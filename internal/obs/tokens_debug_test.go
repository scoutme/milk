package obs

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

// TestRecordTokens_DebugCarriesSessionID: the "tokens" debug line mirrors
// the metric's session_id label, so milk.log token lines are attributable
// per session in a multi-session log (same contract as the metric labels).
func TestRecordTokens_DebugCarriesSessionID(t *testing.T) {
	var buf bytes.Buffer
	prev := Logger()
	SetLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { SetLogger(prev) })

	RecordTokens(ContextWithSessionID(context.Background(), "sess-tok"), "m", "primary", 10, 5)
	RecordTokens(context.Background(), "m", "primary", 10, 5) // no session: must not invent one

	withSess, without := "", ""
	for _, line := range strings.Split(buf.String(), "\n") {
		if !strings.Contains(line, "msg=tokens") && !strings.Contains(line, `msg="tokens"`) {
			continue
		}
		if strings.Contains(line, "session_id=sess-tok") {
			withSess = line
		} else {
			without = line
		}
	}
	if withSess == "" {
		t.Errorf("session-carrying RecordTokens must stamp session_id on the tokens debug line, log=%q", buf.String())
	}
	if without == "" {
		t.Errorf("RecordTokens without a session must emit an unstamped tokens line, log=%q", buf.String())
	} else if strings.Contains(without, "session_id=") {
		t.Errorf("no-session tokens line must not invent an id, got %q", without)
	}
}
