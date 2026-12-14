package teammate

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
)

// The fake child stands in for the milk binary: a shell script that writes a
// canned stream-json run to stdout (which Run redirects to the inbox) and
// exits with a chosen code. No model calls, no network. Unix-only — the
// spawn path is tested on the platform milk runs these workflows on.

func fakeChild(t *testing.T, script string) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fake child is a shell script")
	}
	path := filepath.Join(t.TempDir(), "fake-milk")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// cannedSuccessStream is a minimal but contract-shaped run: system/init,
// then the terminal result with an aggregate usage bucket.
const cannedSuccessStream = `{"type":"system","subtype":"init","session_id":"s1","seq":1,"ts":"2026-12-14T00:00:00Z"}
{"type":"result","subtype":"success","session_id":"s1","seq":2,"ts":"2026-12-14T00:00:01Z","is_error":false,"num_turns":1,"duration_ms":10,"result":"child says done","usage":{"input_tokens":1234,"output_tokens":567,"cache_read":8000,"cache_creation":200}}
`

func successChild(t *testing.T) string {
	return fakeChild(t, "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$(dirname \"$0\")/args.txt\"\ncat <<'EOF'\n"+cannedSuccessStream+"EOF\nexit 0\n")
}

func runRequest(bin, stateDir string) Request {
	return Request{Objective: "do the thing", Agent: "mimo-local", StateDir: stateDir, JobID: "stageA-w0-1", Binary: bin, Timeout: 30 * time.Second}
}

func TestBuildPrompt_DelegationContract(t *testing.T) {
	p := BuildPrompt("Investigate the flaky test.", 8)

	// Objective first, verbatim.
	if !strings.HasPrefix(p, "Investigate the flaky test.") {
		t.Errorf("prompt should start with the objective, got:\n%s", p)
	}
	// Output format: the one-paragraph paste contract.
	if !strings.Contains(p, "End your reply with the result in one paragraph the caller can paste.") {
		t.Error("missing output-format line")
	}
	// Boundaries: directory, no commits, stop condition.
	if !strings.Contains(p, "Work only in this directory") {
		t.Error("missing directory boundary")
	}
	if !strings.Contains(p, "do not commit") {
		t.Error("missing no-commit boundary")
	}
	if !strings.Contains(p, "stop when done or when the budget is reached") {
		t.Error("missing stop boundary")
	}
	// Budget line.
	if !strings.Contains(p, "Budget: at most 8 turns") {
		t.Errorf("missing budget line, got:\n%s", p)
	}
	// Identity line.
	if !strings.Contains(p, "detached teammate") {
		t.Error("missing teammate identity line")
	}
	// Short: the whole contract is ~6 lines (objective may span lines itself).
	if n := len(strings.Split(strings.TrimRight(p, "\n"), "\n")); n > 8 {
		t.Errorf("contract is %d lines, want at most 8:\n%s", n, p)
	}
}

func TestBuildPrompt_NoBudgetLineWhenUnset(t *testing.T) {
	p := BuildPrompt("obj", 0)
	if strings.Contains(p, "Budget:") {
		t.Errorf("budget_turns=0 must not add a budget line:\n%s", p)
	}
}

