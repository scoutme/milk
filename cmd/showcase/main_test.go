package main

import (
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/showcase"
)

// A replay manifest must launch with --replay (never Launch's --new — the
// prompts are the recorded ones), a live manifest keeps Launch as-is.
func TestSubjectTail(t *testing.T) {
	got := subjectTail(showcase.Manifest{ReplaySession: "abc123", Launch: "--new"})
	if got != "--replay 'abc123'" {
		t.Errorf("replay tail = %q, want %q", got, "--replay 'abc123'")
	}
	got = subjectTail(showcase.Manifest{Launch: " --new  "})
	if strings.Contains(got, "--replay") || got != "--new" {
		t.Errorf("live tail = %q, want trimmed Launch without --replay", got)
	}
}
