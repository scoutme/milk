package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/tasks"
)

// execTask's guard branches and the resolve-then-complete failure path —
// codecov flagged them as missing lines on the /task-done-title PR (#574).
// The callers trim their arguments, so the empty-id branch is only reachable
// through execTask directly: it is pinned here as the function's own
// contract, not as a call-path claim.
func TestExecTask_Guards(t *testing.T) {
	store, err := tasks.New(filepath.Join(t.TempDir(), "tasks"), "sess")
	if err != nil {
		t.Fatal(err)
	}
	if out := execTask("done ", store); !strings.Contains(out, "usage: /task done") {
		t.Errorf("empty id = %q, want usage", out)
	}
	if out := execTask("done anything", nil); !strings.Contains(out, "task store not available") {
		t.Errorf("nil store = %q, want the store message", out)
	}
}

// resolveTaskTitle's List-error branch: a corrupt session file makes both
// Complete and the title fallback fail, and the result must be the id error,
// never a guess.
func TestExecTask_ResolveListErrorFallsBackToIDError(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tasks")
	store, err := tasks.New(dir, "sess")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sess.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := resolveTaskTitle(store, "anything"); ok {
		t.Fatal("resolve must fail on an unreadable store")
	}
	out := execTask("done anything", store)
	if !strings.Contains(out, `task "anything"`) || strings.Contains(out, "marked done") {
		t.Errorf("corrupt store = %q, want the id error", out)
	}
}

// The resolve-then-complete failure branch: resolution succeeds (reads only)
// but the completion's write fails, and that inner error is what the user
// sees. A read-only store directory forces the write failure deterministically.
// Unix only — a Windows directory read-only attribute does not block file
// creation, so the branch simply wouldn't trigger there.
func TestExecTask_ResolvedButCompleteFails(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("read-only directories do not block writes on Windows")
	}
	dir := filepath.Join(t.TempDir(), "tasks")
	store, err := tasks.New(dir, "sess")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create("writable title", nil); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	// Restore before the test framework's TempDir cleanup runs.
	defer func() { _ = os.Chmod(dir, 0o755) }()

	out := execTask("done writable title", store)
	if !strings.Contains(out, `task "writable title"`) || strings.Contains(out, "marked done") {
		t.Errorf("read-only store = %q, want the resolve-then-complete error", out)
	}
}
