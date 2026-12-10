package local

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/session"
)

func TestWithContextProfile(t *testing.T) {
	base := &Agent{}
	small := base.WithContextProfile(true, -1)
	if small.systemPromptTier != "lean" || !small.keepMemoryGuidance {
		t.Errorf("small profile with no tier: tier %q keepMemory %v, want lean/true", small.systemPromptTier, small.keepMemoryGuidance)
	}
	if small.toolSearchStubCap != -1 || small.toolSearchMinSavings != -1 || !small.smallContext {
		t.Errorf("small profile: stubCap %d minSavings %d small %v, want -1/-1/true", small.toolSearchStubCap, small.toolSearchMinSavings, small.smallContext)
	}
	if base.smallContext || base.systemPromptTier != "" {
		t.Error("WithContextProfile must not mutate the receiver")
	}

	explicit := (&Agent{systemPromptTier: "full", toolSearchStubCap: 5, toolSearchMinSavings: 100}).WithContextProfile(true, 0)
	if explicit.systemPromptTier != "full" || explicit.keepMemoryGuidance {
		t.Errorf("explicit tier must win: tier %q keepMemory %v", explicit.systemPromptTier, explicit.keepMemoryGuidance)
	}
	if explicit.toolSearchStubCap != 5 || explicit.toolSearchMinSavings != 100 {
		t.Errorf("explicit stub cap / zero minSavings must be kept: %d/%d", explicit.toolSearchStubCap, explicit.toolSearchMinSavings)
	}

	std := base.WithContextProfile(false, 2048)
	if std.systemPromptTier != "" || std.toolSearchStubCap != 0 || std.toolSearchMinSavings != 2048 {
		t.Errorf("standard profile: tier %q stubCap %d minSavings %d", std.systemPromptTier, std.toolSearchStubCap, std.toolSearchMinSavings)
	}
}

func TestSlimPinSet(t *testing.T) {
	wire := []string{"bash", "read_file", "get_memory", "record_memory", "create_task", "web_fetch", "board_post", "escalate_thing"}
	rules := "Track work with create_task. Never call escalate_thingy."
	pin := slimPinSet(wire, rules, []string{"board_post"}, []string{"record_memory", "bash"})
	for _, want := range []string{"bash", "read_file", "get_memory", "create_task", "board_post"} {
		if !pin[want] {
			t.Errorf("%s must be pinned", want)
		}
	}
	for _, gone := range []string{"web_fetch", "escalate_thing", "record_memory"} {
		if pin[gone] {
			t.Errorf("%s must not be pinned", gone)
		}
	}
}

func TestNamesWord(t *testing.T) {
	cases := map[string]bool{
		"call get_memory now":    true,
		"get_memory":             true,
		"(get_memory)":           true,
		"get_memory_all":         false,
		"xget_memory":            false,
		"no tool here":           false,
		"get_memoryx get_memory": true,
	}
	for text, want := range cases {
		if got := namesWord(text, "get_memory"); got != want {
			t.Errorf("namesWord(%q) = %v, want %v", text, got, want)
		}
	}
}

func TestUnavailableEscalate(t *testing.T) {
	a := &Agent{}
	if !a.canEscalate() || a.soloPrimary() {
		t.Fatal("a plain primary can escalate")
	}
	solo := a.WithUnavailableTools("escalate")
	if solo.canEscalate() || !solo.soloPrimary() {
		t.Error("escalate unavailable: canEscalate must be false and the role text solo")
	}
	for _, n := range []string{recoveryNudgeStrong, recoveryDuplicateToolStrong, recoveryNgramReplan} {
		if !strings.Contains(a.nudge(n), "escalate(") {
			t.Error("with escalation available the strong nudges keep their escalate point")
		}
		got := solo.nudge(n)
		if strings.Contains(got, "escalate") {
			t.Errorf("nudge still mentions escalate:\n%s", got)
		}
		if !strings.HasPrefix(got, "<system-reminder>") || !strings.HasSuffix(got, "</system-reminder>") {
			t.Errorf("stripped nudge lost its frame:\n%s", got)
		}
	}
	if strings.Contains(primaryRoleTailSolo, "escalat") {
		t.Error("the solo role tail must not mention escalation")
	}
	p := buildSystemPromptOpts(t.TempDir(), "gemma", "", false, "lean", true, 0, false, true)
	if strings.Contains(p, "escalat") {
		t.Errorf("solo lean prompt mentions escalation:\n%s", p)
	}
}

func TestRepeatedPromptDoesNotEscalateWhenUnavailable(t *testing.T) {
	history := []Message{
		{Role: "user", Content: "fix the failing test"},
		{Role: "assistant", Content: "done"},
	}
	a := &Agent{}
	if _, err := a.Run(t.Context(), history, "fix the failing test", io.Discard, nil, nil); !isEscalationSignal(err) {
		t.Fatalf("control: a repeated prompt must raise an EscalationSignal, got %v", err)
	}
	// Escalation unavailable: the turn runs (and fails fast against a dead
	// endpoint) instead of handing off.
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if _, err := New("http://127.0.0.1:1", "m").WithUnavailableTools("escalate").Run(ctx, history, "fix the failing test", io.Discard, &session.Session{CWD: t.TempDir()}, nil); isEscalationSignal(err) {
		t.Fatal("repeated prompt raised an EscalationSignal although escalate is unavailable")
	}
}

func isEscalationSignal(err error) bool {
	var sig *EscalationSignal
	return errors.As(err, &sig)
}

func TestTurnContextBlockTrailingAndSwap(t *testing.T) {
	if turnContextBlockTrailing("", "  ") != "" {
		t.Fatal("no segments, no block")
	}
	full := turnContextBlockTrailing("orientation", "goal")
	reduced := turnContextBlockTrailing("goal")
	if !strings.HasPrefix(full, "\n\n<milk-context>\n") || !strings.HasSuffix(full, "</milk-context>") || !strings.Contains(full, "precedes this block") {
		t.Fatalf("trailing block shape: %q", full)
	}
	m := swapUserBlock(Message{Role: "user", Content: "do it" + full}, full, reduced)
	if m.Content != "do it"+reduced {
		t.Errorf("suffix swap: got %q", m.Content)
	}
	lead, leadReduced := turnContextBlock("orientation", "goal"), turnContextBlock("goal")
	if got := swapUserBlock(Message{Content: lead + "do it"}, lead, leadReduced).Content; got != leadReduced+"do it" {
		t.Errorf("prefix swap: got %q", got)
	}
	parts := swapUserBlock(Message{ContentParts: []ContentPart{{Type: "text", Text: "do it" + full}, {Type: "image_url"}}}, full, reduced)
	if parts.ContentParts[0].Text != "do it"+reduced || len(parts.ContentParts) != 2 {
		t.Errorf("multipart suffix swap: got %+v", parts.ContentParts)
	}
}
