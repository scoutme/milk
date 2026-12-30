package main

// Coverage for the tuitester command's setup path: with runTuitesterProgram
// swapped for a capture stub, Execute must read, parse, resolve the mode
// (flag over dump metadata) and hand a fully-built view to the loop — and a
// malformed dump must fail before any loop starts.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDumpFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "dump.txt")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTuitesterCmd_SetupWithoutTUI(t *testing.T) {
	f := writeDumpFile(t, dumpFileHeader+"\n# colorize: balanced\n"+dumpInputMark+"\nhello **x**\n"+
		dumpRenderedMark+"\n\x1b[1mbold\x1b[0m painted\n")

	var got tuitesterView
	old := runTuitesterProgram
	runTuitesterProgram = func(v tuitesterView) error { got = v; return nil }
	defer func() { runTuitesterProgram = old }()

	// No --mode: the dump's own mode wins.
	cmd := newTuitesterCmd()
	cmd.SetArgs([]string{f})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got.mode != ColorizeBalanced {
		t.Errorf("mode from dump metadata = %q, want balanced", got.mode)
	}
	if got.raw {
		t.Error("without --raw the view must re-render the input")
	}

	// --mode overrides the dump; --raw starts on the as-painted section.
	cmd = newTuitesterCmd()
	cmd.SetArgs([]string{f, "--mode", "off", "--raw"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got.mode != ColorizeOff {
		t.Errorf("--mode off = %q", got.mode)
	}
	if !got.raw {
		t.Error("--raw must arm the as-painted replay")
	}
	if !strings.Contains(strings.Join(got.lines, "\n"), "painted") {
		t.Errorf("raw view must show the rendered section, lines=%q", got.lines)
	}
}

// A dump header without its input marker fails during setup — before the
// program loop starts.
func TestTuitesterCmd_MalformedDumpFails(t *testing.T) {
	f := writeDumpFile(t, dumpFileHeader+"\n# colorize: off\nno marker here\n")
	cmd := newTuitesterCmd()
	cmd.SetArgs([]string{f})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "input marker") {
		t.Errorf("malformed dump must fail with the marker error, got %v", err)
	}
}
