package replay

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"time"

	"github.com/scoutme/milk/internal/obs"
)

// Pace controls how fast the server writes its SSE chunks. It delays
// writes only — never the sequence itself.
type Pace struct {
	// Mode is PaceInstant (no delay) or PaceRate (delay per chunk in
	// proportion to CharsPerSec).
	Mode string
	// CharsPerSec is the typing rate used in PaceRate mode.
	CharsPerSec int
}

const (
	PaceInstant = "instant"
	PaceRate    = "rate"
)

// EndMarker is the content of the final stop message served once the
// script is exhausted.
const EndMarker = "[replay: end of recorded session]"

// flatStep is one step paired with the ReplayTurn that owns it, in
// serving order across the whole script.
type flatStep struct {
	turn ReplayTurn
	step Step
}

// Server serves a Script over milk's OpenAI-compatible chat endpoint
// (the path internal/agent/local posts to: /v1/chat/completions). One
// HTTP request consumes exactly one step of the sequence: reasoning
// deltas, content deltas, then either tool_calls + finish_reason
// "tool_calls" (the real client then dispatches those calls — job B
// intercepts the results) or finish_reason "stop".
type Server struct {
	script *Script
	steps  []flatStep
	pace   Pace

	mu      sync.Mutex
	next    int
	curTurn int // turn the sequence is currently serving; -1 = none yet
	al      *align

	ts *httptest.Server
}

// NewServer starts a loopback HTTP server serving script in sequence.
// Call Close when done.
func NewServer(script *Script, pace Pace) *Server {
	if pace.Mode == "" {
		pace.Mode = PaceInstant
	}
	s := &Server{script: script, pace: pace, curTurn: -1, al: newAlign()}
	for _, rt := range script.Turns {
		for _, st := range rt.Steps {
			s.steps = append(s.steps, flatStep{turn: rt, step: st})
		}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/chat/completions", s.handleChat)
	mux.HandleFunc("/chat/completions", s.handleChat)
	// /health answers the agent's availability Ping (GET, status-only) —
	// without it a --replay run fails the startup probe before the first
	// turn. The models seed stays best-effort 404 as on any bare server.
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	s.ts = httptest.NewServer(mux)
	return s
}

// URL is the base URL of the loopback server (point the client's base
// URL here).
func (s *Server) URL() string { return s.ts.URL }

// Close shuts the server down.
func (s *Server) Close() { s.ts.Close() }

// NextIndex is how many steps have been served so far (script position).
func (s *Server) NextIndex() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.next
}

// NewIterator returns the dispatch iterator aligned with this server:
// when take seeks to a prompted turn, the iterator jumps its call
// position to the same turn, so dispatched results always belong to the
// responses being served (the clip's beats are different prompts in one
// process — without this, both walkers drift from the session start).
func (s *Server) NewIterator() *Iterator {
	return &Iterator{calls: s.script.calls, script: s.script, al: s.al, turn: -1}
}

// chatRequest is the incoming OpenAI chat completions request body.
type chatRequest struct {
	Model    string        `json:"model"`
	Messages []chatMessage `json:"messages"`
	Stream   bool          `json:"stream"`
}

type chatMessage struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (s *Server) handleChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req chatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, `{"error":"bad request"}`, http.StatusBadRequest)
		return
	}
	step, end := s.take(lastUserMessage(req.Messages))
	if !req.Stream {
		s.writeSync(w, req, step, end)
		return
	}
	s.writeSSE(w, req, step, end)
}

// take consumes the next step in sequence. Prompt matching does two
// jobs: a request NAMING a recorded turn (the clip's beats are distinct
// prompts in one process) SEEKS the sequence to that turn's first step
// and signals the iterator via the shared align cursor — responses and
// dispatched results then stay aligned per beat. A prompt that matches
// nothing (notices, resume-history prefixes) keeps the current position:
// sequence over assertion, so a replayed session never wedges on drift.
func (s *Server) take(prompt string) (Step, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.script.FindTurn(prompt); j >= 0 {
		// Seek only when the sequence is OUTSIDE the named turn AND that
		// turn isn't the one already being served: follow-ups (same
		// prompt, or an unmatched opener that walked into the turn) must
		// continue, not restart — a repeat would rewind and re-serve the
		// turn forever. A new named beat (the clip) jumps both walkers.
		start := s.script.turnStepStart(j)
		end := s.script.turnStepStart(j + 1)
		if j != s.curTurn && (s.next < start || s.next >= end) {
			s.next = start
			s.al.set(j)
		}
		s.curTurn = j
	}
	if s.next >= len(s.steps) {
		return Step{}, true
	}
	fs := s.steps[s.next]
	s.next++
	s.matchPrompt(fs.turn, prompt)
	return fs.step, false
}

