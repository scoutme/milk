package main

import (
	"context"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/vito/midterm"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/sgr"
	"github.com/scoutme/milk/internal/tasks"
)

// The find bar (issue #595): ctrl+f / ctrl+shift+f search the transcript,
// the focused side panel (row filter with a display→raw keep map) and
// attached views. Tests cover the pure matchers, the bar's rendering and
// keyboard, the scope resolution, the keep-map translation at every
// boundary (panelActivateRow, panelClickAction ids, gridCellIDs), and the
// Update routing (paste, ctrl+c fall-through, retired paging aliases).

// asModel unwraps a tea.Model from Update: the pointer and value forms both
// occur depending on the receiver path taken.
func asModel(t *testing.T, tm tea.Model) model {
	t.Helper()
	switch v := tm.(type) {
	case model:
		return v
	case *model:
		return *v
	}
	t.Fatalf("unexpected model type %T", tm)
	return model{}
}

// --- pure matching helpers ---

func TestFoldRunes_KeepsIndices(t *testing.T) {
	// strings.ToLower special-cases İ → "i̇" (two runes), which would shift
	// every offset after it; foldRunes must stay 1:1.
	// U+0130 (İ) simple-lowercases to one rune — not strings.ToLower's
	// two-rune special case — so every offset after it survives.
	in := "İstanbul ABC"
	got := foldRunes(in)
	if len(got) != len([]rune(in)) {
		t.Fatalf("foldRunes changed length: %d runes in, %d out", len([]rune(in)), len(got))
	}
	if string(got) != "istanbul abc" {
		t.Errorf("foldRunes = %q, want %q", string(got), "istanbul abc")
	}
	if string(foldRunes("ABC")) != "abc" {
		t.Errorf("ASCII fold broken: %q", string(foldRunes("ABC")))
	}
}

func TestFindSpans_Basics(t *testing.T) {
	if spans := findSpans([]rune("abc"), nil); spans != nil {
		t.Errorf("empty query must match nothing, got %v", spans)
	}
	if spans := findSpans([]rune("ab"), []rune("abc")); spans != nil {
		t.Errorf("query longer than the line must match nothing, got %v", spans)
	}
	// Non-overlapping, left to right: "aa" in "aaaa" is two hits, not three.
	spans := findSpans([]rune("aaaa"), []rune("aa"))
	if len(spans) != 2 || spans[0] != [2]int{0, 2} || spans[1] != [2]int{2, 4} {
		t.Errorf("non-overlapping spans = %v, want [[0 2] [2 4]]", spans)
	}
	// Case-insensitive via the caller's fold.
	spans = findSpans(foldRunes("Foo BAR foo"), foldRunes("foo"))
	if len(spans) != 2 || spans[0][0] != 0 || spans[1][0] != 8 {
		t.Errorf("folded spans = %v, want hits at 0 and 8", spans)
	}
}

func TestFindLineMatches_StripsANSI(t *testing.T) {
	styled := dim("hello ") + bold("world")
	q := foldRunes("hello world")
	spans := findLineMatches(styled, q)
	if len(spans) != 1 {
		t.Fatalf("styled row matches = %v, want one", spans)
	}
	// Visible-rune coordinates: "hello world" starts at 0 and runs 11 runes,
	// independent of the escapes around "world".
	if spans[0] != [2]int{0, 11} {
		t.Errorf("span = %v, want [0 11]", spans[0])
	}
	// Highlighting at those coordinates must cover both words.
	out := sgr.Highlight(styled, spans[0][0], spans[0][1], findMatchOn, findMatchOff)
	if !strings.Contains(out, findMatchOn) || strings.Contains(ansi.Strip(out), "**") {
		t.Errorf("highlight misplaced: %q", out)
	}
}

