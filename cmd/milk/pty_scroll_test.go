package main

import (
	"os"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/vito/midterm"
)

// writePTY feeds the pane exactly like the reader does: under vtMu.
func writePTY(t *testing.T, state *ptyPaneState, s string) {
	t.Helper()
	state.vtMu.Lock()
	defer state.vtMu.Unlock()
	if _, err := state.vt.Write([]byte(s)); err != nil {
		t.Fatalf("vt.Write: %v", err)
	}
}

// TestPTYScrollbackCapture pins the history path: midterm's OnScrollback
// hook (the call site was a commented-out no-op in v0.2.4 — history used
// to stay empty, which is why ptySnapshot only ever saw the screen) must
// push every line that scrolls off the top, and a scrolled view must
// freeze against new output instead of chasing the bottom.
func TestPTYScrollbackCapture(t *testing.T) {
	vt := midterm.NewTerminal(5, 30)
	state := &ptyPaneState{vt: vt}
	attachPTYScrollback(state)

	var b strings.Builder
	for i := 1; i <= 12; i++ {
		b.WriteString("line")
		b.WriteString(strconv.Itoa(i))
		b.WriteString("\r\n")
	}
	writePTY(t, state, b.String())

	state.vtMu.Lock()
	got := len(state.scrollback)
	state.vtMu.Unlock()
	if got == 0 {
		t.Fatal("scrollback empty — OnScrollback hook not firing")
	}

	state.scrollBy(2)
	before := state.scrolledLines()
	if before == 0 {
		t.Fatal("scrollBy(2) with history available stayed at the bottom")
	}
	writePTY(t, state, "more1\r\nmore2\r\n")
	if after := state.scrolledLines(); after != before+2 {
		t.Errorf("scrollOff = %d after 2 pushed lines, want %d (frozen view)", after, before+2)
	}

	// Clamps: up beyond all history pins at the top, down returns to live.
	state.scrollBy(10_000)
	state.vtMu.Lock()
	pinned := state.scrollOff
	avail := len(state.scrollback)
	state.vtMu.Unlock()
	if pinned != avail {
		t.Errorf("scrollOff = %d after huge scroll-up, want %d (all history)", pinned, avail)
	}
	state.scrollBy(-10_000)
	if n := state.scrolledLines(); n != 0 {
		t.Errorf("scrollOff = %d after huge scroll-down, want 0 (live)", n)
	}
}

// TestPTYRenderScrolledWindow: at the bottom the pane renders exactly the
// screen (the pre-existing behavior); scrolled up it windows over
// scrollback + screen so older output is reachable.
func TestPTYRenderScrolledWindow(t *testing.T) {
	vt := midterm.NewTerminal(4, 30)
	state := &ptyPaneState{vt: vt}
	attachPTYScrollback(state)
	writePTY(t, state, "histA\r\nhistB\r\nhistC\r\nscrD\r\nscrE\r\nscrF\r\nscrG\r\n")
	m := &model{ptyPane: state}
	live := m.renderPTYPane(4, 30)
	if strings.Contains(live, "histA") {
		t.Errorf("live view leaked history:\n%q", live)
	}
	if !strings.Contains(live, "scrG") {
		t.Errorf("live view missing the screen bottom:\n%q", live)
	}
	if strings.Contains(live, "scrD") {
		t.Errorf("live view holds a line that already scrolled off:\n%q", live)
	}

	// One wheel line up: the line just above the live top appears.
	state.scrollBy(+1)
	scrolled := m.renderPTYPane(4, 30)
	if !strings.Contains(scrolled, "scrD") {
		t.Errorf("scrolled view missing the line above the live top:\n%q", scrolled)
	}
	// Deeper: history reaches the window and the live bottom leaves it.
	state.scrollBy(+3)
	deep := m.renderPTYPane(4, 30)
	if !strings.Contains(deep, "histC") {
		t.Errorf("deep scroll missing the newest history line:\n%q", deep)
	}
	if strings.Contains(deep, "scrG") {
		t.Errorf("deep scroll still pinned to the live bottom:\n%q", deep)
	}
}

