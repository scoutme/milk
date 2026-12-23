package eval

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/testutil"
	"github.com/scoutme/milk/internal/tmux"
)

// ---------------------------------------------------------------------------
// claudeAdapter: isolateRW / setupProjectSettings (were 0%)
// ---------------------------------------------------------------------------

func TestClaudeIsolateRWAndSetupProjectSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	a := &claudeAdapter{}

	// isolateRW returns the two writable surfaces Claude Code needs outside
	// the workdir: ~/.claude (created) and ~/.claude.json (created empty).
	rw := a.isolateRW()
	if len(rw) != 2 {
		t.Fatalf("isolateRW = %v, want 2 entries", rw)
	}
	if fi, err := os.Stat(filepath.Join(home, ".claude")); err != nil || !fi.IsDir() {
		t.Errorf("~/.claude not created: %v", err)
	}
	if fi, err := os.Stat(filepath.Join(home, ".claude.json")); err != nil || fi.IsDir() {
		t.Errorf("~/.claude.json not created: %v", err)
	}

	// Unresolvable home → nil (bubblewrap gets no extra RW binds).
	t.Setenv("HOME", "")
	if got := (&claudeAdapter{}).isolateRW(); got != nil {
		t.Errorf("HOME unset: isolateRW = %v, want nil", got)
	}

	// setupProjectSettings success: settings.json lands in the encoded
	// project dir and pins the workdir in its permissions.
	t.Setenv("HOME", home)
	workdir := t.TempDir()
	if err := a.setupProjectSettings(workdir); err != nil {
		t.Fatalf("setupProjectSettings: %v", err)
	}
	settingsPath := filepath.Join(home, ".claude", "projects", strings.ReplaceAll(workdir, "/", "-"), "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatalf("settings.json: %v", err)
	}
	if !strings.Contains(string(data), workdir) {
		t.Errorf("settings.json missing workdir: %s", data)
	}

	// Error path: HOME points at a regular file, so MkdirAll must fail.
	f := filepath.Join(t.TempDir(), "notadir")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", f)
	if err := a.setupProjectSettings(workdir); err == nil {
		t.Error("HOME is a file: want setupProjectSettings error")
	}
}

// ---------------------------------------------------------------------------
// claudeActivityStatePath default closure + readClaudeLastActivity /
// recordClaudeActivity error paths (were partially 0%)
// ---------------------------------------------------------------------------

