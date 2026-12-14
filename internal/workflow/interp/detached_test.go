package interp

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"gopkg.in/yaml.v3"

	"github.com/scoutme/milk/internal/workflow"
)

// End-to-end detached stage against a FAKE child: a shell script stands in
// for the milk binary (argv ignored, canned stream-json to stdout) — no
// model calls. The seam under test: spawn → inbox → parse → SaveAs → the
// next stage's template vars, plus the cost line on the transcript.

const e2eChildStream = `{"type":"system","subtype":"init","session_id":"s","seq":1,"ts":"2026-12-14T00:00:00Z"}
{"type":"result","subtype":"success","session_id":"s","seq":2,"ts":"2026-12-14T00:00:01Z","is_error":false,"num_turns":1,"duration_ms":12,"result":"child says done","usage":{"input_tokens":1234,"output_tokens":567,"cache_read":8000,"cache_creation":200}}
`

// e2eFakeChild writes a shell script that records its argv (so the test can
// assert the delegation contract reached the child) and emits stream.
func e2eFakeChild(t *testing.T, body string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake child is a shell script")
	}
	path := filepath.Join(t.TempDir(), "fake-milk")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$(dirname \"$0\")/args.txt\"\n" + body
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func detachedYAMLDef(t *testing.T, yamlBody string) workflow.Definition {
	t.Helper()
	var def workflow.Definition
	if err := yaml.Unmarshal([]byte(yamlBody), &def); err != nil {
		t.Fatalf("unmarshal definition: %v", err)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	return def
}

func TestDetachedStage_EndToEnd_FakeChildFeedsNextStage(t *testing.T) {
	bin := e2eFakeChild(t, "cat <<'EOF'\n"+e2eChildStream+"EOF\nexit 0\n")
	def := detachedYAMLDef(t, `name: detached-e2e
stages:
  - id: teammate
    detached:
      prompt: "Investigate {{.task}}"
      agent: mimo-local
      budget_turns: 8
    save_as: teammate_out
  - id: wrap
    kind: agent_turn
    role: checker
    prompt: "Teammate said: {{.teammate_out}}"
`)

	checker := &fakeRunner{name: "checker", responses: []string{"wrapped"}}
	stateDir := t.TempDir()
	var chunks []string
	r := New(def, "fix the flaky test").WithTeammateBinary(bin)
	cfg := workflow.RunConfig{
		Runners:    map[string]workflow.TurnRunner{"checker": checker},
		StateDir:   stateDir,
		WorkflowID: 3,
		Send: func(m tea.Msg) {
			if c, ok := m.(workflow.WorkflowChunkMsg); ok {
				chunks = append(chunks, c.Text)
			}
		},
	}
	if err := r.Run(context.Background(), cfg); err != nil {
		t.Fatalf("Run: %v", err)
	}

	// The child's result reached the next stage through {{.teammate_out}}.
	if got := checker.lastPrompt(); !strings.Contains(got, "child says done") {
		t.Errorf("next stage prompt = %q, want the teammate's result", got)
	}

	// The transcript line carries the child's token cost (honesty line).
	joined := strings.Join(chunks, "")
	if !strings.Contains(joined, "teammate cost: 10001 tokens") {
		t.Errorf("transcript missing the teammate cost line:\n%s", joined)
	}
	if !strings.Contains(joined, "spawning detached teammate") {
		t.Errorf("transcript missing the spawn line:\n%s", joined)
	}

	// Inbox artifacts landed under the run's state dir.
	matches, err := filepath.Glob(filepath.Join(stateDir, "teammates", "*.jsonl"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("inbox jsonl matches = %v (err %v), want exactly one", matches, err)
	}
	if _, err := os.Stat(strings.TrimSuffix(matches[0], ".jsonl") + ".pid"); err != nil {
		t.Errorf("pid file next to the result file: %v", err)
	}

	// The delegation contract (objective + format + boundaries + budget)
	// reached the child's argv — not a raw prompt string.
	argsBytes, err := os.ReadFile(filepath.Join(filepath.Dir(bin), "args.txt"))
	if err != nil {
		t.Fatalf("child argv: %v", err)
	}
	args := string(argsBytes)
	for _, want := range []string{
		"Investigate fix the flaky test", // rendered objective ({{.task}})
		"End your reply with the result in one paragraph",
		"do not commit",
		"Budget: at most 8 turns",
		"--output-format", "stream-json", "--agent", "mimo-local",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("child argv missing %q:\n%s", want, args)
		}
	}
}

func TestDetachedStage_Crash_NamesExitCode(t *testing.T) {
	bin := e2eFakeChild(t, "echo \"child died hard\" >&2\nexit 7\n")
	def := detachedYAMLDef(t, `name: detached-crash
stages:
  - id: teammate
    detached:
      prompt: "do it"
`)

	r := New(def, "task").WithTeammateBinary(bin)
	cfg := workflow.RunConfig{
		Runners:  map[string]workflow.TurnRunner{},
		StateDir: t.TempDir(),
	}
	err := r.Run(context.Background(), cfg)
	if err == nil {
		t.Fatal("expected the step to fail when the child crashes")
	}
	for _, want := range []string{"stage \"teammate\"", "exited with code 7", "child died hard"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error missing %q: %v", want, err)
		}
	}
}

func TestDetachedStage_NoResultEvent_Fails(t *testing.T) {
	bin := e2eFakeChild(t, "echo '{\"type\":\"system\",\"subtype\":\"init\"}'\nexit 0\n")
	def := detachedYAMLDef(t, `name: detached-empty
stages:
  - id: teammate
    detached:
      prompt: "do it"
`)
	r := New(def, "task").WithTeammateBinary(bin)
	err := r.Run(context.Background(), workflow.RunConfig{StateDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "no result event") {
		t.Errorf("error = %v, want the missing-result-event failure", err)
	}
}

func TestDetachedStage_RequiresStateDir(t *testing.T) {
	bin := e2eFakeChild(t, "exit 0\n")
	def := detachedYAMLDef(t, `name: detached-nostate
stages:
  - id: teammate
    detached:
      prompt: "do it"
`)
	r := New(def, "task").WithTeammateBinary(bin)
	err := r.Run(context.Background(), workflow.RunConfig{})
	if err == nil || !strings.Contains(err.Error(), "state dir") {
		t.Errorf("error = %v, want a missing-state-dir failure", err)
	}
}
