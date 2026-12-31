package main

// The find bar (issue #595): ctrl+f opens it, ctrl+shift+g back-searches.
// One search surface for the three places text lives in the TUI:
//
//   - the transcript — every match underlined in place, the current one
//     reverse-video, stepping scrolls the match into view;
//   - the focused side panel — the panel's rows are filtered to the
//     matches (the title row always stays: the tab strip reads row 0), and
//     stepping moves the row cursor;
//   - an attached view (background job / workflow / preview) — like the
//     transcript: highlight + step-scroll.
//
// The scope resolves once, when the bar opens (focused panel > attached
// view > transcript), and is pinned for the search's lifetime. While the
// bar is open it owns every key: Update routes to handleFindKey below the
// pending prompts and above the attach/PTY/busy branches, so search works
// mid-turn and over an attached view. One exception — the embedded shell
// keeps ctrl+f/ctrl+u as readline keys (pty_pane.go), so the bar stands
// down there. ↑/↓ walk the search history (accepted queries), not the
// matches — stepping is ctrl+f / ctrl+shift+g only.
//
// Matching is rune-wise and case-insensitive via per-rune unicode.ToLower —
// NOT strings.ToLower, whose special casing (İ → "i̇") is not length-
// preserving and would shift every match offset. Match offsets are computed
// on the ANSI-stripped line and applied through sgr.Highlight, which counts
// visible runes — the styled row keeps its own styling and the coordinates
// stay exact. Highlights are fixed SGR pairs (underline for matches, reverse
// video for the current one): theme-independent, testable without a TTY.
//
// The design doc is docs/internal/design/find-bar.md; the key decisions
// (retiring the ctrl+u/ctrl+f paging aliases, the shell exception, the
// panel-filter keep map) live in ADR-0116.

import (
	"fmt"
	"slices"
	"strings"
	"unicode"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/sgr"
	viewport "github.com/scoutme/milk/internal/vp"
)

// Fixed SGR pairs for the find highlights: matches underline (4), the
// current match reverse-videoes (7). Not theme-aware on purpose — the
// escapes are the test surface (no TTY needed to pin them).
const (
	findMatchOn    = "\x1b[4m"
	findMatchOff   = "\x1b[24m"
	findCurrentOn  = "\x1b[7m"
	findCurrentOff = "\x1b[27m"
)

// findMaxMatches caps one search's match list: a one-letter query over a
// huge transcript would otherwise materialise tens of thousands of spans.
// The cap truncates from the end (the newest matches fall off first).
const findMaxMatches = 10000

// findScope is what the bar searches. Resolved at open, pinned after.
type findScope int

const (
	findScopeTranscript findScope = iota
	findScopePanel
	findScopeAttach
)

// findMatch is one hit: a line index into the search's row source (the
// transcript's cached rows, the attach view's content rows, or — panel
// scope — the filtered display rows) plus the match's [start, end) span in
// visible-rune offsets of the ANSI-stripped line, the coordinate space
// sgr.Highlight takes.
type findMatch struct {
	line, start, end int
}

// findState is the whole find bar. It lives on the model as `find`; zero
// value is "never used" (inactive, no query, transcript scope).
type findState struct {
	active  bool      // the bar is open and owns the keyboard
	kept    bool      // highlights survive the bar: Enter closed it (Esc clears)
	back    bool      // opened in back mode — the prompt reads "?"
	scope   findScope // resolved at open, pinned
	region  panelRegion
	query   string
	matches []findMatch
	idx     int // the current match

	// History walk (↑/↓ while the bar is open): histIdx is the position in
	// m.findHistory being shown — len(history) is the live position (what
	// the user typed), histLive holds the live query while a walk is in
	// progress so Down past the newest entry restores it. -1 = not walking.
	histIdx  int
	histLive string

	// origLine is the panel filter's keep map: origLine[display row] = raw
	// row. Maintained by sidePanelLines' filter pass, read by findRawLine
	// and filterGridIDs. Stale once the filter is inactive — every reader
	// guards on findFilters, which requires the bar open.
	origLine []int
}

// --- pure matching helpers (no model state: the test surface) ---

