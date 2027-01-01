//go:build windows

package local

import (
	"os/exec"
	"strconv"
	"sync"

	"golang.org/x/sys/windows"
)

func setProcGroup(_ *exec.Cmd) {}

// procJobs maps a running *exec.Cmd to its job object: the Windows
// equivalent of a process group, which everything the command starts joins.
var procJobs sync.Map

// trackProcTree puts a just-started command in a job object. The returned
// func forgets it once the command has ended, and does not touch processes
// still running in it. Without a job, killProcGroup falls back to taskkill.
func trackProcTree(cmd *exec.Cmd) (release func()) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return func() {}
	}
	proc, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err == nil {
		err = windows.AssignProcessToJobObject(job, proc)
		_ = windows.CloseHandle(proc)
	}
	if err != nil {
		_ = windows.CloseHandle(job)
		return func() {}
	}
	procJobs.Store(cmd, job)
	return func() {
		if j, ok := procJobs.LoadAndDelete(cmd); ok {
			_ = windows.CloseHandle(j.(windows.Handle))
		}
	}
}

// killProcGroup kills the command and everything it started. taskkill /T
// alone is not enough: it follows parent PIDs, and a bash from Git or MSYS2
// starts its children through a process that is already gone, so they would
// survive and keep the output pipe open.
func killProcGroup(cmd *exec.Cmd) {
	if cmd.Process == nil {
		return
	}
	// LoadAndDelete: the handle is ours from here, release can't close it.
	if j, ok := procJobs.LoadAndDelete(cmd); ok {
		job := j.(windows.Handle)
		err := windows.TerminateJobObject(job, 1)
		_ = windows.CloseHandle(job)
		if err == nil {
			return
		}
	}
	kill := exec.Command("taskkill", "/T", "/F", "/PID", strconv.Itoa(cmd.Process.Pid))
	if err := kill.Run(); err != nil {
		_ = cmd.Process.Kill()
	}
}
