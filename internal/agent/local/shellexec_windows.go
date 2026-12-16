//go:build windows

package local

import (
	"context"
	"os/exec"
	"strings"
)

// shellCommand resolves the shell that the bash tool runs commands through on
// Windows. models write POSIX command lines (the tool is literally named bash),
// so the resolution order serves that first and degrades gracefully:
//
//  1. a real bash — Git Bash's bash.exe or a native sh on PATH. The WindowsApps
//     bash.exe is the WSL launcher stub, not a shell: passing it "-c" only
//     prints WSL help, so stubs are skipped.
//  2. PowerShell — always present on Windows 10+. No "&&" on 5.1 and different
//     syntax, so it is the fallback of last resort, not the default.
//
// The tool description and the startup hint stay POSIX-shaped; when only
// PowerShell is available the result header says so (see shellUsedNote).
func shellCommandContext(ctx context.Context, command string) *exec.Cmd {
	if p := lookPathNotStub("bash.exe", "bash"); p != "" {
		return exec.CommandContext(ctx, p, "-c", command)
	}
	if p := lookPathNotStub("sh.exe", "sh"); p != "" {
		return exec.CommandContext(ctx, p, "-c", command)
	}
	return exec.CommandContext(ctx, "powershell.exe", "-NoProfile", "-NonInteractive", "-Command", command)
}

// shellUsedNote reports the shell family in use so a PowerShell fallback is
// never silent: models get told their POSIX command lines may not parse.
func shellUsedNote() string {
	if lookPathNotStub("bash.exe", "bash") == "" && lookPathNotStub("sh.exe", "sh") == "" {
		return " (commands run via PowerShell — POSIX syntax like && may not parse; install Git Bash for a real bash)"
	}
	return ""
}

// lookPathNotStub finds the first candidate that resolves to an executable
// that is not the Microsoft Store WSL launcher stub (...\WindowsApps\...).
func lookPathNotStub(names ...string) string {
	for _, n := range names {
		p, err := exec.LookPath(n)
		if err == nil && !strings.Contains(strings.ToLower(p), `\windowsapps\`) {
			return p
		}
	}
	return ""
}
