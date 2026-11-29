package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// Transcript selection mode must follow the selection, not the anchor:
// a zero-length click leaves a dormant anchor but does NOT enter selection
// mode (no hint, ctrl+arrows stay with the input field), while a keyboard
// selection that collapses back to zero stays in mode as long as the user
// keeps extending/reducing it.

func selTestModel(t *testing.T) (*model, int) {
	t.Helper()
	m := dragTestModel()
	m.appendTranscript("hello world\nsecond line\n")
	m.setViewportContent()
	top, _ := m.viewportRows()
	return m, top
}

// keyStep runs one key through handleKey (value receiver) and returns the
// resulting model.
func keyStep(t *testing.T, m model, msg tea.KeyPressMsg) model {
	t.Helper()
	res, _ := m.handleKey(msg)
	nm, ok := res.(model)
	if !ok {
		t.Fatalf("handleKey returned %T, want model", res)
	}
	return nm
}

func ctrlLeft() tea.KeyPressMsg  { return tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModCtrl} }
func shiftLeft() tea.KeyPressMsg { return tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift} }
func shiftRight() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift}
}

func TestTranscriptSel_ZeroClickLeavesNoMode(t *testing.T) {
	m, y := selTestModel(t)
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())

	if m.selAnchorLine < 0 {
		t.Fatal("the click should leave a dormant anchor for ctrl+click extend")
	}
	if m.transcriptSelActive() {
		t.Error("a zero-length click must not enter selection mode")
	}
	if strings.Contains(m.statusBar(), "transcript selection") {
		t.Error("status bar must not announce selection mode after a zero-length click")
	}

	// ctrl+left must reach the textarea (word motion), not extend the
	// selection: selEnd must not move.
	before := model{selEndLine: m.selEndLine, selEndCol: m.selEndCol}
	nm := keyStep(t, *m, ctrlLeft())
	if nm.selEndLine != before.selEndLine || nm.selEndCol != before.selEndCol {
		t.Errorf("ctrl+left diverted to selection: end moved to (%d,%d), want (%d,%d)",
			nm.selEndLine, nm.selEndCol, before.selEndLine, before.selEndCol)
	}
}

func TestTranscriptSel_PressOnlyIsNotActive(t *testing.T) {
	m, y := selTestModel(t)
	// Press with no release — a dropped release must not keep mode on.
	m.handleMouse(mouseEvent{X: 3, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())

	if m.transcriptSelActive() {
		t.Error("anchor-only state (end unset) must not be selection mode")
	}
	if strings.Contains(m.statusBar(), "transcript selection") {
		t.Error("status bar must not announce selection mode with no committed end")
	}
}

func TestTranscriptSel_KeyboardCollapseStaysActive(t *testing.T) {
	m, y := selTestModel(t)
	// Drag-select "hello" (cols 0..5) on the first line.
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 5, Y: y, Button: tea.MouseLeft, Action: mouseMotion}.msg())
	m.handleMouse(mouseEvent{X: 9, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	if got := m.selText; got != "llo wor" {
		t.Fatalf("drag selection = %q, want %q", got, "llo wor")
	}

	// Reduce with shift+left until the range collapses to zero (anchor col 2).
	cur := *m
	for i := 0; i < 7; i++ {
		cur = keyStep(t, cur, shiftLeft())
	}
	if cur.selectionText() != "" {
		t.Fatalf("selection should be empty after 7×shift+left, got %q", cur.selectionText())
	}
	if !cur.transcriptSelActive() {
		t.Error("a keyboard selection that collapses to zero must stay in mode")
	}
	if !strings.Contains(cur.statusBar(), "transcript selection") {
		t.Error("status bar must keep announcing mode mid keyboard flow")
	}

	// ctrl+left while collapsed must keep extending (selection keys), not
	// hand the key to the textarea: the end must move past the anchor.
	next := keyStep(t, cur, ctrlLeft())
	if next.selEndCol == cur.selEndCol && next.selEndLine == cur.selEndLine {
		t.Error("ctrl+left after a keyboard collapse must extend the selection")
	}

	// And re-expanding with shift+right works again.
	again := keyStep(t, cur, shiftRight())
	if again.selectionText() == "" {
		t.Error("shift+right must re-expand the collapsed selection")
	}
}

func TestTranscriptSel_KeyboardStartFromDormantAnchor(t *testing.T) {
	m, y := selTestModel(t)
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	if m.transcriptSelActive() {
		t.Fatal("precondition: zero-length click must leave mode off")
	}

	// shift+arrows start the keyboard selection from the anchor.
	nm := keyStep(t, *m, shiftRight())
	if nm.selectionText() == "" {
		t.Error("shift+right from a dormant anchor must start a selection")
	}
	if !nm.transcriptSelActive() {
		t.Error("keyboard expansion from an anchor must enter selection mode")
	}
}

func TestTranscriptSel_ClearSelectionEndsMode(t *testing.T) {
	m, y := selTestModel(t)
	m.handleMouse(mouseEvent{X: 0, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 7, Y: y, Button: tea.MouseLeft, Action: mouseMotion}.msg())
	m.handleMouse(mouseEvent{X: 7, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	cur := *m
	for i := 0; i < 7; i++ {
		cur = keyStep(t, cur, shiftLeft())
	}
	if cur.selectionText() != "" {
		t.Fatal("precondition: the keyboard selection should be collapsed to zero")
	}
	if !cur.transcriptSelActive() {
		t.Fatal("precondition: collapsed keyboard selection must be in mode")
	}

	cm := &cur
	cm.clearSelection()
	if cm.transcriptSelActive() {
		t.Error("clearSelection must end selection mode")
	}
	nm := keyStep(t, *cm, ctrlLeft())
	if nm.selEndLine != -1 {
		t.Errorf("ctrl+left after clear must not extend: end = %d, want -1", nm.selEndLine)
	}
}

func TestTranscriptSel_CtrlClickExtendsFromDormantAnchor(t *testing.T) {
	m, y := selTestModel(t)
	// Zero-length click at col 2 …
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	// … then ctrl+click at col 7 extends from the dormant anchor.
	m.handleMouse(mouseEvent{X: 7, Y: y, Button: tea.MouseLeft, Ctrl: true, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 7, Y: y, Button: tea.MouseLeft, Ctrl: true, Action: mouseRelease}.msg())

	if got := m.selText; got != "llo w" {
		t.Fatalf("ctrl+click extend = %q, want %q", got, "llo w")
	}
	if !m.transcriptSelActive() {
		t.Error("ctrl+click extend must leave selection mode on")
	}
}