// foldRunes lowercases s rune by rune. unicode.ToLower is a 1:1 mapping, so
// the folded slice keeps the original's indices — strings.ToLower is not
// (its special casing changes lengths and would shift every offset).
func foldRunes(s string) []rune {
	rs := []rune(s)
	for i, r := range rs {
		rs[i] = unicode.ToLower(r)
	}
	return rs
}

// findSpans returns the [start, end) visible-rune spans of every
// non-overlapping occurrence of q in the folded line, left to right. An
// empty q matches nothing — "no query" means "no search", not "match all".
func findSpans(folded, q []rune) [][2]int {
	if len(q) == 0 || len(folded) < len(q) {
		return nil
	}
	var spans [][2]int
	for i := 0; i+len(q) <= len(folded); i++ {
		if slices.Equal(folded[i:i+len(q)], q) {
			spans = append(spans, [2]int{i, i + len(q)})
			i += len(q) - 1 // occurrences never overlap
		}
	}
	return spans
}

// findLineMatches returns every match on one (already styled) row.
func findLineMatches(styled string, q []rune) [][2]int {
	return findSpans(foldRunes(ansi.Strip(styled)), q)
}

// filterPanelLines applies the find filter to a panel's raw rows. Row 0
// (the title) always survives — the tab strip and the panel chrome read it;
// every other row survives when its stripped text matches. It returns the
// filtered rows, the keep map (origLine[display] = raw) and one match per
// surviving row (its first hit): panel stepping moves the cursor to rows,
// and the filter itself already shows where each row matched.
func filterPanelLines(raw []string, q []rune) (filtered []string, orig []int, matches []findMatch) {
	if len(raw) == 0 {
		return nil, nil, nil
	}
	filtered = append(filtered, raw[0])
	orig = append(orig, 0)
	for i := 1; i < len(raw); i++ {
		spans := findLineMatches(raw[i], q)
		if len(spans) == 0 {
			continue
		}
		filtered = append(filtered, raw[i])
		orig = append(orig, i)
		matches = append(matches, findMatch{line: len(filtered) - 1, start: spans[0][0], end: spans[0][1]})
	}
	return filtered, orig, matches
}

// findPanelName names a panel for the bar's scope suffix — the names
// /panel understands.
func findPanelName(region panelRegion) string {
	switch region {
	case regionMemory:
		return "memory"
	case regionTasks:
		return "tasks"
	case regionBackground:
		return "jobs"
	case regionWorkflow:
		return "workflow"
	case regionProject:
		return "files"
	case regionGit:
		return "git"
	}
	// regionNone — not a panel. Unreachable from the bar, which resolves a
	// real region at open; the fallback satisfies the compiler and is
	// pinned by a test.
	return "panel"
}

// --- model state predicates ---

// findFilters reports whether a side panel is currently rendered through
// the find filter: the bar is open, panel scope, this panel, and a query
// is set. Every display→raw translation guards on this, so an inactive bar
// leaves all panel indices in their raw space.
func (m *model) findFilters(region panelRegion) bool {
	return m.find.active && m.find.scope == findScopePanel &&
		m.find.region == region && m.find.query != ""
}

// findHighlightOn reports whether the highlights paint for a scope: a query
// is set, results exist, and they are live — the bar open, or kept open by
// an Enter close.
func (m *model) findHighlightOn(scope findScope) bool {
	return m.find.query != "" && len(m.find.matches) > 0 &&
		(m.find.active || m.find.kept) && m.find.scope == scope
}

// findRawLine translates a display row to the raw row it points at under an
// active panel filter (the keep map). Outside a filter it is the identity —
// every caller passes through here unconditionally.
func (m *model) findRawLine(region panelRegion, line int) int {
	if m.findFilters(region) && line >= 0 && line < len(m.find.origLine) {
		return m.find.origLine[line]
	}
	return line
}

// filterGridIDs renumbers a multi-root grid's id column through the keep
// map, so the cursor walk counts the filtered rows' ids (parallel to the
// filtered display rows).
func (m *model) filterGridIDs(ids []string) []string {
	out := make([]string, 0, len(m.find.origLine))
	for _, raw := range m.find.origLine {
		if raw >= 0 && raw < len(ids) {
			out = append(out, ids[raw])
		}
	}
	return out
}

// --- open / close / reset ---

