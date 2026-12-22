package eval

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// --- judge JSON repair helpers (repairUnescapedQuotes / repairTrailingCommas / findCriterion / NormalizedScore) ---

func TestJudgeRepairHelpersCoverage(t *testing.T) {
	// repairUnescapedQuotes: an inner quote that is NOT a string terminator
	// (next non-space char isn't ,}]:) gets escaped; valid structure passes
	// through; already-escaped sequences are preserved.
	got := repairUnescapedQuotes(`{"text":"say "hi" now"}`)
	if !strings.Contains(got, `\"hi\"`) {
		t.Errorf("inner quotes not escaped: %q", got)
	}
	// A valid key/value structure passes through unchanged.
	if got := repairUnescapedQuotes(`{"a":"b"}`); got != `{"a":"b"}` {
		t.Errorf("valid input changed: %q", got)
	}
	// Escaped sequences inside a string are preserved as-is.
	if got := repairUnescapedQuotes(`{"a":"x\"y"}`); got != `{"a":"x\"y"}` {
		t.Errorf("escaped quote mangled: %q", got)
	}

	// repairTrailingCommas: trailing comma before } or ].
	got = repairTrailingCommas(`{"a":1,}`)
	if strings.Contains(got, ",}") {
		t.Errorf("trailing comma kept: %q", got)
	}
	if got := repairTrailingCommas(`{"a":1}`); got != `{"a":1}` {
		t.Errorf("valid input changed: %q", got)
	}

	// findCriterion: hit and miss (name first, rubric second).
	crits := []RubricCriterion{{Criterion: "accuracy", Description: "acc"}, {Criterion: "speed", Description: "fast", Weight: 2, Scoring: "scale_1_5"}}
	if c := findCriterion("Speed", crits); c == nil || c.Criterion != "speed" {
		t.Errorf("findCriterion(Speed) = %+v, want match (case-insensitive)", c)
	}
	if c := findCriterion("nope", crits); c != nil {
		t.Errorf("findCriterion(nope) = %+v, want nil", c)
	}

	// NormalizedScore: empty rubric/scores → 0, weighting, clamping, scale_1_5.
	if got := NormalizedScore(nil, nil); got != 0 {
		t.Errorf("empty = %v, want 0", got)
	}
	scores := []JudgeScore{
		{Criterion: "accuracy", Score: 0.5, Weight: 1, Scoring: "binary"},
		{Criterion: "speed", Score: 5, Weight: 3, Scoring: "scale_1_5"}, // (5-1)/4 = 1
	}
	if got := NormalizedScore(scores, crits); got != 0.875 {
		t.Errorf("weighted = %v, want 0.875", got)
	}
	clamp := []JudgeScore{{Criterion: "accuracy", Score: 20, Weight: 1, Scoring: "binary"}}
	if got := NormalizedScore(clamp, crits); got != 1 {
		t.Errorf("over max must clamp to 1, got %v", got)
	}
	// Weight-0 scores with no rubric match are skipped; all-skip → 0.
	skip := []JudgeScore{{Criterion: "nope", Score: 1}}
	if got := NormalizedScore(skip, crits); got != 0 {
		t.Errorf("all skipped = %v, want 0", got)
	}
}

// --- checks.go: copyTree / clipOutput / runCheck error paths ---

func TestChecksCopyTreeAndClip(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sub", "a.txt"), []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := copyTree(src, dst); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dst, "sub", "a.txt"))
	if err != nil || string(data) != "hello" {
		t.Errorf("copied file = %q, %v", data, err)
	}
	// clipOutput keeps head+tail of long output around a clipped marker.
	clip := clipOutput(strings.Repeat("x", 5000))
	if len(clip) >= 5000 || !strings.Contains(clip, "output clipped") {
		t.Errorf("clipOutput len = %d, want shorter with marker", len(clip))
	}
	// Short output passes through untouched.
	if got := clipOutput("  short  "); got != "short" {
		t.Errorf("clipOutput short = %q, want trimmed passthrough", got)
	}
}

// --- harness applyBaseDefaults / LoadScenarios error path ---