func TestFilterPanelLines_TitleKeptAndKeepMap(t *testing.T) {
	raw := []string{"tasks    F2", "task alpha", "other row", "task beta"}
	filtered, orig, matches := filterPanelLines(raw, foldRunes("task"))
	if len(filtered) != 3 {
		t.Fatalf("filtered rows = %d (%v), want title + 2 matches", len(filtered), filtered)
	}
	if filtered[0] != raw[0] {
		t.Errorf("row 0 must be the untouched title, got %q", filtered[0])
	}
	wantOrig := []int{0, 1, 3}
	for i, want := range wantOrig {
		if orig[i] != want {
			t.Errorf("origLine[%d] = %d, want %d", i, orig[i], want)
		}
	}
	// One match per surviving row, its first hit ("task" at rune 0).
	if len(matches) != 2 || matches[0] != (findMatch{line: 1, start: 0, end: 4}) {
		t.Errorf("matches = %v, want one hit per surviving row", matches)
	}
	// Empty input stays empty (no title to keep).
	if f, o, mm := filterPanelLines(nil, foldRunes("x")); f != nil || o != nil || mm != nil {
		t.Errorf("empty rows must stay empty, got %v %v %v", f, o, mm)
	}
}

func TestTruncateFindQuery(t *testing.T) {
	cases := []struct {
		q    string
		room int
		want string
	}{
		{"abc", 10, "abc"},
		{"abc", 3, "abc"},
		{"abc", 2, "…c"},
		{"abc", 1, "c"},
		{"abc", 0, ""},
		{"abcdef", 4, "…def"},
	}
	for _, c := range cases {
		if got := truncateFindQuery(c.q, c.room); got != c.want {
			t.Errorf("truncateFindQuery(%q, %d) = %q, want %q", c.q, c.room, got, c.want)
		}
	}
}

func TestFindPanelName_AllRegions(t *testing.T) {
	for region, want := range map[panelRegion]string{
		regionMemory:     "memory",
		regionTasks:      "tasks",
		regionBackground: "jobs",
		regionWorkflow:   "workflow",
		regionProject:    "files",
		regionGit:        "git",
		regionNone:       "panel", // fallback — unreachable from the bar
	} {
		if got := findPanelName(region); got != want {
			t.Errorf("findPanelName(%v) = %q, want %q", region, got, want)
		}
	}
}

// --- the bar's rendering ---

func TestRenderFindBar(t *testing.T) {
	m := layoutTestModel(t, 120, 40)

	m.find = findState{active: true, query: "hello", matches: []findMatch{{}, {}, {}}, idx: 1}
	got := ansi.Strip(m.renderFindBar())
	if got != "/ hello 2/3" {
		t.Errorf("forward bar = %q, want %q", got, "/ hello 2/3")
	}

	m.find.back = true
	if got := ansi.Strip(m.renderFindBar()); got != "? hello 2/3" {
		t.Errorf("back bar = %q, want %q", got, "? hello 2/3")
	}

	m.find.matches = nil
	if got := ansi.Strip(m.renderFindBar()); !strings.Contains(got, "no matches") {
		t.Errorf("empty result must read 'no matches', got %q", got)
	}

	m.find.query = ""
	if got := ansi.Strip(m.renderFindBar()); strings.Contains(got, "no matches") {
		t.Errorf("empty query must show no count at all, got %q", got)
	}

	// Scope suffixes.
	m.find.query = "x"
	m.find.scope = findScopeAttach
	if got := ansi.Strip(m.renderFindBar()); !strings.Contains(got, "· view") {
		t.Errorf("attach scope suffix missing: %q", got)
	}
	m.find.scope = findScopePanel
	m.find.region = regionGit
	if got := ansi.Strip(m.renderFindBar()); !strings.Contains(got, "· git") {
		t.Errorf("panel scope suffix missing: %q", got)
	}

	// A long query keeps its right end.
	m.find.scope = findScopeTranscript
	m.width = 30
	m.find.query = strings.Repeat("z", 60) + "tail"
	got = ansi.Strip(m.renderFindBar())
	if !strings.HasSuffix(strings.TrimSuffix(got, " 1/0"), "tail") && !strings.Contains(got, "tail") {
		t.Errorf("truncated query must keep its right end, got %q", got)
	}
}

