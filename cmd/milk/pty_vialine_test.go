package main

// The pane's identity note (directBashViaLine) — pinned so the "which shell
// picked this" line cannot silently disappear.

import (
	"strings"
	"testing"
)

func TestDirectBashViaLine(t *testing.T) {
	line := directBashViaLine("Git Bash (C:\\Git\\bin\\bash.exe)")
	if !strings.Contains(line, "direct-bash via Git Bash") {
		t.Errorf("line must name the shell: %q", line)
	}
	if !strings.HasSuffix(line, "\n") {
		t.Errorf("line must be one line: %q", line)
	}
	if strings.TrimSpace(line) == "" {
		t.Error("line must not be empty")
	}
}
