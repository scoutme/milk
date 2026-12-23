package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// covAdapter is a trivial in-process adapter registered as "cov-cli" so the
// eval CLI commands run end-to-end without any external binary or network.
type covAdapter struct{}

func (c *covAdapter) Name() string          { return "cov-cli" }
func (c *covAdapter) SetArgs(args []string) {}
func (c *covAdapter) Start(ctx context.Context, wd string) error {
	return nil
}
func (c *covAdapter) Stop() error { return nil }
func (c *covAdapter) RunPrompt(ctx context.Context, prompt string) (RunResult, error) {
	if strings.HasPrefix(prompt, "fail") {
		return RunResult{}, fmt.Errorf("simulated prompt failure")
	}
	return RunResult{Response: "ok: " + prompt}, nil
}

func init() {
	Register("cov-cli", func() AgentAdapter { return &covAdapter{} })
}

// covJudgeServer is a local fake judge LLM: it scores the "correctness"
// criterion 4.0, returns garbage for prompts containing "bad-marker" (forces
// the judge's parse-repair attempts to fail) and "[]" for "empty-marker"
// (valid-but-empty reply → missing-criteria handling).
func covJudgeServer(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		content := `[{"criterion":"correctness","score":4.0,"reasoning":"ok"}]`
		switch {
		case strings.Contains(string(body), "bad-marker"):
			content = "definitely-not-json"
		case strings.Contains(string(body), "empty-marker"):
			content = "[]"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"choices": []map[string]any{{"message": map[string]string{"content": content}}},
		})
	}))
}

