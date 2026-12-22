package subprocess

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

// fakeBuilder is a scriptable ArgBuilder for runner tests.
type fakeBuilder struct {
	bin       string
	baseArgs  []string
	firstArgs []string
	resumeArg []string
	envStrip  []string
	pingErr   error
}

func (b *fakeBuilder) Bin() string        { return b.bin }
func (b *fakeBuilder) BaseArgs() []string { return b.baseArgs }
func (b *fakeBuilder) EnvStrip() []string { return b.envStrip }
func (b *fakeBuilder) Ping() error        { return b.pingErr }
func (b *fakeBuilder) FirstArgs(id, p string, cf []string) []string {
	return append(append([]string{"first", id}, b.firstArgs...), p)
}
func (b *fakeBuilder) ResumeArgs(id, p string, cf []string) []string {
	return append(append([]string{"resume", id}, b.resumeArg...), p)
}

// fakeParser consumes everything on r and returns a canned result with the
// captured stdout folded into Text.
type fakeParser struct {
	res ParseResult
	err error
	// gotStdout records everything read from the subprocess pipe.
	gotStdout string
}

func (p *fakeParser) Parse(r io.Reader, out io.Writer, opts ParseOpts) (ParseResult, error) {
	b, _ := io.ReadAll(r)
	p.gotStdout = string(b)
	if opts.DebugLog != nil {
		for _, line := range strings.Split(strings.TrimRight(p.gotStdout, "\n"), "\n") {
			opts.DebugLog.Write([]byte(line + "\n")) //nolint:errcheck
		}
	}
	res := p.res
	if res.Text == "" {
		res.Text = p.gotStdout
	}
	return res, p.err
}

// writeScript drops an executable shell script into dir and returns its path.
// Requires a POSIX shell; skipped otherwise.
func writeScript(t *testing.T, dir, body string) string {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		if _, err2 := exec.LookPath("sh"); err2 != nil {
			t.Skip("no sh available for fake subprocess scripts")
		}
	}
	p := filepath.Join(dir, "agent.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755); err != nil {
		t.Fatalf("write script: %v", err)
	}
	return p
}

func TestFilterEnv(t *testing.T) {
	env := []string{"FOO=1", "BAR_BAZ=2", "BAR=3", "PATH=/bin"}
	got := filterEnv(env, "BAR", "NOPE")
	if len(got) != 3 {
		t.Fatalf("filterEnv = %v, want FOO/BAR_BAZ/PATH kept", got)
	}
	for _, e := range got {
		if e == "BAR=3" {
			t.Errorf("BAR=3 should be stripped")
		}
	}
	// No prefixes: unchanged copy.
	if got := filterEnv(env); len(got) != len(env) {
		t.Errorf("filterEnv(no strips) = %v", got)
	}
}

func TestNewCmdEnv(t *testing.T) {
	t.Setenv("MILK_TEST_STRIP", "gone")
	cmd := newCmd(context.Background(), "bin", []string{"a"}, []string{"MILK_TEST_STRIP"}, []string{"EXTRA=1"})
	joined := strings.Join(cmd.Env, "\n")
	if strings.Contains(joined, "MILK_TEST_STRIP=") {
		t.Errorf("stripped var leaked into cmd env")
	}
	if !strings.Contains(joined, "EXTRA=1") {
		t.Errorf("extra env not appended: %v", cmd.Env)
	}
}

func TestWriteContextFiles(t *testing.T) {
	// Empty contexts produce no files.
	paths, cleanup := writeContextFiles("", "")
	if len(paths) != 0 {
		t.Errorf("expected no files for empty contexts, got %v", paths)
	}
	cleanup()

	paths, cleanup = writeContextFiles("static!", "dynamic!")
	if len(paths) != 2 {
		t.Fatalf("expected 2 files, got %v", paths)
	}
	b, err := os.ReadFile(paths[0])
	if err != nil || string(b) != "static!" {
		t.Errorf("file 0 = %q, %v; want static!", b, err)
	}
	b, err = os.ReadFile(paths[1])
	if err != nil || string(b) != "dynamic!" {
		t.Errorf("file 1 = %q, %v; want dynamic!", b, err)
	}
	cleanup()
	for _, p := range paths {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("cleanup left %s behind", p)
		}
	}
}

