package claude

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

// fakeClaudeBin writes a shell script acting as the claude CLI to a temp dir
// and returns its path. The script runs with the test's working environment.
func fakeClaudeBin(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude.sh")
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// readArgv loads a newline-separated argv file written by a fake claude script.
func readArgv(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading argv file %s: %v", path, err)
	}
	return strings.Split(strings.TrimRight(string(data), "\n"), "\n")
}

func hasFlagValue(args []string, flag, value string) bool {
	for i := range args {
		if args[i] == flag && i+1 < len(args) && args[i+1] == value {
			return true
		}
	}
	return false
}

func hasFlag(args []string, flag string) bool {
	for _, a := range args {
		if a == flag {
			return true
		}
	}
	return false
}

func TestNew_DefaultBin(t *testing.T) {
	if got := New("").bin; got != "claude" {
		t.Errorf("New(\"\").bin = %q, want %q", got, "claude")
	}
	if got := New("/opt/claude").bin; got != "/opt/claude" {
		t.Errorf("New(path).bin = %q, want %q", got, "/opt/claude")
	}
}

func TestNewWithOpts(t *testing.T) {
	a := NewWithOpts("", true, []string{"Read"}, []string{"/d"})
	if a.bin != "claude" {
		t.Errorf("bin = %q, want %q", a.bin, "claude")
	}
	if !a.skipPermissions {
		t.Error("skipPermissions = false, want true")
	}
	if len(a.allowedTools) != 1 || a.allowedTools[0] != "Read" {
		t.Errorf("allowedTools = %v, want [Read]", a.allowedTools)
	}
	if len(a.addDirs) != 1 || a.addDirs[0] != "/d" {
		t.Errorf("addDirs = %v, want [/d]", a.addDirs)
	}

	b := NewWithOpts("cb", false, nil, nil)
	if b.bin != "cb" || b.skipPermissions {
		t.Errorf("bin = %q skipPermissions = %v, want cb/false", b.bin, b.skipPermissions)
	}
}