// writeCovConfig points MILK_CONFIG_ROOT at a temp root whose config.json
// defines judge agent "j" against the fake server.
func writeCovConfig(t *testing.T, srv *httptest.Server) {
	t.Helper()
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	cfg := map[string]any{
		"agent":  "j",
		"agents": []map[string]any{{"name": "j", "model": "judge-model", "url": srv.URL}},
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.json"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writeCovScenarios writes the scenario suite used by the CLI tests.
func writeCovScenarios(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"s_good.yaml": `
name: cov-good
category: covcat
prompt: say hi
setup:
  files:
    - path: src/nested.txt
      content: hello
rubric:
  - criterion: correctness
    description: did it
    weight: 1
    scoring: scale_1_5
`,
		"s_multi.yaml": `
name: cov-multi
category: covcat
multi_turn: true
turns:
  - prompt: m1
    rubric:
      - criterion: correctness
        description: d1
        weight: 1
        scoring: scale_1_5
  - prompt: m2
    rubric:
      - criterion: correctness
        description: d2
        weight: 1
        scoring: scale_1_5
`,
		"s_bad.yaml": `
name: cov-bad
category: covcat
prompt: bad-marker please score
rubric:
  - criterion: correctness
    description: did it
    weight: 1
    scoring: scale_1_5
`,
		"s_empty.yaml": `
name: cov-empty
category: covcat
prompt: empty-marker please score
rubric:
  - criterion: correctness
    description: did it
    weight: 1
    scoring: scale_1_5
`,
		"s_fail.yaml": `
name: cov-fail
category: covcat
prompt: fail now
rubric:
  - criterion: correctness
    description: did it
    weight: 1
    scoring: scale_1_5
`,
		"s_newsession.yaml": `
name: cov-newsession
category: covcat
turns:
  - prompt: resume me
    new_session: true
`,
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// ---------------------------------------------------------------------------
// eval Command() root
// ---------------------------------------------------------------------------

func TestCommandRootListAndHelp(t *testing.T) {
	root := Command()
	root.SetArgs([]string{"--list"})
	if err := root.Execute(); err != nil {
		t.Fatalf("eval --list: %v", err)
	}
	root2 := Command()
	root2.SetArgs([]string{})
	if err := root2.Execute(); err != nil {
		t.Fatalf("eval (no args, Help): %v", err)
	}
}

// ---------------------------------------------------------------------------
// eval run
// ---------------------------------------------------------------------------

func TestEvalRunCommand(t *testing.T) {
	srv := covJudgeServer(t)
	defer srv.Close()
	writeCovConfig(t, srv)
	scdir := writeCovScenarios(t)
	resdir := filepath.Join(t.TempDir(), "results")

	// Flag-driven path: no experiment, repetitions > 1, isolation off.
	t.Run("FlagPath", func(t *testing.T) {
		root := Command()
		root.SetArgs([]string{
			"run",
			"--agents", "cov-cli",
			"--scenarios", scdir,
			"--results", resdir,
			"--repetitions", "2",
			"--isolate", "off",
			"--judge-agent", "j",
		})
		if err := root.Execute(); err != nil {
			t.Fatalf("eval run (flags): %v", err)
		}
		data, err := os.ReadFile(filepath.Join(resdir, "results.json"))
		if err != nil {
			t.Fatal(err)
		}
		var results []ScenarioResult
		if err := json.Unmarshal(data, &results); err != nil {
			t.Fatal(err)
		}
		// 5 runnable scenarios × 2 repetitions; the new_session scenario
		// errors out (cov-cli is not a TurnConfigurer) and is skipped.
		if len(results) != 10 {
			t.Errorf("got %d results, want 10", len(results))
		}
	})

	// Experiment path: every --flag is Changed, so each override branch runs.
	// --multi-turn narrows the suite to cov-multi.
	t.Run("ExperimentPath", func(t *testing.T) {
		expPath := filepath.Join(t.TempDir(), "exp.yaml")
		expYAML := fmt.Sprintf(`name: covexp
agents: [cov-cli]
scenarios: %s
results: %s
repetitions: 3
judge_agent: j
select:
  category: wrongcat
`, scdir, resdir)
		if err := os.WriteFile(expPath, []byte(expYAML), 0o644); err != nil {
			t.Fatal(err)
		}
		root := Command()
		root.SetArgs([]string{
			"run",
			"--experiment", expPath,
			"--agents", "cov-cli",
			"--scenarios", scdir,
			"--category", "covcat",
			"--multi-turn",
			"--judge-agent", "j",
			"--results", resdir,
			"--repetitions", "1",
			"--isolate", "off",
		})
		if err := root.Execute(); err != nil {
			t.Fatalf("eval run (experiment): %v", err)
		}
		// Second write to the same results dir must back up the first run's
		// results.json instead of overwriting it.
		backups, err := filepath.Glob(filepath.Join(resdir, "results.*.json"))
		if err != nil {
			t.Fatal(err)
		}
		if len(backups) == 0 {
			t.Errorf("no backup of previous results.json in %s", resdir)
		}
	})

	t.Run("Errors", func(t *testing.T) {
		// Missing experiment file.
		root := Command()
		root.SetArgs([]string{"run", "--experiment", filepath.Join(t.TempDir(), "nope.yaml"), "--results", resdir})
		if err := root.Execute(); err == nil {
			t.Error("missing experiment: want error")
		}
		// Unparseable experiment file.
		garbage := filepath.Join(t.TempDir(), "bad.yaml")
		if err := os.WriteFile(garbage, []byte("agents: [1,2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		root = Command()
		root.SetArgs([]string{"run", "--experiment", garbage, "--results", resdir})
		if err := root.Execute(); err == nil {
			t.Error("garbage experiment: want error")
		}
		// Unknown adapter → creating-harness error.
		root = Command()
		root.SetArgs([]string{"run", "--agents", "ghost-adapter", "--scenarios", scdir, "--results", resdir})
		err := root.Execute()
		if err == nil || !strings.Contains(err.Error(), "creating harness") {
			t.Errorf("ghost adapter = %v, want creating-harness error", err)
		}
		// Scenario dir with no scenarios.
		root = Command()
		root.SetArgs([]string{"run", "--agents", "cov-cli", "--scenarios", t.TempDir(), "--results", resdir})
		err = root.Execute()
		if err == nil || !strings.Contains(err.Error(), "running scenarios") {
			t.Errorf("empty scenario dir = %v, want running-scenarios error", err)
		}
	})
}

// ---------------------------------------------------------------------------
// eval judge
// ---------------------------------------------------------------------------

func TestEvalJudgeCommand(t *testing.T) {
	srv := covJudgeServer(t)
	defer srv.Close()
	writeCovConfig(t, srv)
	scdir := writeCovScenarios(t)
	resdir := filepath.Join(t.TempDir(), "results")

	// Seed a prior run's results: cov-good (scores fine), ghost-scenario
	// (not in the scenario dir → warning + skip), cov-bad (judge reply
	// never parses → scoring error + skip).
	seed := []ScenarioResult{
		{
			ScenarioName: "cov-good",
			Category:     "covcat",
			AgentResults: map[string]AgentResult{
				"cov-cli": {RunResults: []RunResult{{Response: "hello"}}, Judged: false},
			},
		},
		{
			ScenarioName: "ghost-scenario",
			AgentResults: map[string]AgentResult{
				"cov-cli": {RunResults: []RunResult{{Response: "x"}}},
			},
		},
		{
			ScenarioName: "cov-bad",
			Category:     "covcat",
			AgentResults: map[string]AgentResult{
				"cov-cli": {RunResults: []RunResult{{Response: "x"}}},
			},
		},
	}
	if err := writeResults(resdir, seed); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, args ...string) error {
		t.Helper()
		root := Command()
		root.SetArgs(args)
		return root.Execute()
	}

	if err := run(t, "judge", "--scenarios", scdir, "--results", resdir, "--judge-agent", "j"); err != nil {
		t.Fatalf("eval judge: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(resdir, "results.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got []ScenarioResult
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	byName := map[string]ScenarioResult{}
	for _, sr := range got {
		byName[sr.ScenarioName] = sr
	}
	if ar, ok := byName["cov-good"]; !ok || !ar.AgentResults["cov-cli"].Judged || len(ar.AgentResults["cov-cli"].Scores) != 1 {
		t.Errorf("cov-good not re-scored: %+v", byName["cov-good"])
	}
	if ar, ok := byName["ghost-scenario"]; !ok || ar.AgentResults["cov-cli"].Judged {
		t.Errorf("ghost-scenario should be skipped unjudged: %+v", byName["ghost-scenario"])
	}
	if ar, ok := byName["cov-bad"]; !ok || ar.AgentResults["cov-cli"].Judged {
		t.Errorf("cov-bad scoring should have failed: %+v", byName["cov-bad"])
	}

	// Re-judge the same dir → results.json backed up, not clobbered.
	if err := run(t, "judge", "--scenarios", scdir, "--results", resdir, "--judge-agent", "j"); err != nil {
		t.Fatalf("eval judge (second run): %v", err)
	}
	if backups, _ := filepath.Glob(filepath.Join(resdir, "results.*.json")); len(backups) == 0 {
		t.Error("no backup after re-judging the same results dir")
	}

	// Errors: missing results, missing scenario dir.
	if err := run(t, "judge", "--scenarios", scdir, "--results", t.TempDir(), "--judge-agent", "j"); err == nil {
		t.Error("judge with no results.json: want error")
	}
	if err := run(t, "judge", "--scenarios", filepath.Join(t.TempDir(), "nope"), "--results", resdir, "--judge-agent", "j"); err == nil {
		t.Error("judge with missing scenario dir: want error")
	}
}

// ---------------------------------------------------------------------------
// eval report
// ---------------------------------------------------------------------------

func TestEvalReportCommand(t *testing.T) {
	resdir := filepath.Join(t.TempDir(), "results")
	if err := writeResults(resdir, sampleScenarioResults()); err != nil {
		t.Fatal(err)
	}

	run := func(t *testing.T, args ...string) error {
		t.Helper()
		root := Command()
		root.SetArgs(args)
		return root.Execute()
	}

	if err := run(t, "report", "--results", resdir); err != nil {
		t.Fatalf("report (text): %v", err)
	}
	if err := run(t, "report", "--results", resdir, "--json"); err != nil {
		t.Fatalf("report --json: %v", err)
	}
	if err := run(t, "report", "--results", resdir, "--cache-only"); err != nil {
		t.Fatalf("report --cache-only: %v", err)
	}

	// --html without -o writes <results>/report.html.
	if err := run(t, "report", "--results", resdir, "--html"); err != nil {
		t.Fatalf("report --html: %v", err)
	}
	if _, err := os.Stat(filepath.Join(resdir, "report.html")); err != nil {
		t.Errorf("default html report: %v", err)
	}

	// --html with -o writes exactly there.
	htmlOut := filepath.Join(t.TempDir(), "custom.html")
	if err := run(t, "report", "--results", resdir, "--html", "-o", htmlOut); err != nil {
		t.Fatalf("report --html -o: %v", err)
	}
	if _, err := os.Stat(htmlOut); err != nil {
		t.Errorf("html -o report: %v", err)
	}

	// Plain -o writes the text report.
	textOut := filepath.Join(t.TempDir(), "custom.txt")
	if err := run(t, "report", "--results", resdir, "-o", textOut); err != nil {
		t.Fatalf("report -o: %v", err)
	}
	if data, err := os.ReadFile(textOut); err != nil || len(data) == 0 {
		t.Errorf("text -o report: %d bytes, %v", len(data), err)
	}

	// Error: no results to report on.
	if err := run(t, "report", "--results", t.TempDir()); err == nil {
		t.Error("report with no results.json: want error")
	}
}