// findOpen opens the bar. back distinguishes the two entry keys: ctrl+f
// (forward) and ctrl+shift+g (back mode — the prompt reads "?"). A fresh
// open always starts with an empty query (issue #595 round 2): the
// previous queries live in the search history (↑/↓ walks it), not in the
// bar — reopening never resurrects stale highlights either.
func (m *model) findOpen(back bool) {
	m.find.active = true
	m.find.kept = false
	m.find.back = back
	m.find.query = ""
	m.find.matches = nil
	m.find.origLine = nil
	m.find.histIdx = -1
	m.find.histLive = ""
	m.findResolveScope()
	m.findRecompute()
	m.clampFindIdx()
	obs.Debug("find.open", "back", back, "scope", int(m.find.scope))
}

// findResolveScope picks the search target: the focused panel wins (the bar
// opened where the user's keyboard is), then an attached view, then the
// transcript. The choice pins — rotating focus or attaching mid-search does
// not re-target it; Esc + reopen does.
func (m *model) findResolveScope() {
	if r := m.focusedPanel(); r != regionNone {
		m.find.scope = findScopePanel
		m.find.region = r
		return
	}
	if m.attached != nil {
		m.find.scope = findScopeAttach
		return
	}
	m.find.scope = findScopeTranscript
}

// findCancel is Esc: close the bar and clear the search entirely. The
// panel cursor is carried over to its raw row first when a filter was up —
// lifting the filter must not leave the cursor pointing at a stranger.
func (m *model) findCancel() {
	m.findReset()
}

// findReset closes the bar and clears every piece of search state. It is
// also the ctrl+c path: Update calls it and lets the same press fall
// through to the normal interrupt/quit handling.
func (m *model) findReset() {
	if m.findFilters(m.find.region) {
		m.panelCursorLine = m.findRawLine(m.find.region, m.panelCursorLine)
	}
	m.find = findState{}
}

// findSubmit is Enter: jump to the current match, close the bar, keep the
// highlights (they drop the moment the bar reopens with its fresh query).
// The query is recorded in the search history first — Enter is the accept
// key, the same line a shell saves on.
func (m *model) findSubmit() {
	m.findPushHistory(m.find.query)
	m.findJumpCurrent()
	if m.find.scope == findScopePanel {
		// The filter lifts on close: carry the cursor to the raw row it
		// pointed at, then re-scroll it into the unfiltered window.
		m.panelCursorLine = m.findRawLine(m.find.region, m.panelCursorLine)
		m.scrollCursorIntoView(m.find.region)
	}
	m.find.active = false
	m.find.kept = len(m.find.matches) > 0
}

// --- recompute ---

// findRecompute rebuilds the match list for the pinned scope from the
// current row source. Panel scope delegates to sidePanelLines' filter pass
// (the rows ARE the filter's output); an empty query clears the list.
func (m *model) findRecompute() {
	switch m.find.scope {
	case findScopeTranscript:
		m.findRecomputeTranscript(m.txLinesCache)
	case findScopeAttach:
		if m.attached != nil {
			m.findRecomputeAttach(m.attachContentLines())
		}
	case findScopePanel:
		if m.find.query != "" {
			m.sidePanelLines(m.find.region) // the filter pass refreshes matches + keep map
		} else {
			m.find.matches = nil
			m.find.origLine = nil
		}
	}
	m.clampFindIdx()
}

// findRecomputeTranscript walks the transcript's cached display rows and
// collects every match. The list is capped (findMaxMatches).
func (m *model) findRecomputeTranscript(lines []string) {
	m.find.matches = nil
	if m.find.query == "" {
		return
	}
	q := foldRunes(m.find.query)
	for i, line := range lines {
		for _, sp := range findLineMatches(line, q) {
			m.find.matches = append(m.find.matches, findMatch{line: i, start: sp[0], end: sp[1]})
			if len(m.find.matches) >= findMaxMatches {
				return
			}
		}
	}
}

// findRecomputeAttach is the attach view's twin: the live buffer's wrapped
// rows are the source, rebuilt on every resync so a growing job output
// keeps its matches fresh.
func (m *model) findRecomputeAttach(lines []string) {
	m.find.matches = nil
	if m.find.query == "" {
		return
	}
	q := foldRunes(m.find.query)
	for i, line := range lines {
		for _, sp := range findLineMatches(line, q) {
			m.find.matches = append(m.find.matches, findMatch{line: i, start: sp[0], end: sp[1]})
			if len(m.find.matches) >= findMaxMatches {
				return
			}
		}
	}
}

