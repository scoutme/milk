package main

// Multi-root workspace (issue #501): the files and git panels can show more
// than one root — the session cwd (always root #0, never removable) plus up
// to panelRootMax-1 user-added roots — managed by the top-level /root
// command. Roots are shared workspace state; the panels are just views over
// them, which is exactly why /root lives outside the /panel family.
//
// Roots persist folder-bound in the panel-state file (ADR-0078): stored
// relative to the file's folder when they live under it, absolute otherwise,
// so a moved checkout degrades gracefully instead of stranding dead entries.
// Persistence rides the same "remember_panel_state" feature gate as every
// other panel preference — with it off, roots are session-only.
//
// Rendering: single-root output is byte-identical to the pre-#501 panels
// (no headings, bare row ids) except for the shared "+ add root…" gesture
// row. Multi-root mode qualifies every path id and expansion key with
// "r<idx>:" and adds one heading row per root, so two roots can both
// contain "src/main.go" without colliding in the row ids, the expansion
// state, or the click handlers. Sentinels (changes row, add-root row) stay
// unqualified and resolve to the cwd.

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

const (
	// panelRootMax caps the total root count (session cwd included). Two:
	// the side-by-side layout (review of the first cut) renders roots as
	// columns in one doubled-width panel — three would need either tabs
	// (hidden roots are invisible roots) or unreadable column widths.
	panelRootMax = 2
)

// projectRootFiles is one extra root's file listing as it arrived from the
// index (files nil = still loading, distinct from a scanned-but-empty root).
type projectRootFiles struct {
	root      string
	files     []string
	truncated bool
}

// gitRootSection is one extra root's git snapshot as it arrived. transient
// marks a retryable probe failure (timeout, lock contention) — the handler
// keeps the last good snapshot instead of flashing a false verdict, exactly
// like the cwd's own transient rule.
type gitRootSection struct {
	root      string
	rows      []gitGraphLine
	branch    string
	dirty     int
	err       string
	transient bool
}

// panelRoots returns the ordered root list: the session cwd first, then the
// user-added extras (all absolute). Nil when no session cwd is bound (tests,
// pre-session startup) — callers treat that as "single-root rendering".
func (m *model) panelRoots() []string {
	if m.st == nil || m.st.cwd == "" {
		return nil
	}
	roots := make([]string, 0, 1+len(m.panelExtraRoots))
	roots = append(roots, m.st.cwd)
	return append(roots, m.panelExtraRoots...)
}

// multiRoot reports whether the panels render more than one root — the
// switch for root-qualified row ids, expansion keys and headings. Keyed on
// the derived list (not just the extras) so a cwd-less edge state can never
// half-enter multi-root rendering.
func (m *model) multiRoot() bool { return len(m.panelRoots()) > 1 }

// rootPath resolves a root index (0 = session cwd) to its absolute path.
func (m *model) rootPath(idx int) string {
	if m.st == nil {
		return ""
	}
	if idx <= 0 {
		return m.st.cwd
	}
	if idx-1 < len(m.panelExtraRoots) {
		return m.panelExtraRoots[idx-1]
	}
	return ""
}

// splitRootID splits a row id into its root index and the root-local rest.
// Single-root mode never parses — a cwd file may legitimately be named
// "r1:…". Multi-root mode parses "r<idx>:" because the builder qualifies
// every path id there, root #0's included, so a bare id is only ever a
// sentinel (changes row, add-root row) and resolves to the cwd.
func (m *model) splitRootID(id string) (int, string) {
	if !m.multiRoot() || len(id) < 3 || id[0] != 'r' {
		return 0, id
	}
	i := 1
	for i < len(id) && id[i] >= '0' && id[i] <= '9' {
		i++
	}
	if i == 1 || i >= len(id) || id[i] != ':' {
		return 0, id
	}
	n, err := strconv.Atoi(id[1:i])
	if err != nil || n < 0 || n > len(m.panelExtraRoots) {
		return 0, id
	}
	return n, id[i+1:]
}

// rootQual qualifies a row id with its root index in multi-root mode; the
// empty prefix in single-root mode keeps every id — and every existing
// test — unchanged.
func (m *model) rootQual(idx int) string {
	if !m.multiRoot() {
		return ""
	}
	return "r" + strconv.Itoa(idx) + ":"
}

// expansionKey namespaces a directory's expansion state per root: two roots
// can both contain "cmd/", and their open/closed state must not collide.
// The prefix carries no "/", so projectDirExpanded's depth heuristic keeps
// working on the qualified key unchanged.
func (m *model) expansionKey(idx int, dir string) string {
	if !m.multiRoot() {
		return dir
	}
	return m.rootQual(idx) + dir
}

