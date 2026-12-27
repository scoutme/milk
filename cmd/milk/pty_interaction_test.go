package main

// Interaction contract while a directbash pane owns the main area: the pane
// replaces the chat, not the rest of the TUI. Panels keep their mouse and
// keyboard (click-focus, double-click actions, the row cursor), a panel's
// preview opens over the shell without touching its execution, and typing
// stays the shell's — the exceptions are exactly the chrome and the focused
// panel's own keys.

import (
	"os"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/vito/midterm"

	"github.com/scoutme/milk/internal/livebuf"
)

// ptyTestModel wires a shell slot over an os.Pipe the test can read: the
// handler writes keystrokes to state.ptm (the pipe's write end), so what
// lands in the read end IS what the shell received.
func ptyTestModel(t *testing.T) (*model, *os.File) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close(); _ = r.Close() })
	state := &ptyPaneState{ptm: w, vt: midterm.NewTerminal(24, 80), shellCmd: "echo hi"}
	attachPTYScrollback(state)
	m := projectClickModel(t)
	// The project panel must actually be on screen: focusedPanel() is
	// self-healing and reports regionNone for hidden panels.
	*m.panelOpenPtr(regionProject) = true
	m.ptyPane = state
	return m, r
}

// readPTY drains whatever the shell has received so far.
func readPTY(t *testing.T, r *os.File) string {
	t.Helper()
	if err := r.SetReadDeadline(time.Now().Add(50 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 512)
	var out strings.Builder
	for {
		n, err := r.Read(buf)
		out.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return out.String()
}

// TestPTYKey_PanelNavQuiet_TypingLoud pins the keyboard split: the focused
// panel keeps its navigation keys (cursor, row action, focus release) and
// none of them leak to the shell — while typing hands keyboard ownership
// back to the shell, keystroke included (the type-to-focus twin).
func TestPTYKey_PanelNavQuiet_TypingLoud(t *testing.T) {
	m, r := ptyTestModel(t)
	m.panelFocus = regionProject
	m.panelCursorLine = 1 // one down lands on row 2 ("▾ cmd/")

	next, _ := m.handlePTYKey(tea.KeyPressMsg{Code: tea.KeyDown})
	nm := next.(model)
	if got := readPTY(t, r); got != "" {
		t.Fatalf("panel cursor key leaked to the shell: %q", got)
	}
	if nm.panelFocus != regionProject {
		t.Fatal("navigation must not release panel focus")
	}

	// Enter runs the cursor row's double-click action (row 2 = "▾ cmd/"):
	// the keyboard twin of collapse/unfold — and still nothing to the shell.
	next, _ = nm.handlePTYKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	nm = next.(model)
	if got := readPTY(t, r); got != "" {
		t.Fatalf("panel row action leaked to the shell: %q", got)
	}
	if m.projectDirExpanded("cmd/") == nm.projectDirExpanded("cmd/") {
		t.Error("Enter should collapse the open dir (the double-click twin)")
	}

	// Esc releases the panel back to the shell.
	next, _ = nm.handlePTYKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	nm = next.(model)
	if nm.panelFocus != regionNone {
		t.Errorf("Esc must release panel focus, got %v", nm.panelFocus)
	}
	if got := readPTY(t, r); got != "" {
		t.Fatalf("Esc leaked to the shell: %q", got)
	}

	// Typing with a panel focused hands ownership back — keystroke included.
	nm.panelFocus = regionProject
	next, _ = nm.handlePTYKey(tea.KeyPressMsg{Code: 'x', Text: "x"})
	nm = next.(model)
	if nm.panelFocus != regionNone {
		t.Error("typing must release panel focus (type-to-focus twin)")
	}
	if got := readPTY(t, r); got != "x" {
		t.Fatalf("typed rune did not reach the shell after handoff: %q", got)
	}
}

// TestPTYKey_TypingReachesShell: the baseline contract — everything that is
// not panel chrome forwards, including readline keys (ctrl+u = kill-line).
func TestPTYKey_TypingReachesShell(t *testing.T) {
	m, r := ptyTestModel(t)
	next, _ := m.handlePTYKey(tea.KeyPressMsg{Code: 'x', Text: "x"})
	nm := next.(model)
	next, _ = nm.handlePTYKey(tea.KeyPressMsg{Code: 'u', Mod: tea.ModCtrl})
	next, _ = next.(model).handlePTYKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if got := readPTY(t, r); !strings.Contains(got, "x") || !strings.ContainsRune(got, 0x15) {
		t.Fatalf("shell did not receive the keystrokes: %q", got)
	}
}

// TestPTYMouse_PanelClicksWork: panel clicks fall through the pane's mouse
// gate — single click arms the deferred focus, the double click runs the
// row's action (the "collapse/unfold" case), and the shell keeps running
// throughout (ptyPane never touched).
func TestPTYMouse_PanelClicksWork(t *testing.T) {
	m, r := ptyTestModel(t)
	px := probeRegionX(t, m, regionProject)
	top, _ := m.viewportRows()
	y := top + 2 // row 2 is "▾ cmd/"

	click := func() {
		t.Helper()
		for _, action := range []mouseAction{mousePress, mouseRelease} {
			next, _ := m.handleMouse(mouseEvent{X: px, Y: y, Button: tea.MouseLeft, Action: action}.msg())
			m = next.(*model)
		}
	}

	click()
	if !m.panelClickPending.valid {
		t.Fatal("single click on the panel must arm the deferred focus during directbash")
	}
	if !m.projectDirExpanded("cmd/") {
		t.Fatal("single click must not toggle the dir")
	}

	click() // double: the action
	if m.projectDirExpanded("cmd/") {
		t.Error("double click should collapse the open dir")
	}
	if m.ptyPane == nil {
		t.Error("panel interaction must never tear down the running shell")
	}
	if got := readPTY(t, r); got != "" {
		t.Fatalf("panel clicks leaked to the shell: %q", got)
	}
}

// TestPTYMouse_MainAreaPressHandsKeysToShell: clicking the shell slot
// releases any focused panel — the pointer is back on the terminal.
func TestPTYMouse_MainAreaPressHandsKeysToShell(t *testing.T) {
	m, _ := ptyTestModel(t)
	m.panelFocus = regionProject
	next, _ := m.handleMouse(mouseEvent{X: 3, Y: 3, Button: tea.MouseLeft, Action: mousePress}.msg())
	nm := next.(*model)
	if nm.panelFocus != regionNone {
		t.Error("pressing the shell must release panel focus")
	}
}

// TestViewBody_PTYWithAttachPreview: a panel's preview (git show, working
// tree, file diff...) opens over the shell slot without affecting its
// execution — the preview is what renders, the PTY keeps running.
func TestViewBody_PTYWithAttachPreview(t *testing.T) {
	m, _ := ptyTestModel(t)
	writePTY(t, m.ptyPane, "SHELLMARK\r\n")
	buf := livebuf.New(1024)
	buf.Append([]byte("PREVIEWMARK from git show\n"))
	m.startAttach(attachPreview, "", "preview", buf)

	view := m.viewBody()
	if !strings.Contains(view, "PREVIEWMARK") {
		t.Errorf("preview must own the main slot while attached:\n%q", view)
	}
	if strings.Contains(view, "SHELLMARK") {
		t.Errorf("shell screen must not fight the preview:\n%q", view)
	}
	if m.ptyPane == nil {
		t.Error("the preview must not tear down the running shell")
	}
}

// TestViewBody_PTYYieldsToPrompt: a permission ask (a concurrent turn's)
// renders in the transcript — the pane yields the slot so answering is
// visible, exactly like the attach view's hasPendingPrompt rule.
func TestViewBody_PTYYieldsToPrompt(t *testing.T) {
	m, _ := ptyTestModel(t)
	writePTY(t, m.ptyPane, "SHELLMARK\r\n")
	next, _ := m.handlePermRequest(permRequestMsg{
		prompt: "Allow? [Y/n/a/d]", label: "bash", respCh: make(chan string, 1),
	})
	nm := next.(model)

	view := nm.viewBody()
	if !strings.Contains(view, "Allow?") {
		t.Errorf("the permission prompt must be visible while the shell runs:\n%q", view)
	}
	if strings.Contains(view, "SHELLMARK") {
		t.Errorf("the shell must yield the slot to the prompt:\n%q", view)
	}
}

// TestPTYKey_RotationPagingCursor: the panel set's remaining keys — focus
// rotation (shift+pgup/pgdn), the cursor's up motion, and paging (pgup/
// pgdown) — execute against the focused panel and never reach the shell.
func TestPTYKey_RotationPagingCursor(t *testing.T) {
	m, r := ptyTestModel(t)
	m.panelFocus = regionProject
	m.panelCursorLine = 1

	quiet := func(key tea.KeyPressMsg, what string) {
		t.Helper()
		next, _ := m.handlePTYKey(key)
		mm := next.(model)
		if got := readPTY(t, r); got != "" {
			t.Fatalf("%s leaked to the shell: %q", what, got)
		}
		m = &mm
	}

	// Rotation: both variants run the rotate body (one visible panel keeps
	// focus where it is — the command still executes).
	quiet(tea.KeyPressMsg{Code: tea.KeyPgUp, Mod: tea.ModShift}, "shift+pgup")
	quiet(tea.KeyPressMsg{Code: tea.KeyPgDown, Mod: tea.ModShift}, "shift+pgdown")
	if m.panelFocus != regionProject {
		t.Errorf("rotation with a single visible panel lost focus: %v", m.panelFocus)
	}

	// Cursor up from row 1 → row 0.
	quiet(tea.KeyPressMsg{Code: tea.KeyUp}, "up")
	if m.panelCursorLine != 0 {
		t.Errorf("up must move the cursor to 0, got %d", m.panelCursorLine)
	}

	// Paging runs scrollFocusedPanel (offsets clamp on a short panel — the
	// branch executes regardless).
	quiet(tea.KeyPressMsg{Code: tea.KeyPgUp}, "pgup")
	quiet(tea.KeyPressMsg{Code: tea.KeyPgDown}, "pgdown")
}

// TestPTYKey_CtrlCCopiesPanelSelection: while the shell owns typing, the
// visible-view rule still applies — an active panel selection copies on
// Ctrl+C instead of forwarding ^C to the shell.
func TestPTYKey_CtrlCCopiesPanelSelection(t *testing.T) {
	m, r := ptyTestModel(t)
	m.panelSelText = "selected panel text"

	next, cmd := m.handlePTYKey(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	nm := next.(model)
	if nm.panelSelText != "" {
		t.Error("Ctrl+C must clear the copied selection")
	}
	if !strings.Contains(nm.copyFeedback, "copied") {
		t.Errorf("Ctrl+C must report the copy, got %q", nm.copyFeedback)
	}
	if cmd == nil {
		t.Error("want the copy-feedback clear command")
	}
	if got := readPTY(t, r); got != "" {
		t.Fatalf("shell received ^C despite a selection: %q", got)
	}
}

// TestPTYUpdateDispatch: the KeyPress leaf in updateInner must route to
// handlePTYKey — the pane's gate sits below every modal and the attach
// view, so only an Update-driven test proves the wiring (the sibling
// tests call handlePTYKey directly).
func TestPTYUpdateDispatch(t *testing.T) {
	m, r := ptyTestModel(t)
	next, _ := m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	if next == nil {
		t.Fatal("Update returned nothing")
	}
	if got := readPTY(t, r); got != "x" {
		t.Fatalf("Update did not dispatch to the pane, shell got %q", got)
	}
}
