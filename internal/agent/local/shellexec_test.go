package local

import (
	"context"
	"runtime"
	"testing"
)

// The bash tool's shell is a platform seam (shellexec_unix.go /
// shellexec_windows.go). On unix the historical behavior is pinned byte-for-
// byte: sh -c. Windows resolution order (real bash -> sh -> PowerShell,
// skipping the Microsoft Store WSL stub) is tested in shellexec_windows_test.go.
func TestShellCommandContext_UnixIsShC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("windows behavior is tested in shellexec_windows_test.go")
	}
	cmd := shellCommandContext(context.Background(), "echo hi")
	// exec.CommandContext resolves the path but keeps the caller's argv[0].
	if cmd.Args[0] != "sh" {
		t.Fatalf("unix shell must be sh, got %q (path %q)", cmd.Args[0], cmd.Path)
	}
	if len(cmd.Args) != 3 || cmd.Args[1] != "-c" || cmd.Args[2] != "echo hi" {
		t.Fatalf("want sh -c 'echo hi', got %v", cmd.Args)
	}
}

func TestShellUsedNote_UnixEmpty(t *testing.T) {
	if shellUsedNote() != "" {
		t.Fatal("unix must not carry a PowerShell caveat")
	}
}
