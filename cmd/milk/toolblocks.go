package main

import (
	"encoding/json"
	"io"
	"regexp"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/livebuf"
	"github.com/scoutme/milk/internal/sgr"
	"github.com/scoutme/milk/internal/tags"
)

// Tool-call fold containers — the tool-side sibling of ADR-0067's think
// blocks (issue: reuse the inline-preview machinery for tools). Every tool
// call the main turn runs becomes a fold container anchored where its
// streamed hint line used to be: a one-line header (`▸ bash · git status —
// 34 lines`, `· running` until the outcome lands, `· error` on failure) with
// the full input and output in the body — the data the transcript only ever
// hinted at (`» name: summary`), fed live by onToolCallView/onToolCallDone
// (internal/agent/local) and closed at turn end.
//
// Display rules — deliberately the think-block rules (the same machinery
// renders both, over the same fold surface, with disjoint header patterns):
//   - The header always renders; folded by default; a user-set expand state
//     pins against the turn-boundary tidy (/tools expand opts out, exactly
//     like /think expand).
//   - Clicking a header toggles that block (toolBlockAtLine — same ordinal
//     argument as thinkBlockAtLine, gated on the header's own paint via
//     foldHeaderStyleRow so header-shaped text quoted inside an expanded
//     body never counts toward the ordinal; the accepted residual is only a
//     quote that carries the exact header SGR signature — summaries and
//     outputs are not adversarial input).
//   - The header truncates to the viewport width so it is always one row —
//     the ordinal hit-test counts complete headers per row and a wrapped
//     header would never complete its first row.
//   - The container renders on the shared fold surface (ansiThinkBg — one
//     "inspectable region" family; the header pattern and body style
//     distinguish reasoning from execution), so tintThinkSurface paints its
//     rows full-width and transcriptPlainLines keeps copy/hit-testing plain.
//
// Ownership: blocks are created only for main-turn runs — the view callback
// is out-gated (isMainTurnOut) so job/workflow/buffer streams keep their
// streamed `»` hints untouched. workflowDisplaySend translates a start into
// a plain hint chunk for the workflow's live view instead.

// toolBlock is one tool-call fold container in the visible transcript.
type toolBlock struct {
	// anchor is the byte offset in model.transcript this block renders
	// after (same contract as thinkBlock.anchor; shifted by
	// adjustBlockAnchors on retract surgery).
	anchor int
	// seq orders containers that share an anchor (creation order across
	// both block families — a tool call and the reasoning block it closed
	// can sit on the same byte offset).
	seq int
	// closed is true once the outcome arrived or the turn ended. While
	// open the header carries `· running`.
	closed bool
	// expanded/userSet mirror thinkBlock: folded by default, a user
	// choice pins against the turn-boundary tidy.
	expanded bool
	userSet  bool

	id, name, summary string
	// argsText is the pretty-printed input, computed once at creation;
	// body() appends the outcome when it arrives.
	argsText string
	result   string
	// hasResult distinguishes "outcome landed and was empty" from "no
	// outcome yet" (a cancelled turn closes without one).
	hasResult bool
	isError   bool
}

// prettyArgs renders a tool call's raw argument JSON indented for display,
// falling back to the raw string when it isn't JSON (providers without a
// JSON argument blob).
func prettyArgs(argsJSON string) string {
	argsJSON = strings.TrimSpace(argsJSON)
	if argsJSON == "" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(argsJSON), &v); err != nil {
		return argsJSON
	}
	out, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return argsJSON
	}
	return string(out)
}

// body returns the block's full body text: the pretty input, and once the
// outcome landed, a blank line and the result.
func (b *toolBlock) body() string {
	if !b.hasResult {
		return b.argsText
	}
	if b.argsText == "" {
		return b.result
	}
	return b.argsText + "\n\n" + b.result
}

// toolLines reports the block's rendered body line count (for the fold
// header) — same counting as thinkLines.
func (b *toolBlock) toolLines() int {
	s := b.body()
	if s == "" {
		return 0
	}
	n := strings.Count(s, "\n")
	if !strings.HasSuffix(s, "\n") {
		n++
	}
	return n
}