func TestRun_Success_ParsesInboxAndTracksProcess(t *testing.T) {
	stateDir := t.TempDir()
	bin := successChild(t)
	req := runRequest(bin, stateDir)

	res, err := Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Text != "child says done" {
		t.Errorf("Text = %q", res.Text)
	}
	want := Usage{InputTokens: 1234, OutputTokens: 567, CacheRead: 8000, CacheCreation: 200}
	if res.Usage != want {
		t.Errorf("Usage = %+v, want %+v", res.Usage, want)
	}
	if res.Usage.Total() != 10001 {
		t.Errorf("Total = %d, want 10001", res.Usage.Total())
	}
	if res.ExitCode != 0 {
		t.Errorf("ExitCode = %d", res.ExitCode)
	}
	if res.PID <= 0 {
		t.Errorf("PID = %d", res.PID)
	}
	// Inbox layout: <state-dir>/teammates/<jobid>.jsonl with .pid and .log alongside.
	inbox := filepath.Join(stateDir, DirName)
	for _, f := range []string{"stageA-w0-1.jsonl", "stageA-w0-1.pid", "stageA-w0-1.log"} {
		if _, err := os.Stat(filepath.Join(inbox, f)); err != nil {
			t.Errorf("missing inbox file %s: %v", f, err)
		}
	}
	pidBytes, err := os.ReadFile(filepath.Join(inbox, "stageA-w0-1.pid"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(pidBytes)) == "" || strings.TrimSpace(string(pidBytes)) == "0" {
		t.Errorf("pid file = %q, want the child's pid", pidBytes)
	}
	// The child's argv must carry the delegation contract in single-prompt
	// stream-json mode: objective first, then the flags.
	argsBytes, err := os.ReadFile(filepath.Join(filepath.Dir(bin), "args.txt"))
	if err != nil {
		t.Fatalf("child did not record its argv: %v", err)
	}
	args := string(argsBytes)
	for _, want := range []string{"do the thing", "--output-format", "stream-json", "--agent", "mimo-local", "--turn-timeout", "End your reply with the result in one paragraph"} {
		if !strings.Contains(args, want) {
			t.Errorf("child argv missing %q:\n%s", want, args)
		}
	}
}

func TestRun_Crash_NamesExitCodeAndStderr(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake child is a shell script")
	}
	bin := fakeChild(t, "#!/bin/sh\necho \"provider exploded\" >&2\nexit 3\n")
	res, err := Run(context.Background(), runRequest(bin, t.TempDir()))
	if err == nil {
		t.Fatal("expected an error for a crashing child")
	}
	if !strings.Contains(err.Error(), "exited with code 3") {
		t.Errorf("error must name the exit code, got: %v", err)
	}
	if !strings.Contains(err.Error(), "provider exploded") {
		t.Errorf("error should carry the stderr tail, got: %v", err)
	}
	if res.ExitCode != 3 {
		t.Errorf("ExitCode = %d", res.ExitCode)
	}
}

func TestRun_NoResultEvent_Fails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake child is a shell script")
	}
	bin := fakeChild(t, "#!/bin/sh\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nexit 0\n")
	_, err := Run(context.Background(), runRequest(bin, t.TempDir()))
	if err == nil {
		t.Fatal("expected an error when the inbox has no result event")
	}
	if !strings.Contains(err.Error(), "no result event") {
		t.Errorf("error = %v, want it to name the missing result event", err)
	}
}

func TestRun_ErrorResult_Fails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake child is a shell script")
	}
	stream := `{"type":"result","subtype":"error_during_execution","session_id":"s","seq":1,"ts":"t","is_error":true,"result":"provider request failed: connection reset","usage":{"input_tokens":0,"output_tokens":0,"cache_read":0,"cache_creation":0}}` + "\n"
	bin := fakeChild(t, "#!/bin/sh\ncat <<'EOF'\n"+stream+"EOF\nexit 1\n")
	_, err := Run(context.Background(), runRequest(bin, t.TempDir()))
	if err == nil {
		t.Fatal("expected an error for an is_error result")
	}
	// Non-zero exit is reported first (exit code), which is the crash signal.
	if !strings.Contains(err.Error(), "exited with code 1") {
		t.Errorf("error = %v, want the exit code", err)
	}
}