func TestAgentBuilders(t *testing.T) {
	base := NewWithOpts("cb", false, []string{"Read"}, []string{"/base"})

	ph := func(ControlRequest, io.Writer) {}
	g := base.WithPermissionHandler(ph)
	if g == base {
		t.Fatal("WithPermissionHandler returned the same pointer")
	}
	if g.permissionHandler == nil {
		t.Error("permissionHandler not set")
	}
	if base.permissionHandler != nil {
		t.Error("WithPermissionHandler mutated the original agent")
	}

	g = base.WithLogContext(true)
	if !g.logContext || base.logContext {
		t.Error("WithLogContext: copy/original mismatch")
	}

	var dbg bytes.Buffer
	g = base.WithDebugLog(&dbg)
	if g.debugLog != &dbg || base.debugLog != nil {
		t.Error("WithDebugLog: copy/original mismatch")
	}

	toolFn := func(id, name string) {}
	g = base.WithOnToolUse(toolFn)
	if g.onToolUse == nil || base.onToolUse != nil {
		t.Error("WithOnToolUse: copy/original mismatch")
	}
	if g.OnToolUseCallback() == nil {
		t.Error("OnToolUseCallback returned nil after WithOnToolUse")
	}
	if New("").OnToolUseCallback() != nil {
		t.Error("OnToolUseCallback should be nil on a fresh agent")
	}

	g = base.WithOnToolUseReady(func(id, name string, input map[string]any) {})
	if g.onToolUseReady == nil || base.onToolUseReady != nil {
		t.Error("WithOnToolUseReady: copy/original mismatch")
	}

	g = base.WithOnToolResult(func(id, name, result string, isError bool) {})
	if g.onToolResult == nil || base.onToolResult != nil {
		t.Error("WithOnToolResult: copy/original mismatch")
	}

	g = base.WithOnResponseSegment(func(string) {})
	if g.onResponseSegment == nil || base.onResponseSegment != nil {
		t.Error("WithOnResponseSegment: copy/original mismatch")
	}

	g = base.WithOnThinking(func(string) {})
	if g.onThinking == nil || base.onThinking != nil {
		t.Error("WithOnThinking: copy/original mismatch")
	}

	g = base.WithSettings([]byte(`{"a":1}`))
	if string(g.settingsJSON) != `{"a":1}` || base.settingsJSON != nil {
		t.Error("WithSettings: copy/original mismatch")
	}

	if base.SkipPermissions() {
		t.Error("SkipPermissions = true, want false")
	}
	g = base.WithSkipPermissions(true)
	if !g.SkipPermissions() || base.SkipPermissions() {
		t.Error("WithSkipPermissions: copy/original mismatch")
	}

	g = base.WithOnPercept(func(content, consumerHint string) {}, "nonce1", "primary", "escalation")
	if g.onPercept == nil || base.onPercept != nil {
		t.Error("WithOnPercept: copy/original mismatch")
	}
	if g.perceptNonce != "nonce1" || len(g.agentNames) != 2 ||
		g.agentNames[0] != "primary" || g.agentNames[1] != "escalation" {
		t.Errorf("WithOnPercept: nonce/agentNames = %q %v", g.perceptNonce, g.agentNames)
	}

	g = base.WithOnNeed(func(string) {}, "need-nonce")
	if g.onNeed == nil || base.onNeed != nil || g.needNonce != "need-nonce" {
		t.Error("WithOnNeed: copy/original mismatch")
	}

	g = base.WithExtraAllowedTool("Read") // duplicate: must not grow the list
	if len(g.allowedTools) != 1 {
		t.Errorf("WithExtraAllowedTool dup: allowedTools = %v", g.allowedTools)
	}
	g = g.WithExtraAllowedTool("Bash")
	if len(g.allowedTools) != 2 || g.allowedTools[1] != "Bash" {
		t.Errorf("WithExtraAllowedTool: allowedTools = %v", g.allowedTools)
	}
	if len(base.allowedTools) != 1 {
		t.Errorf("base allowedTools mutated: %v", base.allowedTools)
	}

	servers := []config.MCPServerConfig{{Name: "s1", Transport: "stdio", Command: "mcp-x"}}
	g = base.WithMCPServers(servers)
	if len(g.mcpServers) != 1 || g.mcpServers[0].Name != "s1" || len(base.mcpServers) != 0 {
		t.Error("WithMCPServers: copy/original mismatch")
	}

	g = base.WithExtraEnv("A=1").WithExtraEnv("B=2")
	if len(g.extraEnv) != 2 || g.extraEnv[0] != "A=1" || g.extraEnv[1] != "B=2" {
		t.Errorf("WithExtraEnv accumulate: %v", g.extraEnv)
	}
	if len(base.extraEnv) != 0 {
		t.Errorf("base extraEnv mutated: %v", base.extraEnv)
	}

	g = base.WithExtraDir("/base") // duplicate
	if len(g.addDirs) != 1 {
		t.Errorf("WithExtraDir dup: addDirs = %v", g.addDirs)
	}
	g = g.WithExtraDir("/extra")
	if len(g.addDirs) != 2 || g.addDirs[1] != "/extra" {
		t.Errorf("WithExtraDir: addDirs = %v", g.addDirs)
	}

	oauthFn := func(serverName, url string) {}
	g = base.WithOAuthRequiredHandler(oauthFn)
	if g.onOAuthRequired == nil || base.onOAuthRequired != nil {
		t.Error("WithOAuthRequiredHandler: copy/original mismatch")
	}
}

func TestWithTurnContext(t *testing.T) {
	if got := WithTurnContext("", "hello"); got != "hello" {
		t.Errorf("empty turn context: got %q, want %q", got, "hello")
	}
	if got := WithTurnContext("   \n ", "hello"); got != "hello" {
		t.Errorf("whitespace turn context: got %q, want %q", got, "hello")
	}
	got := WithTurnContext("the brief", "hello")
	if !strings.HasPrefix(got, "<milk-context>\n") {
		t.Errorf("missing <milk-context> prefix: %q", got)
	}
	if !strings.Contains(got, "the brief") || !strings.HasSuffix(got, "hello") {
		t.Errorf("turn context block malformed: %q", got)
	}
	if !strings.Contains(got, "not typed by the user") {
		t.Errorf("missing not-typed-by-user marker: %q", got)
	}
}