// rootLabel is a root's heading text: "." for the session cwd, the path
// relative to the cwd when it resolves ("../sibling", "sub/lib"), the
// absolute path otherwise.
func rootLabel(root, cwd string) string {
	if root == cwd {
		return "."
	}
	if rel, err := filepath.Rel(cwd, root); err == nil && rel != "" {
		return rel
	}
	return root
}

// projectMentionPath turns a file row id into the path the triple-click
// @-mention inserts: the root-local relative path for the session cwd
// (today's behaviour, byte-identical), a cwd-relative path when the file
// lives under the cwd, absolute otherwise — the input resolves both, since
// @-paths resolve against the session cwd.
func (m *model) projectMentionPath(id string) string {
	idx, rest := m.splitRootID(id)
	if m.st == nil || idx == 0 || m.rootPath(idx) == m.st.cwd {
		return rest
	}
	abs := filepath.Join(m.rootPath(idx), rest)
	if rel, err := filepath.Rel(m.st.cwd, abs); err == nil && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return abs
}

// rootHintRow is the static discoverability line at the bottom of the file
// tree while another root still fits (review of the first cut: the old
// "+ add root…" click-to-prefill gesture is gone — a hint cannot be an
// awkward half-action). Deliberately not a row: no id, no click behavior.
func rootHintRow() string {
	return dim("  · /root add <path> opens a second root")
}

// padCell pads s with spaces to exactly w display cells (ANSI-aware), for
// the side-by-side root grid.
// padCell fits s into exactly w display cells for a grid row. It clamps
// first: a cell builder that overshoots its column (a wide rune, a minimum
// clamp beating its own budget) must never push the gutter — that shifts
// the whole row and clips the other column (the separator glitch).
func padCell(s string, w int) string {
	if ansi.StringWidth(ansi.Strip(s)) > w {
		s = ansi.Truncate(s, w, "…")
	}
	if gap := w - ansi.StringWidth(ansi.Strip(s)); gap > 0 {
		return s + strings.Repeat(" ", gap)
	}
	return s
}

// gridZip pairs two single-column renders side by side inside inner: left
// occupies [0, colW), a │ gutter at colW, right the rest. Shorter columns
// pad with blank cells; ids travel per column so a click resolves against
// the cell it landed in (projectCellID/gitCellID). The section renders must
// have been built at colW width.
func gridZip(left, leftIDs, right, rightIDs []string, colW, inner int) (lines, idsL, idsR []string) {
	n := max(len(left), len(right))
	for i := 0; i < n; i++ {
		l, r := "", ""
		li, ri := "", ""
		if i < len(left) {
			l, li = left[i], leftIDs[i]
		}
		if i < len(right) {
			r, ri = right[i], rightIDs[i]
		}
		lines = append(lines, padCell(l, colW)+"│"+padCell(r, inner-colW-1))
		idsL = append(idsL, li)
		idsR = append(idsR, ri)
	}
	return lines, idsL, idsR
}

// panelWidthOf is panelWidth for a live model: the project/git panels claim
// double width in multi-root mode (roots render side by side, ADR-0110).
func (m *model) panelWidthOf(region panelRegion) int {
	w := panelWidth(region)
	if m.multiRoot() && (region == regionProject || region == regionGit) {
		return 2 * w
	}
	return w
}

// panelInnerOf is the content width sidePanelLines reports for a region:
// doubled with the root grid in multi-root mode (2*32 cells + the gutter).
func (m *model) panelInnerOf(region panelRegion) int {
	inner := projectPanelInner
	if region == regionGit {
		inner = gitPanelInner
	}
	if m.multiRoot() && (region == regionProject || region == regionGit) {
		return 2*inner + 1
	}
	return inner
}

// panelCellCol maps a clicked content column to the root grid cell (0 =
// left, 1 = right); always 0 outside the multi-root grid.
func (m *model) panelCellCol(region panelRegion, charCol int) int {
	if !m.multiRoot() || (region != regionProject && region != regionGit) {
		return 0
	}
	colW := (m.panelInnerOf(region) - 1) / 2
	if charCol > colW {
		return 1
	}
	return 0
}

// gridCellSpan returns a cell's [start, end) display span inside the grid
// row — the cursor highlight tints one cell, not the whole row.
func (m *model) gridCellSpan(region panelRegion, cell int) (int, int) {
	inner := m.panelInnerOf(region)
	colW := (inner - 1) / 2
	if cell == 1 {
		return colW + 1, inner
	}
	return 0, colW
}

// rootHeadingRow renders one root's heading in the panel (multi-root mode):
// the house glyph plus the root's label, section-styled like a tree dir so
// it reads as a header above the rows.
func rootHeadingRow(label string, inner int) string {
	return stylePanelSection.Render("⌂ " + truncateRunes(label, max(inner-2, 4)))
}

