//go:build unix

package state

import (
	"path/filepath"
	"syscall"
	"testing"
)

// TestAppendArchive_WriteFails makes the line write fail deterministically
// with RLIMIT_FSIZE: the fd opens fine, every write past the tiny limit is
// refused with EFBIG (and the runtime surfaces it as a plain error rather
// than the SIGXFSZ default). The limit is process-wide — set, call,
// restore; the test is never parallel.
func TestAppendArchive_WriteFails(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "global-archive.jsonl")

	var lim syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &lim); err != nil {
		t.Skipf("getrlimit: %v", err)
	}
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &syscall.Rlimit{Cur: 4, Max: lim.Max}); err != nil {
		t.Skipf("setrlimit: %v", err)
	}
	defer func() { _ = syscall.Setrlimit(syscall.RLIMIT_FSIZE, &lim) }()

	if _, err := appendArchive(target, []byte(`{"percept":{"id":"p1"},"archived_at":"2026-01-01T00:00:00Z"}`+"\n"), false); err == nil {
		t.Fatal("appendArchive must surface the write failure")
	}
}
