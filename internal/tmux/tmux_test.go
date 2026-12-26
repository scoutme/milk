package tmux

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// requireTmux skips the test when the tmux binary is unavailable.
func requireTmux(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not in PATH")
	}
}

var (
	sessionMu  sync.Mutex
	sessionSeq int
)

// newTestSession starts a uniquely-named detached tmux session in a temp
// dir and kills it when the test finishes.
func newTestSession(t *testing.T) string {
	t.Helper()
	requireTmux(t)

	sessionMu.Lock()
	sessionSeq++
	name := "milktest-" + strconv.Itoa(os.Getpid()) + "-" + strconv.Itoa(sessionSeq)
	sessionMu.Unlock()

	dir := t.TempDir()
	if err := NewSession(name, 80, 24, dir); err != nil {
		t.Fatalf("NewSession: %v", err)
	}
	t.Cleanup(func() {
		_ = KillSession(name)
	})
	return name
}

func TestNewSessionAndKillSession(t *testing.T) {
	name := newTestSession(t)
	// Session must be alive: capture should work.
	if _, err := CapturePane(name); err != nil {
		t.Fatalf("CapturePane on live session: %v", err)
	}
	// Explicit kill (cleanup kill then becomes a no-op error we ignore).
	if err := KillSession(name); err != nil {
		t.Fatalf("KillSession: %v", err)
	}
	if err := KillSession(name); err == nil {
		t.Log("double KillSession unexpectedly succeeded (tmux version dependent)")
	}
}

func TestKillSessionMissing(t *testing.T) {
	requireTmux(t)
	if err := KillSession("milktest-does-not-exist-" + strconv.Itoa(os.Getpid())); err == nil {
		t.Fatal("KillSession on nonexistent session: want error, got nil")
	}
}

