package replay

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/session"
)

// TestRealLocalClientAgainstReplayServer drives the real
// internal/agent/local client at the replay server: one recorded step
// carries a tool call (dispatched for real — a no-match grep, read-only),
// the next serves the final text, and the client's own tool loop must
// therefore issue both requests in sequence with no model behind it.
func TestRealLocalClientAgainstReplayServer(t *testing.T) {
	sess := session.Session{
		ID: "real-client-fixture",
		History: []session.Turn{
			{Role: session.RoleUser, Content: "find the needle", Sent: "find the needle", Timestamp: fixtureTime},
			{
				Role:      session.RoleAssistant,
				Content:   "No match anywhere — done.",
				Timestamp: fixtureTime.Add(time.Second),
				Trail: []session.TrailStep{
					{
						Text: "Searching",
						Calls: []session.TrailCall{
							{ID: "call_1", Name: "grep",
								Args: `{"pattern":"replay-no-match-9f3a2b"}`, Result: ""},
						},
					},
				},
			},
		},
	}
	srv := NewServer(buildScript(&sess), Pace{Mode: PaceInstant})
	defer srv.Close()

	agent := local.New(srv.URL(), "replay-model").
		WithMemConfig(local.MemConfig{MaxToolIterations: 5})
	out, err := agent.Run(context.Background(), nil, "find the needle",
		io.Discard, &session.Session{}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := srv.NextIndex(); got != 2 {
		t.Errorf("served steps = %d, want 2 (tool step then final step)", got)
	}
	var final string
	for _, m := range out {
		if m.Role == "assistant" && m.Content != "" {
			final = m.Content
		}
	}
	if !strings.Contains(final, "No match anywhere") {
		t.Errorf("final assistant message = %q, want recorded final text", final)
	}
}