func TestRun_Timeout_KillsProcessGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake child is a shell script")
	}
	bin := fakeChild(t, "#!/bin/sh\nsleep 60\n")
	req := runRequest(bin, t.TempDir())
	req.Timeout = time.Second
	start := time.Now()
	res, err := Run(context.Background(), req)
	if err == nil {
		t.Fatal("expected a timeout error")
	}
	if !strings.Contains(err.Error(), "timed out after 1s") {
		t.Errorf("error = %v, want the timeout named", err)
	}
	if elapsed := time.Since(start); elapsed > 15*time.Second {
		t.Errorf("Run took %s, kill did not fire promptly", elapsed)
	}
	if res.PID <= 0 {
		t.Fatalf("PID not reported on timeout: %+v", res)
	}
	// The child must actually be dead (kill(-pid) took out the group).
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := syscall.Kill(res.PID, 0); err == syscall.ESRCH {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("child pid %d still alive after timeout kill", res.PID)
		}
		time.Sleep(50 * time.Millisecond)
	}
	// PID file still exists as the triage handle.
	if _, err := os.Stat(res.PIDPath); err != nil {
		t.Errorf("pid file missing after timeout: %v", err)
	}
}

func TestRun_MissingStateDirAndJobID(t *testing.T) {
	if _, err := Run(context.Background(), Request{Objective: "x", JobID: "j"}); err == nil || !strings.Contains(err.Error(), "state dir") {
		t.Errorf("missing state dir: %v", err)
	}
	if _, err := Run(context.Background(), Request{Objective: "x", StateDir: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "job id") {
		t.Errorf("missing job id: %v", err)
	}
}

func TestParseResultEvent_ModelUsageFallback(t *testing.T) {
	// No aggregate `usage` bucket — the per-model breakdown is the truth.
	stream := `{"type":"system","subtype":"init","session_id":"s","seq":1,"ts":"t"}
{"type":"result","subtype":"success","session_id":"s","seq":2,"ts":"t","is_error":false,"result":"from models","model_usage":{"qwen":{"input_tokens":10,"output_tokens":5,"cache_read":100,"cache_creation":0},"gemma":{"input_tokens":1,"output_tokens":2,"cache_read":0,"cache_creation":3}}}
`
	path := filepath.Join(t.TempDir(), "job.jsonl")
	if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	ev, ok, err := parseResultEvent(path)
	if err != nil || !ok {
		t.Fatalf("parse: ok=%v err=%v", ok, err)
	}
	if ev.Result != "from models" {
		t.Errorf("Result = %q", ev.Result)
	}
	u := usageOf(ev)
	if u.InputTokens != 11 || u.OutputTokens != 7 || u.CacheRead != 100 || u.CacheCreation != 3 {
		t.Errorf("usage = %+v", u)
	}
	if u.Total() != 121 {
		t.Errorf("Total = %d, want 121", u.Total())
	}
}

func TestParseResultEvent_TakesLastResultAndSkipsGarbage(t *testing.T) {
	stream := `{"type":"result","subtype":"success","session_id":"s","seq":1,"ts":"t","is_error":false,"result":"first"}
not json at all
{"type":"assistant","session_id":"s","seq":2,"ts":"t"}
{"type":"result","subtype":"success","session_id":"s","seq":3,"ts":"t","is_error":false,"result":"last"}
`
	path := filepath.Join(t.TempDir(), "job.jsonl")
	if err := os.WriteFile(path, []byte(stream), 0o600); err != nil {
		t.Fatal(err)
	}
	ev, ok, err := parseResultEvent(path)
	if err != nil || !ok {
		t.Fatalf("parse: ok=%v err=%v", ok, err)
	}
	if ev.Result != "last" {
		t.Errorf("Result = %q, want the last result event", ev.Result)
	}
}

func TestSanitizeJobID(t *testing.T) {
	if got := sanitizeJobID("a/b..c"); got != "a_b..c" {
		t.Errorf("sanitizeJobID(a/b..c) = %q", got)
	}
	if got := sanitizeJobID(".."); got != "job" {
		t.Errorf("sanitizeJobID(..) = %q, want fallback", got)
	}
	if got := sanitizeJobID(strings.Repeat("x", 200)); len(got) > 96 {
		t.Errorf("length not bounded: %d", len(got))
	}
}
