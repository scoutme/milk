//go:build windows

package teammate

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
)

// detachedSysProcAttr mirrors cmd/milk/serverproc.go's Windows pattern:
// CREATE_NEW_PROCESS_GROUP detaches the child from milk's console group
// without hiding it, which also keeps taskkill /T able to traverse its
// children.
func detachedSysProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{CreationFlags: 0x00000200}
}

// killGroup terminates the child's process tree with taskkill /T /F — the
// Windows counterpart of signalling the whole process group.
func killGroup(pid int) {
	_ = exec.Command("taskkill", "/T", "/F", "/PID", fmt.Sprintf("%d", pid)).Run()
}

// processGone reports whether pid no longer exists: os.FindProcess on
// Windows fails to open the process once it is gone — the counterpart of
// the unix ESRCH probe (teammate_test.go must not touch syscall directly,
// because vet on Windows compiles the test files too).
func processGone(pid int) bool {
	_, err := os.FindProcess(pid)
	return err != nil
}