func TestAppendContextFiles(t *testing.T) {
	args := []string{"--x"}
	got, cleanup := appendContextFiles(args, "static-ctx", "dynamic-ctx")
	if !hasFlag(got, "--append-system-prompt-file") {
		t.Fatalf("missing --append-system-prompt-file in %v", got)
	}
	var path string
	for i, a := range got {
		if a == "--append-system-prompt-file" && i+1 < len(got) {
			path = got[i+1]
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading context file: %v", err)
	}
	if string(data) != "static-ctx\ndynamic-ctx" {
		t.Errorf("context file = %q, want %q", data, "static-ctx\ndynamic-ctx")
	}
	cleanup()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("cleanup did not remove context file %s", path)
	}
}

func TestAppendContextFiles_Empty(t *testing.T) {
	args := []string{"--x"}
	got, cleanup := appendContextFiles(args, "", "")
	if hasFlag(got, "--append-system-prompt-file") {
		t.Errorf("empty contexts must not add a flag: %v", got)
	}
	if len(got) != len(args) {
		t.Errorf("args changed: %v", got)
	}
	cleanup() // must be safe to call
}

func TestAppendContextFiles_ExtraFiles(t *testing.T) {
	dir := t.TempDir()
	extra := filepath.Join(dir, "extra.txt")
	if err := os.WriteFile(extra, []byte("extra-ctx"), 0o644); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(dir, "empty.txt")
	if err := os.WriteFile(empty, nil, 0o644); err != nil {
		t.Fatal(err)
	}

	got, cleanup := appendContextFiles(nil, "static", "", "", extra, filepath.Join(dir, "missing.txt"), empty)
	defer cleanup()
	if !hasFlag(got, "--append-system-prompt-file") {
		t.Fatalf("missing --append-system-prompt-file in %v", got)
	}
	var path string
	for i, a := range got {
		if a == "--append-system-prompt-file" && i+1 < len(got) {
			path = got[i+1]
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "static\nextra-ctx" {
		t.Errorf("combined = %q, want %q", data, "static\nextra-ctx")
	}
	// extra files are owned by the caller: cleanup must not delete them.
	cleanup()
	if _, err := os.Stat(extra); err != nil {
		t.Errorf("cleanup removed caller-owned file: %v", err)
	}
}

func TestWriteTempContext(t *testing.T) {
	path, err := writeTempContext("some context body")
	if err != nil {
		t.Fatalf("writeTempContext: %v", err)
	}
	defer os.Remove(path) //nolint:errcheck
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "some context body" {
		t.Errorf("content = %q", data)
	}
}

func TestReadFileOrEmpty(t *testing.T) {
	if got := readFileOrEmpty(filepath.Join(t.TempDir(), "nope.txt")); len(got) != 0 {
		t.Errorf("missing file: got %q, want empty", got)
	}
	p := filepath.Join(t.TempDir(), "f.txt")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := readFileOrEmpty(p); string(got) != "abc" {
		t.Errorf("got %q, want %q", got, "abc")
	}
}

func TestFilterEnv(t *testing.T) {
	env := []string{"A=1", "B=2", "A=3", "PATH=/bin"}
	got := filterEnv(env, "A")
	want := []string{"B=2", "PATH=/bin"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	// No keys stripped: everything survives; prefix-only match must not strip "AX=1".
	got = filterEnv([]string{"AX=1"}, "A")
	if len(got) != 1 {
		t.Errorf("prefix must not match: got %v", got)
	}
}

func TestNewCmd_EnvStripping(t *testing.T) {
	t.Setenv("CLAUDE_CODE_SESSION_ID", "parent-session")
	t.Setenv("CLAUDE_CODE_ENTRYPOINT", "entry")
	t.Setenv("AWS_PROFILE", "prod")
	ctx := context.Background()

	cmd := newCmd(ctx, "claude", nil, nil)
	env := strings.Join(cmd.Env, "\n")
	if strings.Contains(env, "CLAUDE_CODE_SESSION_ID=") {
		t.Error("CLAUDE_CODE_SESSION_ID not stripped")
	}
	if strings.Contains(env, "CLAUDE_CODE_ENTRYPOINT=") {
		t.Error("CLAUDE_CODE_ENTRYPOINT not stripped")
	}
	if !strings.Contains(env, "AWS_PROFILE=") {
		t.Error("AWS_PROFILE unexpectedly stripped when extraEnv is empty")
	}

	cmd = newCmd(ctx, "claude", nil, []string{"FOO=bar"})
	env = strings.Join(cmd.Env, "\n")
	if strings.Contains(env, "AWS_PROFILE=") {
		t.Error("AWS_PROFILE not stripped when extraEnv is set")
	}
	if !strings.Contains(env, "FOO=bar") {
		t.Error("extraEnv not appended")
	}
}

func TestPing(t *testing.T) {
	okBin := fakeClaudeBin(t, `exit 0`)
	if err := New(okBin).Ping(); err != nil {
		t.Errorf("Ping on working binary: %v", err)
	}

	failBin := fakeClaudeBin(t, `exit 1`)
	err := New(failBin).Ping()
	if err == nil {
		t.Error("Ping on failing binary: want error, got nil")
	} else if !strings.Contains(err.Error(), "not available") {
		t.Errorf("Ping error = %v", err)
	}

	if err := New("/nonexistent/claude-binary").Ping(); err == nil {
		t.Error("Ping on missing binary: want error, got nil")
	}
}

func TestIsInvalidSession(t *testing.T) {
	if IsInvalidSession(nil) {
		t.Error("nil error must not be an invalid session")
	}
	if !IsInvalidSession(errors.New(`No conversation found with session ID "abc"`)) {
		t.Error("matching error should report invalid session")
	}
	if IsInvalidSession(errors.New("some other failure")) {
		t.Error("unrelated error must not report invalid session")
	}
}

func TestFilterKnownWarnings(t *testing.T) {
	in := "warning: no stdin data received\nreal problem happened"
	if got := filterKnownWarnings(in); got != "real problem happened" {
		t.Errorf("got %q, want %q", got, "real problem happened")
	}
	if got := filterKnownWarnings("no stdin data received"); got != "" {
		t.Errorf("warning-only stderr: got %q, want empty", got)
	}
	if got := filterKnownWarnings("  spaced error  "); got != "spaced error" {
		t.Errorf("got %q, want %q", got, "spaced error")
	}
}

func TestMergeUniq(t *testing.T) {
	got := mergeUniq([]string{"a", "b"}, []string{"b", "c", "a", "d"})
	want := []string{"a", "b", "c", "d"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d] = %q, want %q", i, got[i], want[i])
		}
	}
	if got2 := mergeUniq(nil, []string{"x"}); len(got2) != 1 || got2[0] != "x" {
		t.Errorf("mergeUniq(nil, ...) = %v", got2)
	}
}

func TestDiscardWriteCloser(t *testing.T) {
	var d discardWriteCloser
	n, err := d.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Errorf("Write = (%d, %v), want (5, nil)", n, err)
	}
	if err := d.Close(); err != nil {
		t.Errorf("Close = %v, want nil", err)
	}
}

