//go:build windows

package shell

import (
	"os"
	"path/filepath"
	"strings"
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
			if p := filepath.Join(dir, "bin", "bash.exe"); isFile(p) && !isStub(p) {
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

// onPath returns the first name on PATH that is not a Windows-provided stub.
// exec.LookPath stops at the first hit, which is usually the WSL launcher.
func onPath(name string) string {
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		if isStub(p) || !isFile(p) {
			continue
		}
		return p
	}
	return ""
}

func isFile(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && !fi.IsDir()
}

// Note reports a PowerShell fallback, so a failed POSIX command line is
// never a mystery to the model that wrote it.
func Note() string {
	if posixShell() == "" {
		return " (commands run via PowerShell — POSIX syntax like && may not parse; install Git Bash for a real bash)"
	}
	return ""
}
