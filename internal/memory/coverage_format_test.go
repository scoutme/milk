package memory

import (
	"strings"
	"testing"
	"time"
)

// Coverage for FormatListVerbose (was 0%): the verbose /memory list
// rendering, including the global-scope and theme lines.

func TestFormatListVerboseCoverage(t *testing.T) {
	created := time.Date(2026, 12, 22, 14, 30, 0, 0, time.UTC)
	percepts := []Percept{
		{ID: "abcdefgh1234", Content: "milk routes prompts", Producer: "user", W: 0.9, Core: true,
			Roles: Roles{Theme: "ui"}, CreatedAt: created},
		{ID: "shortid5678", Content: "session fact", Producer: "primary", W: 0.4, CreatedAt: created},
	}
	got := FormatListVerbose(percepts)
	for _, want := range []string{
		"[1] abcdefgh",
		"scope=global",
		"W=0.90",
		"producer=user",
		"core=true",
		"content: milk routes prompts",
		"created: 2026-12-22 14:30:00",
		"theme:   ui",
		"[2] shortid5",
		"scope=session",
		"core=false",
		"content: session fact",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	// Two entries are separated by a blank line.
	if !strings.Contains(got, "\n\n[2]") {
		t.Errorf("entries not separated by a blank line:\n%s", got)
	}
	// Empty input renders nothing.
	if out := FormatListVerbose(nil); out != "" {
		t.Errorf("nil percepts = %q, want empty", out)
	}
}
