package showcase

import (
	"context"
	"testing"
	"time"
)

// TestStepSleepMS_ParsesAndPauses pins the pause primitive: back-to-back key
// steps land in one pty read and the key parser coalesces them (two Escapes
// become one no-op — the showcase manifest hit this with the attach view's
// layered peel), so a step can carry sleep_ms as the gap between keys.
func TestStepSleepMS_ParsesAndPauses(t *testing.T) {
	yaml := `
name: t
output: o.gif
launch: milk
terminal: {cols: 10, rows: 10}
beats:
  - id: a
    steps:
      - key: Escape
      - sleep_ms: 120
      - key: Escape
        wait_absent: "attached"
`
	m, err := Load(writeManifest(t, yaml))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Beats[0].Steps[1].SleepMS; got != 120 {
		t.Fatalf("sleep_ms = %d, want 120", got)
	}

	// A SleepMS-only step touches no pane: runStep just pauses, and the
	// measured pause is the tape's replayable step duration.
	step := &Step{SleepMS: 120}
	start := time.Now()
	if err := runStep(context.Background(), &Options{}, &Beat{ID: "a"}, step, nil); err != nil {
		t.Fatalf("runStep: %v", err)
	}
	if elapsed := time.Since(start); elapsed < 120*time.Millisecond {
		t.Errorf("pause %v, want ≥120ms", elapsed)
	}
}

// TestKeyNames_RecordableOnly pins the tape-vocabulary gate: manifest keys
// are tmux names, tapes need vhs names — divergent spellings translate
// (BTab -> Shift+Tab), and keys vhs cannot spell are rejected at Load with
// the replacement named (S-PPage verified fine but died mid-recording).
func TestKeyNames_RecordableOnly(t *testing.T) {
	if name, err := vhsKeyName("BTab"); err != nil || name != "Shift+Tab" {
		t.Errorf("vhsKeyName(BTab) = %q, %v; want Shift+Tab", name, err)
	}
	if _, err := vhsKeyName("S-PPage"); err == nil {
		t.Error("S-PPage must be rejected — vhs has no Shift+PageUp spelling")
	}
	yaml := `
name: t
output: o.gif
launch: milk
terminal: {cols: 10, rows: 10}
beats:
  - id: a
    steps: [{key: S-PPage}]
`
	if _, err := Load(writeManifest(t, yaml)); err == nil {
		t.Error("Load must reject a manifest with an unrecordable key")
	}
}
