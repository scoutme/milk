package local

// Coverage for the layered reduction ladder's request-assembly block in
// runToolLoop (issue #236): when reductionLevel reports pressure, the
// request that goes on the wire must be the REDUCED one — stepped-down
// system prompt, compacted tool schemas, and the user message's optional
// <milk-context> block swapped for the reduced variant. The block is hard
// to reach through the estimate-triggered tests (the token compaction fires
// first and absorbs the pressure), so these drive runToolLoop directly with
// the ladder already engaged — including the spb == nil shape the
// background-job runner uses (local.go:3413).

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/contextreduce"
	"github.com/scoutme/milk/internal/session"
)

// ladderCaptureServer answers every request with a plain final completion
// (no tool calls — one loop iteration) and records the decoded bodies.
type ladderCaptureServer struct {
	mu   sync.Mutex
	reqs []chatRequest
}

func (s *ladderCaptureServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req chatRequest
		json.Unmarshal(body, &req) //nolint:errcheck
		s.mu.Lock()
		s.reqs = append(s.reqs, req)
		s.mu.Unlock()
		promptTokens := len(body) / 4
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"choices":[{"message":{"content":"done"}}],"usage":{"prompt_tokens":%d,"completion_tokens":5}}`, promptTokens)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprintf(w, `data: {"choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":5}}`+"\n\n", promptTokens)
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
}

func (s *ladderCaptureServer) first(t *testing.T) chatRequest {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.reqs) == 0 {
		t.Fatal("no request reached the server")
	}
	return s.reqs[0]
}

// ladderFixture builds the runToolLoop inputs under pressure the ladder
// cannot ignore: 20KB of user text against a 1000-token denominator is
// pct >= 2000 — above every threshold, so the level is LevelToolsPrune
// deterministically.
func ladderFixture(t *testing.T, srvURL string) (*Agent, *sysPromptBuilder, []Message, []map[string]any) {
	t.Helper()
	agent := New(srvURL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 2}).
		WithMaxPayloadBytes(0).   // byte-payload trim must not pre-empt the ladder
		WithCompactionTrigger(0). // token compaction must not pre-empt the ladder
		WithContextReduction(config.ContextReductionConfig{}, 1000)

	tools := []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "demo",
			"description": "First sentence. Second sentence.",
		},
	}}
	sess := &session.Session{ID: "reduction-ladder"}
	spb := agent.newSystemPromptBuilder(context.Background(), sess, tools)
	fullBlock := "<milk-context>project orientation LONG</milk-context>\n\n"
	reducedBlock := "<milk-context>goal</milk-context>\n\n"
	spb.userBlockFull, spb.userBlockReduced = fullBlock, reducedBlock

	msgs := []Message{
		{Role: "system", Content: spb.render(contextreduce.LevelNone, agent.reductionPolicy)},
		{Role: "user", Content: fullBlock + strings.Repeat("x", 20_000) + " do the thing"},
	}
	return agent, spb, msgs, tools
}

// TestRunToolLoop_ReductionLadder_SendsReducedRequest is the wire-level
// contract: under pressure the outgoing request carries the reduced system
// prompt (not the LevelNone render), the user message with its optional
// context block shed, and compacted tool schemas.
func TestRunToolLoop_ReductionLadder_SendsReducedRequest(t *testing.T) {
	capture := &ladderCaptureServer{}
	ts := httptest.NewServer(capture.handler())
	defer ts.Close()

	agent, spb, msgs, tools := ladderFixture(t, ts.URL)
	wantLevel := agent.reductionLevel(msgs, tools)
	if wantLevel != contextreduce.LevelToolsPrune {
		t.Fatalf("fixture must force LevelToolsPrune, got %v", wantLevel)
	}

	var out strings.Builder
	if _, err := agent.runToolLoop(context.Background(), msgs, tools, &out,
		&session.Session{ID: "reduction-ladder"}, nil, "do the thing", 1, nil, spb); err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}

	req := capture.first(t)
	fullSys := spb.render(contextreduce.LevelNone, agent.reductionPolicy)
	wantSys := spb.render(wantLevel, agent.reductionPolicy)
	if wantSys == fullSys {
		t.Fatal("test proves nothing: reduced render equals the full render")
	}
	if req.Messages[0].Content != wantSys {
		t.Errorf("system message is not the reduced render:\n got %q\nwant %q", req.Messages[0].Content, wantSys)
	}
	if !strings.HasPrefix(req.Messages[1].Content, spb.userBlockReduced) {
		t.Errorf("user message kept the full context block: %q", req.Messages[1].Content)
	}
	if strings.Contains(req.Messages[1].Content, spb.userBlockFull) {
		t.Errorf("user message still carries the full context block: %q", req.Messages[1].Content)
	}
	// LevelToolsPrune compacts schemas: "First sentence. Second sentence."
	// one-lines to "First sentence".
	fn, _ := req.Tools[0]["function"].(map[string]any)
	if got := fn["description"]; got != "First sentence" {
		t.Errorf("tool description not compacted: %q", got)
	}
}

// TestRunToolLoop_ReductionLadder_NilSPB covers the background-job shape
// (runToolLoop called with spb == nil): the system prompt stays untouched
// but the tool-side layers still apply.
func TestRunToolLoop_ReductionLadder_NilSPB(t *testing.T) {
	capture := &ladderCaptureServer{}
	ts := httptest.NewServer(capture.handler())
	defer ts.Close()

	agent, _, msgs, tools := ladderFixture(t, ts.URL)
	if got := agent.reductionLevel(msgs, tools); got == contextreduce.LevelNone {
		t.Fatal("fixture must engage the ladder")
	}

	var out strings.Builder
	if _, err := agent.runToolLoop(context.Background(), msgs, tools, &out,
		&session.Session{ID: "reduction-ladder"}, nil, "do the thing", 1, nil, nil); err != nil {
		t.Fatalf("runToolLoop: %v", err)
	}

	req := capture.first(t)
	if req.Messages[0].Content != msgs[0].Content {
		t.Error("nil spb must send the system prompt untouched")
	}
	fn, _ := req.Tools[0]["function"].(map[string]any)
	if got := fn["description"]; got != "First sentence" {
		t.Errorf("tool description not compacted: %q", got)
	}
}