func TestClaudeActivityStateErrorPaths(t *testing.T) {
	orig := claudeActivityStatePath
	defer func() { claudeActivityStatePath = orig }()

	// The default closure (usually swapped out by withTempActivityState):
	// resolves the state file under the state root.
	t.Setenv("HOME", t.TempDir())
	p, err := orig()
	if err != nil || p == "" {
		t.Fatalf("default claudeActivityStatePath = %q, %v", p, err)
	}

	// State path lookup fails → read reports "never ran", record is a no-op.
	claudeActivityStatePath = func() (string, error) { return "", errors.New("state root unavailable") }
	if got := readClaudeLastActivity(); !got.IsZero() {
		t.Errorf("path error: readClaudeLastActivity = %v, want zero", got)
	}
	recordClaudeActivity() // must not panic; best-effort no-op

	// Unparseable timestamp → zero time.
	bad := filepath.Join(t.TempDir(), "activity")
	if err := os.WriteFile(bad, []byte("not-a-time\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeActivityStatePath = func() (string, error) { return bad, nil }
	if got := readClaudeLastActivity(); !got.IsZero() {
		t.Errorf("garbage timestamp: readClaudeLastActivity = %v, want zero", got)
	}

	// MkdirAll failure (parent is a regular file) → record gives up quietly.
	f := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeActivityStatePath = func() (string, error) { return filepath.Join(f, "sub", "activity"), nil }
	recordClaudeActivity()
	if _, err := os.Stat(filepath.Join(f, "sub")); err == nil {
		t.Error("recordClaudeActivity created a dir under a regular file")
	}
}

// ---------------------------------------------------------------------------
// Start error paths (the happy path needs a live claude CLI; these do not)
// ---------------------------------------------------------------------------

func TestClaudeStartErrorPaths(t *testing.T) {
	statePath := withTempActivityState(t)
	// Keep HOME inside a temp dir: Start writes project settings early.
	t.Setenv("HOME", t.TempDir())

	// 1. SetArgs failure is reported before anything launches.
	a := &claudeAdapter{cacheCooldownErr: errors.New("bad --cache-cooldown")}
	if err := a.Start(context.Background(), t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "bad --cache-cooldown") {
		t.Errorf("cooldown err = %v, want bad --cache-cooldown", err)
	}

	// 2. Cache-cooldown wait interrupted by a canceled context. A fresh
	// activity timestamp keeps the wait positive so Start returns here,
	// long before any tmux session would be created.
	writeActivityTimestamp(t, statePath, time.Now())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	a2 := &claudeAdapter{cacheCooldown: time.Hour}
	if err := a2.Start(ctx, t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "waiting for cache cooldown") {
		t.Errorf("canceled cooldown = %v, want waiting-for-cooldown error", err)
	}

	// 3. Project settings setup fails (HOME is a regular file) — reached
	// after the git init preamble.
	f := filepath.Join(t.TempDir(), "homefile")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", f)
	a3 := &claudeAdapter{}
	if err := a3.Start(context.Background(), t.TempDir()); err == nil ||
		!strings.Contains(err.Error(), "setting up project settings") {
		t.Errorf("settings failure = %v, want setting-up-project-settings error", err)
	}
}

// Stop is a one-liner; just make sure it runs (kill-session of a missing
// session errors, which the harness ignores for an adapter that never started).
func TestClaudeStop(t *testing.T) {
	_ = (&claudeAdapter{sessionName: "claude-cov-no-such-session"}).Stop()
}

// ---------------------------------------------------------------------------
// RunPrompt: stat-transcript error path
// ---------------------------------------------------------------------------

func TestClaudeRunPromptStatError(t *testing.T) {
	withTempActivityState(t)
	// A transcript path whose parent is a regular file → non-ENOENT stat error.
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &claudeAdapter{transcriptPath: filepath.Join(f, "child"), workdir: t.TempDir()}
	if _, err := a.RunPrompt(context.Background(), "hi"); err == nil ||
		!strings.Contains(err.Error(), "stat transcript") {
		t.Errorf("err = %v, want stat-transcript error", err)
	}
}

// ---------------------------------------------------------------------------
// tmux-driven paths: RunPrompt happy path, sendPromptUntilAccepted,
// confirmTrustDialogIfShown (LookPath + Skip guarded)
// ---------------------------------------------------------------------------

func newCovSession(t *testing.T, suffix string) string {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	// An rc-less HOME makes interactive zsh run its newuser-install menu,
	// which sits in the foreground and swallows every keystroke typed into
	// the pane — the typed command never runs and the poll times out. Fresh
	// HOMEs (CI runners, HOME-isolated runs) have no .zshrc; seed one.
	if err := testutil.EnsureShellRC(os.Getenv("HOME")); err != nil {
		t.Fatalf("seed shell rc: %v", err)
	}
	sess := fmt.Sprintf("claude-cov-%d-%s", os.Getpid(), suffix)
	_ = tmux.KillSession(sess) // stale session from a crashed run
	if err := tmux.NewSession(sess, 100, 30); err != nil {
		t.Skipf("tmux new-session: %v", err)
	}
	t.Cleanup(func() { _ = tmux.KillSession(sess) })
	return sess
}

func shortenEnterDelay(t *testing.T) {
	t.Helper()
	orig := enterDelay
	enterDelay = time.Millisecond
	t.Cleanup(func() { enterDelay = orig })
}

// TestClaudeRunPromptThroughTmux drives RunPrompt end-to-end against a real
// tmux session with a pre-seeded transcript: the prompt is accepted as soon
// as the marker lands past prevSize, and the turn is already complete in the
// transcript, so no claude CLI is ever launched.
func TestClaudeRunPromptThroughTmux(t *testing.T) {
	sess := newCovSession(t, "runprompt")
	shortenEnterDelay(t)
	withTempActivityState(t)

	// The transcript starts out empty (prevSize = 0): the prompt typed into
	// the session is a shell command that appends both records of the "turn"
	// — a user record whose content is the prompt path itself (so the
	// marker matches) and the end_turn assistant record.
	dir := t.TempDir()
	tr := filepath.Join(dir, "t.jsonl")
	script := filepath.Join(dir, "turn.sh")
	assistant := `{"type":"assistant","message":{"id":"m1","model":"claude-test","stop_reason":"end_turn","content":[{"type":"text","text":"pong"}],"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":2,"cache_read_input_tokens":3}}}`
	user := `{"type":"user","message":{"role":"user","content":"` + script + `"}}`
	body := "#!/bin/sh\ncat >> '" + tr + "' <<'MILKJSON'\n" + user + "\n" + assistant + "\nMILKJSON\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	a := &claudeAdapter{transcriptPath: tr, workdir: t.TempDir(), sessionName: sess}
	res, err := a.RunPrompt(context.Background(), script)
	if err != nil {
		t.Fatalf("RunPrompt: %v", err)
	}
	if res.Response != "pong" {
		t.Errorf("Response = %q, want pong", res.Response)
	}
	if res.Tokens.InputTokens != 10 || res.Tokens.OutputTokens != 5 {
		t.Errorf("Tokens = %+v, want 10/5", res.Tokens)
	}
	if res.Model != "claude-test" {
		t.Errorf("Model = %q, want claude-test", res.Model)
	}
	if res.CostUSD != 0 {
		t.Errorf("CostUSD = %v, want 0 (no result line)", res.CostUSD)
	}
}

// sendPromptUntilAccepted with an already-canceled context: the first Enter
// goes out, the settle poll fails immediately, and ctx.Err is returned.
func TestClaudeSendPromptUntilAcceptedCanceled(t *testing.T) {
	sess := newCovSession(t, "sendprompt")
	shortenEnterDelay(t)

	tr := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(tr, []byte(`{"type":"system","subtype":"startup"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &claudeAdapter{transcriptPath: tr, sessionName: sess}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := a.sendPromptUntilAccepted(ctx, "neverrecorded", 0); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
}

// waitForTurn error paths: missing transcript, and a transcript that never
// reaches end_turn — both against an already-canceled context.
func TestClaudeWaitForTurnCanceled(t *testing.T) {
	missing := &claudeAdapter{transcriptPath: filepath.Join(t.TempDir(), "missing.jsonl")}
	ctx1, cancel1 := context.WithCancel(context.Background())
	cancel1()
	if _, err := waitForTurnCtx(missing, ctx1, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("missing file: err = %v, want context.Canceled", err)
	}

	tr := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(tr, []byte(`{"type":"system","subtype":"startup"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	incomplete := &claudeAdapter{transcriptPath: tr}
	ctx2, cancel2 := context.WithCancel(context.Background())
	cancel2()
	if _, err := waitForTurnCtx(incomplete, ctx2, 0); !errors.Is(err, context.Canceled) {
		t.Errorf("incomplete turn: err = %v, want context.Canceled", err)
	}
}

// waitForTurnCtx is a tiny shim so the test reads naturally.
func waitForTurnCtx(a *claudeAdapter, ctx context.Context, prev int64) ([]claudeJSONLLine, error) {
	return a.waitForTurn(ctx, prev)
}

// pollPromptRecorded: no marker + canceled context → false immediately.
func TestClaudePollPromptRecordedCanceled(t *testing.T) {
	tr := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(tr, []byte(`{"type":"system","subtype":"startup"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a := &claudeAdapter{transcriptPath: tr}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if a.pollPromptRecorded(ctx, 0, "absent-marker", time.Hour) {
		t.Error("canceled poll reported the prompt as recorded")
	}
	// Missing transcript file → promptRecorded (open failure) → false.
	a2 := &claudeAdapter{transcriptPath: filepath.Join(t.TempDir(), "missing.jsonl")}
	if a2.pollPromptRecorded(ctx, 0, "marker", time.Hour) {
		t.Error("missing transcript reported the prompt as recorded")
	}
}

// ---------------------------------------------------------------------------
// readNewLines / promptRecorded / fileSize edge paths
// ---------------------------------------------------------------------------

func TestClaudeReadNewLinesEdgePaths(t *testing.T) {
	a := writeTranscript(t, `{"type":"system","subtype":"startup"}`)
	// Negative offset → seek error.
	if _, _, err := a.readNewLines(-1); err == nil {
		t.Error("negative offset: want seek error")
	}
	// Oversized line → scanner error (buffer cap is 1MiB).
	big := filepath.Join(t.TempDir(), "big.jsonl")
	if err := os.WriteFile(big, []byte(strings.Repeat("a", 1_100_000)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	b := &claudeAdapter{transcriptPath: big}
	if _, _, err := b.readNewLines(0); err == nil {
		t.Error("1.1MiB line: want scanner error")
	}
	// Malformed line is skipped; the turn still completes.
	c := writeTranscript(t,
		`not json at all`,
		`{"type":"assistant","message":{"id":"m1","stop_reason":"end_turn","content":[{"type":"text","text":"ok"}]}}`,
	)
	lines, done, err := c.readNewLines(0)
	if err != nil || !done || len(lines) != 1 {
		t.Errorf("malformed skip: done=%v err=%v lines=%d, want done with 1 line", done, err, len(lines))
	}
}

func TestClaudePromptRecordedEdgePaths(t *testing.T) {
	a := writeTranscript(t, `{"type":"system","subtype":"startup"}`)
	// Negative offset → seek error → false.
	if a.promptRecorded(-1, "marker") {
		t.Error("negative offset: want false")
	}
	// Block-shaped user content: marker inside a text block counts.
	f, err := os.OpenFile(a.transcriptPath, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"block marker here"}]}}` + "\n")
	f.Close()
	if !a.promptRecorded(0, "block marker") {
		t.Error("text block containing marker: want recorded")
	}
	// String-shaped user content that does NOT contain the marker → false.
	if a.promptRecorded(0, "different-marker-entirely") {
		t.Error("no marker present: want not recorded")
	}
}

func TestClaudeFileSizeStatError(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Parent is a regular file → ENOTDIR (not a not-exist error).
	if _, err := fileSize(filepath.Join(f, "child")); err == nil {
		t.Error("path through regular file: want stat error")
	}
}

// ---------------------------------------------------------------------------
// confirmTrustDialogIfShown against a live pane
// ---------------------------------------------------------------------------

// No dialog ever appears: the watch window expires and reports success.
func TestClaudeConfirmTrustNoDialog(t *testing.T) {
	sess := newCovSession(t, "trust-none")
	a := &claudeAdapter{sessionName: sess}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := a.confirmTrustDialogIfShown(ctx); err != nil {
		t.Errorf("no dialog: %v", err)
	}
}

// Dialog text without a selectable Yes option → three Down presses, then an
// explicit failure (never a silent Enter on the default "No, exit").
func TestClaudeConfirmTrustCannotSelect(t *testing.T) {
	sess := newCovSession(t, "trust-bad")
	if err := tmux.SendKeys(sess, "echo trust this folder"); err != nil {
		t.Fatal(err)
	}
	if err := tmux.SendEnter(sess); err != nil {
		t.Fatal(err)
	}
	a := &claudeAdapter{sessionName: sess}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := a.confirmTrustDialogIfShown(ctx)
	if err == nil || !strings.Contains(err.Error(), "could not select") {
		t.Errorf("err = %v, want could-not-select error", err)
	}
}

// Dialog with "Yes, I trust this folder" selected: confirmed with Enter, and
// the helper waits until the dialog clears off the pane.
func TestClaudeConfirmTrustAccepts(t *testing.T) {
	sess := newCovSession(t, "trust-yes")
	// Print the dialog with the selection marker already on Yes, then clear
	// the pane shortly after, simulating Claude Code dismissing it.
	cmd := `sh -c 'printf "❯ Yes, I trust this folder\n"; sleep 2; clear'`
	if err := tmux.SendKeys(sess, cmd); err != nil {
		t.Fatal(err)
	}
	if err := tmux.SendEnter(sess); err != nil {
		t.Fatal(err)
	}
	a := &claudeAdapter{sessionName: sess}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := a.confirmTrustDialogIfShown(ctx); err != nil {
		t.Errorf("trust dialog: %v", err)
	}
}
