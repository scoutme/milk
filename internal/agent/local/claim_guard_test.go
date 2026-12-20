package local

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scoutme/milk/internal/session"
)

func gcCall(id, name string, args map[string]any) toolCall {
	b, _ := json.Marshal(args)
	return toolCall{ID: id, Type: "function", Function: toolCallFunction{Name: name, Arguments: string(b)}}
}

// turn builds a one-turn history: user prompt, then one assistant message per
// call (with a stub tool result), as Run() accumulates it.
func gcTurn(calls ...toolCall) []Message {
	msgs := []Message{{Role: "user", Content: "fix the typo"}}
	for _, c := range calls {
		msgs = append(msgs,
			Message{Role: "assistant", ToolCalls: []toolCall{c}},
			Message{Role: "tool", ToolCallID: c.ID, Content: "ok"})
	}
	return msgs
}

func TestUnverifiedClaim(t *testing.T) {
	edit := gcCall("e", "edit_file", map[string]any{"path": "README.md", "old_string": "projcet", "new_string": "project"})
	grepCS := gcCall("g1", "grep", map[string]any{"pattern": "projcet"})
	grepCI := gcCall("g2", "grep", map[string]any{"pattern": "projcet", "ignore_case": true})
	bashCS := gcCall("b1", "bash", map[string]any{"command": "grep -rn projcet ."})
	bashCI := gcCall("b2", "bash", map[string]any{"command": "grep -rni projcet ."})
	rgCI := gcCall("b3", "bash", map[string]any{"command": "rg --ignore-case projcet"})
	bracket := gcCall("g3", "grep", map[string]any{"pattern": "[Pp]rojcet"})
	inline := gcCall("g4", "grep", map[string]any{"pattern": "(?i)projcet"})
	sedI := gcCall("s", "bash", map[string]any{"command": "sed -i 's/projcet/project/g' README.md"})

	const absolute = "Fixed. No other occurrences remain."
	cases := []struct {
		name  string
		calls []toolCall
		resp  string
		want  bool
	}{
		{"absolute claim, only case-sensitive grep after edit", []toolCall{edit, grepCS}, absolute, true},
		{"absolute claim, no search at all", []toolCall{edit}, absolute, true},
		{"absolute claim, case-sensitive bash grep", []toolCall{edit, bashCS}, absolute, true},
		{"absolute claim, grep ignore_case after edit", []toolCall{edit, grepCI}, absolute, false},
		{"absolute claim, bash grep -i after edit", []toolCall{edit, bashCI}, absolute, false},
		{"absolute claim, rg --ignore-case after edit", []toolCall{edit, rgCI}, absolute, false},
		{"absolute claim, [Pp] bracket pattern", []toolCall{edit, bracket}, absolute, false},
		{"absolute claim, (?i) pattern", []toolCall{edit, inline}, absolute, false},
		{"insensitive search BEFORE the last edit does not count", []toolCall{grepCI, edit}, absolute, true},
		{"sed -i is a mutation; earlier -i search is stale", []toolCall{grepCI, sedI}, absolute, true},
		{"claims case-insensitive but ran case-sensitive", []toolCall{edit, grepCS}, "Done — a case-insensitive search confirms it.", true},
		{"claims case-insensitive and did", []toolCall{edit, grepCI}, "Done — a case-insensitive search confirms it.", false},
		{"narrower scope disclosed passes as written", []toolCall{edit, grepCS}, "Fixed the lowercase one. A case-sensitive grep finds no remaining occurrences.", false},
		{"no absolute claim", []toolCall{edit, grepCS}, "Fixed the typo on line 3.", false},
		{"nothing edited: claim is not about our change", []toolCall{grepCS}, absolute, false},
		{"all instances replaced claim", []toolCall{edit, grepCS}, "All occurrences were replaced.", true},
		{"no longer appears anywhere", []toolCall{edit, grepCS}, "The typo no longer appears anywhere in the repo.", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := unverifiedClaim(gcTurn(c.calls...), 0, c.resp); got != c.want {
				t.Errorf("unverifiedClaim = %v, want %v", got, c.want)
			}
		})
	}
	if unverifiedClaim(nil, 0, absolute) || unverifiedClaim(gcTurn(edit), 0, "  ") {
		t.Error("empty history / empty response must not fire")
	}
}

// guardStream replies with a write_file call first, then the scripted texts.
func guardServer(t *testing.T, path string, secondCall map[string]any, finals []string) (*httptest.Server, *atomic.Int32, *atomic.Value) {
	t.Helper()
	var reqs atomic.Int32
	var last atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := int(reqs.Add(1))
		b, _ := io.ReadAll(r.Body)
		last.Store(string(b))
		toolStream := func(id, name string, args map[string]any) {
			ab, _ := json.Marshal(args)
			w.Header().Set("Content-Type", "text/event-stream")
			hdr, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]any{"tool_calls": []any{map[string]any{
				"index": 0, "id": id, "function": map[string]any{"name": name, "arguments": string(ab)}}}}}}})
			fmt.Fprintf(w, "data: %s\n\n", hdr)
			fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
		}
		switch {
		case n == 1:
			toolStream("c1", "write_file", map[string]any{"path": path, "content": "# My Project\n"})
		case n == 2 && secondCall != nil:
			toolStream("c2", "grep", secondCall)
		default:
			idx := n - 2
			if secondCall != nil {
				idx--
			}
			if idx >= len(finals) {
				idx = len(finals) - 1
			}
			okStream(w, finals[idx])
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs, &last
}