// toolHeader renders the one-line fold header: glyph, `name · summary`, the
// body line count, then ` · running` while the outcome is pending and
// ` · error` on a failed one. The summary truncates to fit the row (the
// ordinal hit-test needs a complete header on exactly one row). The ` — N
// lines` form is what makes the tool pattern disjoint from think headers
// (`▸ thinking · N lines` — no em-dash before the count).
func (m *model) toolHeader(b *toolBlock) string {
	glyph := "▸"
	if b.expanded {
		glyph = "▾"
	}
	tail := " — " + lineLabel(b.toolLines())
	if !b.closed {
		tail += " · running"
	}
	if b.isError {
		tail += " · error"
	}
	mid := b.name
	if b.summary != "" {
		mid += " · " + b.summary
	}
	head := glyph + " " + mid
	if w := m.vpWidth(); w > 0 {
		// Reserve the tail so it never gets cut: the count is the one
		// piece the hit-test and the reader both need.
		if room := w - ansi.StringWidth(tail) - 1; room > 8 {
			if ansi.StringWidth(head) > room {
				head = ansi.Truncate(head, room, "…")
			}
		}
	}
	return toolHeaderLine(head + tail)
}

// toolHeaderLine styles a tool fold header: accent-italic on the fold
// surface — the accent keeps execution distinct from reasoning's muted
// header on the same surface (ADR-0070's italic-tool-name vocabulary).
func toolHeaderLine(s string) string {
	if th.skin {
		return thinkSurfaceLines(s, ansiThinkBg+"\033[3m"+tkAccent.sgrFg())
	}
	return thinkSurfaceLines(s, ansiThinkBg+ansiDim)
}

// toolBodyLine styles an expanded body: plain full-contrast text on the
// fold surface (no reasoning tint, no italic — input/output is data, not
// thought).
func toolBodyLine(s string) string {
	if th.skin {
		return thinkSurfaceLines(compactBlankLines(s), ansiThinkBg+tkText.sgrFg())
	}
	if tkText.present() {
		// Body ink as data: a classic theme that declares text paints its
		// tool data with it; palette-less themes keep the terminal default.
		return thinkSurfaceLines(s, ansiThinkBg+tkText.sgrFg())
	}
	return thinkSurfaceLines(s, ansiThinkBg)
}

// renderToolBlock renders one block's container (header + optional body).
// Same contract as renderThinkBlock: always ends with a newline, never
// starts mid-line.
func (m *model) renderToolBlock(b *toolBlock) string {
	var sb strings.Builder
	sb.WriteString(m.toolHeader(b))
	sb.WriteString("\n")
	if b.expanded {
		if body := b.body(); body != "" {
			sb.WriteString(toolBodyLine(body))
			if !strings.HasSuffix(body, "\n") {
				sb.WriteString("\n")
			}
		}
	}
	return sb.String()
}

// toolHeaderRe matches a complete tool fold header anywhere in a row —
// folded or expanded, running or error. The ` — N lines` anchor keeps it
// disjoint from think headers (checked in both directions by tests). The
// span is LAZY (`.+?`): the markdown reflow can glue two headers onto one
// render row (the way "intro text▸ thinking · 2 lines" glues text+header),
// and a greedy span would swallow both into one match — silently dropping
// every glued header after the first from the click ordinal and toggling a
// block a few entries before the clicked one.
var toolHeaderRe = regexp.MustCompile(`[▸▾] .+? — [0-9]+ lines?( · running| · error)?`)

// foldFamilyNone / foldFamilyThink / foldFamilyTool label which fold family
// a click row belongs to.
const (
	foldFamilyNone = iota
	foldFamilyThink
	foldFamilyTool
)

// foldSpan is one fold header's extent on a render row: its family and its
// [start,end) in terminal CELL columns — the coordinate system a mouse
// click reports (ev.X), NOT the byte offsets the header patterns return.
type foldSpan struct {
	family     int
	start, end int
}