func (s *Server) matchPrompt(rt ReplayTurn, got string) {
	if rt.PromptSent == "" && rt.Prompt == "" {
		return // turn had no preceding kept user prompt
	}
	if got == rt.PromptSent || got == rt.Prompt {
		return
	}
	if strings.TrimSpace(got) == strings.TrimSpace(rt.PromptSent) ||
		strings.TrimSpace(got) == strings.TrimSpace(rt.Prompt) {
		return
	}
	obs.Warn("replay prompt mismatch — serving next step anyway",
		"got", logHead(got), "want_sent", logHead(rt.PromptSent), "want", logHead(rt.Prompt))
}

// logHead truncates a prompt for a log line.
func logHead(s string) string {
	const n = 120
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// lastUserMessage returns the content of the last user message — the
// prompt the client is asking about (tool-loop follow-ups keep the same
// last user message).
func lastUserMessage(msgs []chatMessage) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			return msgs[i].Content
		}
	}
	return ""
}

// writeSSE streams one step as SSE, copying milk-mock's chunk shape:
// one `data:` JSON per delta, `data: [DONE]` terminator.
func (s *Server) writeSSE(w http.ResponseWriter, req chatRequest, step Step, end bool) {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming not supported", http.StatusInternalServerError)
		return
	}
	id := fmt.Sprintf("chatcmpl-replay-%d", time.Now().UnixNano())
	model := req.Model
	if model == "" {
		model = "replay-model"
	}
	send := func(delta map[string]any, finish any, chars int) {
		chunk := map[string]any{
			"id":      id,
			"object":  "chat.completion.chunk",
			"model":   model,
			"choices": []map[string]any{{"index": 0, "delta": delta, "finish_reason": finish}},
		}
		s.paceSleep(chars)
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
		flusher.Flush()
	}

	if end {
		send(map[string]any{"content": EndMarker}, nil, len(EndMarker))
		send(map[string]any{}, "stop", 0)
		fmt.Fprint(w, "data: [DONE]\n\n")
		flusher.Flush()
		return
	}

	// Reasoning first (the client replays it as reasoning_content so the
	// next request extends the recorded cache), then the step's text.
	for _, part := range splitChunks(step.Reasoning) {
		send(map[string]any{"reasoning_content": part}, nil, len(part))
	}
	for _, part := range splitChunks(step.Text) {
		send(map[string]any{"content": part}, nil, len(part))
	}

	if len(step.Calls) > 0 {
		for i, c := range step.Calls {
			send(map[string]any{
				"tool_calls": []map[string]any{{
					"index": i,
					"id":    c.ID,
					"type":  "function",
					"function": map[string]any{
						"name":      c.Name,
						"arguments": c.Args,
					},
				}},
			}, nil, len(c.Args))
		}
		send(map[string]any{}, "tool_calls", 0)
	} else {
		send(map[string]any{}, "stop", 0)
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	flusher.Flush()
}

// writeSync answers a non-streaming request with the same step.
func (s *Server) writeSync(w http.ResponseWriter, req chatRequest, step Step, end bool) {
	model := req.Model
	if model == "" {
		model = "replay-model"
	}
	message := map[string]any{"role": "assistant"}
	finish := "stop"
	switch {
	case end:
		message["content"] = EndMarker
	case len(step.Calls) > 0:
		message["content"] = step.Text
		tcs := make([]map[string]any, 0, len(step.Calls))
		for _, c := range step.Calls {
			tcs = append(tcs, map[string]any{
				"id": c.ID, "type": "function",
				"function": map[string]any{"name": c.Name, "arguments": c.Args},
			})
		}
		message["tool_calls"] = tcs
		finish = "tool_calls"
	default:
		message["content"] = step.Text
	}
	resp := map[string]any{
		"id":      fmt.Sprintf("chatcmpl-replay-%d", time.Now().UnixNano()),
		"object":  "chat.completion",
		"model":   model,
		"choices": []map[string]any{{"index": 0, "message": message, "finish_reason": finish}},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// paceSleep delays a write by the chunk's character count at the
// configured rate. No delay in instant mode.
func (s *Server) paceSleep(chars int) {
	if s.pace.Mode != PaceRate || s.pace.CharsPerSec <= 0 || chars <= 0 {
		return
	}
	secs := float64(chars) / float64(s.pace.CharsPerSec)
	time.Sleep(time.Duration(secs * float64(time.Second)))
}

// splitChunks splits text into delta-sized pieces — whitespace runs stay
// attached as their own piece — so concatenating the pieces reproduces
// the recorded text exactly.
func splitChunks(text string) []string {
	if text == "" {
		return nil
	}
	var out []string
	isSpace := func(b byte) bool { return b == ' ' || b == '\t' || b == '\n' || b == '\r' }
	for i := 0; i < len(text); {
		j := i
		if isSpace(text[i]) {
			for j < len(text) && isSpace(text[j]) {
				j++
			}
		} else {
			for j < len(text) && !isSpace(text[j]) {
				j++
			}
		}
		out = append(out, text[i:j])
		i = j
	}
	return out
}