// --- fake-subprocess run paths -------------------------------------------

const resultLine = `{"type":"result","subtype":"success","is_error":false,"session_id":"sess-42","result":"hello"}`

func TestRunFirst_FullArgvAndHappyPath(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	settingsGot := filepath.Join(dir, "settings-got.txt")
	ctxGot := filepath.Join(dir, "ctx-got.txt")
	mcpGot := filepath.Join(dir, "mcp-got.txt")
	envGot := filepath.Join(dir, "env-got.txt")
	sessEnvGot := filepath.Join(dir, "sessenv-got.txt")

	script := fakeClaudeBin(t, fmt.Sprintf(`
printf '%%s\n' "$@" > %q
prev=""
for a in "$@"; do
  if [ "$prev" = "--settings" ]; then cat "$a" > %q; fi
  if [ "$prev" = "--append-system-prompt-file" ]; then cat "$a" > %q; fi
  if [ "$prev" = "--mcp-config" ]; then cat "$a" > %q; fi
  prev="$a"
done
printf '%%s' "$MILK_TEST_VAR" > %q
printf '%%s' "$CLAUDE_CODE_SESSION_ID" > %q
printf '%%s\n' '%s'
`, argsFile, settingsGot, ctxGot, mcpGot, envGot, sessEnvGot, resultLine))

	t.Setenv("CLAUDE_CODE_SESSION_ID", "parent-session")

	var dbg bytes.Buffer
	a := NewWithOpts(script, false, []string{"Read"}, nil).
		WithExtraAllowedTool("Read"). // dedup
		WithExtraAllowedTool("Bash(git:*)").
		WithExtraDir("/srv/extra").
		WithSettings([]byte(`{"key":"val"}`)).
		WithMCPServers([]config.MCPServerConfig{
			{Name: "stdio1", Transport: "stdio", Command: "mcp-serve", Args: []string{"--port", "1"}},
		}).
		WithExtraEnv("MILK_TEST_VAR=hello").
		WithLogContext(true).
		WithDebugLog(&dbg)

	var out bytes.Buffer
	sid, res, err := a.RunFirst(context.Background(), "static-ctx", "dynamic-ctx", "the prompt", &out)
	if err != nil {
		t.Fatalf("RunFirst: %v", err)
	}
	if sid != "sess-42" {
		t.Errorf("session id = %q, want sess-42", sid)
	}
	if res.SessionID != "sess-42" {
		t.Errorf("res.SessionID = %q", res.SessionID)
	}

	argv := readArgv(t, argsFile)
	if !hasFlagValue(argv, "--permission-prompt-tool", "stdio") {
		t.Errorf("missing --permission-prompt-tool stdio in %v", argv)
	}
	if hasFlag(argv, "--dangerously-skip-permissions") {
		t.Errorf("--dangerously-skip-permissions must be absent in %v", argv)
	}
	if !hasFlagValue(argv, "--allowedTools", "Read,Bash(git:*)") {
		t.Errorf("missing --allowedTools in %v", argv)
	}
	if !hasFlagValue(argv, "--add-dir", "/srv/extra") {
		t.Errorf("missing --add-dir in %v", argv)
	}
	if !hasFlag(argv, "--session-id") || !hasFlag(argv, "--settings") ||
		!hasFlag(argv, "--mcp-config") || !hasFlag(argv, "--append-system-prompt-file") {
		t.Errorf("missing expected flags in %v", argv)
	}
	if argv[len(argv)-1] != "the prompt" {
		t.Errorf("prompt arg = %q", argv[len(argv)-1])
	}

	if data, err := os.ReadFile(settingsGot); err != nil || string(data) != `{"key":"val"}` {
		t.Errorf("settings payload = %q (err=%v)", data, err)
	}
	if data, err := os.ReadFile(ctxGot); err != nil || string(data) != "static-ctx\ndynamic-ctx" {
		t.Errorf("context file = %q (err=%v)", data, err)
	}
	if data, err := os.ReadFile(mcpGot); err != nil || !strings.Contains(string(data), "stdio1") ||
		!strings.Contains(string(data), "mcp-serve") {
		t.Errorf("mcp config = %q (err=%v)", data, err)
	}
	if data, err := os.ReadFile(envGot); err != nil || string(data) != "hello" {
		t.Errorf("MILK_TEST_VAR = %q (err=%v), want hello", data, err)
	}
	if data, err := os.ReadFile(sessEnvGot); err != nil || string(data) != "" {
		t.Errorf("CLAUDE_CODE_SESSION_ID leaked to subprocess: %q (err=%v)", data, err)
	}

	if !strings.Contains(dbg.String(), `"type":"result"`) {
		t.Errorf("debug log did not capture raw NDJSON: %q", dbg.String())
	}

	// Temp files created for --settings / --mcp-config are cleaned up after the run.
	for _, flag := range []string{"--settings", "--mcp-config", "--append-system-prompt-file"} {
		for i := range argv {
			if argv[i] == flag && i+1 < len(argv) {
				if _, err := os.Stat(argv[i+1]); !os.IsNotExist(err) {
					t.Errorf("%s file %s not cleaned up (err=%v)", flag, argv[i+1], err)
				}
			}
		}
	}
}