// foldHeaderSpans finds every fold header one ANSI-stripped render row
// carries and returns their extents in cell columns, sorted by (start,
// end). Three rules beyond the raw patterns:
//
//  1. Think spans match FIRST and are masked out (byte-preserving) before
//     the tool pattern runs. The tool span is lazy (`.+?`) but still anchors
//     at ANY [▸▾] glyph, so on a glued "▸ thinking · 2 lines▸ bash · x — 3
//     lines" row it starts on the THINK glyph and swallows across to the
//     tool's ` — N lines` tail — one tool match overlapping the think
//     match, every column on the row claiming the tool family. Masking the
//     think spans kills the swallow and the overlap.
//  2. A think match contained in a tool span is dropped: a tool summary can
//     quote the think format ("▸ bash · grep '▸ thinking · 2 lines' — 3
//     lines"), and that quote is body text of the tool header, not a second
//     header — counting it used to skew every think ordinal below it.
//  3. Offsets convert to cell columns via ansi.StringWidth of the prefix.
//     The patterns report byte offsets, but every header carries multi-byte
//     glyphs (▸ 3 bytes, · 2, — 3): byte spans ran 2–5+ columns right of
//     the visible text, so a click on a glued row's later entry landed
//     inside the earlier entry's span and toggled the block before it.
//
// The container paint gate stays the callers' (headerSpansRow on a TTY): a
// header shape without the container signature is body text. This plain
// form is the predicate for tests and tools.
func foldHeaderSpans(s string) []foldSpan {
	return foldHeaderSpansFiltered(s, nil)
}

// foldHeaderSpansFiltered is foldHeaderSpans keeping only the matches whose
// glyph passes accept (given the match's byte offset in s). headerSpansRow
// passes the paint check there; nil accepts everything.
func foldHeaderSpansFiltered(s string, accept func(start int) bool) []foldSpan {
	masked := []byte(s)
	type bspan struct{ start, end int }
	var think []bspan
	for _, m := range thinkHeaderRe.FindAllStringIndex(s, -1) {
		think = append(think, bspan{m[0], m[1]})
		for i := m[0]; i < m[1]; i++ {
			masked[i] = ' '
		}
	}
	col := func(off int) int { return ansi.StringWidth(s[:off]) }
	var spans []foldSpan
	for _, m := range toolHeaderRe.FindAllStringIndex(string(masked), -1) {
		if accept != nil && !accept(m[0]) {
			continue
		}
		spans = append(spans, foldSpan{foldFamilyTool, col(m[0]), col(m[1])})
	}
	for _, t := range think {
		if accept != nil && !accept(t.start) {
			continue
		}
		c0, c1 := col(t.start), col(t.end)
		quoted := false
		for _, sp := range spans {
			if sp.family == foldFamilyTool && c0 >= sp.start && c1 <= sp.end {
				quoted = true
				break
			}
		}
		if !quoted {
			spans = append(spans, foldSpan{foldFamilyThink, c0, c1})
		}
	}
	sort.Slice(spans, func(i, j int) bool { return foldSpanLess(spans[i], spans[j]) })
	return spans
}

// headerSpansRow is foldHeaderSpans over one (still wrapped) render row: on
// a TTY a pattern match only counts when its glyph carries the fold header's
// own paint — the paint active at the glyph (headerPaintActive) *and*
// arriving there directly (the glyph opens the painted span). Content can
// quote the header format anywhere — a tool summary (under the header's own
// paint, which defeated paint-only checks), an expanded body with inline
// code (the backtick spans add dim to the row, which defeated the old
// row-level Contains(ansiDim) gate) — and every such phantom used to inflate
// the header count and skew every click below it (the 2026-12-30 report).
// Off-TTY paintLines is a no-op and rows are plain: the plain predicate is
// used, mirroring the old gate's skip.
func headerSpansRow(row string) []foldSpan {
	plain, at, escBefore := rowPlainStates(row)
	if !isTTY {
		return foldHeaderSpans(plain)
	}
	return foldHeaderSpansFiltered(plain, func(start int) bool {
		if start >= len(at) || !headerPaintActive(at[start]) {
			return false
		}
		// The real header's glyph starts its painted span: paint, glyph.
		// A quoted shape sits mid-span behind visible text (a summary), so
		// requiring the escape run right before the glyph separates the two.
		return start == 0 || escBefore[start]
	})
}

