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

// heldCallRetryServer emits the identical delete_file call on requests 1
// and 2, then finishes. The identical second call is the teach-inline
// refusal's prescribed re-call — it must execute, not be eaten by the
// duplicate-tool-call detector.
func heldCallRetryServer(victim string) (*httptest.Server, *int32) {
	var requests int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&requests, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		if count <= 2 {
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

// TestHeldCallRetryExecutesWithoutDuplicateLoop pins the issue #480 probe
// root cause (the gemma discovery runs terminated 3/3 turns): a held
// (corrective soft) dispatch never ran the tool, so its identical re-call
// is the designed next step — but the loop detectors treated the held key
// as "already executed with the same arguments", nudged and skipped the
// re-call, and the consecutive-identical-batch streak then terminated the
// turn as a runaway. Held calls must leave no duplicate evidence and must
// reset the doom-loop streak.
func TestHeldCallRetryExecutesWithoutDuplicateLoop(t *testing.T) {
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv, requests := heldCallRetryServer(victim)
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
	if *requests < 3 {
		t.Fatalf("expected the turn to continue past the held call to a final response, got %d requests", *requests)
	}

	// The 2nd identical call must have EXECUTED: the victim is gone.
	if _, statErr := os.Stat(victim); !os.IsNotExist(statErr) {
		t.Errorf("the identical re-call after the hold must execute (teach-inline), but %s still exists", victim)
	}

	// The turn must complete normally — no doom-loop termination and no
	// duplicate-loop nudge (the call was never executed before, so the
	// "you already executed this" nudge is factually wrong).
	joined := ""
	for _, m := range history {
		joined += m.Content + "\n"
	}
	if strings.Contains(joined, "[turn terminated") {
		t.Errorf("the held-call retry must not trip the doom-loop gate, got %q", joined[max(0, len(joined)-300):])
	}
	if strings.Contains(joined, "repeated a tool call you already executed") {
		t.Error("the duplicate-loop nudge must not fire on a held call's identical re-call")
	}
	if !strings.Contains(joined, "did not run") {
		t.Error("history must contain the teach-inline hold message")
	}
	if !strings.Contains(joined, "done") {
		t.Errorf("expected a normal final response, got %q", joined[max(0, len(joined)-200):])
	}
}
