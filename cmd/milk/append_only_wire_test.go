package main

// Wire-level test for the append-only history projection (ADR-0112).
//
// Providers that cache by prefix only hit when a request extends one sent
// earlier; MiMo's cache, measured, gives 0 cached tokens to a request that
// merely shares a prefix with an earlier one. So the request that opens turn
// N+1 must start with every message of the request that ended turn N, byte
// for byte, followed by turn N's final reply. This drives real turns of a real
// local agent against a scripted server that streams reasoning, and checks
// that property on the captured bodies.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/session"
)

// reasoningScriptServer answers a user message containing "read" with a
// read_file call and anything else with text; every reply streams
// reasoning_content first, as thinking models do.
type reasoningScriptServer struct {
	mu       sync.Mutex
	messages [][]json.RawMessage
	tools    [][]string // tool names per request
	readPath string
}

func (s *reasoningScriptServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Messages []json.RawMessage `json:"messages"`
			Tools    []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		names := make([]string, 0, len(req.Tools))
		for _, t := range req.Tools {
			names = append(names, t.Function.Name)
		}
		s.mu.Lock()
		s.messages = append(s.messages, req.Messages)
		s.tools = append(s.tools, names)
		n := len(s.messages)
		s.mu.Unlock()
		wantTool := false
		if k := len(req.Messages); k > 0 {
			var last struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			}
			_ = json.Unmarshal(req.Messages[k-1], &last)
			wantTool = last.Role == "user" && strings.Contains(last.Content, "read")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		chunk := func(delta map[string]any, finish any) {
			b, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": delta, "finish_reason": finish}}})
			fmt.Fprintf(w, "data: %s\n\n", b)
		}
		chunk(map[string]any{"reasoning_content": fmt.Sprintf("thinking about request %d", n)}, nil)
		if wantTool {
			args, _ := json.Marshal(map[string]any{"path": s.readPath})
			chunk(map[string]any{"tool_calls": []map[string]any{{
				"index": 0, "id": fmt.Sprintf("call_%d", n), "type": "function",
				"function": map[string]any{"name": "read_file", "arguments": string(args)},
			}}}, "tool_calls")
		} else {
			chunk(map[string]any{"content": fmt.Sprintf("reply %d", n)}, "stop")
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
}

var appendOnlyTurns = []string{
	"read the notes file",
	"thanks — what did it say?",
	"read it once more",
	"read it a third time",
	"summarize everything",
}

// runScriptedTurns runs appendOnlyTurns through runPrimary against a
// reasoningScriptServer and returns the server and each turn's first request
// index.
func runScriptedTurns(ctx context.Context, t *testing.T, ac config.AgentConfig, mem *memory.Store) (*reasoningScriptServer, []int, *session.Session) {
	t.Helper()
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	dir := t.TempDir()
	notes := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(notes, []byte("alpha\nbeta\ngamma\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	srv := &reasoningScriptServer{readPath: notes}
	ts := httptest.NewServer(srv.handler())
	t.Cleanup(ts.Close)
	ac.URL = ts.URL
	cfg := config.Config{Agent: ac.Name, Agents: []config.AgentConfig{ac}}
	agent := local.NewFromConfig(ac).WithSkipPermissions(true)
	runner := newLocalRunner(agent, ac.Name)
	sess := &session.Session{CWD: dir}

	var firsts []int // index of each turn's first request
	var out strings.Builder
	for _, p := range appendOnlyTurns {
		srv.mu.Lock()
		firsts = append(firsts, len(srv.messages))
		srv.mu.Unlock()
		if err := runPrimary(ctx, cfg, sess, runner, nil, mem, p, &out, nil, nil, nil, nil); err != nil {
			t.Fatalf("runPrimary(%q): %v", p, err)
		}
	}
	return srv, firsts, sess
}

// checkAppendOnly asserts each turn's first request extends the previous
// turn's last request, followed by that turn's final reply — without its
// reasoning (ADR-0115: the reply was output, never part of a request, so the
// prefix still matches; replaying its reasoning taught claims without calls).
func checkAppendOnly(t *testing.T, srv *reasoningScriptServer, firsts []int, sess *session.Session) {
	t.Helper()
	srv.mu.Lock()
	reqs := srv.messages
	srv.mu.Unlock()
	turns := appendOnlyTurns

	canon := func(raw json.RawMessage) string {
		var v any
		_ = json.Unmarshal(raw, &v)
		b, _ := json.Marshal(v)
		return string(b)
	}
	for k := 1; k < len(turns); k++ {
		prev, next := reqs[firsts[k]-1], reqs[firsts[k]]
		if len(next) <= len(prev) {
			t.Fatalf("turn %d: first request has %d messages, previous turn's last %d", k, len(next), len(prev))
		}
		for i := range prev {
			if a, b := canon(prev[i]), canon(next[i]); a != b {
				t.Fatalf("turn %d: request diverges from the previous turn's last request at message %d/%d\nprev: %.240s\nnext: %.240s",
					k, i, len(prev), a, b)
			}
		}
		// The message right after is the previous turn's final reply,
		// replayed without the reasoning it was streamed with.
		var reply struct {
			Role      string `json:"role"`
			Content   string `json:"content"`
			Reasoning string `json:"reasoning_content"`
		}
		_ = json.Unmarshal(next[len(prev)], &reply)
		if reply.Role != "assistant" || !strings.HasPrefix(reply.Content, "reply ") || reply.Reasoning != "" {
			t.Errorf("turn %d: message after the previous request must be its final reply without reasoning, got %s", k, canon(next[len(prev)]))
		}
	}
	for _, turn := range sess.History {
		if turn.Role == session.RoleUser && strings.Contains(turn.Content, "<milk-context>") {
			t.Errorf("persisted user Content must stay clean (Sent carries the wire copy), got %.80q", turn.Content)
		}
	}
}

func TestNextTurnRequestExtendsPreviousTurnRequest(t *testing.T) {
	for _, layout := range []string{"stable", "classic"} {
		t.Run(layout, func(t *testing.T) {
			ac := config.AgentConfig{Name: "primary", Model: "m", PromptLayout: layout, ContextWindowTokens: 1 << 26}
			srv, firsts, sess := runScriptedTurns(context.Background(), t, ac, nil)
			checkAppendOnly(t, srv, firsts, sess)
		})
	}
}

// TestSmallWindowWire pins the small context profile (ADR-0113) on the wire:
// a 32K-token window with no escalation agent, run headless, sends the lean
// prompt with memory guidance and the tool_search line (in the system prompt,
// never in a turn's context block), the core and memory tools plus
// tool_search with no stubs for the rest, no escalate or start_workflow, and
// a system prompt that names no tool it does not send. Turn boundaries stay
// append-only.
func TestSmallWindowWire(t *testing.T) {
	ac := config.AgentConfig{Name: "primary", Model: "m", ContextWindowTokens: 32768}
	ctx := withEscalationUnavailable(context.Background())
	mem, err := memory.NewStore(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	srv, firsts, sess := runScriptedTurns(ctx, t, ac, mem)
	checkAppendOnly(t, srv, firsts, sess)

	srv.mu.Lock()
	tools, first := srv.tools[0], srv.messages[0]
	srv.mu.Unlock()
	sent := map[string]bool{}
	for _, n := range tools {
		sent[n] = true
	}
	for _, want := range []string{"bash", "read_file", "edit_file", "grep", "get_memory", "record_memory", "current_need", "tool_search"} {
		if !sent[want] {
			t.Errorf("small profile must send %s; tools = %v", want, tools)
		}
	}
	for _, gone := range []string{"escalate", "start_workflow", "web_fetch", "http_request"} {
		if sent[gone] {
			t.Errorf("small profile must not send %s; tools = %v", gone, tools)
		}
	}
	var sys struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(first[0], &sys); err != nil || sys.Role != "system" {
		t.Fatalf("first message must be the system prompt: %s", first[0])
	}
	if strings.Contains(sys.Content, "escalate") {
		t.Errorf("system prompt mentions escalate with no escalation path:\n%s", sys.Content)
	}
	if !strings.Contains(sys.Content, "Use tool_search(query)") {
		t.Errorf("small profile carries the tool_search line in the system prompt:\n%s", sys.Content)
	}
	var user struct {
		Content string `json:"content"`
	}
	_ = json.Unmarshal(first[len(first)-1], &user)
	if !strings.HasPrefix(user.Content, appendOnlyTurns[0]) {
		t.Errorf("small profile: the user's text leads its message, any <milk-context> block follows; got %.200q", user.Content)
	}
	for _, raw := range first[1:] {
		if strings.Contains(string(raw), "tools deferred") {
			t.Errorf("small profile must not repeat the tool_search line in a turn's context block: %.200s", raw)
		}
	}
	if !strings.Contains(sys.Content, "call current_need with a one-sentence summary") {
		t.Errorf("small profile carries the one-line current_need rule; system prompt:\n%s", sys.Content)
	}
	if !strings.Contains(sys.Content, "get_memory") {
		t.Errorf("small profile keeps the memory guidance; system prompt:\n%s", sys.Content)
	}
	// Pin guard: every tool this setup registers (the full set, as sent with
	// tool_search off) that the prompt names must be on the wire, not behind
	// tool_search.
	full := ac
	full.ToolSearch = "off"
	fsrv, _, _ := runScriptedTurns(ctx, t, full, mem)
	fsrv.mu.Lock()
	registered := fsrv.tools[0]
	fsrv.mu.Unlock()
	if len(registered) <= len(tools) {
		t.Fatalf("full tool set (%d) should exceed the small profile's (%d)", len(registered), len(tools))
	}
	for _, n := range registered {
		if regexp.MustCompile(`\b`+n+`\b`).MatchString(sys.Content) && !sent[n] {
			t.Errorf("system prompt names %s, which is registered but not on the wire", n)
		}
	}
	t.Logf("tools (%d of %d): %v; system prompt %d bytes", len(tools), len(registered), tools, len(sys.Content))
}
