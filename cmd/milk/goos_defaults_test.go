package main

// The GOOS noun tables (goos_defaults.go): the default entry, the per-GOOS
// entries, and the shape of what each produces. These run on any host — the
// tables are keyed data, so a Linux CI pins the Windows entries too (the
// lesson from openURLCommand's table test).

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoosEntry(t *testing.T) {
	table := map[string]string{"": "default", "windows": "win"}
	if got := goosEntry(table, "windows"); got != "win" {
		t.Errorf("known key: got %q, want win", got)
	}
	if got := goosEntry(table, "plan9"); got != "default" {
		t.Errorf("unknown key: got %q, want default", got)
	}
}

func TestDefaultEditorsFor(t *testing.T) {
	win := defaultEditorsFor("windows")
	if strings.Join(win, ",") != "$EDITOR,$VISUAL,notepad" {
		t.Errorf("windows editors = %v, want $EDITOR $VISUAL notepad", win)
	}
	fallback := defaultEditorsFor("plan9")
	if strings.Join(fallback, ",") != "$EDITOR,$VISUAL,nano,vim,vi" {
		t.Errorf("default editors = %v, want $EDITOR $VISUAL nano vim vi", fallback)
	}
}

func TestFileOpenerCandidates(t *testing.T) {
	// Every platform appends the path as the final argument.
	for _, goos := range []string{"darwin", "windows", "plan9"} {
		for _, o := range fileOpenerCandidates(goos, "/tmp/x") {
			if n := len(o.args); n == 0 || o.args[n-1] != "/tmp/x" {
				t.Errorf("%s: %s args = %v, want path last", goos, o.bin, o.args)
			}
		}
	}
	// Darwin: open. Default entry: xdg-open.
	if got := fileOpenerCandidates("darwin", "/tmp/x"); len(got) != 1 || got[0].bin != "open" {
		t.Errorf("darwin candidates = %+v, want just open", got)
	}
	if got := fileOpenerCandidates("plan9", "/tmp/x"); len(got) != 1 || got[0].bin != "xdg-open" {
		t.Errorf("default candidates = %+v, want just xdg-open", got)
	}
	// Windows: rundll32 first, cmd start fallback with its placeholder arg.
	win := fileOpenerCandidates("windows", `C:\x`)
	if len(win) != 2 || win[0].bin != "rundll32" || win[1].bin != "cmd" {
		t.Fatalf("windows candidates = %+v, want rundll32 then cmd", win)
	}
	if strings.Join(win[0].args, " ") != "url.dll,FileProtocolHandler C:\\x" {
		t.Errorf("rundll32 args = %v", win[0].args)
	}
	if strings.Join(win[1].args, " ") != "/c start  C:\\x" {
		t.Errorf("cmd args = %v", win[1].args)
	}
}

func TestClaudeDesktopConfigPath(t *testing.T) {
	// Each GOOS entry is a distinct layout, all ending in the file name.
	seen := map[string]bool{}
	for _, goos := range []string{"", "darwin", "windows"} {
		rel := goosEntry(claudeDesktopRelByGOOS, goos)
		joined := filepath.Join(rel...)
		if !strings.HasSuffix(joined, "claude_desktop_config.json") {
			t.Errorf("entry %q = %v, want claude_desktop_config.json at the end", goos, rel)
		}
		if seen[joined] {
			t.Errorf("entry %q duplicates %q", goos, joined)
		}
		seen[joined] = true
	}
	// The path is home-derived on every platform (sandbox-friendly).
	p := claudeDesktopConfigPath("/home/u")
	if !strings.HasPrefix(p, "/home/u"+string(filepath.Separator)) || !strings.HasSuffix(p, "claude_desktop_config.json") {
		t.Errorf("claudeDesktopConfigPath = %q, want below /home/u", p)
	}
}

// TestResolveEditorCmd_DefaultList: with no config_editors and no $EDITOR/
// $VISUAL, resolveEditorCmd walks the built-in default list (the
// defaultEditorsFor lookup that replaced the old GOOS if/else).
func TestResolveEditorCmd_DefaultList(t *testing.T) {
	if _, err := exec.LookPath("cat"); err != nil {
		t.Skip("cat not available")
	}
	t.Setenv("EDITOR", "cat")
	t.Setenv("VISUAL", "")
	m := model{st: &interactiveState{}}
	got, args := m.resolveEditorCmd()
	if got != "cat" || len(args) != 0 {
		t.Errorf("resolveEditorCmd = %q %v, want cat with no args", got, args)
	}
}
