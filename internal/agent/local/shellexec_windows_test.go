//go:build windows

package local

import (
	"context"
	"strings"
	"testing"
)

// Windows shell resolution for the bash tool: a real bash (Git Bash) or sh
// wins because models write POSIX command lines; the Microsoft Store WSL
// launcher stub must never be selected (it only prints WSL help for -c);
// PowerShell is the last-resort fallback and then must announce itself.
func TestShellCommandContext_WindowsSkipsWSLStub(t *testing.T) {
	cmd := shellCommandContext(context.Background(), "echo hi")
	p := strings.ToLower(cmd.Path)
	if strings.Contains(p, `\windowsapps\`) {
		t.Fatalf("selected the WSL launcher stub: %q", cmd.Path)
	}
	if strings.Contains(p, "powershell") {
		// fallback path: must carry -Command and the caveat must be visible
		joined := strings.Join(cmd.Args, " ")
		if !strings.Contains(joined, "-Command") {
			t.Fatalf("powershell fallback without -Command: %v", cmd.Args)
		}
		if shellUsedNote() == "" {
			t.Fatal("powershell fallback must announce itself via shellUsedNote")
		}
		return
	}
	// real bash/sh: POSIX shape and no caveat
	if len(cmd.Args) < 3 || cmd.Args[len(cmd.Args)-2] != "-c" {
		t.Fatalf("want <bash> -c 'echo hi', got %v", cmd.Args)
	}
	if shellUsedNote() != "" {
		t.Fatalf("a real bash present must not carry the powershell caveat, got %q", shellUsedNote())
	}
}

func TestLookPathNotStub_RejectsWindowsApps(t *testing.T) {
	if got := lookPathNotStub("definitely-not-a-real-binary-xyz"); got != "" {
		t.Fatalf("unknown binary resolved to %q", got)
	}
}