// TestHandleMouse_PTYWheel: during directbash the wheel scrolls the PTY
// over the shell's columns and a side panel over its own — presses stay
// dropped (focus/attach would fight the interactive shell).
func TestHandleMouse_PTYWheel(t *testing.T) {
	m := dragTestModel()
	*m.panelOpenPtr(regionBackground) = true

	ptm, ptmW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ptmW.Close() })
	vt := midterm.NewTerminal(24, 80)
	state := &ptyPaneState{ptm: ptm, vt: vt, shellCmd: "echo hi"}
	attachPTYScrollback(state)
	m.ptyPane = state
	// Some history so the pane has somewhere to scroll to: the screen is
	// 24 rows, so the writes must pass the bottom before scrollBy clamps.
	var b strings.Builder
	for i := 1; i <= 30; i++ {
		b.WriteString("hist")
		b.WriteString(strconv.Itoa(i))
		b.WriteString("\r\n")
	}
	writePTY(t, state, b.String())

	// Wheel up over the shell columns (X=10 is left of the panel strip).
	next, _ := m.handleMouse(mouseEvent{X: 10, Y: 5, Button: tea.MouseWheelUp, Action: mouseMotion}.msg())
	nm := next.(*model)
	if nm.ptyPane.scrolledLines() == 0 {
		t.Fatal("wheel up over the shell did not scroll the pane")
	}
	// Wheel down returns to the live view.
	next, _ = nm.handleMouse(mouseEvent{X: 10, Y: 5, Button: tea.MouseWheelDown, Action: mouseMotion}.msg())
	nm = next.(*model)
	if n := nm.ptyPane.scrolledLines(); n != 0 {
		t.Errorf("scrollOff = %d after wheel-down, want 0 (live)", n)
	}

	// Wheel over the panel columns scrolls the panel, not the shell:
	// the shell keeps its history (the shell path would have moved
	// scrollOff), and the panel branch stamps the activity — its only
	// side effect here, since animations are off in tests and an empty
	// panel has no rows to scroll yet.
	panelX := m.width - 5
	next, _ = nm.handleMouse(mouseEvent{X: panelX, Y: 5, Button: tea.MouseWheelUp, Action: mouseMotion}.msg())
	nm = next.(*model)
	if n := nm.ptyPane.scrolledLines(); n != 0 {
		t.Errorf("wheel over the panel scrolled the shell (scrollOff=%d)", n)
	}
	if nm.panelActivity[regionBackground].IsZero() {
		t.Error("wheel over the panel did not take the panel branch")
	}

	// A click over the panel goes through the normal cadence now (the
	// pane replaces the chat, not the panels): single click defers focus
	// and never acts.
	next, _ = nm.handleMouse(mouseEvent{X: panelX, Y: 5, Button: tea.MouseLeft, Action: mousePress}.msg())
	nm = next.(*model)
	next, _ = nm.handleMouse(mouseEvent{X: panelX, Y: 5, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	nm = next.(*model)
	if nm.attached != nil {
		t.Error("a single click must never open an attach")
	}
	if !nm.panelClickPending.valid {
		t.Error("a single click on the panel must arm the deferred focus")
	}
}

// TestPTYStatusScrolledHint: the status bar advertises the scroll state
// only while scrolled — the live shell line stays as it was.
func TestPTYStatusScrolledHint(t *testing.T) {
	vt := midterm.NewTerminal(5, 30)
	state := &ptyPaneState{vt: vt, shellCmd: "echo hi"}
	attachPTYScrollback(state)
	m := &model{ptyPane: state}
	if s := m.statusAgent(); strings.Contains(s, "scrolled") {
		t.Errorf("live shell status shows a scroll hint: %q", s)
	}
	writePTY(t, state, "l1\r\nl2\r\nl3\r\nl4\r\nl5\r\nl6\r\nl7\r\nl8\r\n")
	state.scrollBy(+2)
	if s := m.statusAgent(); !strings.Contains(s, "scrolled") {
		t.Errorf("scrolled status missing the hint: %q", s)
	}
}

// TestPTYScroll_CapTrimAndPinnedOldest: the 5000-line cap must trim under
// the hook, and a view scrolled beyond the trimmed history (the state the
// cap-plus-scrolled combination produces) must pin at the oldest available
// line instead of rendering an empty or negative window.
func TestPTYScroll_CapTrimAndPinnedOldest(t *testing.T) {
	vt := midterm.NewTerminal(4, 30)
	state := &ptyPaneState{vt: vt}
	attachPTYScrollback(state)

	var b strings.Builder
	for i := 1; i <= 5010; i++ {
		b.WriteString("L")
		b.WriteString(strconv.Itoa(i))
		b.WriteString("\r\n")
	}
	writePTY(t, state, b.String())

	state.vtMu.Lock()
	n := len(state.scrollback)
	oldest := ""
	if n > 0 {
		oldest = state.scrollback[0]
	}
	state.vtMu.Unlock()
	if n != ptyScrollbackMax {
		t.Fatalf("scrollback = %d lines, want the cap at %d", n, ptyScrollbackMax)
	}

	// The end<1 pin branch: scrollOff past total, exactly the state the cap
	// leaves behind when it trims under a scrolled view (scrollBy clamps to
	// the pre-trim length; the next hook push then removes the oldest line
	// while scrollOff++ moves past it). Set directly — the arithmetic is
	// what renderPTYPane must defend against, however it arises.
	state.scrollBy(10_000)
	state.vtMu.Lock()
	state.scrollOff = ptyScrollbackMax + 5
	state.vtMu.Unlock()

	m := &model{ptyPane: state}
	out := m.renderPTYPane(4, 30)
	if !strings.Contains(out, oldest) {
		t.Errorf("pinned render missing the oldest available line %q:\n%q", oldest, out)
	}
	// total = 5000 scrollback + 4 screen rows → pinned scrollOff = total-1.
	if off := state.scrolledLines(); off != ptyScrollbackMax+3 {
		t.Errorf("pinned render left scrollOff = %d, want %d", off, ptyScrollbackMax+3)
	}
}

// TestPTYSnapshot_TrimsScrollbackTail: the exit snapshot keeps only the
// last ptySnapshotScrollbackMax history lines — a long command must not
// dump thousands of lines into the transcript.
func TestPTYSnapshot_TrimsScrollbackTail(t *testing.T) {
	vt := midterm.NewTerminal(4, 30)
	state := &ptyPaneState{vt: vt}
	attachPTYScrollback(state)

	var b strings.Builder
	for i := 1; i <= 150; i++ {
		b.WriteString("S")
		b.WriteString(strconv.Itoa(i))
		b.WriteString("\r\n")
	}
	writePTY(t, state, b.String())

	state.vtMu.Lock()
	n := len(state.scrollback)
	tail := []string(nil)
	if n > ptySnapshotScrollbackMax {
		tail = append(tail, state.scrollback[n-ptySnapshotScrollbackMax:]...)
	}
	state.vtMu.Unlock()
	if len(tail) == 0 {
		t.Fatalf("scrollback = %d lines, need > %d to exercise the tail trim", n, ptySnapshotScrollbackMax)
	}

	m := &model{ptyPane: state}
	snap := m.ptySnapshot()
	if !strings.HasPrefix(snap, tail[0]) {
		t.Errorf("snapshot must start at the trimmed tail (%q), got prefix %q", tail[0], snap[:min(len(snap), 40)])
	}
	if !strings.Contains(snap, tail[len(tail)-1]) {
		t.Errorf("snapshot tail lost its newest line %q", tail[len(tail)-1])
	}
}
