package main

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/vito/midterm"

	"github.com/scoutme/milk/internal/agent/local"
)

// TestViewBody_PTYPaneKeepsPanelsVisible pins the directbash layout rule:
// while a PTY pane owns the transcript area, the side panels keep rendering
// beside it. mainWidth() already reserves their columns for the layout (the
// PTY is sized to the reduced width at launch and on resize), so skipping
// the panel join left the reserved strip blank — the user saw an empty
// region where the panels used to be.
func TestViewBody_PTYPaneKeepsPanelsVisible(t *testing.T) {
	oldTTY := isTTY
	isTTY = true // panels render blank rows without a TTY
	t.Cleanup(func() { isTTY = oldTTY })

	m := dragTestModel()
	m.agents.backgroundMgr = local.NewManager(context.Background(), 1)
	// Open exactly one panel; its title row renders even with no jobs.
	*m.panelOpenPtr(regionBackground) = true

	ptm, ptmW, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ptmW.Close() })
	vt := midterm.NewTerminal(24, 80)
	if _, err := vt.Write([]byte("direct-bash output\r\n")); err != nil {
		t.Fatal(err)
	}
	m.ptyPane = &ptyPaneState{ptm: ptm, vt: vt, shellCmd: "echo hi"}

	view := m.viewString()
	if !strings.Contains(view, "direct-bash output") {
		t.Errorf("view missing the PTY content:\n%s", view)
	}
	if !strings.Contains(view, "background") {
		t.Errorf("view missing the open background panel during directbash:\n%s", view)
	}
	// PTY + separator + panel must land inside the window exactly — the
	// width math reserves the panel columns whether or not they render.
	for _, ln := range strings.Split(view, "\n") {
		if w := ansi.StringWidth(ln); w > m.width {
			t.Errorf("line wider than the window (%d > %d): %q", w, m.width, ln)
		}
	}
}