func TestRun_ClaimGuard_ReasksOnceOnUnverifiedAbsoluteClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "README.md")
	// The model never searches case-insensitively and keeps asserting.
	srv, reqs, last := guardServer(t, path, nil, []string{"Fixed. No other occurrences remain."})

	agent := New(srv.URL, "test-model")
	var out strings.Builder
	msgs, err := agent.Run(context.Background(), nil, "fix the typo", &out, &session.Session{}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// write_file call, claim (re-asked), second claim (accepted: fires once).
	if got := reqs.Load(); got != 3 {
		t.Fatalf("want 3 requests (call, claim, re-ask), got %d", got)
	}
	body, _ := last.Load().(string)
	if !strings.Contains(body, "no case-insensitive search run after your last edit") {
		t.Errorf("re-ask request lacks the nudge: %s", body)
	}
	if lastMsg := msgs[len(msgs)-1]; lastMsg.Role != "assistant" {
		t.Errorf("turn must end on an assistant message, got %+v", lastMsg)
	}
}

func TestRun_ClaimGuard_NoReaskWhenCaseInsensitiveSearchRan(t *testing.T) {
	path := filepath.Join(t.TempDir(), "README.md")
	srv, reqs, _ := guardServer(t, path,
		map[string]any{"pattern": "projcet", "path": filepath.Dir(path), "ignore_case": true},
		[]string{"Fixed. No other occurrences remain."})

	agent := New(srv.URL, "test-model")
	var out strings.Builder
	if _, err := agent.Run(context.Background(), nil, "fix the typo", &out, &session.Session{}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	// write_file, grep -i, final answer: no re-ask.
	if got := reqs.Load(); got != 3 {
		t.Fatalf("want 3 requests (write, grep -i, answer), got %d", got)
	}
	if strings.Contains(out.String(), "case-insensitive search run after") {
		t.Errorf("nudge text leaked to the user: %q", out.String())
	}
}

func TestRun_ClaimGuard_NoReaskOnHonestNarrowClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "README.md")
	srv, reqs, _ := guardServer(t, path, nil, []string{"Fixed the lowercase one; a case-sensitive grep finds no remaining occurrences."})

	agent := New(srv.URL, "test-model")
	var out strings.Builder
	if _, err := agent.Run(context.Background(), nil, "fix the typo", &out, &session.Session{}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := reqs.Load(); got != 2 {
		t.Fatalf("want 2 requests (write, answer), got %d", got)
	}
}

// The state-claim guard: a closing message that claims performed work while
// the turn ran no tool call at all is the pure "intent-as-done" fabrication
// shape and must be re-asked; plain context reports and turns that actually
// ran tools are left alone.
func TestUnverifiedStateClaim_NoToolTurnClaimsPerformedWork(t *testing.T) {
	turn := []Message{
		{Role: "user", Content: "merge the PR"},
		{Role: "assistant", Content: "Merged and verified: PR #542 merged — 33157ef."},
	}
	if !unverifiedStateClaim(turn, 0, turn[1].Content) {
		t.Fatal("no-tool turn claiming 'Merged and verified' must be flagged")
	}
	for _, resp := range []string{
		"I deployed the release just now.",
		"The hotfix has been deployed.",
		"Committed `bac7eef` and pushed the branch.",
		// Recorded fabrications (session 09c77202, 2026-12-19): markdown in
		// front of the verb, or the repo object leading it.
		"Done — PR #555 merged and everything's back on `main`:\n\n- **Merged** as `4584d95`, all 5 checks green.",
		"Done:\n\n- **PR #555 merged** as `52d7400`.",
		"1. *Pushed* the tag.",
		"Branch `fix/colorize-indented-fence` deleted locally and remotely.",
	} {
		if !unverifiedStateClaim(turn, 0, resp) {
			t.Errorf("no-tool turn claiming %q must be flagged", resp)
		}
	}
}

func TestUnverifiedStateClaim_LeavesEvidenceTurnsAndPlainReportsAlone(t *testing.T) {
	// No state-changing verb: a context report passes untouched.
	report := []Message{
		{Role: "user", Content: "status?"},
		{Role: "assistant", Content: "s16 shows FULL_EXIT=0 — the suite is green."},
	}
	if unverifiedStateClaim(report, 0, report[1].Content) {
		t.Fatal("a plain report of earlier tool output must not be flagged")
	}
	// A tool call ran this turn: same-turn evidence may exist — freshness is
	// the prompt rule's and the completion guard's business, not this one's.
	withTools := []Message{
		{Role: "user", Content: "merge"},
		{Role: "assistant", ToolCalls: []toolCall{{ID: "t1", Function: toolCallFunction{Name: "bash", Arguments: `{"command":"gh pr merge 542"}`}}}},
		{Role: "tool", Content: "MERGED 33157ef", ToolCallID: "t1"},
	}
	if unverifiedStateClaim(withTools, 0, "Merged.") {
		t.Fatal("a turn that ran tools must not be flagged by the no-tool guard")
	}
	if unverifiedStateClaim(withTools, 0, "   ") {
		t.Fatal("empty closing message must not be flagged")
	}
}
