package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMainFunc exercises the main() entrypoint through rootCmd with the
// claude subcommand, writing recordings only into a temp dir.
func TestMainFunc(t *testing.T) {
	resetClaudeFlags(t)
	claudeSessionID = "main-test-session"

	rootCmd.SetArgs([]string{"claude", "--", "hello from main"})
	out := captureStdout(t, main)
	// Restore args so no later code inherits os.Args-based parsing.
	rootCmd.SetArgs([]string{})

	events := parseNDJSON(t, out)
	if len(events) < 2 {
		t.Fatalf("want at least system+result events, got %d: %q", len(events), out)
	}
	if events[0]["type"] != "system" || events[0]["session_id"] != "main-test-session" {
		t.Fatalf("first event = %#v", events[0])
	}
	last := events[len(events)-1]
	if last["type"] != "result" {
		t.Fatalf("last event = %#v", last)
	}
	if text, _ := last["result"].(string); !strings.Contains(text, "hello from main") {
		t.Fatalf("result = %#v", last["result"])
	}

	sessions := filepath.Join(claudeRecDir, claudeRecName+"-sessions.jsonl")
	b, err := os.ReadFile(sessions)
	if err != nil {
		t.Fatalf("sessions file: %v", err)
	}
	if !strings.Contains(string(b), "hello from main") {
		t.Fatalf("sessions file missing prompt: %q", b)
	}
}

// TestMainExitsOnError re-executes this test binary (guarded by LookPath)
// with args that make rootCmd.Execute fail, covering main()'s os.Exit(1).
func TestMainExitsOnError(t *testing.T) {
	if os.Getenv("MILK_MOCK_TEST_EXIT_CHILD") == "1" {
		rootCmd.SetArgs([]string{"definitely-not-a-subcommand"})
		main()     // must os.Exit(1)
		os.Exit(0) // only reached if main() did not exit
	}
	self, err := exec.LookPath(os.Args[0])
	if err != nil {
		t.Skipf("cannot locate test binary %q: %v", os.Args[0], err)
	}
	cmd := exec.Command(self, "-test.run=TestMainExitsOnError")
	cmd.Env = append(os.Environ(), "MILK_MOCK_TEST_EXIT_CHILD=1")
	err = cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok {
		t.Fatalf("child run err = %v, want exit status 1", err)
	}
	if code := exitErr.ExitCode(); code != 1 {
		t.Fatalf("child exit code = %d, want 1", code)
	}
}