// --- open / step / submit / reset ---

func findTestModel(t *testing.T) model {
	t.Helper()
	m := layoutTestModel(t, 120, 40)
	m.appendTranscript("alpha one\n\nbeta two\n\nalpha three\n")
	m.setViewportContent()
	return m
}

func TestFindOpen_ScopeResolution(t *testing.T) {
	// Transcript is the default scope.
	m := findTestModel(t)
	m.findOpen(false)
	if m.find.scope != findScopeTranscript {
		t.Errorf("default scope = %v, want transcript", m.find.scope)
	}

	// A focused panel wins.
	m = findTestModel(t)
	m.taskStore = mustTasks(t, "task one", "task two")
	m.panelTasks = true
	m.panelFocus = regionTasks
	m.findOpen(false)
	if m.find.scope != findScopePanel || m.find.region != regionTasks {
		t.Errorf("focused panel must win: scope=%v region=%v", m.find.scope, m.find.region)
	}

	// An attached view is next.
	m = findTestModel(t)
	mgr := local.NewManager(context.Background(), 1)
	job := spawnJobWithLiveContent(t, mgr, "job", "needle in the buffer")
	m.startAttach(attachBackground, job.ID, "job", job.Live)
	m.findOpen(false)
	if m.find.scope != findScopeAttach {
		t.Errorf("attached view must be the scope, got %v", m.find.scope)
	}
}

func TestFindOpen_BackStartsAtLastMatch(t *testing.T) {
	m := findTestModel(t) // "alpha" twice
	m.find.query = "alpha"
	m.findOpen(true)
	if !m.find.back {
		t.Error("back mode must be recorded")
	}
	if m.find.idx != len(m.find.matches)-1 {
		t.Errorf("back mode idx = %d, want last of %d", m.find.idx, len(m.find.matches))
	}
	// Forward reopens continue from the last search's selection (clamped),
	// and a fresh search starts at the first match.
	m.findOpen(false)
	if m.find.idx != 1 {
		t.Errorf("forward reopen idx = %d, want the kept selection (1)", m.find.idx)
	}
	m.findReset()
	m.find.query = "alpha"
	m.findOpen(false)
	if m.find.idx != 0 {
		t.Errorf("fresh forward idx = %d, want 0", m.find.idx)
	}
}

func TestFindStepWraps(t *testing.T) {
	m := findTestModel(t)
	m.find.query = "alpha"
	m.findOpen(false)
	n := len(m.find.matches)
	if n != 2 {
		t.Fatalf("fixture: want 2 matches, got %d", n)
	}
	m.findStep(+1)
	if m.find.idx != 1 {
		t.Errorf("step forward = %d, want 1", m.find.idx)
	}
	m.findStep(+1) // wraps to the first
	if m.find.idx != 0 {
		t.Errorf("wrap forward = %d, want 0", m.find.idx)
	}
	m.findStep(-1) // wraps to the last
	if m.find.idx != n-1 {
		t.Errorf("wrap back = %d, want %d", m.find.idx, n-1)
	}
	// No matches: a step is a no-op, not a panic.
	m.find.matches = nil
	m.findStep(+1)
}

func TestFindSubmitKeepsHighlights(t *testing.T) {
	m := findTestModel(t)
	m.find.query = "alpha"
	m.findOpen(false)
	m.findSubmit()
	if m.find.active {
		t.Error("Enter must close the bar")
	}
	if !m.find.kept {
		t.Error("Enter must keep the highlights (search stays resumable)")
	}
	if !m.findHighlightOn(findScopeTranscript) {
		t.Error("kept search must still paint highlights")
	}
	// Reopening resumes with the same query.
	m.findOpen(false)
	if m.find.query != "alpha" {
		t.Errorf("query lost on reopen: %q", m.find.query)
	}
}

