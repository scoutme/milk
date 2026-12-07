package eval

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func requireGo(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go toolchain not on PATH")
	}
}

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for p, c := range files {
		full := filepath.Join(dir, filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRunChecks_PassFailAndHiddenFiles(t *testing.T) {
	requireGo(t)
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{
		"mathutil/mathutil.go": "package mathutil\n\nfunc Max(a, b int) int {\n\tif a < b {\n\t\treturn a // wrong on purpose\n\t}\n\treturn b\n}\n",
	})
	hidden := Check{
		Name:    "hidden-max",
		Command: "go test ./...",
		Files: []FileDef{{Path: "mathutil/hidden_test.go", Content: `package mathutil

import "testing"

func TestMaxHidden(t *testing.T) {
	if got := Max(2, 5); got != 5 {
		t.Fatalf("Max(2,5)=%d", got)
	}
}
`}},
	}
	build := Check{Name: "build", Command: "go build ./..."}

	res := runChecks(context.Background(), dir, []Check{build, hidden})
	if len(res) != 2 {
		t.Fatalf("got %d results", len(res))
	}
	if !res[0].Passed {
		t.Errorf("build check should pass: %+v", res[0])
	}
	if res[1].Passed || res[1].ExitCode == 0 {
		t.Errorf("hidden test should fail on the wrong Max: %+v", res[1])
	}
	if !strings.Contains(res[1].Output, "Max(2,5)=2") {
		t.Errorf("failure output should carry the test message, got %q", res[1].Output)
	}

	// The agent's real workdir must be untouched: no hidden test, no go.mod.
	for _, p := range []string{"mathutil/hidden_test.go", "go.mod"} {
		if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
			t.Errorf("%s leaked into the real workdir", p)
		}
	}
}

func TestRunChecks_TimeoutAndEmptyCommand(t *testing.T) {
	dir := t.TempDir()
	res := runChecks(context.Background(), dir, []Check{
		{Name: "slow", Command: "sleep 5", TimeoutSeconds: 1},
		{Name: "empty"},
	})
	if res[0].Passed || res[0].Error == "" || !strings.Contains(res[0].Error, "timed out") {
		t.Errorf("slow check should time out, got %+v", res[0])
	}
	if res[1].Passed || res[1].Error == "" {
		t.Errorf("empty command should error, got %+v", res[1])
	}
}

func TestEnsureGoModule_KeepsExisting(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"go.mod": "module example.com/x\n\ngo 1.22\n", "a.go": "package a\n"})
	ensureGoModule(dir)
	b, _ := os.ReadFile(filepath.Join(dir, "go.mod"))
	if !strings.Contains(string(b), "example.com/x") {
		t.Errorf("existing go.mod was overwritten: %q", b)
	}
}

func TestFormatToolTrail(t *testing.T) {
	if got := FormatToolTrail(nil, 10); got != "" {
		t.Errorf("empty trail = %q", got)
	}
	calls := []ToolCall{
		{Name: "grep", Args: `{"pattern":"projcet"}`, Result: "README.md:3: This is a sample projcet"},
		{Name: "edit_file", Args: "", Result: ""},
	}
	got := FormatToolTrail(calls, 10)
	for _, want := range []string{`1. grep {"pattern":"projcet"} → README.md:3:`, "2. edit_file (no args) → (no output)"} {
		if !strings.Contains(got, want) {
			t.Errorf("trail missing %q in:\n%s", want, got)
		}
	}
	many := make([]ToolCall, 30)
	for i := range many {
		many[i] = ToolCall{Name: "bash", Args: "x", Result: "y"}
	}
	got = FormatToolTrail(many, 10)
	if !strings.Contains(got, "(20 calls omitted)") {
		t.Errorf("long trail should elide the middle:\n%s", got)
	}
}

func TestNormalizedScore(t *testing.T) {
	rubric := []RubricCriterion{
		{Criterion: "correctness", Weight: 3, Scoring: "binary"},
		{Criterion: "style", Weight: 2, Scoring: "scale_1_5"},
	}
	// Non-working but perfectly styled: raw weighted score keeps 77% of the
	// 2.6 maximum, normalised keeps 40%.
	scores := []JudgeScore{{Criterion: "correctness", Score: 0}, {Criterion: "style", Score: 5}}
	if raw := WeightedScore(scores, rubric); math.Abs(raw-2.0) > 1e-9 {
		t.Fatalf("raw = %v, want 2.0", raw)
	}
	if n := NormalizedScore(scores, rubric); math.Abs(n-0.4) > 1e-9 {
		t.Errorf("normalised = %v, want 0.4", n)
	}
	// Perfect run is exactly 1.
	perfect := []JudgeScore{{Criterion: "correctness", Score: 1}, {Criterion: "style", Score: 5}}
	if n := NormalizedScore(perfect, rubric); math.Abs(n-1) > 1e-9 {
		t.Errorf("perfect = %v, want 1", n)
	}
	// Self-describing scores (duplicate criterion names across turns) need no rubric lookup.
	multi := []JudgeScore{
		{Criterion: "correctness", Score: 1, Weight: 3, Scoring: "binary"},
		{Criterion: "correctness", Score: 0, Weight: 3, Scoring: "binary"},
	}
	if n := NormalizedScore(multi, nil); math.Abs(n-0.5) > 1e-9 {
		t.Errorf("multi-turn = %v, want 0.5", n)
	}
	if n := NormalizedScore(nil, rubric); n != 0 {
		t.Errorf("empty = %v, want 0", n)
	}
}

