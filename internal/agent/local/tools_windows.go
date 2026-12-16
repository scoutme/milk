//go:build windows

package local

import (
	"os/exec"
	"strconv"
)

func setProcGroup(_ *exec.Cmd) {}

// killProcGroup kills the command and everything it started. Plain
// cmd.Process.Kill() only reaches the direct child: a bash-tool background
// `npm run dev` would leave the node process alive after the kill — the same
// orphaning the teammate package solved with taskkill /T (see
// internal/workflow/teammate/proc_windows.go). taskkill is the documented
// tree-kill; Kill is the last-resort fallback.
func killProcGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	if err := kill.Run(); err != nil {
		_ = cmd.Process.Kill()
	}
}