// rowPlainStates strips row's ANSI and records the rendition active before
// every plain byte (indexed by the plain byte offset) plus whether that byte
// directly follows an SGR run — what headerSpansRow needs to tell a real
// header's glyph from a quote inside its summary.
func rowPlainStates(row string) (string, []sgr.State, []bool) {
	var (
		plain     strings.Builder
		at        []sgr.State
		escBefore []bool
		st        sgr.State
		run       bool
	)
	for i := 0; i < len(row); {
		if row[i] == 0x1B && i+1 < len(row) && row[i+1] == '[' {
			j := i + 2
			for j < len(row) && (row[j] < 0x40 || row[j] > 0x7E) {
				j++
			}
			if j < len(row) {
				if row[j] == 'm' {
					st.Apply(row[i+2 : j])
				}
				i = j + 1
				run = true
				continue
			}
		}
		at = append(at, st)
		escBefore = append(escBefore, run)
		run = false
		plain.WriteByte(row[i])
		i++
	}
	return plain.String(), at, escBefore
}

// headerPaintActive reports whether st is the fold header's own paint: the
// thinking surface plus the header ink — dim on the classic surface, italic
// with the header token (accent for tools, muted for thinking) on a skin.
// Bodies share the surface but not this signature, and inline markdown on a
// body row can add dim spans anywhere (backtick runs) — so the distinction
// is checked at the header's glyph, where only the real header's paint is
// ever active. headerSpansRow pairs this with the glyph opening its painted
// span, which also excludes header shapes quoted inside a header's own
// summary (those sit under the same paint, behind visible text).
func headerPaintActive(st sgr.State) bool {
	if st.BG != thinkBgParams {
		return false
	}
	if !th.skin {
		return st.Dim()
	}
	fg := st.FG
	return st.Italic() && fg != "" && (fg == fgOf(tkAccent.sgrFg()) || fg == fgOf(tkMuted.sgrFg()))
}

// fgOf extracts the foreground parameters from one SGR escape (a theme
// token's sgrFg), for comparison against sgr.State.FG.
func fgOf(esc string) string {
	var st sgr.State
	st.Scan(esc)
	return st.FG
}

// foldSpanLess is the total order over fold spans: start column first, end
// column as the tie-break. Ties cannot arise from foldHeaderSpans today
// (every header carries visible glyphs, so distinct match offsets always map
// to distinct columns), but the comparator is total by contract and is
// tested directly — TestFoldSpanLess.
func foldSpanLess(a, b foldSpan) bool {
	if a.start != b.start {
		return a.start < b.start
	}
	return a.end < b.end
}

// toolHeaderCount reports how many tool fold headers one render row carries.
// Same argument as thinkHeaderCount: a complete header, *and* the header's
// own paint at its glyph (headerSpansRow/headerPaintActive) — the container
// signature. A quote without the paint never counts on a TTY; off-TTY
// paintLines is a no-op and the plain predicate runs, mirroring the think
// side. The spans come from headerSpansRow (think spans masked first), so a
// think header glued on the same row can never be swallowed into a tool
// match.
func toolHeaderCount(row string) int {
	n := 0
	for _, sp := range headerSpansRow(row) {
		if sp.family == foldFamilyTool {
			n++
		}
	}
	return n
}

// foldHitAt maps a click on one render row to the fold header the click
// landed on: the family whose header span contains the click column (cell
// columns — the coordinate system of ev.X, see foldHeaderSpans) and the
// header's ordinal within the row. The markdown reflow can glue two headers
// — even one of each family — onto a single row, so a row can hold several
// clickable headers and the column decides which one the user meant. A row
// with exactly one header claims the click wherever on the row it landed
// (container rows paint full-width; a click on the padding is still "on the
// header"); with several, a click outside every span falls back to the
// nearest header at or before the column, else the first. col < 0 selects
// the first header — the column-less path the family at-line helpers use.
// The container paint gate is the span finder's (headerSpansRow: a quoted
// header shape without the header's own paint is body text).
func foldHitAt(row string, col int) (family, ordinal int) {
	hits := headerSpansRow(row)
	if len(hits) == 0 {
		return foldFamilyNone, -1
	}
	pick := 0
	if col >= 0 {
		pick = -1
		for i, h := range hits {
			if col >= h.start && col < h.end {
				pick = i
				break
			}
			if h.start <= col {
				pick = i
			}
		}
		if pick < 0 {
			pick = 0
		}
	}
	ord := 0
	for _, h := range hits[:pick] {
		if h.family == hits[pick].family {
			ord++
		}
	}
	return hits[pick].family, ord
}

