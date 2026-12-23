package eval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// copyTree edge paths: .git skip, non-regular/oversized skips, unreadable
// entries skipped best-effort instead of failing the copy.
func TestCopyTreeEdgePaths(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, ".git", "config"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(src, "missing-target"), filepath.Join(src, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "big"), make([]byte, maxCheckCopyBytes+1), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "secret"), []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(src, "noperm"), 0o000); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "copy")
	if err := copyTree(src, dst); err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dst, ".git")); err == nil {
		t.Error(".git was copied")
	}
	if _, err := os.Stat(filepath.Join(dst, "big")); err == nil {
		t.Error("oversized file was copied")
	}
	if _, err := os.Stat(filepath.Join(dst, "link")); err == nil {
		t.Error("symlink was copied")
	}
	_ = os.Chmod(filepath.Join(src, "noperm"), 0o755)
}

// copyTree onto a source that is a plain file: the root WriteFile fails.
func TestCopyTreeFileSourceErrors(t *testing.T) {
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := copyTree(f, t.TempDir()); err == nil {
		t.Error("file source: want error")
	}
}

// runCheck: empty command, copy failure (workdir is a file), check-file
// write failure (workdir has a file where a directory is needed), timeout.
func TestRunCheckErrorPaths(t *testing.T) {
	ctx := context.Background()
	if res := runCheck(ctx, t.TempDir(), Check{Name: "empty"}, ""); res.Error != "check has no command" {
		t.Errorf("empty command error = %q", res.Error)
	}
	f := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res := runCheck(ctx, f, Check{Name: "c", Command: "true"}, "")
	if !strings.Contains(res.Error, "copying workdir") {
		t.Errorf("file workdir error = %q, want copying-workdir", res.Error)
	}
	wd := t.TempDir()
	if err := os.WriteFile(filepath.Join(wd, "x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = runCheck(ctx, wd, Check{Name: "c", Command: "true", Files: []FileDef{{Path: "x/y", Content: "z"}}}, "")
	if !strings.Contains(res.Error, "writing check file") {
		t.Errorf("conflict error = %q, want writing-check-file", res.Error)
	}
	// Timeout branch.
	res = runCheck(ctx, t.TempDir(), Check{Name: "slow", Command: "sleep 5", TimeoutSeconds: 1}, "")
	if !strings.Contains(res.Error, "timed out") || res.ExitCode != -1 {
		t.Errorf("timeout = %+v, want timed-out with ExitCode -1", res)
	}
	// Missing binary: sh reports it as a non-zero exit, not an exec error.
	res = runCheck(ctx, t.TempDir(), Check{Name: "gone", Command: "milk-no-such-binary-xyz"}, "")
	if res.Passed || res.ExitCode == 0 {
		t.Errorf("missing binary = %+v, want failed with non-zero exit", res)
	}
}

// FormatToolTrail clamps tiny max values up to 4.
func TestFormatToolTrailClampsMax(t *testing.T) {
	got := FormatToolTrail([]ToolCall{{Name: "Bash", Args: "{}"}}, 1)
	if !strings.Contains(got, "1. Bash") {
		t.Errorf("trail = %q", got)
	}
}

// EvalHome falls back to a temp-dir path when no state root resolves.
func TestEvalHomeFallback(t *testing.T) {
	t.Setenv("HOME", "")
	if got := EvalHome(); !strings.HasSuffix(filepath.Join("milk-eval"), filepath.Base(got)) {
		t.Errorf("EvalHome fallback = %q", got)
	}
}