// findQueryChanged runs after the query text changed (typing, backspace,
// paste): matches rebuild, and the selection restarts at the search's
// leading edge — first match forward, last match in back mode.
func (m *model) findQueryChanged() {
	switch m.find.scope {
	case findScopePanel:
		if m.find.query == "" {
			m.find.matches = nil
			m.find.origLine = nil
		} else {
			m.sidePanelLines(m.find.region) // the filter pass refreshes matches + keep map
		}
	default:
		m.findRecompute()
	}
	switch {
	case len(m.find.matches) == 0:
		m.find.idx = 0
	case m.find.back:
		m.find.idx = len(m.find.matches) - 1
	default:
		m.find.idx = 0
	}
}

func (m *model) clampFindIdx() {
	m.find.idx = min(max(m.find.idx, 0), max(len(m.find.matches)-1, 0))
}

// --- stepping and jumping ---

// findStep moves the selection by dir (wrapping) and jumps to the new
// current match.
func (m *model) findStep(dir int) {
	if len(m.find.matches) == 0 {
		return
	}
	m.find.idx = (m.find.idx + dir + len(m.find.matches)) % len(m.find.matches)
	m.findJumpCurrent()
}

// findJumpCurrent scrolls/cursors to the current match.
func (m *model) findJumpCurrent() {
	if len(m.find.matches) == 0 {
		return
	}
	mt := m.find.matches[m.find.idx]
	switch m.find.scope {
	case findScopeTranscript:
		findCenterLine(&m.vp, mt.line)
	case findScopeAttach:
		if m.attached != nil {
			findCenterLine(&m.attached.vp, mt.line)
		}
	case findScopePanel:
		m.panelCursorCell = 0
		m.panelCursorLine = mt.line // a filtered display row
		m.scrollCursorIntoView(m.find.region)
		m.syncLayout()
	}
}

// findCenterLine scrolls a viewport just enough to bring line into view —
// centred when it had to move, untouched when already visible.
func findCenterLine(vp *viewport.Model, line int) {
	h := vp.Height()
	if line < vp.YOffset() || line >= vp.YOffset()+h {
		vp.SetYOffset(max(line-h/2, 0))
	}
}

// --- rendering ---

// applyFindHighlights paints the find matches onto rows: every match
// underlined, the current one reverse-video. sgr.Highlight counts visible
// runes and re-asserts the highlight after any SGR inside the span, so the
// escapes injected for one match never shift the next match's coordinates.
// Rows past the match list (stale indices after a content shrink) are
// simply never reached.
func (m *model) applyFindHighlights(lines []string) {
	mi := 0
	for i := 0; i < len(lines) && mi < len(m.find.matches); i++ {
		for mi < len(m.find.matches) && m.find.matches[mi].line < i {
			mi++ // matches are ordered by line
		}
		for mi < len(m.find.matches) && m.find.matches[mi].line == i {
			mt := m.find.matches[mi]
			on, off := findMatchOn, findMatchOff
			if mi == m.find.idx {
				on, off = findCurrentOn, findCurrentOff
			}
			lines[i] = sgr.Highlight(lines[i], mt.start, mt.end, on, off)
			mi++
		}
	}
}

// renderFindBar is the hint-slot line: the prompt ("/" forward, "?" back
// mode), the query, the match count, and a dim scope suffix when the search
// is not over the transcript. The query keeps the right-hand end of itself
// when it outgrows the bar (queries grow rightward, like a shell line).
func (m *model) renderFindBar() string {
	prompt := "/"
	if m.find.back {
		prompt = "?"
	}
	count := ""
	switch {
	case m.find.query == "":
	case len(m.find.matches) == 0:
		count = " no matches"
	default:
		count = fmt.Sprintf(" %d/%d", m.find.idx+1, len(m.find.matches))
	}
	scope := ""
	switch m.find.scope {
	case findScopePanel:
		scope = " · " + findPanelName(m.find.region)
	case findScopeAttach:
		scope = " · view"
	}
	q := m.find.query
	overhead := len([]rune(prompt)) + len([]rune(count)) + len([]rune(scope)) + 2 // + prompt's space
	if room := m.width - overhead; len([]rune(q)) > room {
		q = truncateFindQuery(q, room)
	}
	return dim(prompt) + " " + q + dim(count+scope)
}