// foldBlockAtClick maps a click at (line, col) of the wrapped-transcript
// render to the fold block whose header the click landed on. Headers render
// in blocksForRender order (anchor, then creation seq) — the family arrays
// are creation order, and the two can diverge — so the clicked header's
// ordinal among its family's *rendered* headers indexes that render order.
func (m *model) foldBlockAtClick(line, col int) (tool bool, idx int) {
	if line < 0 {
		return false, -1
	}
	rows := strings.Split(m.wrappedTranscript(), "\n")
	if line >= len(rows) {
		return false, -1
	}
	family, inRow := foldHitAt(rows[line], col)
	if family == foldFamilyNone {
		return false, -1
	}
	above := 0
	for i := 0; i < line; i++ {
		if family == foldFamilyTool {
			above += toolHeaderCount(rows[i])
		} else {
			above += thinkHeaderCount(rows[i])
		}
	}
	ordinal := above + inRow
	k := 0
	for _, e := range blocksForRender(m.thinkBlocks, m.toolBlocks) {
		if (family == foldFamilyTool) != e.tool {
			continue
		}
		if k == ordinal {
			return e.tool, e.idx
		}
		k++
	}
	return false, -1
}

// toolBlockAtLine maps a clicked transcript row to the tool-block index whose
// fold header sits there, or -1 (the column-less form of foldBlockAtClick —
// on a glued multi-header row it claims the first header).
func (m *model) toolBlockAtLine(line int) int {
	tool, idx := m.foldBlockAtClick(line, -1)
	if !tool {
		return -1
	}
	return idx
}

// openToolBlock creates the block for a starting tool call, anchored at the
// transcript's current end — the position its streamed hint line used to
// occupy. Always folded (no auto-open: the header's `· running` is the
// live signal, exactly like a streaming think header's line count).
func (m *model) openToolBlock(msg toolCallStartMsg) {
	b := toolBlock{
		anchor: m.transcript.Len(),
		seq:    m.takeBlockSeq(),
		id:     msg.id,
		name:   msg.name,
		// Constructor invariant: headers are one row by construction,
		// whatever the sender passed (the producers flatten too — this is
		// the guarantee at the sink; toolHeaderRe cannot span \n, so a
		// multi-line summary would mean an unclickable, uncollapsible
		// block).
		summary:  flattenSummary(msg.summary),
		argsText: prettyArgs(msg.argsJSON),
	}
	m.toolBlocks = append(m.toolBlocks, b)
	m.invalidateThinkDisplay()
}

// completeToolBlock lands a tool outcome on its block: body gains the
// result, `· running` drops, `· error` appears on failure. Unknown ids are
// no-ops (a job's outcome can never reach here — the view callback is
// out-gated — but a stale or duplicated id must not misfire either).
func (m *model) completeToolBlock(id, result string, isError bool) {
	found := false
	for i := range m.toolBlocks {
		b := &m.toolBlocks[i]
		if b.id == "" || b.id != id || b.closed {
			continue
		}
		b.result = result
		b.hasResult = true
		b.isError = isError
		b.closed = true
		if !b.userSet {
			b.expanded = false
		}
		found = true
	}
	if found {
		m.invalidateThinkDisplay()
	}
}

// closeOpenToolBlock ends every still-running block — turn end (a cancelled
// or interrupted call never produced an outcome; args-only body stays
// truthful) and the next turn's start as a defensive sweep. No-op when
// nothing is open.
func (m *model) closeOpenToolBlock() {
	changed := false
	for i := range m.toolBlocks {
		b := &m.toolBlocks[i]
		if b.closed {
			continue
		}
		b.closed = true
		if !b.userSet {
			b.expanded = false
		}
		changed = true
	}
	if changed {
		m.invalidateThinkDisplay()
	}
}

// toggleToolBlock flips one block's expand state and pins it (userSet) —
// the click action, same semantics as toggleThinkBlock minus the fold-status
// bookkeeping (toolFoldOpen is the session status; toggling one block does
// not redefine what new blocks do — /tools expand does).
func (m *model) toggleToolBlock(idx int) {
	if idx < 0 || idx >= len(m.toolBlocks) {
		return
	}
	b := &m.toolBlocks[idx]
	b.userSet = true
	b.expanded = !b.expanded
	m.invalidateThinkDisplay()
}