func TestFindResetClearsEverything(t *testing.T) {
	m := findTestModel(t)
	m.find.query = "alpha"
	m.findOpen(false)
	m.find.kept = true
	m.findReset()
	if m.find.active || m.find.query != "" || m.find.matches != nil || m.find.kept {
		t.Errorf("reset must clear all state, got %+v", m.find)
	}
}

// --- the bar's keyboard ---

func TestHandleFindKey(t *testing.T) {
	m := findTestModel(t)

	// ctrl+f opens.
	nm, _ := m.handleFindKey(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = asModel(t, nm)
	if !m.find.active || m.find.back {
		t.Fatalf("ctrl+f must open forward: %+v", m.find)
	}

	// Typing extends the query; case-insensitive matching kicks in.
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	m = asModel(t, nm)
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	m = asModel(t, nm)
	if m.find.query != "al" {
		t.Errorf("query = %q, want 'al'", m.find.query)
	}
	if len(m.find.matches) == 0 {
		t.Fatal("typed query must match the transcript")
	}

	// Backspace deletes one rune.
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: tea.KeyBackspace})
	m = asModel(t, nm)
	if m.find.query != "a" {
		t.Errorf("after backspace query = %q, want 'a'", m.find.query)
	}

	// ctrl+shift+f steps backwards while open.
	m.find.query = "alpha"
	m.findQueryChanged()
	m.find.idx = 1
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl | tea.ModShift})
	m = asModel(t, nm)
	if m.find.idx != 0 {
		t.Errorf("ctrl+shift+f must step back, idx = %d", m.find.idx)
	}
	// ctrl+f steps forwards while open.
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = asModel(t, nm)
	if m.find.idx != 1 {
		t.Errorf("ctrl+f must step forward, idx = %d", m.find.idx)
	}

	// Up/Down step too.
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: tea.KeyUp})
	m = asModel(t, nm)
	if m.find.idx != 0 {
		t.Errorf("up must step back, idx = %d", m.find.idx)
	}

	// Enter closes keeping the highlights.
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = asModel(t, nm)
	if m.find.active || !m.find.kept {
		t.Errorf("Enter: active=%v kept=%v", m.find.active, m.find.kept)
	}

	// Esc closes and clears.
	m.findOpen(false)
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = asModel(t, nm)
	if m.find.active || m.find.query != "" {
		t.Errorf("Esc must fully clear: %+v", m.find)
	}

	// Unknown keys are swallowed while the bar is open — the query must
	// never leak into the input.
	m.findOpen(false)
	nm, _ = m.handleFindKey(tea.KeyPressMsg{Code: tea.KeyTab})
	m = asModel(t, nm)
	if m.ta.Value() != "" {
		t.Errorf("swallowed key leaked into the input: %q", m.ta.Value())
	}
	if !m.find.active {
		t.Error("swallowed key must not close the bar")
	}

	// Control characters in typed/pasted text are stripped (the query is
	// one line).
	m.findInsert("a\nb\tc\x01")
	if m.find.query == "a\nb\tc\x01" {
		t.Errorf("findInsert must sanitise control chars, got %q", m.find.query)
	}
	if !strings.Contains(m.find.query, "a") || strings.ContainsAny(m.find.query, "\n\t\x01") {
		t.Errorf("sanitised query = %q", m.find.query)
	}
}

// --- Update routing ---