// attachLabel rewrites a preview/diff label's path to the mention form in
// multi-root mode: two roots can both hold "README.md", and the attach view
// must say which one it opened. Single-root labels stay untouched.
func (m *model) attachLabel(label, id string) string {
	if !m.multiRoot() {
		return label
	}
	i := strings.IndexByte(label, ' ')
	if i < 0 {
		return label
	}
	return label[:i+1] + m.projectMentionPath(id)
}

// attachRootLabel qualifies the git panel's "working tree" label with the
// root it belongs to — every root has one, so the bare label is ambiguous
// in multi-root mode.
func (m *model) attachRootLabel(base string, idx int) string {
	if !m.multiRoot() {
		return base
	}
	return base + " (" + rootLabel(m.rootPath(idx), m.sessionCwd()) + ")"
}

// sessionCwd is the cwd used for root resolution and persistence encoding,
// guarded for the nil-state test models.
func (m *model) sessionCwd() string {
	if m.st == nil {
		return ""
	}
	return m.st.cwd
}

// expandRootPath expands a leading "@" (the @-path completion syntax, same
// rule as /open) and "~", then resolves against the session cwd — no
// filesystem check, so /root remove can still address a root whose directory
// has since disappeared.
func expandRootPath(cwd, p string) string {
	p = strings.TrimPrefix(p, "@")
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p)
}

// resolveRootPath is expandRootPath plus /root add's validation: the target
// must exist and be a directory.
func resolveRootPath(cwd, p string) (string, error) {
	p = expandRootPath(cwd, p)
	fi, err := os.Stat(p)
	if err != nil {
		return "", fmt.Errorf("%s: %v", p, err)
	}
	if !fi.IsDir() {
		return "", fmt.Errorf("not a directory: %s", p)
	}
	return p, nil
}

// handleRootCmd runs /root — the top-level root manager shared by the files
// and git panels: "/root list", "/root add <path>", "/root remove <path|#n>"
// (numbered as list shows them; 0 is the session cwd and never removable).
// Every mutation persists the folder-bound panel state and refreshes both
// panels; the new root renders "(loading…)" until its first data lands.
func (m model) handleRootCmd(rest string) (tea.Model, tea.Cmd) {
	sub, arg, _ := strings.Cut(strings.TrimSpace(rest), " ")
	arg = strings.TrimSpace(arg)
	switch sub {
	case "", "list":
		var b strings.Builder
		b.WriteString(fmt.Sprintf("%s roots (files + git panels):\n", milkTag()))
		roots := m.panelRoots()
		if len(roots) == 0 {
			b.WriteString("  (no session cwd)\n")
		}
		for i, r := range roots {
			note := ""
			if i == 0 {
				note = "  (session cwd)"
			}
			b.WriteString(fmt.Sprintf("  %d  %s%s\n", i, rootLabel(r, roots[0]), note))
		}
		m.appendTranscript(b.String())
		return m, nil

	case "add":
		cwd := m.sessionCwd()
		if cwd == "" {
			m.notify("no session cwd — root adding unavailable", "")
			return m, nil
		}
		if arg == "" {
			m.notify("usage: /root add <path>", "/root add .")
			return m, nil
		}
		root, err := resolveRootPath(cwd, arg)
		if err != nil {
			m.notify(err.Error(), "")
			return m, nil
		}
		if root == filepath.Clean(cwd) {
			m.notify("that is already the session root (root 0)", "/root list")
			return m, nil
		}
		if slices.Contains(m.panelExtraRoots, root) {
			m.notify("root already open: "+rootLabel(root, cwd), "/root list")
			return m, nil
		}
		if len(m.panelExtraRoots) >= panelRootMax-1 {
			m.notify(fmt.Sprintf("root limit reached (%d roots incl. the session cwd)", panelRootMax), "")
			return m, nil
		}
		m.panelExtraRoots = append(m.panelExtraRoots, root)
		// No data seed: a missing map entry already renders "(loading…)".
		m.rebuildProjectTree()
		m.rebuildGitLines()
		m.savePanelStateReport()
		m.notify("root added: "+rootLabel(root, cwd), "/root list")
		return m, tea.Batch(m.projectRefreshCmd(), m.gitRefreshCmd())

	case "remove":
		if arg == "" {
			m.notify("usage: /root remove <path|#n>", "/root list")
			return m, nil
		}
		cwd := m.sessionCwd()
		idx := -1
		if n, err := strconv.Atoi(arg); err == nil {
			// Numbered as /root list shows them: 0 = session cwd.
			if n == 0 {
				m.notify("the session cwd is always root 0 — it cannot be removed", "")
				return m, nil
			}
			if n < 0 || n > len(m.panelExtraRoots) {
				m.notify("no such root: "+arg, "/root list")
				return m, nil
			}
			idx = n - 1
		} else {
			// expandRootPath (no stat): removing a root whose directory
			// vanished must still work — that is when you need it most.
			root := expandRootPath(cwd, arg)
			idx = slices.Index(m.panelExtraRoots, root)
			if idx < 0 {
				m.notify("no such root: "+arg, "/root list")
				return m, nil
			}
		}
		removed := m.panelExtraRoots[idx]
		m.panelExtraRoots = append(m.panelExtraRoots[:idx], m.panelExtraRoots[idx+1:]...)
		delete(m.projectExtraFiles, removed)
		delete(m.gitExtraSections, removed)
		m.rebuildProjectTree()
		m.rebuildGitLines()
		m.savePanelStateReport()
		m.notify("root removed: "+rootLabel(removed, cwd), "/root list")
		return m, tea.Batch(m.projectRefreshCmd(), m.gitRefreshCmd())

	default:
		m.notify("usage: /root list | add <path> | remove <path|#n>", "/root")
		return m, nil
	}
}

