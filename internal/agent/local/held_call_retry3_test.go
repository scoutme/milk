package local

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scoutme/milk/internal/session"
)

// heldCallRetry3Server emits the identical delete_file call THREE times
// (the probe's exact shape), then finishes. Request 2 is the designed
// identical retry after the teach-inline refusal; request 3 is a genuine
// repeat of an EXECUTED call — the duplicate nudge is correct there, and
// the doom-loop gate must not fire (the streak saw corrective info).
func heldCallRetry3Server(victim string) (*httptest.Server, *int32) {
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		if count <= 3 {
			args := fmt.Sprintf("{\"path\":%q}", victim)
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc\",\"function\":{\"name\":\"delete_file\",\"arguments\":%q}}]}}]}\n\n", args)
			fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n")
		} else {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	return srv, &requests
}

// TestHeldCallRetryThirdRepeatDoesNotDoom pins the probe shape end to end:
// THREE identical batches (what the gemma discovery probe emitted). The
// held retry must execute (victim deleted), and the third call — a genuine
// repeat of an EXECUTED call — may draw the duplicate nudge but must NOT
// trip the doom-loop gate (the streak was reset by the corrective outcome
// at request 1; requests 2-3 are a normal post-execution repeat).
func TestHeldCallRetryThirdRepeatDoesNotDoom(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, requests := heldCallRetry3Server(victim)
	defer srv.Close()

	agent := New(srv.URL, "test-model").WithMemConfig(MemConfig{MaxToolIterations: 15})
	agent.toolSearchMode = "auto"
	agent.toolSearchMinSavings = -1 // these tests are about tool_search behaviour, not the engagement threshold
	agent.toolSearch = newToolSearchStore()
	agent.skipPerms = true
	sess := &session.Session{}
	var out strings.Builder

	history, err := agent.Run(context.Background(), nil, "delete the file", &out, sess, nil)
	if err != nil {
		t.Fatalf("Run returned error: %v", err)
	}
	if *requests < 4 {
		t.Fatalf("expected the turn to continue past the held call and its retry to a final response, got %d requests", *requests)
	}
	if _, statErr := os.Stat(victim); !os.IsNotExist(statErr) {
		t.Errorf("the identical re-call after the hold must execute (teach-inline), but %s still exists", victim)
	}
	joined := ""
	for _, m := range history {
		joined += m.Content + "\n"
	}
	if strings.Contains(joined, "[turn terminated") {
		t.Errorf("the doom-loop gate must not fire on a held retry plus one post-execution repeat, got %q", joined[max(0, len(joined)-300):])
	}
	if !strings.Contains(joined, "done") {
		t.Errorf("expected a normal final response, got %q", joined[max(0, len(joined)-200):])
	}
}