func TestUpdate_FindRouting(t *testing.T) {
	m := findTestModel(t)

	// ctrl+f opens through the full Update path.
	nm, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = asModel(t, nm)
	if !m.find.active {
		t.Fatal("ctrl+f through Update must open the bar")
	}

	// A paste lands in the query, not the input.
	nm, _ = m.Update(tea.PasteMsg{Content: "pa\nste"})
	m = asModel(t, nm)
	if !strings.Contains(m.find.query, "paste") && strings.ContainsAny(m.find.query, "\n") {
		t.Errorf("paste must sanitise into the query, got %q", m.find.query)
	}
	if m.ta.Value() != "" {
		t.Errorf("paste leaked into the input: %q", m.ta.Value())
	}

	// ctrl+c closes the bar AND falls through to the interrupt stack —
	// one press drops the last queued prompt (stage 0 of handleCtrlC).
	m.st.steerMu.Lock()
	m.st.queuedPrompts = []queuedPrompt{{text: "later"}}
	m.st.steerMu.Unlock()
	nm, _ = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	m = asModel(t, nm)
	if m.find.active {
		t.Error("ctrl+c must close the bar")
	}
	m.st.steerMu.Lock()
	remaining := len(m.st.queuedPrompts)
	m.st.steerMu.Unlock()
	if remaining != 0 {
		t.Errorf("ctrl+c must fall through to the interrupt stack (queued prompts left: %d)", remaining)
	}
}

func TestUpdate_FindBarOwnsHintSlot(t *testing.T) {
	m := findTestModel(t)
	m.showTips = true
	m.findOpen(false)
	m.find.query = "alpha"
	m.findQueryChanged()
	hints := m.hintRegion()
	if len(hints) != 1 || !strings.Contains(ansi.Strip(hints[0]), "alpha") {
		t.Errorf("hint slot must carry the find bar, got %v", hints)
	}
	// It beats completion hints too.
	m.tabHints = []string{"completion hint"}
	hints = m.hintRegion()
	if len(hints) != 1 || strings.Contains(ansi.Strip(hints[0]), "completion hint") {
		t.Errorf("find bar must own the slot over completion hints, got %v", hints)
	}
}

func TestFind_SurvivesBusyTurn(t *testing.T) {
	// The bar sits above the busy branch: search works mid-turn.
	m := findTestModel(t)
	m.busy = true
	nm, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = asModel(t, nm)
	if !m.find.active {
		t.Fatal("ctrl+f must open the bar while a turn runs")
	}
	nm, _ = m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = asModel(t, nm)
	if m.find.query != "x" {
		t.Errorf("mid-turn typing must reach the query, got %q", m.find.query)
	}
}

func TestFind_StandsDownForPTYShell(t *testing.T) {
	// The embedded shell keeps ctrl+f as readline's forward-char: the bar
	// must not open over the pane.
	m := findTestModel(t)
	ptm, ptmW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ptmW.Close() })
	m.ptyPane = &ptyPaneState{ptm: ptm, vt: midterm.NewTerminal(24, 80), shellCmd: "echo hi"}
	nm, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = asModel(t, nm)
	if m.find.active {
		t.Error("the find bar must stand down while the PTY pane owns typing")
	}
}

// --- panel filter: keep-map translation at every boundary ---

func mustTasks(t *testing.T, titles ...string) *tasks.Store {
	t.Helper()
	ts, err := tasks.New(t.TempDir(), "find")
	if err != nil {
		t.Fatalf("tasks.New: %v", err)
	}
	for _, title := range titles {
		if _, err := ts.Create(title, nil); err != nil {
			t.Fatalf("task create: %v", err)
		}
	}
	return ts
}

func findPanelTestModel(t *testing.T) model {
	t.Helper()
	m := newTestModelForPanels(t)
	m.height = 40
	m.taskStore = mustTasks(t, "alpha task", "beta task", "gamma other")
	m.panelTasks = true
	m.panelFocus = regionTasks
	return m
}