// setAllToolBlocks expands or folds every block, pinning each (userSet) and
// setting the session's tool fold status for the turn-boundary tidy —
// /tools expand|collapse, mirroring setAllThinkBlocks.
func (m *model) setAllToolBlocks(expanded bool) {
	changed := false
	for i := range m.toolBlocks {
		if m.toolBlocks[i].expanded != expanded || !m.toolBlocks[i].userSet {
			m.toolBlocks[i].userSet = true
			m.toolBlocks[i].expanded = expanded
			changed = true
		}
	}
	m.toolFoldOpen = expanded
	if changed {
		m.invalidateThinkDisplay()
	}
}

// ctrlTChordWindow is the double-press window for Ctrl+T's fold-all chord —
// a package var so tests can drive chord legs without sleeping.
var ctrlTChordWindow = 400 * time.Millisecond

// handleCtrlT is Ctrl+T: one press toggles the most recent thinking block
// (unchanged); two presses within ctrlTChordWindow fold every fold
// container — thinking and tool blocks alike (the "collapse all"
// counterpart), pinning each and setting both fold statuses so the
// turn-boundary tidy stays coherent (/think collapse + /tools collapse in
// one gesture).
//
// The window compares against the previous press and EVERY press stamps
// lastCtrlTPress — chord legs included. Held-key auto-repeat (first repeat
// ~500ms apart, then rapid) therefore settles into repeated fold-alls
// (idempotent) instead of a toggle cascade, and a press outside the window
// is a fresh single toggle. Fold-all is silent, like every keyboard fold.
func (m model) handleCtrlT() model {
	now := time.Now()
	chord := !m.lastCtrlTPress.IsZero() && now.Sub(m.lastCtrlTPress) <= ctrlTChordWindow
	m.lastCtrlTPress = now
	if chord {
		m.setAllThinkBlocks(false)
		m.setAllToolBlocks(false)
		return m
	}
	return m.toggleLastThinkBlock()
}

// collapseToolBlocksBefore folds every block before index n — the
// turn-boundary tidy, gated on the tool fold status exactly like the think
// tidy (/tools expand defines the current default and opts out).
func (m *model) collapseToolBlocksBefore(n int) {
	if m.toolFoldOpen {
		return
	}
	if n > len(m.toolBlocks) {
		n = len(m.toolBlocks)
	}
	changed := false
	for i := 0; i < n; i++ {
		if m.toolBlocks[i].expanded {
			m.toolBlocks[i].expanded = false
			m.toolBlocks[i].userSet = true
			changed = true
		}
	}
	if changed {
		m.invalidateThinkDisplay()
	}
}

// isMainTurnOut reports whether the agent's run writer ultimately delivers to
// the main turn's program send — the ownership test behind out-gated view
// callbacks. The chain is deeper than its terminals: runTurn wraps sendWriter
// in touchWriter (idle watchdog), dispatch wraps that in activityWriter
// (spinner), and local.Run wraps that in the tags writers (need/percept
// interception) whenever tag callbacks are set — which they always are for a
// dispatched turn. Every transparent wrapper in that chain must unwrap here;
// anything else (job live buffers, workflow buffers, plain writers) returns
// false and keeps its streamed hints. (The original gate knew only
// touchWriter/sendWriter, so it returned false for EVERY real turn and no
// fold container was ever created — live symptom: tools kept their » prefix.)
func isMainTurnOut(out io.Writer) bool {
	for {
		switch w := out.(type) {
		case *sendWriter:
			return true
		case *touchWriter:
			out = w.w
		case *activityWriter:
			out = w.w
		case *tags.TagWriter:
			out = w.W
		case *tags.PerceptWriter:
			out = w.W
		default:
			return false
		}
	}
}

// startToolView swaps the main area to a tool-only view (/tools view): every
// block's fold header plus its full body, force-expanded, over the static
// preview attach view — the tool-side mirror of startThinkView, so full
// inputs and outputs are inspectable independent of the transcript's scroll
// position.
func (m model) startToolView() (model, tea.Cmd) {
	if len(m.toolBlocks) == 0 {
		m.notify("no tool blocks in this session yet", "")
		return m, nil
	}
	var sb strings.Builder
	for i := range m.toolBlocks {
		b := &m.toolBlocks[i]
		if i > 0 {
			sb.WriteString("\n")
		}
		v := *b
		v.expanded = true
		sb.WriteString(m.toolHeader(&v))
		sb.WriteString("\n")
		if body := b.body(); body != "" {
			sb.WriteString(toolBodyLine(body))
			if !strings.HasSuffix(body, "\n") {
				sb.WriteString("\n")
			}
		}
	}
	buf := livebuf.New(thinkViewMaxBytes)
	buf.Append([]byte(sb.String()))
	cmd := m.startAttach(attachPreview, "", "tools", buf)
	return m, cmd
}

