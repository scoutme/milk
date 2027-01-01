//go:build windows

package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func TestWindowsDroppedFileAndEditor(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a file.txt")
	if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{p, `"` + p + `"`} {
		if !isLikelyFilePath(s) || unquoteFilePath(s) != p {
			t.Errorf("dropped file not recognised: %s", s)
		}
	}
	if isLikelyFilePath(`C:\no such file is mentioned here`) {
		t.Error("text that merely starts with a drive is not a file")
	}
	t.Setenv("EDITOR", "")
	t.Setenv("VISUAL", "")
	m := model{st: &interactiveState{cfg: config.Config{}}}
	if got, _ := m.resolveEditorCmd(); got != "notepad" {
		t.Errorf("editor = %q, want notepad", got)
	}
}