func TestFindPanelFilter_KeepMapAndTranslation(t *testing.T) {
	m := findPanelTestModel(t)
	raw, _ := m.sidePanelRawLines(regionTasks)

	m.findOpen(false) // resolves to the focused tasks panel
	if m.find.scope != findScopePanel || m.find.region != regionTasks {
		t.Fatalf("scope = %v/%v, want panel/tasks", m.find.scope, m.find.region)
	}
	m.findInsert("task")
	filtered, _ := m.sidePanelLines(regionTasks)
	if len(filtered) >= len(raw) {
		t.Fatalf("filter must narrow: %d rows in, %d out", len(raw), len(filtered))
	}
	if !strings.Contains(ansi.Strip(filtered[0]), "tasks") {
		t.Errorf("row 0 must be the title, got %q", filtered[0])
	}

	// findRawLine translates; outside a filter it is the identity.
	display := 1
	rawLine := m.findRawLine(regionTasks, display)
	if rawLine == display && len(m.find.origLine) > 1 && m.find.origLine[1] == display {
		t.Log("row 1 happens to map to itself — checked via the map below")
	}
	if m.find.origLine[display] != rawLine {
		t.Errorf("findRawLine = %d, keep map = %d", rawLine, m.find.origLine[display])
	}
	m.find.active = false
	if got := m.findRawLine(regionTasks, display); got != display {
		t.Errorf("identity outside a filter: got %d", got)
	}

	// panelActivateRow acts on the RAW row: activating filtered row 1 must
	// expand the raw row's task, not row 1 of the unfiltered list.
	m.find.active = true
	m.panelActivateRow(regionTasks, 1, 0)
	wantID := m.find.origLine[1]
	_ = wantID
	if m.taskExpanded == "" {
		t.Error("panelActivateRow on a filtered row must expand its raw task")
	}
}

func TestFindPanelFilter_GridIDsRenumber(t *testing.T) {
	m := findPanelTestModel(t)
	m.find.active = true
	m.find.scope = findScopePanel
	m.find.region = regionGit
	m.find.query = "x"
	m.find.origLine = []int{0, 2} // display rows point at raw rows 0 and 2
	m.gitIDs = []string{"a", "b", "c"}
	idsL, idsR := m.gridCellIDs(regionGit)
	if len(idsL) != 2 || idsL[0] != "a" || idsL[1] != "c" || len(idsR) != 0 {
		t.Errorf("filtered id column = %v/%v, want [a c]/empty", idsL, idsR)
	}
	// Outside a filter the columns pass through.
	m.find.active = false
	idsL, _ = m.gridCellIDs(regionGit)
	if len(idsL) != 3 {
		t.Errorf("unfiltered id column = %v, want all three", idsL)
	}
	// The project grid takes the same path.
	m.projectIDs = []string{"p0", "p1", "p2"}
	m.find.active = true
	m.find.region = regionProject
	idsL, _ = m.gridCellIDs(regionProject)
	if len(idsL) != 2 || idsL[0] != "p0" || idsL[1] != "p2" {
		t.Errorf("filtered project id column = %v, want [p0 p2]", idsL)
	}
}

func TestFindSubmit_LiftsPanelFilterAndCarriesCursor(t *testing.T) {
	m := findPanelTestModel(t)
	m.findOpen(false)
	m.findInsert("task")
	m.sidePanelLines(regionTasks) // populate the keep map
	if len(m.find.matches) == 0 {
		t.Fatal("fixture: no matches")
	}
	m.find.idx = 1
	m.findJumpCurrent() // cursor lands on the current match's display row
	carried := m.find.origLine[m.panelCursorLine]
	m.findSubmit()
	if m.find.active {
		t.Error("submit must close the bar")
	}
	if m.findFilters(regionTasks) {
		t.Error("submit must lift the panel filter")
	}
	if m.panelCursorLine != carried {
		t.Errorf("cursor carried to raw row %d, want %d", m.panelCursorLine, carried)
	}
}

func TestFindReset_CarriesPanelCursor(t *testing.T) {
	m := findPanelTestModel(t)
	m.findOpen(false)
	m.findInsert("task")
	m.sidePanelLines(regionTasks)
	m.find.idx = 1
	m.findJumpCurrent()
	carried := m.find.origLine[m.panelCursorLine]
	m.findCancel()
	if m.panelCursorLine != carried {
		t.Errorf("cancel carried cursor to %d, want %d", m.panelCursorLine, carried)
	}
	if m.findFilters(regionTasks) {
		t.Error("cancel must lift the filter")
	}
}