func TestRunFirst_SkipPermissions(t *testing.T) {
	script := fakeClaudeBin(t, "printf '%s\\n' '"+resultLine+"'")
	a := New(script).WithSkipPermissions(true)
	sid, _, err := a.RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err != nil {
		t.Fatalf("RunFirst(skipPermissions): %v", err)
	}
	if sid != "sess-42" {
		t.Errorf("session id = %q, want sess-42", sid)
	}
}

func TestRunFirst_EmptyContextNoFlag(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	script := fakeClaudeBin(t, fmt.Sprintf(`
printf '%%s\n' "$@" > %q
printf '%%s\n' '%s'`, argsFile, resultLine))
	_, _, err := New(script).RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err != nil {
		t.Fatalf("RunFirst: %v", err)
	}
	argv := readArgv(t, argsFile)
	if hasFlag(argv, "--append-system-prompt-file") {
		t.Errorf("empty contexts must not add --append-system-prompt-file: %v", argv)
	}
}

func TestRunResume(t *testing.T) {
	dir := t.TempDir()
	argsFile := filepath.Join(dir, "args.txt")
	ctxGot := filepath.Join(dir, "ctx-got.txt")
	script := fakeClaudeBin(t, fmt.Sprintf(`
printf '%%s\n' "$@" > %q
prev=""
for a in "$@"; do
  if [ "$prev" = "--append-system-prompt-file" ]; then cat "$a" > %q; fi
  prev="$a"
done
printf '%%s\n' '%s'`, argsFile, ctxGot, resultLine))

	a := New(script).WithLogContext(true)
	res, err := a.RunResume(context.Background(), "sess-xyz", "system-ctx", "turn brief", "the prompt", io.Discard)
	if err != nil {
		t.Fatalf("RunResume: %v", err)
	}
	if res.SessionID != "sess-42" {
		t.Errorf("res.SessionID = %q", res.SessionID)
	}
	argv := readArgv(t, argsFile)
	if !hasFlagValue(argv, "--resume", "sess-xyz") {
		t.Errorf("missing --resume sess-xyz in %v", argv)
	}
	// The prompt arg is a multi-line <milk-context> block, so check the raw file.
	raw, err := os.ReadFile(argsFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "<milk-context>") ||
		!strings.Contains(string(raw), "turn brief") ||
		!strings.Contains(string(raw), "the prompt") {
		t.Errorf("argv missing <milk-context> block: %s", raw)
	}
	if data, err := os.ReadFile(ctxGot); err != nil || string(data) != "system-ctx" {
		t.Errorf("resume system context = %q (err=%v)", data, err)
	}
}

