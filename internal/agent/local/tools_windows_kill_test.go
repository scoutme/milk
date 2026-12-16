//go:build windows

package local

import (
	"context"
	"os/exec"
	"testing"
	"time"
)

// killProcGroup must kill the whole tree, not just the direct child: the
// bash tool's background jobs may spawn grandchildren (dev servers via npm,
// test watchers) that plain Process.Kill() would orphan. taskkill /T is the
// mechanism; the fallback still removes the direct child.
func TestKillProcGroup_KillsDirectChild(t *testing.T) {
	ctx := context.Background()
	cmd := exec.CommandContext(ctx, "cmd", "/c", "ping -n 60 127.0.0.1 >NUL")
	if err := cmd.Start(); err != nil {
		t.Skipf("cannot start cmd.exe here: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	time.Sleep(200 * time.Millisecond) // let it settle into the run

	killProcGroup(cmd)

	select {
	case <-done:
		// killed — expected path
	case <-time.After(5 * time.Second):
		t.Fatal("killProcGroup left the direct child running")
	}
}