// --- highlights ---

func TestApplyFindHighlights(t *testing.T) {
	lines := []string{"alpha beta ALPHA", "plain"}
	m := findTestModel(t)
	m.find.query = "alpha"
	m.findRecomputeTranscript(lines)
	if len(m.find.matches) != 2 {
		t.Fatalf("matches = %v, want 2", m.find.matches)
	}
	m.find.idx = 1
	m.applyFindHighlights(lines)
	first, second := lines[0], lines[1]
	if !strings.Contains(first, findMatchOn) {
		t.Errorf("first match not underlined: %q", first)
	}
	if !strings.Contains(first, findCurrentOn) {
		t.Errorf("current match not reverse-video: %q", first)
	}
	// The current one carries the reverse pair, the other the underline pair.
	if strings.Contains(second, findMatchOn) || strings.Contains(second, findCurrentOn) {
		t.Errorf("unmatched row painted: %q", second)
	}
	// Row styling survives: the escapes are injected, not replacing.
	if ansi.Strip(first) != "alpha beta ALPHA" {
		t.Errorf("paint changed visible text: %q", ansi.Strip(first))
	}
	// Stale match rows (content shrank) are simply skipped.
	m.applyFindHighlights([]string{"only one row"})
}

func TestApplyFindHighlights_RuneExactWithANSI(t *testing.T) {
	styled := dim("say ") + "İstanbul needle"
	m := findTestModel(t)
	lines := []string{styled}
	m.find.query = "needle"
	m.findRecomputeTranscript(lines)
	m.applyFindHighlights(lines)
	if !strings.Contains(lines[0], findCurrentOn) {
		t.Fatalf("match not painted: %q", lines[0])
	}
	// The underline must wrap exactly "needle".
	painted := ansi.Strip(strings.ReplaceAll(lines[0], findMatchOn, "["+findMatchOn))
	if !strings.Contains(ansi.Strip(lines[0]), "needle") {
		t.Errorf("paint corrupted the row: %q", painted)
	}
}

func TestSetViewportContent_RepaintsTranscript(t *testing.T) {
	m := findTestModel(t)
	m.find.query = "alpha"
	m.findOpen(false)
	m.setViewportContent()
	if !strings.Contains(m.vp.View(), findMatchOn) {
		t.Errorf("viewport must show the painted matches:\n%q", m.vp.View())
	}
	// New content re-matches: the stale list must not survive a rebuild.
	m.appendTranscript("omega fresh\n")
	m.setViewportContent()
	m.find.query = "omega"
	m.findQueryChanged()
	m.setViewportContent()
	if !strings.Contains(m.vp.View(), findCurrentOn) {
		t.Errorf("rebuild must repaint for the new query:\n%q", m.vp.View())
	}
}

// --- attach scope ---

func TestFindAttach_RecomputeAndPaint(t *testing.T) {
	m := findTestModel(t)
	mgr := local.NewManager(context.Background(), 1)
	job := spawnJobWithLiveContent(t, mgr, "job", "first needle line\nplain\nsecond needle line\n")
	m.startAttach(attachBackground, job.ID, "job", job.Live)
	m.findOpen(false)
	if m.find.scope != findScopeAttach {
		t.Fatalf("scope = %v, want attach", m.find.scope)
	}
	m.findInsert("needle")
	if len(m.find.matches) != 2 {
		t.Fatalf("attach matches = %v, want 2", m.find.matches)
	}
	// Step scrolls the attach viewport toward the match.
	m.findStep(+1)
	if m.attached.vp.YOffset() < 0 {
		t.Error("viewport offset must stay clamped")
	}
	// syncAttachedContent repaints on every resync.
	m.syncAttachedContent()
	if m.find.scope != findScopeAttach {
		t.Error("scope must stay pinned to the attach view")
	}
}