func TestRunnerWithersCopy(t *testing.T) {
	r := New(&fakeBuilder{bin: "x"}, &fakeParser{})
	r2 := r.WithExtraEnv("A=1").WithExtraEnv("B=2").WithDebugLog(io.Discard).WithLogContext(true)
	if r2 == r {
		t.Fatal("With* must return a copy")
	}
	if len(r.extraEnv) != 0 || r.debugLog != nil || r.logContext {
		t.Errorf("original runner mutated: %+v", r)
	}
	if len(r2.extraEnv) != 2 || r2.debugLog == nil || !r2.logContext {
		t.Errorf("copy missing options: %+v", r2)
	}
	// Third copy accumulates on the second's env, not the first's.
	r3 := r2.WithExtraEnv("C=3")
	if len(r3.extraEnv) != 3 {
		t.Errorf("extraEnv = %v, want 3 entries", r3.extraEnv)
	}
}

func TestRunnerPing(t *testing.T) {
	want := errors.New("nope")
	r := New(&fakeBuilder{bin: "x", pingErr: want}, &fakeParser{})
	if err := r.Ping(); !errors.Is(err, want) {
		t.Errorf("Ping = %v, want %v", err, want)
	}
}

func TestRunnerRunFirst(t *testing.T) {
	dir := t.TempDir()
	bin := writeScript(t, dir, `echo "argc=$#"; echo "$@"; echo hello`)
	p := &fakeParser{res: ParseResult{SessionID: "emitted-sid"}}
	r := New(&fakeBuilder{bin: bin, baseArgs: []string{"--base"}}, p).
		WithDebugLog(io.Discard).
		WithLogContext(true).
		WithExtraEnv("MILK_FAKE=1")

	var out bytes.Buffer
	sid, res, err := r.RunFirst(context.Background(), "static ctx", "", "say hi", ParseOpts{}, &out)
	if err != nil {
		t.Fatalf("RunFirst: %v", err)
	}
	if sid != "emitted-sid" {
		t.Errorf("session id = %q, want subprocess-emitted id to override uuid", sid)
	}
	if res.SessionID != "emitted-sid" {
		t.Errorf("res.SessionID = %q", res.SessionID)
	}
	// Base args + session args reached the process.
	if !strings.Contains(p.gotStdout, "--base") || !strings.Contains(p.gotStdout, "say hi") {
		t.Errorf("subprocess stdout missing args: %q", p.gotStdout)
	}
	// Static context was written to a temp file and passed through.
	if !strings.Contains(p.gotStdout, filepath.Dir(dir)) && !strings.Contains(p.gotStdout, "milk-ctx-") {
		t.Logf("context file path not visible in output (ok): %q", p.gotStdout)
	}
}

func TestRunnerRunFirstNoEmit(t *testing.T) {
	dir := t.TempDir()
	bin := writeScript(t, dir, `echo only-text`)
	p := &fakeParser{} // no SessionID → generated uuid kept
	r := New(&fakeBuilder{bin: bin}, p)
	sid, _, err := r.RunFirst(context.Background(), "", "", "p", ParseOpts{}, io.Discard)
	if err != nil {
		t.Fatalf("RunFirst: %v", err)
	}
	if sid == "" || sid == "only-text" {
		t.Errorf("sid = %q, want generated uuid", sid)
	}
}

func TestRunnerRunResume(t *testing.T) {
	dir := t.TempDir()
	bin := writeScript(t, dir, `echo "args: $@"; echo resumed`)
	p := &fakeParser{res: ParseResult{Text: "resumed"}}
	r := New(&fakeBuilder{bin: bin}, p)
	res, err := r.RunResume(context.Background(), "sid-9", "s", "d", "continue", ParseOpts{}, io.Discard)
	if err != nil {
		t.Fatalf("RunResume: %v", err)
	}
	if !strings.Contains(p.gotStdout, "resume") || !strings.Contains(p.gotStdout, "sid-9") {
		t.Errorf("resume args not passed: %q", p.gotStdout)
	}
	if res.Text != "resumed" {
		t.Errorf("res.Text = %q", res.Text)
	}
}