// adjustBlockAnchors shifts BOTH families' anchors after retractStreamed
// replaced [idx, idx+oldLen) with newLen bytes of text (renamed from
// adjustThinkAnchors: the surgery no longer knows which family sits past
// the replaced region).
func (m *model) adjustBlockAnchors(idx, oldLen, newLen int) {
	delta := newLen - oldLen
	shift := func(a *int) {
		switch {
		case *a >= idx+oldLen:
			*a += delta
		case *a > idx:
			*a = idx + newLen
		}
	}
	for i := range m.thinkBlocks {
		shift(&m.thinkBlocks[i].anchor)
	}
	for i := range m.toolBlocks {
		shift(&m.toolBlocks[i].anchor)
	}
}

// takeBlockSeq hands out the next creation order for either block family
// (splice tie-break — see blocksForRender). Monotonic for the model's
// lifetime; never reset, it only orders.
func (m *model) takeBlockSeq() int {
	m.blockSeq++
	return m.blockSeq
}

// withMainToolCallView attaches the fold-container view callbacks to a
// session agent (buildTUIAgents — never the shared wiring, so jobs, workflow
// runners and agent-as-tool copies built from da.agentWiring keep their
// streamed `»` hints untouched). The callbacks are out-gated: only the main
// turn's stream (isMainTurnOut) yields a message, and `send` is the caller's
// display route — raw program send for main turns, workflowDisplaySend for
// workflow steps, which translates a start into its plain hint chunk.
func withMainToolCallView(a *local.Agent, send func(tea.Msg)) *local.Agent {
	return a.WithOnToolCallView(mainToolCallView(send)).
		WithOnToolCallDone(mainToolCallDone(send))
}

// mainToolCallView builds the start-side view callback for a display route:
// out-gated (only the main turn's stream yields a message) and send-captured.
// Split from withMainToolCallView so the gate is testable without an agent.
func mainToolCallView(send func(tea.Msg)) func(out io.Writer, id, name, summary, argsJSON, diff, hintText string) bool {
	return func(out io.Writer, id, name, summary, argsJSON, diff, hintText string) bool {
		if !isMainTurnOut(out) {
			return false
		}
		send(toolCallStartMsg{id: id, name: name, summary: summary,
			argsJSON: argsJSON, diff: diff, hintText: hintText})
		return true
	}
}

// mainToolCallDone is the outcome-side twin (same gate, same route).
func mainToolCallDone(send func(tea.Msg)) func(out io.Writer, id, result string, isError bool) bool {
	return func(out io.Writer, id, result string, isError bool) bool {
		if !isMainTurnOut(out) {
			return false
		}
		send(toolCallEndMsg{id: id, result: result, isError: isError})
		return true
	}
}

// sortBlocksForRender orders both families for the display splice: by
// anchor, ties by creation sequence (a tool call and the reasoning block it
// closed share the transcript end; the one created first renders first).
type renderBlock struct {
	tool        bool
	idx         int
	anchor, seq int
}

func blocksForRender(think []thinkBlock, tools []toolBlock) []renderBlock {
	all := make([]renderBlock, 0, len(think)+len(tools))
	for i := range think {
		all = append(all, renderBlock{tool: false, idx: i, anchor: think[i].anchor, seq: think[i].seq})
	}
	for i := range tools {
		all = append(all, renderBlock{tool: true, idx: i, anchor: tools[i].anchor, seq: tools[i].seq})
	}
	// SliceStable: a full tie (manually-built blocks sharing anchor and a
	// zero seq) keeps the concatenation order — deterministic for tests and
	// harmless in production, where every created block has a unique seq.
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].anchor != all[j].anchor {
			return all[i].anchor < all[j].anchor
		}
		return all[i].seq < all[j].seq
	})
	return all
}