// truncateFindQuery keeps the rightmost room runes of q, prefixed with an
// ellipsis when there is room for one.
func truncateFindQuery(q string, room int) string {
	rs := []rune(q)
	switch {
	case room <= 0:
		return ""
	case room == 1:
		return string(rs[len(rs)-1:])
	case len(rs) <= room:
		return q
	default:
		return "…" + string(rs[len(rs)-(room-1):])
	}
}

// --- the bar's keyboard ---

// handleFindKey runs while the bar is open (and at open: Update only calls
// it on the two find keys or when the bar is already active). ctrl+c never
// reaches here — Update resets the bar on it and lets the press fall
// through to interrupt/quit.
func (m *model) handleFindKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if !m.find.active {
		// The caller's guard guarantees one of the two find keys.
		if key.Matches(msg, keys.findBack) {
			m.findOpen(true)
		} else {
			m.findOpen(false)
		}
		return m, nil
	}
	switch {
	case key.Matches(msg, keys.find):
		m.findStep(+1)
	case key.Matches(msg, keys.findBack):
		m.findStep(-1)
	case msg.Code == tea.KeyEnter || msg.Code == tea.KeyReturn:
		m.findSubmit()
	case msg.Code == tea.KeyEscape:
		m.findCancel()
	case msg.Code == tea.KeyBackspace:
		m.findBackspace()
	case msg.Code == tea.KeyUp:
		m.findHistoryWalk(-1)
	case msg.Code == tea.KeyDown:
		m.findHistoryWalk(+1)
	case msg.Text != "":
		m.findInsert(msg.Text) // sanitised inside; control chars drop out
	}
	// Everything else is swallowed while the bar owns the keyboard — a
	// half-typed query must not leak into the input, complete, or toggle a
	// panel. Esc/ctrl+c are the ways out.
	return m, nil
}

// --- search history (↑/↓) ---

// findHistoryMax caps the per-session search history; the oldest entries
// fall off first.
const findHistoryMax = 50

// findPushHistory records an accepted query (Enter). Empty queries and a
// repeat of the newest entry are not recorded — the same dedup a shell's
// history does.
func (m *model) findPushHistory(q string) {
	if q == "" {
		return
	}
	if n := len(m.findHistory); n > 0 && m.findHistory[n-1] == q {
		return
	}
	m.findHistory = append(m.findHistory, q)
	if len(m.findHistory) > findHistoryMax {
		m.findHistory = m.findHistory[len(m.findHistory)-findHistoryMax:]
	}
}

// findHistoryWalk moves through the previous queries while the bar is
// open: Up steps to older entries (newest first, like a shell), Down walks
// back toward the live query and restores it past the newest entry. History
// is append-ordered (oldest first); the live position is len(history).
// Typing resets the walk (findInsert/findBackspace), and a walk with an
// empty history is a no-op.
func (m *model) findHistoryWalk(dir int) {
	n := len(m.findHistory)
	if n == 0 {
		return
	}
	if m.find.histIdx < 0 || m.find.histIdx > n {
		m.find.histIdx = n // live position
	}
	if m.find.histIdx == n && dir < 0 {
		m.find.histLive = m.find.query // what Down restores
	}
	m.find.histIdx = min(max(m.find.histIdx+dir, 0), n)
	if m.find.histIdx == n {
		m.find.query = m.find.histLive
	} else {
		m.find.query = m.findHistory[m.find.histIdx]
	}
	m.findQueryChanged()
}

// findInsert appends pasted-or-typed text to the query, sanitised: control
// characters (including the newlines a transcript paste carries) drop out —
// the query is one line.
func (m *model) findInsert(s string) {
	clean := strings.Map(func(r rune) rune {
		if r >= 0x20 && r != 0x7f {
			return r
		}
		return -1
	}, s)
	if clean == "" {
		return
	}
	m.find.histIdx = -1 // typing resumes the live query
	m.find.query += clean
	m.findQueryChanged()
}

func (m *model) findBackspace() {
	if m.find.query == "" {
		return
	}
	m.find.histIdx = -1
	rs := []rune(m.find.query)
	m.find.query = string(rs[:len(rs)-1])
	m.findQueryChanged()
}
