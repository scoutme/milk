// Package shell builds the command that runs a POSIX command line, in one
// place for every caller: the bash tool, token_cmd, bang mode, hooks.
package shell

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"sync"
)

// resolveFn is the platform resolver (shell_unix.go / shell_windows.go),
// a var so tests can swap it and watch the memo below.
var resolveFn = resolve

var memo struct {
	sync.Mutex
	key  string
	name string
	args []string
	have bool
}

// resolved returns the platform shell, memoized per environment: on Windows
// resolve() probes candidates (spawn + timeout), and that cost must not be
// paid on every single command. PATH or SystemRoot changing (the test suite
// does this per case) re-resolves.
func resolved() (string, []string) {
	key := os.Getenv("PATH") + "\x00" + os.Getenv("SystemRoot")
	memo.Lock()
	defer memo.Unlock()
	if memo.have && memo.key == key {
		return memo.name, memo.args
	}
	memo.name, memo.args = resolveFn()
	memo.key, memo.have = key, true
	return memo.name, memo.args
}

// Command returns the command that runs script through the platform's shell:
// sh on unix, a real bash on Windows (see shell_windows.go).
func Command(ctx context.Context, script string) *exec.Cmd {
	name, args := resolved()
	//nolint:gosec // G204: the script is always ONE argument to sh -c /
	// powershell -Command, never interpolated into a command line.
	return exec.CommandContext(ctx, name, append(args, script)...)
}

// displayName turns a shell path into the name a user recognizes.
func displayName(path string) string {
	low := strings.ToLower(path)
	switch {
	case strings.Contains(low, "powershell"):
		return "PowerShell"
	case strings.Contains(low, "msys"):
		return "MSYS2 bash"
	case strings.Contains(low, "cygwin"):
		return "Cygwin bash"
	case strings.Contains(low, "git"):
		return "Git Bash"
	case strings.HasSuffix(low, `\sh.exe`) || strings.HasSuffix(low, "/sh") || strings.HasSuffix(low, "/sh.exe"):
		return "sh"
	default:
		return "bash"
	}
}

// probeVerdict reports whether a shell candidate's probe output proves it a
// native POSIX shell: real bash on Windows prints "native" for
// printf %s "${WSL_DISTRO_NAME:-native}" (MSYS2/Cygwin/Git Bash set no
// WSL_DISTRO_NAME), while the WSL launcher answers with the distro name and
// the WindowsApps shim answers with help or an error.
func probeVerdict(out []byte, err error) bool {
	return err == nil && strings.TrimSpace(string(out)) == "native"
}
