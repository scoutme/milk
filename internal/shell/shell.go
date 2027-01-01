// Package shell builds the command that runs a POSIX command line, in one
// place for every caller: the bash tool, token_cmd, bang mode, hooks.
package shell

import (
	"context"
	"os/exec"
)

// Command returns the command that runs script through the platform's shell:
// sh on unix, a real bash on Windows (see shell_windows.go).
func Command(ctx context.Context, script string) *exec.Cmd {
	name, args := resolve()
	//nolint:gosec // G204: the script is always ONE argument to sh -c /
	// powershell -Command, never interpolated into a command line.
	return exec.CommandContext(ctx, name, append(args, script)...)
}
