//go:build !windows

package local

import (
	"context"
	"os/exec"
)

// shellCommandContext runs command through the POSIX shell, the historical
// and unchanged behavior on unix.
func shellCommandContext(ctx context.Context, command string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", command)
}

func shellUsedNote() string { return "" }