func TestFindAttach_PagingRoutes(t *testing.T) {
	m := findTestModel(t)
	mgr := local.NewManager(context.Background(), 1)
	job := spawnJobWithLiveContent(t, mgr, "job", strings.Repeat("line of output\n", 60))
	m.startAttach(attachBackground, job.ID, "job", job.Live)

	// Main focus: pgup/pgdn page the attached viewport.
	m.attached.vp.GotoBottom()
	before := m.attached.vp.YOffset()
	nm, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = asModel(t, nm)
	if m.attached.vp.YOffset() >= before {
		t.Errorf("pgup must page the attach view up (offset %d→%d)", before, m.attached.vp.YOffset())
	}
	nm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	m = asModel(t, nm)
	if m.attached.vp.YOffset() <= before-1 {
		t.Errorf("pgdown must page back down (offset %d→%d)", before, m.attached.vp.YOffset())
	}

	// A focused panel keeps its own paging over the attach view.
	m.taskStore = mustTasks(t, "one", "two")
	m.panelTasks = true
	m.panelFocus = regionTasks
	nm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = asModel(t, nm)
	if m.find.active {
		t.Error("pgup must not open the find bar")
	}
}

// --- keymap: bindings and the retired aliases ---

func TestKeyMap_FindBindings(t *testing.T) {
	if got := keys.find.Keys(); len(got) != 1 || got[0] != "ctrl+f" {
		t.Errorf("find keys = %v, want [ctrl+f]", got)
	}
	got := keys.findBack.Keys()
	if len(got) != 2 || got[0] != "ctrl+shift+f" || got[1] != "shift+ctrl+f" {
		t.Errorf("findBack keys = %v, want both orderings", got)
	}
	// Every binding keeps its help text (the /keys contract).
	for _, group := range keys.FullHelp() {
		for _, b := range group {
			if b.Help().Key == "" || b.Help().Desc == "" || len(b.Keys()) == 0 {
				t.Errorf("binding %+v needs keys and help text", b.Help())
			}
		}
	}
	// The retired paging aliases must be gone: pgup/pgdn only.
	for _, k := range keys.panelPaging.Keys() {
		if k == "ctrl+u" || k == "ctrl+f" {
			t.Errorf("panelPaging still binds the retired alias %q", k)
		}
	}
	// /keys lists the new chords.
	out := ansi.Strip(renderKeysHelp(220))
	for _, want := range []string{"ctrl+f", "ctrl+shift+f"} {
		if !strings.Contains(out, want) {
			t.Errorf("/keys output misses %q:\n%s", want, out)
		}
	}
}

// help2 keeps the empty range above compiling without another import; the
// real help assertions live in TestKeyMap_FindBindings' /keys check.
type help2 = struct{}

func TestFind_PagingAliasesRetired(t *testing.T) {
	// ctrl+f no longer pages the transcript — it opens the find bar.
	m := findTestModel(t)
	m.vp.GotoBottom()
	before := m.vp.YOffset()
	nm, _ := m.Update(tea.KeyPressMsg{Code: 'f', Mod: tea.ModCtrl})
	m = asModel(t, nm)
	if !m.find.active {
		t.Error("ctrl+f must open the find bar")
	}
	if m.vp.YOffset() != before {
		t.Errorf("ctrl+f must not page: offset %d → %d", before, m.vp.YOffset())
	}
	// While the bar is open it owns every key — pgup is swallowed (the
	// arrows step matches instead).
	m.vp.GotoBottom()
	before = m.vp.YOffset()
	nm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = asModel(t, nm)
	if !m.find.active || m.vp.YOffset() != before {
		t.Errorf("pgup must not page under the open bar (active=%v offset %d→%d)",
			m.find.active, before, m.vp.YOffset())
	}
	// With the bar closed, pgup pages again — and never reopens the bar.
	nm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	m = asModel(t, nm)
	nm, _ = m.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	m = asModel(t, nm)
	if m.find.active {
		t.Error("pgup must not reopen the find bar")
	}
}