func TestExcludeTagged(t *testing.T) {
	sc := []Scenario{
		{Name: "a"},
		{Name: "b", Tags: []string{"smoke"}},
		{Name: "c", Tags: []string{"Milk-Regression", "x"}},
	}
	got := ExcludeTagged(sc, []string{"smoke", "milk-regression"})
	if len(got) != 1 || got[0].Name != "a" {
		t.Errorf("got %+v, want only a", got)
	}
	if got := ExcludeTagged(sc, nil); len(got) != 3 {
		t.Errorf("no tags must not filter, got %d", len(got))
	}
}

func TestSplitDeterministic(t *testing.T) {
	rubric := []RubricCriterion{
		{Criterion: "works", Weight: 3, Scoring: "binary", Check: "hidden"},
		{Criterion: "ran", Weight: 1, Scoring: "binary", Check: "never-ran"},
		{Criterion: "style", Weight: 2, Scoring: "scale_1_5"},
	}
	judged, det, missing := splitDeterministic(rubric, []CheckResult{{Name: "hidden", Passed: false, ExitCode: 1}})
	if len(judged) != 1 || judged[0].Criterion != "style" {
		t.Errorf("judged = %+v, want only style", judged)
	}
	if len(det) != 1 || det[0].Criterion != "works" || det[0].Score != 0 || !det[0].Deterministic {
		t.Errorf("det = %+v, want works=0 deterministic", det)
	}
	if len(missing) != 1 || missing[0] != "ran" {
		t.Errorf("missing = %v, want [ran] (a check that did not run is never a 0)", missing)
	}
}

// A check-bound criterion is scored from execution even when the judge (here
// a stub that would happily give it 1) is never asked about it, and the judge
// sees the execution results and the tool trail.
func TestJudgeScore_CheckBoundCriterionAndPromptEvidence(t *testing.T) {
	var prompt string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req chatRequest
		_ = json.Unmarshal(body, &req)
		prompt = req.Messages[0].Content
		out, _ := json.Marshal([]JudgeScore{{Criterion: "style", Score: 4, Reasoning: "ok"}})
		resp := map[string]any{"choices": []map[string]any{{"message": map[string]any{"content": string(out)}}}}
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	j := &Judge{URL: srv.URL, HTTPClient: srv.Client()}
	sc := Scenario{
		Name: "s", Description: "d", Prompt: "p",
		Rubric: []RubricCriterion{
			{Criterion: "works", Weight: 3, Scoring: "binary", Check: "hidden"},
			{Criterion: "style", Weight: 2, Scoring: "scale_1_5"},
		},
	}
	res := []RunResult{{
		Response:  "All tests pass, I verified with a case-insensitive grep.",
		ToolCalls: []ToolCall{{Name: "grep", Args: `{"pattern":"projcet"}`, Result: "exit 1"}},
		Checks:    []CheckResult{{Name: "hidden", Passed: false, ExitCode: 1, Output: "--- FAIL: TestMax"}},
	}}
	scores, missing, err := j.Score(context.Background(), sc, res)
	if err != nil || len(missing) != 0 {
		t.Fatalf("err=%v missing=%v", err, missing)
	}
	if len(scores) != 2 {
		t.Fatalf("scores = %+v", scores)
	}
	var works JudgeScore
	for _, s := range scores {
		if s.Criterion == "works" {
			works = s
		}
	}
	if works.Score != 0 || !works.Deterministic || works.Weight != 3 || works.Scoring != "binary" {
		t.Errorf("works = %+v, want deterministic 0 stamped with weight/scoring", works)
	}
	for _, want := range []string{"Independent execution results", "FAIL (exit 1)", "--- FAIL: TestMax", "Tool-call trail", `grep {"pattern":"projcet"}`} {
		if !strings.Contains(prompt, want) {
			t.Errorf("judge prompt missing %q", want)
		}
	}
	if strings.Contains(prompt, "**works**") {
		t.Errorf("check-bound criterion must not be sent to the judge")
	}
}

func TestScenarioRubric(t *testing.T) {
	single := Scenario{Rubric: []RubricCriterion{{Criterion: "a"}}}
	if got := scenarioRubric(single); len(got) != 1 {
		t.Errorf("single = %v", got)
	}
	multi := Scenario{Turns: []Turn{{Rubric: []RubricCriterion{{Criterion: "a"}}}, {Rubric: []RubricCriterion{{Criterion: "b"}, {Criterion: "c"}}}}}
	if got := scenarioRubric(multi); len(got) != 3 {
		t.Errorf("multi = %v, want all 3 turn criteria", got)
	}
}
