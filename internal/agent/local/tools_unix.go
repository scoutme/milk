//go:build !windows

package local

import (
	"os/exec"
	"syscall"
)

func setProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

func killProcGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// trackProcTree is a no-op: Setpgid already groups what the command starts.
func trackProcTree(_ *exec.Cmd) (release func()) { return func() {} }
