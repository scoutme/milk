//go:build !windows

package teammate

import (
	"os"
	"syscall"
)

// detachedSysProcAttr starts the child in its own process group (a new
// session's worth of isolation from interactive signals) so it outlives the
// parent milk — same pattern as cmd/milk/serverproc.go's ensureServerRunning.
// The pgid equals the child pid (no child re-exec), which is what lets
// killGroup target the whole tree it may spawn.
func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// killGroup SIGKILLs the child's process group (negative pid = every
// process in the group), falling back to killing just the child when the
// group is already gone.
func killGroup(pid int) {
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil {
		if p, ferr := os.FindProcess(pid); ferr == nil {
			_ = p.Kill()
		}
	}
}
