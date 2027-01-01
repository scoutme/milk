package main

// The git plumbing must survive UNC working directories (\\wsl.localhost\...,
// \\server\share): git rejects them as "dubious ownership" because a network
// share cannot carry trustworthy Unix ownership metadata. gitExec's retry —
// a per-invocation safe.directory exception, exactly what git itself suggests
// — is what keeps the git panel, changeset panel and file index alive there.

import (
	"context"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

// The verbatim rejection git 2.56 (windows) prints for a UNC work tree.
const dubiousStderr = `fatal: detected dubious ownership in repository at '//wsl.localhost/Ubuntu/home/scoutme/altworkspace/adOmnia'
'//wsl.localhost/Ubuntu/home/scoutme/altworkspace/adOmnia' may refer to a non-local directory
To add an exception for this directory, call:

	git config --global --add safe.directory '%(prefix)///wsl.localhost/Ubuntu/home/scoutme/altworkspace/adOmnia'
`

func TestDubiousOwnershipPath(t *testing.T) {
	tests := []struct {
		name   string
		stderr string
		want   string
	}{
		{"git's windows UNC message", dubiousStderr, "//wsl.localhost/Ubuntu/home/scoutme/altworkspace/adOmnia"},
		{"marker without closing quote", "fatal: detected dubious ownership in repository at '/srv/x", ""},
		{"no marker", "fatal: not a git repository", ""},
		{"empty stderr", "", ""},
	}
	for _, tt := range tests {
		if got := dubiousOwnershipPath([]byte(tt.stderr)); got != tt.want {
			t.Errorf("%s: got %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestGitExecRetriesDubiousOwnership(t *testing.T) {
	var calls [][]string
	err := gitExec([]string{"-C", "/repo", "status"}, func(args []string) error {
		calls = append(calls, args)
		if len(calls) == 1 {
			return &exec.ExitError{Stderr: []byte(dubiousStderr)}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("retry should succeed: %v", err)
	}
	if len(calls) != 2 {
		t.Fatalf("calls = %d, want 2", len(calls))
	}
	want := []string{"-c", "safe.directory=//wsl.localhost/Ubuntu/home/scoutme/altworkspace/adOmnia", "-C", "/repo", "status"}
	if !slices.Equal(calls[1], want) {
		t.Errorf("retry args = %q, want %q", calls[1], want)
	}
}

func TestGitExecNoRetry(t *testing.T) {
	// A non-dubious git failure runs once and returns the error untouched.
	calls := 0
	other := &exec.ExitError{Stderr: []byte("fatal: not a git repository")}
	err := gitExec([]string{"status"}, func(args []string) error {
		calls++
		return other
	})
	if err != other || calls != 1 {
		t.Errorf("non-dubious failure: calls=%d err=%v, want 1 call and the original error", calls, err)
	}

	// A non-exit error (missing binary, timeout) also runs once.
	calls = 0
	sentinel := context.DeadlineExceeded
	err = gitExec([]string{"status"}, func(args []string) error {
		calls++
		return sentinel
	})
	if err != sentinel || calls != 1 {
		t.Errorf("non-exit error: calls=%d err=%v, want 1 call and the original error", calls, err)
	}

	// A dubious rejection whose retry also fails surfaces the retry's error.
	calls = 0
	first := &exec.ExitError{Stderr: []byte(dubiousStderr)}
	second := &exec.ExitError{Stderr: []byte("fatal: something else")}
	err = gitExec([]string{"status"}, func(args []string) error {
		calls++
		if calls == 1 {
			return first
		}
		return second
	})
	if calls != 2 || err != second {
		t.Errorf("failed retry: calls=%d err=%v, want 2 calls and the retry error", calls, err)
	}
}

func TestGitOutput(t *testing.T) {
	ctx := context.Background()
	// Real success: --version needs no repository.
	out, err := gitOutput(ctx, "--version")
	if err != nil {
		t.Fatalf("git --version: %v", err)
	}
	if !strings.HasPrefix(string(out), "git version ") {
		t.Errorf("unexpected output: %q", out)
	}
	// Real failure: a path git cannot enter — definitive, not dubious, so
	// no retry fires and the error comes back as-is.
	if _, err := gitOutput(ctx, "-C", "/nonexistent-milk-test", "status"); err == nil {
		t.Fatal("git -C /nonexistent should fail")
	}
}

// --- fetch coalescing (the worktree budget can outlive the 3s poll) ---

// TestChangesetRefreshCmd_CoalescesInFlight: one outstanding status fetch
// per stream. The work-tree scan runs on gitWorktreeTimeout (30s) and can
// outlive the 3s poll cadence; without the guard a new `git status` would
// pile up every tick on slow storage (9.7s measured over \\wsl.localhost).
// The result message clears the flag and the next tick schedules again.
func TestChangesetRefreshCmd_CoalescesInFlight(t *testing.T) {
	m := newTestModelForPanels(t)
	if m.changesetRefreshCmd() == nil {
		t.Fatal("first probe must schedule")
	}
	if !m.changesetInFlight {
		t.Fatal("scheduling must mark the fetch in flight")
	}
	if m.changesetRefreshCmd() != nil {
		t.Fatal("a second tick while a fetch is outstanding must coalesce")
	}
	// The result clears the flag — including the transient (default) path.
	updated, _ := m.Update(changesetMsg{})
	m2 := updated.(model)
	if m2.changesetInFlight {
		t.Fatal("changesetMsg must clear the in-flight flag")
	}
	if m2.changesetRefreshCmd() == nil {
		t.Fatal("a cleared flag must schedule again")
	}
}

// TestGitRefreshCmd_CoalescesInFlight: the git panel's graph fetch is the
// twin of the changeset guard above — same rule, cleared by gitDataMsg.
func TestGitRefreshCmd_CoalescesInFlight(t *testing.T) {
	m := newTestModelForPanels(t)
	if m.gitRefreshCmd() == nil {
		t.Fatal("first fetch must schedule")
	}
	if !m.gitInFlight {
		t.Fatal("scheduling must mark the fetch in flight")
	}
	if m.gitRefreshCmd() != nil {
		t.Fatal("a second tick while a fetch is outstanding must coalesce")
	}
	updated, _ := m.Update(gitDataMsg{transient: true})
	m2 := updated.(model)
	if m2.gitInFlight {
		t.Fatal("gitDataMsg must clear the in-flight flag")
	}
	if m2.gitRefreshCmd() == nil {
		t.Fatal("a cleared flag must schedule again")
	}
}
