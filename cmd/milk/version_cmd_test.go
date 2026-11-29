package main

import (
	"bytes"
	"strings"
	"testing"
)

// `milk version` must dispatch to the version command — before versionCmd
// existed, the root command's ArbitraryArgs swallowed it and run() sent the
// word "version" to the model as a one-shot prompt.
func TestVersionCmdDispatch(t *testing.T) {
	cmd, args, err := rootCmd.Find([]string{"version"})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if cmd.Name() != "version" {
		t.Fatalf("Find([version]) dispatched to %q, want the version subcommand — bare `milk version` would reach the one-shot prompt runner", cmd.Name())
	}
	if len(args) != 0 {
		t.Errorf("leftover args %v, want none", args)
	}
}

// A regular prompt still routes to the root runner — adding the subcommand
// must not eat ordinary one-shot prompts.
func TestOneShotPromptDispatchUnchanged(t *testing.T) {
	cmd, args, err := rootCmd.Find([]string{"hello", "there"})
	if err != nil {
		t.Fatalf("Find: %v", err)
	}
	if cmd != rootCmd {
		t.Fatalf("Find dispatched %q, want the root one-shot runner", cmd.Name())
	}
	if len(args) != 2 || args[0] != "hello" {
		t.Errorf("args = %v, want the prompt preserved", args)
	}
}

// Output matches `milk --version`'s cobra template line exactly.
func TestVersionCmdOutput(t *testing.T) {
	var buf bytes.Buffer
	versionCmd.SetOut(&buf)
	defer versionCmd.SetOut(nil)
	versionCmd.Run(versionCmd, nil)

	want := rootCmd.Name() + " version " + rootCmd.Version + "\n"
	if got := buf.String(); got != want {
		t.Errorf("output = %q, want %q (must match --version)", got, want)
	}
}

// Trailing junk is rejected, not passed through as a prompt fragment.
func TestVersionCmdRejectsArgs(t *testing.T) {
	if err := versionCmd.Args(versionCmd, []string{"--json"}); err == nil {
		t.Error("Args accepted extra arguments, want NoArgs error")
	}
	if !strings.Contains(versionCmd.Short, "version") {
		t.Errorf("Short = %q, should mention version", versionCmd.Short)
	}
}