// projectRefreshCmd / gitRefreshCmd bind the session cwd and the current
// extra roots into the fetch commands, so every refresh site (poll tick,
// panel toggle, /root mutation, changeset, focus regain) feeds the same root
// list without repeating it at each call site. Both return nil without a
// bound cwd (tea.Batch skips nil commands).
func (m *model) projectRefreshCmd() tea.Cmd {
	cwd := m.sessionCwd()
	if cwd == "" {
		return nil
	}
	return refreshProjectCmd(cwd, m.panelExtraRoots...)
}

func (m *model) gitRefreshCmd() tea.Cmd {
	cwd := m.sessionCwd()
	if cwd == "" {
		return nil
	}
	// Coalescing twin of changesetInFlight (the 2027-01-01 UNC report): one
	// outstanding graph fetch per stream — the work-tree status probe it
	// carries can outlive the 3s tick, and a new fetch every tick would
	// pile up scans. The gitDataMsg arrival clears the flag.
	if m.gitInFlight {
		return nil
	}
	m.gitInFlight = true
	return refreshGitCmd(cwd, m.panelExtraRoots...)
}

// mergeProjectExtraFiles folds a fetch result into the per-root map and
// prunes roots that were removed while the fetch was in flight (a stale
// arrival must never resurrect a removed root). The caller always rebuilds —
// the cwd's own fields changed unconditionally — so no change flag.
func (m *model) mergeProjectExtraFiles(extra []projectRootFiles) {
	if len(extra) == 0 && len(m.projectExtraFiles) == 0 {
		return
	}
	if m.projectExtraFiles == nil {
		m.projectExtraFiles = map[string]projectRootFiles{}
	}
	for _, e := range extra {
		m.projectExtraFiles[e.root] = e
	}
	for k := range m.projectExtraFiles {
		if !slices.Contains(m.panelExtraRoots, k) {
			delete(m.projectExtraFiles, k)
		}
	}
}

// mergeGitExtraSections is mergeProjectExtraFiles for the git panel, with
// one extra rule: a transient probe failure never overwrites the last good
// snapshot — the section simply keeps whatever it had (or stays absent =
// loading) until a healthy probe lands. Reports whether anything changed,
// so a transient arrival with no new data skips the rebuild entirely (the
// pre-#501 "keep the last good snapshot" behaviour).
func (m *model) mergeGitExtraSections(extra []gitRootSection) bool {
	if len(extra) == 0 && len(m.gitExtraSections) == 0 {
		return false
	}
	if m.gitExtraSections == nil {
		m.gitExtraSections = map[string]gitRootSection{}
	}
	changed := false
	for _, s := range extra {
		if s.transient {
			continue
		}
		if old, ok := m.gitExtraSections[s.root]; !ok || old.err != s.err ||
			old.branch != s.branch || old.dirty != s.dirty || len(old.rows) != len(s.rows) {
			changed = true
		}
		m.gitExtraSections[s.root] = s
	}
	for k := range m.gitExtraSections {
		if !slices.Contains(m.panelExtraRoots, k) {
			delete(m.gitExtraSections, k)
			changed = true
		}
	}
	return changed
}

// truncateRunes cuts s to at most n runes, appending an ellipsis when it
// had to cut — the row-fitting rule for root headings, which mix a path
// with fixed chrome and must stay inside the panel's inner width.
func truncateRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	if n < 1 {
		return "…"
	}
	return string([]rune(s)[:n-1]) + "…"
}
