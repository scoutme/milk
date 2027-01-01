//go:build windows

package shell

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// resolve picks the shell for POSIX command lines on Windows:
//
//  1. a real bash or sh on PATH (Git Bash, MSYS2, Cygwin). The bash.exe in
//     System32 and WindowsApps is the WSL launcher: it would run the command
//     inside Linux, without the user's variables and Windows tools, so the
//     search continues past it.
//  2. the bash that ships with Git for Windows, whose default install puts
//     only git.exe on PATH.
//  3. PowerShell, always present but not POSIX: Note says so.
func resolve() (string, []string) {
	if p := posixShell(); p != "" {
		return p, []string{"-c"}
	}
	return "powershell.exe", []string{"-NoProfile", "-NonInteractive", "-Command"}
}

func posixShell() string {
	for _, name := range []string{"bash.exe", "sh.exe"} {
		if p := onPath(name); p != "" {
			return p
		}
	}
	if git := onPath("git.exe"); git != "" {
		// <root>\cmd\git.exe or <root>\mingw64\bin\git.exe — at most two
		// levels up. The cap is deliberate: climbing to the drive root would
		// accept an unrelated C:\bin\bash.exe, and a stub is never a bash
		// (same predicate as onPath).
		dir := filepath.Dir(filepath.Dir(git))
		for i := 0; i < 2; i++ {
			if p := filepath.Join(dir, "bin", "bash.exe"); isFile(p) && !isStub(p) && probeNative(p) {
				return p
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return ""
}

// isStub reports whether p is a Windows-provided launcher rather than a real
// shell: anything under SystemRoot or WindowsApps (the WSL bash.exe shim
// only prints help for -c).
func isStub(p string) bool {
	system := strings.ToLower(filepath.Clean(os.Getenv("SystemRoot"))) + `\`
	low := strings.ToLower(p)
	return strings.HasPrefix(low, system) || strings.Contains(low, `\windowsapps\`)
}

// onPath returns the first name on PATH that is a real POSIX shell, not a
// Windows-provided stub. exec.LookPath stops at the first hit, which is
// usually the WSL launcher. The path pre-filter (isStub) keeps the known
// stubs from ever being spawned; probeNative catches shims the heuristic
// does not know (and the SystemRoot-unset case) by asking the candidate
// itself.
func onPath(name string) string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		if isStub(p) || !isFile(p) {
			continue
		}
		if !probeNative(p) {
			continue
		}
		return p
	}
	return ""
}

// probeNative is the behavioral half of the stub filter: a var so tests can
// stand in for the spawn.
var probeNative = realProbeNative

// realProbeNative asks the candidate itself whether it is a native POSIX
// shell: printf %s "${WSL_DISTRO_NAME:-native}" prints "native" under Git
// Bash/MSYS2/Cygwin, the distro name under the WSL launcher, and help text
// or an error under the WindowsApps shim. Two seconds is generous for a
// local spawn; anything slower is not a shell worth waiting for.
func realProbeNative(p string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, p, "-c", `printf %s "${WSL_DISTRO_NAME:-native}"`).Output()
	return probeVerdict(out, err)
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// Describe names the shell the pane picked, for its identity note.
func Describe() string {
	p, _ := resolved()
	if p == "powershell.exe" {
		return "PowerShell (no POSIX shell found — Git Bash for a real bash)"
	}
	return displayName(p) + " (" + p + ")"
}

// Note reports a PowerShell fallback, so a failed POSIX command line is
// never a mystery to the model that wrote it.
func Note() string {
	if posixShell() == "" {
		return " (commands run via PowerShell — POSIX syntax like && may not parse; install Git Bash for a real bash)"
	}
	return ""
}