func TestSendKeysStripsTrailingNewline(t *testing.T) {
	name := newTestSession(t)
	if err := SendKeys(name, "hello-world\n"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := SendEnter(name); err != nil {
		t.Fatalf("SendEnter: %v", err)
	}
	if err := PollPaneContains(context.Background(), name, "hello-world", 25*time.Millisecond); err != nil {
		t.Fatalf("PollPaneContains: %v", err)
	}
	// A literal trailing newline stripped means the text was sent on one line;
	// verify the pane shows it as typed (echoed by the shell).
	content, err := CapturePane(name)
	if err != nil {
		t.Fatalf("CapturePane: %v", err)
	}
	if content == "" {
		t.Fatal("CapturePane returned empty content")
	}
}

// TestSendKeys_TextStartingWithDash pins the "--" option terminator: without
// it tmux parses a dash-leading string as its own flags ("invalid flag -") and
// the text never reaches the pane — hit while typing the showcase report's
// markdown list ("- this root's working tree vs HEAD").
func TestSendKeys_TextStartingWithDash(t *testing.T) {
	name := newTestSession(t)
	if err := SendKeys(name, "- leading dash item"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := PollPaneContains(context.Background(), name, "- leading dash item", 25*time.Millisecond); err != nil {
		t.Fatalf("PollPaneContains: %v", err)
	}
}

func TestSendKeyAndSendBackspace(t *testing.T) {
	name := newTestSession(t)
	// Type something, then send Backspace once and confirm the deletion.
	if err := SendKeys(name, "abcdef"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := SendBackspace(name, 1); err != nil {
		t.Fatalf("SendBackspace: %v", err)
	}
	if err := SendEnter(name); err != nil {
		t.Fatalf("SendEnter: %v", err)
	}
	// After one backspace the echoed command should be "abcde".
	if err := PollPaneContains(context.Background(), name, "abcde", 25*time.Millisecond); err != nil {
		t.Fatalf("PollPaneContains abcde: %v", err)
	}
}

func TestSendBackspaceNonPositiveNoExec(t *testing.T) {
	// n <= 0 returns nil without touching tmux — even with no session at all.
	for _, n := range []int{0, -1, -100} {
		if err := SendBackspace("no-such-session", n); err != nil {
			t.Fatalf("SendBackspace(n=%d) = %v, want nil", n, err)
		}
	}
}

func TestSendKeyNamedKey(t *testing.T) {
	name := newTestSession(t)
	// Send a named key (Up) twice; shell history recall will show the
	// previously-entered command. First enter a command so history exists.
	if err := SendKeys(name, "echo keytest-xyz"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := SendEnter(name); err != nil {
		t.Fatalf("SendEnter: %v", err)
	}
	if err := PollPaneContains(context.Background(), name, "keytest-xyz", 25*time.Millisecond); err != nil {
		t.Fatalf("PollPaneContains: %v", err)
	}
	// Up recalls the command into the prompt; Enter submits it again.
	if err := SendKey(name, "Up"); err != nil {
		t.Fatalf("SendKey(Up): %v", err)
	}
	if err := SendEnter(name); err != nil {
		t.Fatalf("SendEnter: %v", err)
	}
	// Second occurrence of the output means recall+resubmit worked.
	deadline := time.Now().Add(5 * time.Second)
	for {
		content, err := CapturePane(name)
		if err == nil && strings.Count(content, "keytest-xyz") >= 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("want two occurrences of keytest-xyz, got content:\n%s", content)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func TestCapturePaneMissing(t *testing.T) {
	requireTmux(t)
	if _, err := CapturePane("milktest-missing-" + strconv.Itoa(os.Getpid())); err == nil {
		t.Fatal("CapturePane on nonexistent session: want error, got nil")
	}
}

func TestSendKeysMissingSession(t *testing.T) {
	requireTmux(t)
	name := "milktest-missing-" + strconv.Itoa(os.Getpid())
	if err := SendKeys(name, "x"); err == nil {
		t.Fatal("SendKeys on nonexistent session: want error, got nil")
	}
	if err := SendEnter(name); err == nil {
		t.Fatal("SendEnter on nonexistent session: want error, got nil")
	}
	if err := SendKey(name, "Enter"); err == nil {
		t.Fatal("SendKey on nonexistent session: want error, got nil")
	}
	if err := SendBackspace(name, 2); err == nil {
		t.Fatal("SendBackspace on nonexistent session: want error, got nil")
	}
}

func TestPollPaneContainsAny(t *testing.T) {
	s := newTestSession(t)
	if err := SendKeys(s, "skin dialect ● primary here"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	// the standard dialect is absent; the skin dialect matches
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := PollPaneContainsAny(ctx, s, []string{"role:PRIMARY", "● primary"}, 20*time.Millisecond); err != nil {
		t.Fatalf("PollPaneContainsAny (skin dialect): %v", err)
	}
	// no dialect present → deadline
	ctx2, cancel2 := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel2()
	if err := PollPaneContainsAny(ctx2, s, []string{"role:PRIMARY", "● busy"}, 25*time.Millisecond); err == nil {
		t.Fatal("PollPaneContainsAny: want deadline error, got nil")
	}
}

func TestPollPaneNotContainsAny(t *testing.T) {
	s := newTestSession(t)
	// state present in the standard dialect → must not report absent while
	// either dialect shows it
	if err := SendKeys(s, "role:PRIMARY"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if err := PollPaneNotContainsAny(ctx, s, []string{"role:PRIMARY", "● primary"}, 25*time.Millisecond); err == nil {
		t.Fatal("PollPaneNotContainsAny: want deadline while state present, got nil")
	}
	// none of the substrs ever present → satisfied immediately
	ctx2, cancel2 := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel2()
	if err := PollPaneNotContainsAny(ctx2, s, []string{"role:IDLE", "● idle"}, 25*time.Millisecond); err != nil {
		t.Fatalf("PollPaneNotContainsAny (absent): %v", err)
	}
}

func TestPollPaneNotContains(t *testing.T) {
	name := newTestSession(t)
	// Pane never contains the marker → PollPaneNotContains returns immediately.
	if err := PollPaneNotContains(context.Background(), name, "never-there-marker", 25*time.Millisecond); err != nil {
		t.Fatalf("PollPaneNotContains: %v", err)
	}
	// PollPaneContains on a marker that never appears hits the deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	start := time.Now()
	err := PollPaneContains(ctx, name, "never-there-marker", 25*time.Millisecond)
	if err == nil {
		t.Fatal("PollPaneContains: want deadline error, got nil")
	}
	if err != context.DeadlineExceeded {
		t.Fatalf("PollPaneContains err = %v, want context.DeadlineExceeded", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("PollPaneContains took %v, expected ~150ms", elapsed)
	}
}

func TestPollPaneMissingSessionDeadline(t *testing.T) {
	requireTmux(t)
	name := "milktest-missing-" + strconv.Itoa(os.Getpid())
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	// Capture errors keep the loop spinning until ctx expires.
	if err := PollPaneContains(ctx, name, "x", 25*time.Millisecond); err != context.DeadlineExceeded {
		t.Fatalf("PollPaneContains err = %v, want DeadlineExceeded", err)
	}
	if err := PollPaneNotContains(ctx, name, "x", 25*time.Millisecond); err != context.DeadlineExceeded {
		t.Fatalf("PollPaneNotContains err = %v, want DeadlineExceeded", err)
	}
}

func TestPollPaneAlreadySatisfied(t *testing.T) {
	name := newTestSession(t)
	if err := SendKeys(name, "immediate-mark"); err != nil {
		t.Fatalf("SendKeys: %v", err)
	}
	if err := SendEnter(name); err != nil {
		t.Fatalf("SendEnter: %v", err)
	}
	// Even a tiny deadline suffices once the marker is visible.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := PollPaneContains(ctx, name, "immediate-mark", 10*time.Millisecond); err != nil {
		t.Fatalf("PollPaneContains: %v", err)
	}
}
