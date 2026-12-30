package main

// runREPL's startup builds the role-parity alternates (issue #596) and
// hands the finished program to runProgram — the seam that keeps this test
// out of the real event loop (a real p.Run() blocks until a terminal quits,
// and headless stdin behavior is machine-dependent). The startup's stderr
// notice proves the alternates block ran with the configured fields: the
// role reads down ("://invalid" fails its ping instantly), so
// buildStartupAlternates announces the answering alternate.

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/scoutme/milk/internal/config"
)

var errRunREPLSeam = errors.New("runREPL program seam")

func TestRunREPL_StartupBuildsAlternates(t *testing.T) {
	topupBuildIsolate(t)
	cfg, err := config.LoadMerged()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agent = "p"
	cfg.PrimaryAlternative = "alt"
	cfg.Agents = []config.AgentConfig{
		{Name: "p", Provider: "local", URL: "://invalid", Model: "m"},
		{Name: "alt", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
	}

	// Capture the startup's stderr notices: warn writes os.Stderr at call
	// time, so swapping the package variable around the call works.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	oldStderr := os.Stderr
	os.Stderr = w

	oldRun := runProgram
	runProgram = func(*tea.Program) (tea.Model, error) { return nil, errRunREPLSeam }
	defer func() {
		runProgram = oldRun
		os.Stderr = oldStderr
	}()

	runErr := runREPL(cfg, t.TempDir(), false, "", "")

	os.Stderr = oldStderr
	_ = w.Close()
	b, _ := io.ReadAll(r)
	_ = r.Close()

	if !errors.Is(runErr, errRunREPLSeam) {
		t.Fatalf("runREPL must return the seam's error (startup reached the loop), got %v", runErr)
	}
	if !strings.Contains(string(b), "will serve primary") {
		t.Errorf("startup must build the primary alternate and announce it; stderr: %q", b)
	}
}
