package main

// Coverage for `milk config open` (runConfigOpen) — top-up wave. The editor
// is a fake script that records its argv, so nothing interactive ever runs.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/selfdocs"
)

// writeFakeEditor installs an executable that appends its argv to a file and
// points $EDITOR at it. Returns the argv file.
func writeFakeEditor(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	argvFile := filepath.Join(dir, "argv")
	script := filepath.Join(dir, "ed.sh")
	body := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> '" + argvFile + "'\nexit 0\n"
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")
	return argvFile
}

func readArgv(t *testing.T, p string) []string {
	t.Helper()
	data, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("argv file: %v", err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func TestTopupRunConfigOpen(t *testing.T) {
	cwd := topupIsolate(t)

	// --local: creates the local config, opens it.
	flagLocal = true
	argvFile := writeFakeEditor(t)
	if err := runConfigOpen(); err != nil {
		t.Fatalf("open local: %v", err)
	}
	args := readArgv(t, argvFile)
	wantLocal := filepath.Join(cwd, ".milk", "config.json")
	if len(args) != 1 || args[0] != wantLocal {
		t.Fatalf("argv = %v, want [%s]", args, wantLocal)
	}
	if _, err := os.Stat(wantLocal); err != nil {
		t.Fatalf("local config not created: %v", err)
	}

	// --global: opens the config root's config.json.
	flagLocal, flagGlobal = false, true
	if err := os.Remove(argvFile); err != nil {
		t.Fatal(err)
	}
	if err := runConfigOpen(); err != nil {
		t.Fatalf("open global: %v", err)
	}
	args = readArgv(t, argvFile)
	root, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 1 || args[0] != filepath.Join(root, "config.json") {
		t.Fatalf("argv = %v, want global path", args)
	}

	// default scope, local config exists → local path + inheritance note.
	flagGlobal = false
	if err := os.Remove(argvFile); err != nil {
		t.Fatal(err)
	}
	if err := runConfigOpen(); err != nil {
		t.Fatalf("open default-local: %v", err)
	}
	args = readArgv(t, argvFile)
	if len(args) != 1 || args[0] != wantLocal {
		t.Fatalf("argv = %v, want local path", args)
	}
}

func TestTopupRunConfigOpenNoLocalFallsBackToGlobal(t *testing.T) {
	topupIsolate(t)
	// no local config, no flags → global.
	argvFile := writeFakeEditor(t)
	if err := runConfigOpen(); err != nil {
		t.Fatalf("open default-global: %v", err)
	}
	args := readArgv(t, argvFile)
	root, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	if len(args) != 1 || args[0] != filepath.Join(root, "config.json") {
		t.Fatalf("argv = %v, want global path", args)
	}
}

func TestTopupRunConfigOpenEditors(t *testing.T) {
	cwd := topupIsolate(t)

	// config_editors override (global config — Load reads global only),
	// with env expansion and embedded args.
	edDir := t.TempDir()
	argvFile := filepath.Join(edDir, "argv")
	ed := filepath.Join(edDir, "custom-editor")
	if err := os.WriteFile(ed, []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" >> '"+argvFile+"'\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MY_EDITOR", ed)
	t.Setenv("EDITOR", "")
	t.Setenv("VISUAL", "")
	cfg := config.Config{ConfigEditors: []string{"$MY_EDITOR --wait", "definitely-missing-editor-9f3a"}}
	if err := saveConfigForScope(cfg, "global"); err != nil {
		t.Fatal(err)
	}
	flagLocal, flagGlobal = false, false
	if err := runConfigOpen(); err != nil {
		t.Fatalf("open with config_editors: %v", err)
	}
	args := readArgv(t, argvFile)
	if len(args) != 2 || args[0] != "--wait" || !strings.HasSuffix(args[1], filepath.Join(".milk", "config.json")) && !strings.HasSuffix(args[1], "config.json") {
		t.Fatalf("argv = %v, want [--wait <config>]", args)
	}
	_ = cwd

	// no editor anywhere → explicit error.
	flagLocal, flagGlobal = false, false
	t.Setenv("MY_EDITOR", "")
	t.Setenv("EDITOR", "")
	t.Setenv("VISUAL", "")
	if err := saveConfigForScope(config.Config{ConfigEditors: nil}, "global"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", "")
	if err := runConfigOpen(); err == nil || !strings.Contains(err.Error(), "no editor found") {
		t.Fatalf("expected no-editor error, got %v", err)
	}
}

func TestTopupRunConfigDocs(t *testing.T) {
	// empty topic → the topic list.
	if err := runConfigDocs(""); err != nil {
		t.Fatalf("list topics: %v", err)
	}
	if len(selfdocs.Topics()) == 0 {
		t.Fatal("selfdocs must expose at least one topic")
	}
	// known topic → body printed.
	if err := runConfigDocs(selfdocs.Topics()[0]); err != nil {
		t.Fatalf("known topic: %v", err)
	}
	// whitespace-only topic behaves like empty.
	if err := runConfigDocs("   "); err != nil {
		t.Fatalf("blank topic: %v", err)
	}
	// unknown topic → error listing the available ones.
	if err := runConfigDocs("no-such-topic-9f3a"); err == nil || !strings.Contains(err.Error(), "unknown topic") {
		t.Fatalf("expected unknown-topic error, got %v", err)
	}
}
