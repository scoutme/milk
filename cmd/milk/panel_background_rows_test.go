package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/session"
)

// A background job's label is its full task text and can contain line breaks
// ("file this issue:\n- background panel error …"). One panel element must
// render as exactly one row: renderSidePanel counts elements (lines[:h]), so
// an embedded newline splits the element in two, grows the panel block to
// h+1 rows, and — JoinHorizontal padding the transcript to match — pushes the
// whole view one row past the terminal, cutting the status bar off the
// bottom (it becomes invisible).

func TestBackgroundPanel_MultiLineLabelIsOneRowPerElement(t *testing.T) {
	jobs := []local.Job{
		{ID: "job_1", Label: "file this issue:\n- background panel error: the only agent row wraps", Status: local.JobRunning, StartedAt: time.Now()},
	}
	lines := buildBackgroundPanelLines(jobs, nil, backgroundPanelInner)
	for i, line := range lines {
		if strings.Contains(line, "\n") {
			t.Errorf("line %d contains a newline — it would render as two rows: %q", i, line)
		}
		if w := runeWidthNoANSI(line); w > backgroundPanelInner {
			t.Errorf("line %d is %d cols, panel inner is %d: %q", i, w, backgroundPanelInner, line)
		}
	}
}

func TestRenderSidePanel_MultiLineLabelKeepsRowCount(t *testing.T) {
	old := isTTY
	isTTY = true
	t.Cleanup(func() { isTTY = old })

	m := &model{st: &interactiveState{sess: &session.Session{}}}
	m.width = 120
	m.agents.backgroundMgr = local.NewManager(context.Background(), 1)
	spawnJobWithLiveContent(t, m.agents.backgroundMgr, "file this issue:\n- background panel error: the only agent row wraps", "done")

	const h = 12
	out := m.renderSidePanel(regionBackground, h)
	rows := strings.Split(out, "\n")
	if len(rows) != h {
		t.Errorf("panel rendered %d rows, want exactly %d — one extra row makes the view taller than the terminal and pushes the status bar off-screen:\n%q", len(rows), h, out)
	}
}

func TestViewString_PanelWithMultiLineLabelFitsTerminal(t *testing.T) {
	old := isTTY
	isTTY = true
	t.Cleanup(func() { isTTY = old })

	m := layoutTestModel(t, 100, 30)
	m.panelBackground = true
	m.agents.backgroundMgr = local.NewManager(context.Background(), 1)
	spawnJobWithLiveContent(t, m.agents.backgroundMgr, "file this issue:\n- background panel error: the only agent row wraps", "done")

	rows := strings.Split(m.viewString(), "\n")
	if len(rows) > m.height {
		t.Errorf("view is %d rows for a %d-row terminal — the status bar falls off the bottom:\n%s", len(rows), m.height, strings.Join(rows, "\n"))
	}
	if last := rows[len(rows)-1]; !strings.Contains(ansi.Strip(last), "role:") {
		t.Errorf("last row is not the status bar: %q", ansi.Strip(last))
	}
}
