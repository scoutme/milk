package oversight

import (
	"context"
	"errors"
	"testing"
)

// Ensure Noop satisfies the Notifier contract at compile time.
var _ Notifier = Noop{}

func TestPermDecisionAllow(t *testing.T) {
	cases := []struct {
		d    PermDecision
		want bool
	}{
		{PermAllow, true},
		{PermDeny, false},
		{PermTimeout, false},
		{PermAllowAlways, true},
		{PermDenyAlways, false},
	}
	for _, c := range cases {
		if got := c.d.Allow(); got != c.want {
			t.Errorf("PermDecision(%d).Allow() = %v, want %v", c.d, got, c.want)
		}
	}
}

func TestPermDecisionAlways(t *testing.T) {
	cases := []struct {
		d    PermDecision
		want bool
	}{
		{PermAllow, false},
		{PermDeny, false},
		{PermTimeout, false},
		{PermAllowAlways, true},
		{PermDenyAlways, true},
	}
	for _, c := range cases {
		if got := c.d.Always(); got != c.want {
			t.Errorf("PermDecision(%d).Always() = %v, want %v", c.d, got, c.want)
		}
	}
}

func TestNoopMethods(t *testing.T) {
	ctx := context.Background()
	var n Notifier = Noop{}

	// Notification methods must be safe no-ops.
	n.NotifyTurnStart(ctx, "primary", "local", "hello")
	n.NotifyToolUse(ctx, "bash", "ran a command")
	n.NotifyToolResult(ctx, "bash", "ok", true)
	n.NotifyTurnDone(ctx, "primary", errors.New("boom"))
	n.NotifyResponse(ctx, "primary", "final text")

	// AskPermission: nobody answers — silence, plain-deny decision.
	decision, answered := n.AskPermission(ctx, PermRequest{
		ToolName:        "bash",
		Input:           "rm x",
		Description:     "remove",
		BlockedPath:     "/tmp/x",
		AllowAlways:     true,
		SilenceResolves: false,
	})
	if decision != PermDeny || answered {
		t.Errorf("Noop.AskPermission = (%v, %v), want (%v, false)", decision, answered, PermDeny)
	}

	// AskInput: silence is never an answer.
	answer, answered := n.AskInput(ctx, InputRequest{Question: "pick", Options: []string{"a", "b"}})
	if answer != "" || answered {
		t.Errorf("Noop.AskInput = (%q, %v), want (\"\", false)", answer, answered)
	}
}