func TestHarnessBaseDefaultsAndLoadErrors(t *testing.T) {
	// applyBaseDefaults fills empty scoring/weight from the base block,
	// with built-in fallbacks (scale_1_5 / 1), leaving explicit values alone.
	sc := Scenario{Rubric: []RubricCriterion{{Criterion: "a"}, {Criterion: "b", Weight: 4, Scoring: "binary"}}}
	applyBaseDefaults(&sc, map[string]interface{}{})
	if sc.Rubric[0].Scoring != "scale_1_5" || sc.Rubric[0].Weight != 1 {
		t.Errorf("fallback defaults = %+v", sc.Rubric[0])
	}
	if sc.Rubric[1].Weight != 4 || sc.Rubric[1].Scoring != "binary" {
		t.Errorf("explicit values overwritten = %+v", sc.Rubric[1])
	}
	// Base-provided defaults win over the built-ins.
	sc2 := Scenario{Rubric: []RubricCriterion{{Criterion: "c"}}}
	applyBaseDefaults(&sc2, map[string]interface{}{"default_scoring": "binary", "default_weight": 3})
	if sc2.Rubric[0].Scoring != "binary" || sc2.Rubric[0].Weight != 3 {
		t.Errorf("base defaults = %+v", sc2.Rubric[0])
	}
	// Turn-level rubrics get the same treatment.
	sc3 := Scenario{Turns: []Turn{{Rubric: []RubricCriterion{{Criterion: "t"}}}}}
	applyBaseDefaults(&sc3, nil)
	if sc3.Turns[0].Rubric[0].Scoring != "scale_1_5" || sc3.Turns[0].Rubric[0].Weight != 1 {
		t.Errorf("turn defaults = %+v", sc3.Turns[0].Rubric[0])
	}
	// LoadScenarios on a directory that does not exist.
	if _, err := LoadScenarios(filepath.Join(t.TempDir(), "no-such-scenarios")); err == nil {
		t.Error("missing scenarios dir: want error")
	}
}

// --- experiment buildMilkFromRef error paths (git guarded) ---

func TestBuildMilkFromRefNotInGit(t *testing.T) {
	if _, err := os.Stat("/usr/bin/git"); err != nil {
		if _, err2 := os.Stat("/bin/git"); err2 != nil {
			t.Skip("git not available")
		}
	}
	// Outside any git checkout: rev-parse fails before any build runs.
	t.Chdir(t.TempDir())
	if _, err := buildMilkFromRef("HEAD"); err == nil || !strings.Contains(err.Error(), "not inside a git checkout") {
		t.Errorf("outside repo = %v, want not-inside-checkout error", err)
	}
	// Inside a git repo but with an unresolvable ref.
	dir := t.TempDir()
	run := func(args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", args, err, out)
		}
	}
	run("init")
	run("add", ".")
	run("-c", "user.email=eval@eval", "-c", "user.name=eval", "commit", "-m", "init", "--allow-empty")
	t.Chdir(dir)
	if _, err := buildMilkFromRef("no-such-ref"); err == nil || !strings.Contains(err.Error(), "resolving ref") {
		t.Errorf("bad ref = %v, want resolving-ref error", err)
	}
}

// --- scenario MergeBudget merge semantics ---

func TestMergeBudgetMerge(t *testing.T) {
	// Both zero (or nil) → nil: no budget asserted.
	if got := MergeBudget(&Budget{}, &Budget{}); got != nil {
		t.Errorf("both zero = %+v, want nil", got)
	}
	if got := MergeBudget(nil, nil); got != nil {
		t.Errorf("both nil = %+v, want nil", got)
	}
	// Override wins field-by-field; zero override fields keep the base.
	base := &Budget{MaxInputTokens: 1000, MaxToolCalls: 5}
	got := MergeBudget(base, &Budget{MaxOutputTokens: 200})
	if got.MaxInputTokens != 1000 || got.MaxOutputTokens != 200 || got.MaxToolCalls != 5 {
		t.Errorf("merge = %+v", got)
	}
	// nil override → base copy; nil base → override-only budget.
	if got := MergeBudget(base, nil); got == nil || got.MaxInputTokens != 1000 {
		t.Errorf("nil override = %+v", got)
	}
	if got := MergeBudget(nil, &Budget{MaxNumTurns: 3}); got == nil || got.MaxNumTurns != 3 {
		t.Errorf("nil base = %+v", got)
	}
	// The merge must not alias the base (copy semantics).
	got.MaxInputTokens = 42
	if base.MaxInputTokens != 1000 {
		t.Errorf("base mutated through result: %d", base.MaxInputTokens)
	}
}

// --- report helpers (columnLabel / routeHopLabels / fmtCount) ---

func TestReportHelpersCoverage(t *testing.T) {
	if got := columnLabel(""); got == "" {
		t.Error("empty label must fall back to a default")
	}
	_ = routeHopLabels(AgentResult{})
	_ = fmtCount(0)
	_ = fmtCount(1234)
	if formatCompactFloat(0.123456) == "" {
		t.Error("formatCompactFloat empty")
	}
}

// --- judge callLLM error paths ---

func TestCallLLMErrors(t *testing.T) {
	j := &Judge{URL: "http://127.0.0.1:1", APIKey: "k", Model: "m"}
	if _, err := j.callLLM(context.Background(), []chatMessage{{Role: "user", Content: "hi"}}); err == nil {
		t.Error("unreachable judge endpoint: want error")
	}
}
