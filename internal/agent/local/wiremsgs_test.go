package local

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

func TestWireMessages_NoMidSystemIsIdentity(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "a"},
		{Role: "user", Content: "b"}, // already adjacent: must stay as is
		{Role: "assistant", Content: "c"},
	}
	got := wireMessages(msgs)
	if !reflect.DeepEqual(got, msgs) {
		t.Fatalf("messages without a non-leading system must pass through unchanged, got %+v", got)
	}
	if &got[0] != &msgs[0] {
		t.Error("expected the input slice back, not a copy, when nothing needs rewriting")
	}
}

func TestWireMessages_DemotesAndMerges(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "first request"},
		{Role: "system", Content: "[milk] summary"},
		{Role: "system", Content: "[mimo called bash(ls)]"},
		{Role: "assistant", Content: "done"},
		{Role: "system", Content: "[milk] note"},
		{Role: "user", Content: "next prompt"},
	}
	got := wireMessages(msgs)

	roles := rolesOf(got)
	if want := []string{"system", "user", "assistant", "user"}; !equalStrings(roles, want) {
		t.Fatalf("roles = %v, want %v", roles, want)
	}
	if want := "first request\n\n[milk] summary\n\n[mimo called bash(ls)]"; got[1].Content != want {
		t.Errorf("merged content = %q, want %q", got[1].Content, want)
	}
	if want := "[milk] note\n\nnext prompt"; got[3].Content != want {
		t.Errorf("merged content = %q, want %q", got[3].Content, want)
	}
	for i := 1; i < len(got); i++ {
		if got[i].Role == "system" {
			t.Errorf("message %d is still a system message", i)
		}
	}
}

func TestWireMessages_SummaryDirectlyAfterSystemPrompt(t *testing.T) {
	// compactForPayloadSize replaces the first prior user message, so the
	// summary can sit at index 1, right behind the system prompt.
	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "system", Content: "[Summary of earlier conversation]"},
		{Role: "user", Content: "current prompt"},
	}
	got := wireMessages(msgs)
	if want := []string{"system", "user"}; !equalStrings(rolesOf(got), want) {
		t.Fatalf("roles = %v, want %v", rolesOf(got), want)
	}
	if want := "[Summary of earlier conversation]\n\ncurrent prompt"; got[1].Content != want {
		t.Errorf("content = %q, want %q", got[1].Content, want)
	}
}

func TestWireMessages_DoesNotMutateInputOrMergeAcrossStructure(t *testing.T) {
	img := []ContentPart{{Type: "text", Text: "look"}, {Type: "image_url"}}
	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "system", Content: "[milk] note"},
		{Role: "user", Content: "see image", ContentParts: img},
		{Role: "assistant", ToolCalls: []toolCall{{ID: "t1", Function: toolCallFunction{Name: "bash"}}}},
		{Role: "tool", Content: "out", ToolCallID: "t1"},
		{Role: "system", Content: "[milk] after tool"},
	}
	orig := append([]Message(nil), msgs...)
	got := wireMessages(msgs)

	if !reflect.DeepEqual(msgs, orig) {
		t.Fatal("wireMessages modified its input")
	}
	// The multipart user message is never merged into; the demoted note stays
	// its own user message in front of it. The trailing note follows a tool
	// result, so it is a plain user message of its own.
	if want := []string{"system", "user", "user", "assistant", "tool", "user"}; !equalStrings(rolesOf(got), want) {
		t.Fatalf("roles = %v, want %v", rolesOf(got), want)
	}
	if len(got[2].ContentParts) != 2 {
		t.Error("multipart message lost its content parts")
	}
}

// The encoding hook must leave requests without a mid-conversation system
// message byte-identical (prompt-cache prefixes depend on it) and must change
// nothing but the messages otherwise.
func TestChatRequestMarshal_UnchangedWithoutMidSystem(t *testing.T) {
	req := chatRequest{
		Model:     "m",
		Messages:  []Message{{Role: "system", Content: "s"}, {Role: "user", Content: "u"}},
		Stream:    true,
		MaxTokens: 1,
	}
	got, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	type plain chatRequest
	want, err := json.Marshal(plain(req))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(want) {
		t.Errorf("marshal changed for a request with nothing to rewrite:\n got %s\nwant %s", got, want)
	}
}

func TestChatRequestMarshal_RewritesMidSystem(t *testing.T) {
	req := chatRequest{
		Model: "m",
		Messages: []Message{
			{Role: "system", Content: "s"},
			{Role: "user", Content: "u"},
			{Role: "system", Content: "[milk] note"},
		},
	}
	body, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var back struct {
		Messages []struct{ Role, Content string } `json:"messages"`
	}
	if err := json.Unmarshal(body, &back); err != nil {
		t.Fatal(err)
	}
	if len(back.Messages) != 2 || back.Messages[1].Role != "user" || back.Messages[1].Content != "u\n\n[milk] note" {
		t.Errorf("unexpected wire messages: %+v", back.Messages)
	}
	// The caller's slice is untouched.
	if req.Messages[2].Role != "system" {
		t.Error("marshal mutated the request's messages")
	}
}

// End to end: what a strict-template server actually receives from a streamed
// turn has a system message only first. (No payload trim here on purpose: a
// trim would drop the prior turn together with its notes and prove nothing.)
func TestStreamCompletion_StrictTemplateSeesOnlyLeadingSystem(t *testing.T) {
	var gotBody []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotBody, _ = io.ReadAll(r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	agent := New(srv.URL, "test-model")

	big := strings.Repeat("x", 500)
	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "earlier prompt"},
		{Role: "assistant", Content: "earlier answer"},
		{Role: "system", Content: "[milk] middle of the conversation omitted"},
		{Role: "system", Content: "[other called read_file(a.go)]"},
		{Role: "user", Content: "the actual task"},
	}
	for i := range 3 {
		msgs = append(msgs,
			Message{Role: "assistant", ToolCalls: []toolCall{{ID: fmt.Sprintf("tc%d", i), Function: toolCallFunction{Name: "read_file"}}}},
			Message{Role: "tool", Content: big, ToolCallID: fmt.Sprintf("tc%d", i)},
		)
	}

	var out strings.Builder
	if _, _, _, _, _, err := agent.streamCompletion(context.Background(), msgs, nil, &out, 5); err != nil {
		t.Fatalf("streamCompletion: %v", err)
	}

	var req struct {
		Messages []struct {
			Role string `json:"role"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(gotBody, &req); err != nil {
		t.Fatalf("decode request body: %v", err)
	}
	if len(req.Messages) == 0 || req.Messages[0].Role != "system" {
		t.Fatalf("first message must stay the system prompt, got %+v", req.Messages)
	}
	for i, m := range req.Messages[1:] {
		if m.Role == "system" {
			t.Errorf("message %d on the wire is a system message — a strict chat template would reject the request", i+1)
		}
	}
}
