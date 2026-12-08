package eval

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// stubArgv builds a sh stub that appends its argv (one arg per line, a
// "--" separator line after each run) to a log and replays a fixture.
func stubArgv(t *testing.T, fixture string) (stub, argsLog string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("stub binary is a sh script")
	}
	abs, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	argsLog = filepath.Join(tmp, "args.txt")
	stub = filepath.Join(tmp, "stub")
	script := "#!/bin/sh\n" +
		"printf '%s\\n' \"$@\" >> " + strconv.Quote(argsLog) + "\n" +
		"printf '=====\\n' >> " + strconv.Quote(argsLog) + "\n" +
		"cat " + strconv.Quote(abs) + "\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return stub, argsLog
}

func readRuns(t *testing.T, argsLog string) [][]string {
	t.Helper()
	data, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	var runs [][]string
	for _, chunk := range strings.Split(string(data), "=====\n") {
		chunk = strings.TrimSpace(chunk)
		if chunk != "" {
			runs = append(runs, strings.Split(chunk, "\n"))
		}
	}
	return runs
}

// TestPiAdapter_TurnOptions: new_session drops --continue for exactly that
// turn (the next one resumes the new session), agent overrides --model for
// exactly that turn, and neither leaks into later turns.
func TestPiAdapter_TurnOptions(t *testing.T) {
	stub, argsLog := stubArgv(t, filepath.Join(piTestdataDir, "tool_run.jsonl"))
	a := &piAdapter{piBin: stub}
	a.SetArgs([]string{"--model", "flash"})
	ctx := context.Background()
	if err := a.Start(ctx, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()

	a.SetTurnOptions(TurnOptions{})
	_, _ = a.RunPrompt(ctx, "t1")
	a.SetTurnOptions(TurnOptions{NewSession: true})
	_, _ = a.RunPrompt(ctx, "t2-new")
	a.SetTurnOptions(TurnOptions{Agent: "pro"})
	_, _ = a.RunPrompt(ctx, "t3-pro")
	a.SetTurnOptions(TurnOptions{})
	_, _ = a.RunPrompt(ctx, "t4")

	want := [][]string{
		{"--mode", "json", "--model", "flash", "--", "t1"},
		{"--mode", "json", "--model", "flash", "--", "t2-new"},
		{"--mode", "json", "--continue", "--model", "flash", "--model", "pro", "--", "t3-pro"},
		{"--mode", "json", "--continue", "--model", "flash", "--", "t4"},
	}
	if got := readRuns(t, argsLog); !reflect.DeepEqual(got, want) {
		t.Errorf("pi argv =\n%q\nwant\n%q", got, want)
	}
}

func TestMilkAdapter_TurnOptions(t *testing.T) {
	stub, argsLog := stubArgv(t, filepath.Join(streamJSONEventsDir, "tool_use_turn.jsonl"))
	a := &milkAdapter{milkBin: stub}
	a.SetArgs([]string{"--agent", "flash"})
	ctx := context.Background()
	if err := a.Start(ctx, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()

	a.SetTurnOptions(TurnOptions{NewSession: true, Agent: "pro"})
	_, _ = a.RunPrompt(ctx, "s2")
	a.SetTurnOptions(TurnOptions{})
	_, _ = a.RunPrompt(ctx, "s2-next")

	want := [][]string{
		{"--output-format", "stream-json", "--agent", "flash", "--new", "--agent", "pro", "s2"},
		{"--output-format", "stream-json", "--agent", "flash", "s2-next"},
	}
	if got := readRuns(t, argsLog); !reflect.DeepEqual(got, want) {
		t.Errorf("milk argv =\n%q\nwant\n%q", got, want)
	}
}

// TestRunChecks_ResponseFile: a check can grade the agent's final message
// through $MILK_EVAL_RESPONSE, and the file is not part of the workdir copy.
func TestRunChecks_ResponseFile(t *testing.T) {
	dir := t.TempDir()
	writeFiles(t, dir, map[string]string{"a.txt": "x"})
	res := runChecksWithResponse(context.Background(), dir, []Check{
		{Name: "recalls-codename", Command: `grep -q 'HALYARD-7' "$MILK_EVAL_RESPONSE"`},
		{Name: "no-database-invented", Command: `! grep -qi 'postgres' "$MILK_EVAL_RESPONSE"`},
		{Name: "response-not-in-workdir", Command: `test "$(ls | wc -l)" -eq 1`},
		{Name: "wrong-token", Command: `grep -q 'HALYARD-8' "$MILK_EVAL_RESPONSE"`},
	}, "The release codename is HALYARD-7.")
	wantPass := []bool{true, true, true, false}
	for i, r := range res {
		if r.Passed != wantPass[i] {
			t.Errorf("%s: passed=%v want %v (%s %s)", r.Name, r.Passed, wantPass[i], r.Error, r.Output)
		}
	}
}

// fakeNoOptsAdapter is an adapter without TurnConfigurer.
type fakeNoOptsAdapter struct{}

func (fakeNoOptsAdapter) Name() string                        { return "noopts" }
func (fakeNoOptsAdapter) SetArgs([]string)                    {}
func (fakeNoOptsAdapter) Start(context.Context, string) error { return nil }
func (fakeNoOptsAdapter) RunPrompt(context.Context, string) (RunResult, error) {
	return RunResult{}, nil
}
func (fakeNoOptsAdapter) Stop() error { return nil }

// TestHarness_NewSessionUnsupportedAdapterFails: silently continuing the old
// session would make a memory scenario meaningless, so an adapter that cannot
// start a fresh session must fail the run loudly.
func TestHarness_NewSessionUnsupportedAdapterFails(t *testing.T) {
	h := &Harness{progress: newProgressReporter(io.Discard)}
	sc := Scenario{Name: "s", Turns: []Turn{{Prompt: "a"}, {Prompt: "b", NewSession: true}}}
	_, err := h.runOne(context.Background(), sc, fakeNoOptsAdapter{})
	if err == nil || !strings.Contains(err.Error(), "does not support per-turn options") {
		t.Fatalf("err = %v, want unsupported-options error", err)
	}
}

// TestPiAdapter_SandboxFreshAgentDir: with the sandbox on, every Start gets
// its own PI_CODING_AGENT_DIR seeded with auth/settings but no sessions, and
// Stop removes it.
func TestPiAdapter_SandboxFreshAgentDir(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("stub binary is a sh script")
	}
	live := t.TempDir()
	writeFiles(t, live, map[string]string{
		"auth.json":          `{"k":"v"}`,
		"settings.json":      `{}`,
		"sessions/old.jsonl": "history",
		"bin/rg":             "x",
	})
	t.Setenv("PI_CODING_AGENT_DIR", live)

	tmp := t.TempDir()
	envLog := filepath.Join(tmp, "env.txt")
	stub := filepath.Join(tmp, "pi-stub")
	fixture, _ := filepath.Abs(filepath.Join(piTestdataDir, "tool_run.jsonl"))
	script := "#!/bin/sh\n" +
		"echo \"$PI_CODING_AGENT_DIR\" >> " + strconv.Quote(envLog) + "\n" +
		"ls \"$PI_CODING_AGENT_DIR\" | tr '\\n' ' ' >> " + strconv.Quote(envLog) + "\n" +
		"echo >> " + strconv.Quote(envLog) + "\n" +
		"cat " + strconv.Quote(fixture) + "\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	a := &piAdapter{piBin: stub}
	a.SetSandbox(SandboxConfig{Enabled: true})
	ctx := context.Background()
	var dirs []string
	for i := 0; i < 2; i++ {
		if err := a.Start(ctx, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		if _, err := a.RunPrompt(ctx, "p"); err != nil {
			t.Fatal(err)
		}
		dirs = append(dirs, a.sandboxDir)
		_ = a.Stop()
		if _, err := os.Stat(dirs[i]); !os.IsNotExist(err) {
			t.Errorf("sandbox dir %s not removed by Stop", dirs[i])
		}
	}
	if dirs[0] == dirs[1] || dirs[0] == live {
		t.Errorf("sandbox dirs = %v, want two distinct fresh dirs apart from live %s", dirs, live)
	}
	data, _ := os.ReadFile(envLog)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 4 || lines[0] != dirs[0] {
		t.Fatalf("env log = %q", lines)
	}
	if got := strings.Fields(lines[1]); !reflect.DeepEqual(got, []string{"auth.json", "bin", "settings.json"}) {
		t.Errorf("seeded dir contents = %v, want auth.json bin settings.json (no sessions)", got)
	}
}

// TestPiAdapter_SeedsModelsJSON: --pi-models copies the given file into the
// fresh agent dir as models.json (custom providers such as a local server),
// and is refused without the sandbox, where it would edit the live ~/.pi.
func TestPiAdapter_SeedsModelsJSON(t *testing.T) {
	live := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", live)
	models := filepath.Join(t.TempDir(), "local-models.json")
	if err := os.WriteFile(models, []byte(`{"providers":{"llamacpp":{}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "pi")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	a := &piAdapter{piBin: stub}
	a.SetArgs([]string{"--pi-models", models, "--model", "llamacpp/gemma"})
	if want := []string{"--model", "llamacpp/gemma"}; !reflect.DeepEqual(a.extraArgs, want) {
		t.Fatalf("extraArgs = %q, want %q (pseudo-flag stripped)", a.extraArgs, want)
	}
	if err := a.Start(context.Background(), t.TempDir()); err == nil || !strings.Contains(err.Error(), "sandbox") {
		t.Fatalf("without the sandbox Start must refuse --pi-models, got %v", err)
	}
	a.SetSandbox(SandboxConfig{Enabled: true})
	if err := a.Start(context.Background(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	defer a.Stop()
	got, err := os.ReadFile(filepath.Join(a.sandboxDir, "models.json"))
	if err != nil || string(got) != `{"providers":{"llamacpp":{}}}` {
		t.Fatalf("seeded models.json = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(live, "models.json")); !os.IsNotExist(err) {
		t.Error("live agent dir must not gain a models.json")
	}
}
