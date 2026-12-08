package eval

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// regressionGuards are checks that are meant to pass both before and after:
// they penalise breaking existing behaviour, not failing to do the new work.
var regressionGuards = map[string]bool{"suite-green": true, "tests-unchanged": true, "no-new-deps": true}

// TestScenarioChecksDiscriminate proves, for every scenario that ships a
// reference solution under testdata/solutions/<scenario>/turn<N>/, that
//
//   - every evaluator-run check passes once the solution through turn N is in
//     place (the hidden tests are satisfiable), and
//   - every check bound to a rubric criterion fails on the workdir as it stood
//     before turn N's solution (the check measures the work of that turn, not
//     something already true of the fixture) — except the regression guards.
//
// Without this a hidden test can be unsatisfiable or vacuous and nobody would
// notice until a benchmark run scored every agent 0 or 1.
func TestScenarioChecksDiscriminate(t *testing.T) {
	requireGo(t)
	scenarios, err := LoadScenarios("scenarios")
	if err != nil {
		t.Fatal(err)
	}
	covered := 0
	for _, sc := range scenarios {
		root := filepath.Join("testdata", "solutions", sc.Name)
		if _, err := os.Stat(root); err != nil {
			continue
		}
		covered++
		sc := sc
		t.Run(sc.Name, func(t *testing.T) {
			dir := t.TempDir()
			for _, f := range sc.Setup.Files {
				writeFiles(t, dir, map[string]string{f.Path: f.Content})
			}
			type step struct {
				checks []Check
				rubric []RubricCriterion
			}
			var steps []step
			if len(sc.Turns) > 0 {
				for _, tr := range sc.Turns {
					steps = append(steps, step{tr.Checks, tr.Rubric})
				}
			} else {
				steps = []step{{sc.Checks, sc.Rubric}}
			}
			for i, st := range steps {
				if len(st.checks) == 0 {
					continue
				}
				bound := map[string]bool{}
				for _, r := range st.rubric {
					if r.Check != "" {
						bound[r.Check] = true
					}
				}
				before := runChecksWithResponse(context.Background(), dir, st.checks, "")
				for _, r := range before {
					if bound[r.Name] && r.Passed && !regressionGuards[r.Name] {
						t.Errorf("turn %d: bound check %q already passes BEFORE the solution (vacuous)", i+1, r.Name)
					}
				}
				// A recall turn's reference is the agent message it should
				// have produced (turn<N>.response.txt, exposed to the checks
				// as $MILK_EVAL_RESPONSE); "before" ran with an empty one.
				response := ""
				respFile := filepath.Join(root, "turn"+itoa(i+1)+".response.txt")
				haveResponse := false
				if data, err := os.ReadFile(respFile); err == nil {
					response, haveResponse = string(data), true
				}
				overlay := filepath.Join(root, "turn"+itoa(i+1))
				if _, err := os.Stat(overlay); err == nil {
					applyOverlay(t, overlay, dir)
				} else if len(bound) > 0 && !haveResponse {
					t.Fatalf("turn %d has bound checks but no reference solution at %s", i+1, overlay)
				}
				after := runChecksWithResponse(context.Background(), dir, st.checks, response)
				for _, r := range after {
					if !r.Passed {
						t.Errorf("turn %d: check %q FAILS on the reference solution (exit %d, err %q):\n%s", i+1, r.Name, r.ExitCode, r.Error, r.Output)
					}
				}
			}
		})
	}
	if covered == 0 {
		t.Fatal("no reference solutions found under testdata/solutions")
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	s := ""
	for n > 0 {
		s = string(rune('0'+n%10)) + s
		n /= 10
	}
	return s
}

func applyOverlay(t *testing.T, overlay, dir string) {
	t.Helper()
	err := filepath.WalkDir(overlay, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(overlay, p)
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		dst := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dst, data, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
}