func TestRunFirst_StderrErrorSurfaced(t *testing.T) {
	script := fakeClaudeBin(t, `echo "kaboom failure" >&2; exit 1`)
	_, _, err := New(script).RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !strings.Contains(err.Error(), "kaboom failure") {
		t.Errorf("error = %v, want stderr content", err)
	}
}

func TestRunFirst_BenignWarningNotAnError(t *testing.T) {
	// exit 1 with only the known benign warning on stderr and no output:
	// the warning must be filtered and the crash surfaced separately.
	script := fakeClaudeBin(t, `echo "warning: no stdin data received" >&2; exit 1`)
	_, _, err := New(script).RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !strings.Contains(err.Error(), "exited unexpectedly") {
		t.Errorf("error = %v, want unexpected-exit error (warning should be filtered)", err)
	}
	if strings.Contains(err.Error(), "no stdin data received") {
		t.Errorf("benign warning leaked into error: %v", err)
	}
}

func TestRunFirst_UnexpectedExitNoOutput(t *testing.T) {
	script := fakeClaudeBin(t, `exit 1`)
	_, _, err := New(script).RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !strings.Contains(err.Error(), "exited unexpectedly (no output)") {
		t.Errorf("error = %v", err)
	}
}

func TestRunFirst_ErrorResultExitZero(t *testing.T) {
	line := `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1"}`
	script := fakeClaudeBin(t, "printf '%s\\n' '"+line+"'")
	_, _, err := New(script).RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err == nil {
		t.Fatal("want error for is_error result, got nil")
	}
	if !strings.Contains(err.Error(), "error response") {
		t.Errorf("error = %v", err)
	}
}

