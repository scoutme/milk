//go:build !windows

package shell

import (
	"context"
	"slices"
	"testing"
)

func TestCommand_UnixIsShC(t *testing.T) {
	cmd := Command(context.Background(), "echo hi")
	if !slices.Equal(cmd.Args, []string{"sh", "-c", "echo hi"}) {
		t.Fatalf("want sh -c 'echo hi', got %v", cmd.Args)
	}
	if Note() != "" {
		t.Fatal("unix must not carry a PowerShell caveat")
	}
	if Describe() != "sh" {
		t.Fatalf("Describe() = %q, want sh", Describe())
	}
}