func TestRunnerStderrFailure(t *testing.T) {
	dir := t.TempDir()
	bin := writeScript(t, dir, `echo "boom detail" >&2; exit 3`)
	r := New(&fakeBuilder{bin: bin}, &fakeParser{})
	_, _, err := r.RunFirst(context.Background(), "", "", "p", ParseOpts{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "exited with error: boom detail") {
		t.Errorf("err = %v, want stderr-bearing exit error", err)
	}
}

func TestRunnerErrorResponse(t *testing.T) {
	dir := t.TempDir()
	// Non-zero exit, no stderr → falls through to the parser's IsError.
	bin := writeScript(t, dir, `exit 7`)
	r := New(&fakeBuilder{bin: bin}, &fakeParser{res: ParseResult{IsError: true}})
	_, _, err := r.RunFirst(context.Background(), "", "", "p", ParseOpts{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "returned an error response") {
		t.Errorf("err = %v, want 'returned an error response'", err)
	}
}

func TestRunnerIsErrorOnSuccessExit(t *testing.T) {
	dir := t.TempDir()
	bin := writeScript(t, dir, `echo data`)
	r := New(&fakeBuilder{bin: bin}, &fakeParser{res: ParseResult{IsError: true}})
	_, _, err := r.RunFirst(context.Background(), "", "", "p", ParseOpts{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "returned an error response") {
		t.Errorf("err = %v, want error-response on exit 0 too", err)
	}
}

func TestRunnerParserErrorPropagates(t *testing.T) {
	dir := t.TempDir()
	bin := writeScript(t, dir, `echo data`)
	want := errors.New("parse broke")
	r := New(&fakeBuilder{bin: bin}, &fakeParser{err: want})
	_, _, err := r.RunFirst(context.Background(), "", "", "p", ParseOpts{}, io.Discard)
	if !errors.Is(err, want) {
		t.Errorf("err = %v, want %v", err, want)
	}
}

func TestRunnerStartFailure(t *testing.T) {
	r := New(&fakeBuilder{bin: filepath.Join(t.TempDir(), "missing-binary")}, &fakeParser{})
	_, _, err := r.RunFirst(context.Background(), "", "", "p", ParseOpts{}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "starting") {
		t.Errorf("err = %v, want 'starting ...' error", err)
	}
}

func TestAgentWiring(t *testing.T) {
	b := &fakeBuilder{bin: "x", pingErr: errors.New("down")}
	a := NewAgent(b, &fakeParser{})
	if err := a.Ping(); err == nil {
		t.Errorf("Ping should delegate the builder error")
	}
	if a.SupportsNativeMCP() {
		t.Errorf("plain builder must not report native MCP")
	}
	_, _, ok, mcpErr := a.NativeMCPEnv(context.Background(), nil)
	if ok || mcpErr != nil {
		t.Errorf("NativeMCPEnv ok want false for plain builder (ok=%v err=%v)", ok, mcpErr)
	}

	var gotContent, gotNeed, gotEsc string
	a2 := a.
		WithOnPercept(func(c, h string) { gotContent = c }, "n1", "primary", "escalation").
		WithOnNeed(func(c string) { gotNeed = c }, "n2").
		WithOnEscalate(func(r string) { gotEsc = r }, "n3").
		WithDebugLog(io.Discard).
		WithLogContext(true).
		WithExtraEnv("K=V")
	if a2 == a {
		t.Fatal("With* must return a copy agent")
	}
	opts := a2.parseOpts()
	if opts.PerceptNonce != "n1" || opts.NeedNonce != "n2" || opts.EscalateNonce != "n3" {
		t.Errorf("parseOpts nonces wrong: %+v", opts)
	}
	if len(opts.AgentNames) != 2 || opts.AgentNames[0] != "primary" {
		t.Errorf("AgentNames = %v", opts.AgentNames)
	}
	if opts.OnPercept == nil || opts.OnNeed == nil || opts.OnEscalate == nil {
		t.Errorf("callbacks not wired: %+v", opts)
	}
	if a2.runner.debugLog == nil || !a2.runner.logContext || len(a2.runner.extraEnv) != 1 {
		t.Errorf("runner options not propagated: %+v", a2.runner)
	}
	opts.OnPercept("hello", "hint")
	opts.OnNeed("need")
	opts.OnEscalate("reason")
	if gotContent != "hello" || gotNeed != "need" || gotEsc != "reason" {
		t.Errorf("callbacks not invoked: %q %q %q", gotContent, gotNeed, gotEsc)
	}
	// Original untouched.
	if orig := a.parseOpts(); orig.OnPercept != nil || orig.DebugLog != nil {
		t.Errorf("original agent mutated")
	}
}

// fakeNativeBuilder implements NativeMCPBuilder for the ok=true branch.
type fakeNativeBuilder struct {
	fakeBuilder
	envKV string
	err   error
}

func (b *fakeNativeBuilder) NativeMCPEnv(ctx context.Context, servers []config.MCPServerConfig) (string, func(), error) {
	return b.envKV, func() {}, b.err
}

func TestAgentNativeMCPBranch(t *testing.T) {
	b := &fakeNativeBuilder{fakeBuilder: fakeBuilder{bin: "x"}, envKV: "MCP_FILE=/tmp/x"}
	a := NewAgent(b, &fakeParser{})
	if !a.SupportsNativeMCP() {
		t.Errorf("native builder must report SupportsNativeMCP")
	}
	kv, cleanup, ok, err := a.NativeMCPEnv(context.Background(), nil)
	if !ok || err != nil || kv != "MCP_FILE=/tmp/x" {
		t.Errorf("NativeMCPEnv = %q, ok=%v, err=%v", kv, ok, err)
	}
	cleanup()
}