func TestRunFirst_ErrorResultExitOne(t *testing.T) {
	line := `{"type":"result","subtype":"error_during_execution","is_error":true,"session_id":"s1"}`
	script := fakeClaudeBin(t, "printf '%s\\n' '"+line+"'; exit 1")
	_, _, err := New(script).RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err == nil {
		t.Fatal("want error for is_error result, got nil")
	}
	if !strings.Contains(err.Error(), "error response") {
		t.Errorf("error = %v", err)
	}
}

func TestRunFirst_CancelledContext(t *testing.T) {
	script := fakeClaudeBin(t, "printf '%s\\n' '"+resultLine+"'")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, _, err := New(script).RunFirst(ctx, "", "", "hi", io.Discard)
	if err == nil {
		t.Fatal("want error for cancelled context, got nil")
	}
	if !strings.Contains(err.Error(), "starting claude") {
		t.Errorf("error = %v, want starting-claude failure", err)
	}
}

func TestRunFirst_OAuthChallengeCallback(t *testing.T) {
	script := fakeClaudeBin(t, `echo "OAuth required: visit https://auth.example.com/authorize now" >&2; exit 1`)
	var gotURL string
	called := false
	a := New(script).WithOAuthRequiredHandler(func(serverName, url string) {
		called = true
		gotURL = url
	})
	_, _, err := a.RunFirst(context.Background(), "", "", "hi", io.Discard)
	if err == nil {
		t.Fatal("want error, got nil")
	}
	if !called {
		t.Fatal("onOAuthRequired callback not invoked")
	}
	if gotURL != "https://auth.example.com/authorize" {
		t.Errorf("oauth url = %q", gotURL)
	}
}

func TestRunFirst_OAuthCallbackNotCalledWithoutChallenge(t *testing.T) {
	script := fakeClaudeBin(t, `echo "plain failure" >&2; exit 1`)
	called := false
	a := New(script).WithOAuthRequiredHandler(func(serverName, url string) { called = true })
	if _, _, err := a.RunFirst(context.Background(), "", "", "hi", io.Discard); err == nil {
		t.Fatal("want error, got nil")
	}
	if called {
		t.Error("onOAuthRequired invoked for non-oauth stderr")
	}
}

// --- permission helpers (stream.go) ---------------------------------------

func TestGenerateNonce(t *testing.T) {
	const chars = "abcdefghijklmnopqrstuvwxyz0123456789"
	for i := 0; i < 10; i++ {
		n := GenerateNonce()
		if len(n) != 6 {
			t.Fatalf("nonce %q: want length 6", n)
		}
		for _, c := range n {
			if !strings.ContainsRune(chars, c) {
				t.Fatalf("nonce %q contains invalid char %q", n, c)
			}
		}
	}
}

func TestAllowDenyControlResponses(t *testing.T) {
	var buf bytes.Buffer
	Allow("req-1", &buf)
	if !strings.Contains(buf.String(), `"request_id":"req-1"`) ||
		!strings.Contains(buf.String(), `"behavior":"allow"`) {
		t.Errorf("Allow output = %q", buf.String())
	}

	buf.Reset()
	Deny("req-2", &buf)
	if !strings.Contains(buf.String(), `"request_id":"req-2"`) ||
		!strings.Contains(buf.String(), `"behavior":"deny"`) {
		t.Errorf("Deny output = %q", buf.String())
	}
}

func TestDenyAllHandler(t *testing.T) {
	var buf bytes.Buffer
	denyAllHandler(ControlRequest{RequestID: "req-3"}, &buf)
	if !strings.Contains(buf.String(), `"request_id":"req-3"`) ||
		!strings.Contains(buf.String(), `"behavior":"deny"`) {
		t.Errorf("denyAllHandler output = %q", buf.String())
	}
}
