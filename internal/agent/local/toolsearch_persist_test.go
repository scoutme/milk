package local

import (
	"context"
	"strings"
	"testing"
)

// Cross-process load persistence (issue #480 follow-up): the eval milk-tui
// adapter runs one milk subprocess per turn, so the in-memory loaded set
// died with the process — turn 2 re-refused tools turn 1 had taught ("it is
// now loaded" contradicted one turn later), which taught small models that
// refusals are terminal ("gives up rather than loading"). These tests pin
// the marker → seedFromHistory round trip that makes the loaded set live as
// long as the session.

func TestSeedLoadedFromHistory(t *testing.T) {
	s := newToolSearchStore()
	s.seedFromHistory([]Message{
		{Role: "user", Content: "loaded_tools: not_a_tool_result"},
		{Role: "tool", Content: "{\"error\":\"delete_file did not run. ...\\nloaded_tools: delete_file\"}"},
		{Role: "tool", Content: "{\"output\":\"Loaded 2 tools:\\n...\\nloaded_tools: export_session,get_context_stats\"}"},
		{Role: "tool", Content: "{\"output\":\"ordinary result without a marker\"}"},
		{Role: "assistant", Content: "loaded_tools: assistant_text_must_not_seed"},
	})
	for _, n := range []string{"delete_file", "export_session", "get_context_stats"} {
		if !s.has(n) {
			t.Errorf("seed must mark %s loaded", n)
		}
	}
	if s.has("not_a_tool_result") || s.has("assistant_text_must_not_seed") {
		t.Error("only tool-role messages may seed the loaded set")
	}
	if s.has("plain_result_tool") {
		t.Error("tool results without markers must not seed")
	}
}

func TestSeedLoadedFromHistoryIdempotent(t *testing.T) {
	s := newToolSearchStore()
	msgs := []Message{{Role: "tool", Content: "loaded_tools: delete_file"}}
	s.seedFromHistory(msgs)
	s.seedFromHistory(msgs)
	if s.loads != 1 {
		t.Errorf("repeated seeding must not double-count loads, got %d", s.loads)
	}
}

// TestCorrectiveRepetitionEscalates: byte-identical corrective results feed
// identical-call loops (the doom-loop shape seen on gemma-4-E4B). The second
// identical corrective must escalate and differ from the first.
func TestCorrectiveRepetitionEscalates(t *testing.T) {
	ctx := context.Background()
	a := tsAgent()
	entries := []map[string]any{tsFullEntry("web_fetch", "Fetch a URL.", tsStringParam("url"))}
	_, rt := a.applyToolSearch(entries, entries, nil, "")
	bad := toolCall{ID: "c", Function: toolCallFunction{Name: "web_fetch", Arguments: `{"bogus":1}`}}
	out1, _ := a.interceptToolSearch(ctx, rt, bad)
	out2, _ := a.interceptToolSearch(ctx, rt, bad)
	t1 := tsToolResultText(t, out1.msg.Content)
	t2 := tsToolResultText(t, out2.msg.Content)
	if strings.Contains(t1, "ATTEMPT 2") {
		t.Error("the first corrective must not carry an attempt escalation")
	}
	if !strings.Contains(t2, "ATTEMPT 2") {
		t.Errorf("the second identical corrective must escalate, got %q", t2)
	}
	if t1 == t2 {
		t.Error("repeated corrective results must vary — identical results feed loops")
	}
	// A different call is attempt 1 again (per call key, not global).
	out3, _ := a.interceptToolSearch(ctx, rt, toolCall{ID: "d", Function: toolCallFunction{Name: "web_fetch", Arguments: `{"other":2}`}})
	if strings.Contains(tsToolResultText(t, out3.msg.Content), "ATTEMPT 2") {
		t.Error("the escalation counter must be per call key")
	}
}

// TestToolSearchRepeatQueryEscalates: the same search query twice must not
// return byte-identical text — the second answer points at calling instead.
func TestToolSearchRepeatQueryEscalates(t *testing.T) {
	ctx := context.Background()
	a := tsAgent()
	entries := []map[string]any{tsFullEntry("mcp__srv__widget", "Widget frobnicator.", tsStringParam("id"))}
	_, rt := a.applyToolSearch(entries, entries, nil, "")
	tc := toolCall{ID: "s", Function: toolCallFunction{Name: "tool_search", Arguments: `{"query":"widget"}`}}
	out1, _ := a.interceptToolSearch(ctx, rt, tc)
	out2, _ := a.interceptToolSearch(ctx, rt, tc)
	t1 := tsToolResultText(t, out1.msg.Content)
	t2 := tsToolResultText(t, out2.msg.Content)
	if strings.Contains(t1, "already ran this exact search") {
		t.Error("the first search must not carry the repeat note")
	}
	if !strings.Contains(t2, "attempt 2") || !strings.Contains(t2, "CALL one of them now") {
		t.Errorf("the repeated search must escalate toward calling, got %q", t2)
	}
	if t1 == t2 {
		t.Error("repeated search results must vary")
	}
}

// TestRefusalGuidanceLeads: the refusal must lead with the actionable
// outcome (call again → executes), not the prohibition — a 4B model read
// "must not run" and gave up instead of re-calling. Plus the persistence
// marker so the next process does not re-refuse.
func TestRefusalGuidanceLeads(t *testing.T) {
	ctx := context.Background()
	a := tsAgent()
	entries := []map[string]any{tsFullEntry("delete_file", "Delete a file from disk.", tsStringParam("path"))}
	_, rt := a.applyToolSearch(entries, entries, nil, "")
	out, handled := a.interceptToolSearch(ctx, rt, toolCall{ID: "c", Function: toolCallFunction{Name: "delete_file", Arguments: `{"path":"x"}`}})
	if !handled {
		t.Fatal("an unloaded mutating call must be intercepted")
	}
	txt := tsToolResultText(t, out.msg.Content)
	if !strings.HasPrefix(txt, "delete_file did not run.") {
		t.Errorf("the refusal must lead with the actionable outcome, got %q", txt)
	}
	if !strings.Contains(txt, "call delete_file again") || !strings.Contains(txt, "will execute") {
		t.Errorf("the refusal must say the re-call will execute, got %q", txt)
	}
	if !strings.Contains(txt, "loaded_tools: delete_file") {
		t.Errorf("the refusal must carry the persistence marker, got %q", txt)
	}
}

// TestLoadedMarkerRoundtrip: append-then-parse through real toolResult JSON
// (the marker rides inside the error/output string where newlines are
// JSON-escaped).
func TestLoadedMarkerRoundtrip(t *testing.T) {
	escaped := toolResult{Error: "body\n" + loadedToolsMarkerPrefix + " delete_file,export_session"}.String()
	got := parseLoadedTools(escaped)
	if len(got) != 2 || got[0] != "delete_file" || got[1] != "export_session" {
		t.Errorf("parseLoadedTools(%q) = %v", escaped, got)
	}
	plain := toolResult{Output: "no marker here"}.String()
	if got := parseLoadedTools(plain); got != nil {
		t.Errorf("no marker must parse to nothing, got %v", got)
	}
}
