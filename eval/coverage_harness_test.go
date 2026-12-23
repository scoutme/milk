package eval

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// ---------------------------------------------------------------------------
// setupWorkdir
// ---------------------------------------------------------------------------

func TestSetupWorkdirCoverage(t *testing.T) {
	dir, err := setupWorkdir([]FileDef{{Path: "src/deep/file.txt", Content: "content"}})
	if err != nil {
		t.Fatalf("setupWorkdir: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "src/deep/file.txt"))
	if err != nil || string(data) != "content" {
		t.Errorf("nested file = %q, %v", data, err)
	}
	os.RemoveAll(dir)

	// Write failure (NUL byte in the file name).
	if _, err := setupWorkdir([]FileDef{{Path: "bad\x00name.txt", Content: "x"}}); err == nil || !strings.Contains(err.Error(), "writing") {
		t.Errorf("NUL file name err = %v, want writing error", err)
	}
	// Mkdir failure (NUL byte in the directory name).
	if _, err := setupWorkdir([]FileDef{{Path: "d\x00ir/f.txt", Content: "x"}}); err == nil || !strings.Contains(err.Error(), "creating dir") {
		t.Errorf("NUL dir name err = %v, want creating-dir error", err)
	}
}

// ---------------------------------------------------------------------------
// RunAll / runScenarios / runOne
// ---------------------------------------------------------------------------

func TestRunAllStubAdapters(t *testing.T) {
	srv := covJudgeServer(t)
	defer srv.Close()
	scdir := writeCovScenarios(t)

	// Adapter specs resolved by name, repetitions > 1 (fresh lifecycle per
	// repetition), isolation explicitly off.
	h := &Harness{
		Judge:       &Judge{URL: srv.URL, HTTPClient: srv.Client()},
		Repetitions: 2,
		Isolation:   IsolationConfig{Mode: "off"},
	}
	results, err := h.RunAll(context.Background(), scdir, []string{"cov-cli"}, "", false)
	if err != nil {
		t.Fatalf("RunAll: %v", err)
	}
	// 5 runnable scenarios × 2 reps; the new_session scenario fails loudly
	// (cov-cli has no TurnConfigurer) and is logged-and-skipped.
	if len(results) != 10 {
		t.Errorf("got %d results, want 10", len(results))
	}

	// Preset adapters: nil names skips spec resolution entirely.
	h2 := &Harness{
		Adapters: []AgentAdapter{&covAdapter{}},
		Judge:    &Judge{URL: srv.URL, HTTPClient: srv.Client()},
	}
	results2, err := h2.RunAll(context.Background(), scdir, nil, "", false)
	if err != nil {
		t.Fatalf("RunAll (preset adapters): %v", err)
	}
	if len(results2) != 5 {
		t.Errorf("got %d results, want 5", len(results2))
	}
}

// TestRunScenarioJudgeFailurePaths covers runOne's three judge-error
// branches: unreachable judge, valid-but-empty judge reply (missing
// scores), and a failing adapter turn.
func TestRunScenarioJudgeFailurePaths(t *testing.T) {
	ctx := context.Background()
	rubric := []RubricCriterion{{Criterion: "correctness", Weight: 1, Scoring: "scale_1_5"}}

	// (a) Judge unreachable → JudgeError recorded, run still succeeds.
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	hDead := &Harness{Adapters: []AgentAdapter{&covAdapter{}}, Judge: &Judge{URL: deadURL}}
	sr, err := hDead.RunScenario(ctx, Scenario{
		Name:  "unreachable",
		Turns: []Turn{{Prompt: "hi", Rubric: rubric}},
	})
	if err != nil {
		t.Fatalf("RunScenario (dead judge): %v", err)
	}
	if ar := sr.AgentResults["cov-cli"]; ar.JudgeError == "" || ar.Judged {
		t.Errorf("dead judge: JudgeError=%q Judged=%v, want an error and unjudged", ar.JudgeError, ar.Judged)
	}

	// (b) Judge answers "[]" every time → "judge returned no scores".
	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"[]"}}]}`))
	}))
	defer empty.Close()
	hEmpty := &Harness{Adapters: []AgentAdapter{&covAdapter{}}, Judge: &Judge{URL: empty.URL, HTTPClient: empty.Client()}}
	sr, err = hEmpty.RunScenario(ctx, Scenario{
		Name:  "empty-scores",
		Turns: []Turn{{Prompt: "hi", Rubric: rubric}},
	})
	if err != nil {
		t.Fatalf("RunScenario (empty scores): %v", err)
	}
	if ar := sr.AgentResults["cov-cli"]; !strings.Contains(ar.JudgeError, "no scores") {
		t.Errorf("empty scores: JudgeError=%q, want 'no scores'", ar.JudgeError)
	}

	// (c) Adapter turn failure is recorded, not fatal; plus nil-Judge
	// scenarios without a rubric never dereference the judge.
	good := covJudgeServer(t)
	defer good.Close()
	hGood := &Harness{Adapters: []AgentAdapter{&covAdapter{}}, Judge: &Judge{URL: good.URL, HTTPClient: good.Client()}}
	sr, err = hGood.RunScenario(ctx, Scenario{
		Name:  "turn-fails",
		Turns: []Turn{{Prompt: "fail now", Rubric: rubric}},
	})
	if err != nil {
		t.Fatalf("RunScenario (turn failure): %v", err)
	}
	if ar := sr.AgentResults["cov-cli"]; len(ar.RunResults) != 1 || ar.RunResults[0].Error == nil {
		t.Errorf("turn failure not recorded: %+v", ar.RunResults)
	}

	hNil := &Harness{Adapters: []AgentAdapter{&covAdapter{}}}
	sr, err = hNil.RunScenario(ctx, Scenario{
		Name:  "no-rubric",
		Turns: []Turn{{Prompt: "hi"}},
	})
	if err != nil {
		t.Fatalf("RunScenario (nil judge, no rubric): %v", err)
	}
	if ar := sr.AgentResults["cov-cli"]; ar.JudgeError != "" || !ar.Judged {
		t.Errorf("nil judge + no rubric: JudgeError=%q Judged=%v", ar.JudgeError, ar.Judged)
	}
}
