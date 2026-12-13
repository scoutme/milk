package local

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"
)

// --- messagesToResponses ---

func TestMessagesToResponses_RoleMessages(t *testing.T) {
	msgs := []Message{
		{Role: "system", Content: "You are helpful."},
		{Role: "user", Content: "hello"},
		{Role: "assistant", Content: "hi"},
	}
	items := messagesToResponses(msgs)
	if len(items) != 3 {
		t.Fatalf("want 3 items, got %d: %+v", len(items), items)
	}
	for i, want := range []struct{ role, content string }{
		{"system", "You are helpful."},
		{"user", "hello"},
		{"assistant", "hi"},
	} {
		if items[i].Role != want.role || items[i].Content != want.content {
			t.Errorf("item[%d]: want role=%q content=%q, got role=%q content=%q",
				i, want.role, want.content, items[i].Role, items[i].Content)
		}
	}
}

func TestMessagesToResponses_ToolCall(t *testing.T) {
	msgs := []Message{
		{
			Role: "assistant",
			ToolCalls: []toolCall{
				{ID: "call1", Type: "function", Function: toolCallFunction{Name: "bash", Arguments: `{"command":"ls"}`}},
			},
		},
	}
	items := messagesToResponses(msgs)
	if len(items) != 1 {
		t.Fatalf("want 1 item (function_call), got %d: %+v", len(items), items)
	}
	got := items[0]
	if got.Type != "function_call" {
		t.Errorf("want type=function_call, got %q", got.Type)
	}
	if got.CallID != "call1" || got.Name != "bash" || got.Arguments != `{"command":"ls"}` {
		t.Errorf("unexpected function_call item: %+v", got)
	}
}

func TestMessagesToResponses_ToolResult(t *testing.T) {
	msgs := []Message{
		{Role: "tool", Content: "ok", ToolCallID: "call1"},
	}
	items := messagesToResponses(msgs)
	if len(items) != 1 {
		t.Fatalf("want 1 item, got %d", len(items))
	}
	got := items[0]
	if got.Type != "function_call_output" {
		t.Errorf("want type=function_call_output, got %q", got.Type)
	}
	if got.CallID != "call1" || got.Output != "ok" {
		t.Errorf("unexpected function_call_output item: %+v", got)
	}
}

func TestMessagesToResponses_AssistantTextAndToolCallBothEmitted(t *testing.T) {
	// An assistant turn can have both text content and tool calls; both must appear.
	msgs := []Message{
		{
			Role:    "assistant",
			Content: "thinking out loud",
			ToolCalls: []toolCall{
				{ID: "c2", Type: "function", Function: toolCallFunction{Name: "read_file", Arguments: `{}`}},
			},
		},
	}
	items := messagesToResponses(msgs)
	if len(items) != 2 {
		t.Fatalf("want 2 items (function_call + message), got %d: %+v", len(items), items)
	}
	if items[0].Type != "function_call" {
		t.Errorf("first item must be function_call, got %q", items[0].Type)
	}
	if items[1].Role != "assistant" || items[1].Content != "thinking out loud" {
		t.Errorf("second item must be assistant text, got %+v", items[1])
	}
}

// --- convertToolsToResponsesFormat ---

func TestConvertToolsToResponsesFormat_FlattensFunction(t *testing.T) {
	tools := []map[string]any{
		{
			"type": "function",
			"function": map[string]any{
				"name":        "bash",
				"description": "Run a shell command",
				"parameters":  map[string]any{"type": "object"},
			},
		},
	}
	result := convertToolsToResponsesFormat(tools)
	if len(result) != 1 {
		t.Fatalf("want 1 tool, got %d", len(result))
	}
	got := result[0]
	if got["type"] != "function" {
		t.Errorf("want type=function, got %q", got["type"])
	}
	if got["name"] != "bash" {
		t.Errorf("want name=bash, got %q", got["name"])
	}
	if got["description"] != "Run a shell command" {
		t.Errorf("want description set, got %q", got["description"])
	}
	// The "function" wrapper key must not appear in the flat result.
	if _, ok := got["function"]; ok {
		t.Error("flat result must not contain a nested 'function' key")
	}
}

func TestConvertToolsToResponsesFormat_NonFunctionPassthrough(t *testing.T) {
	// Entries without a "function" sub-map pass through unchanged.
	tool := map[string]any{"type": "computer", "display_width_px": 1920}
	result := convertToolsToResponsesFormat([]map[string]any{tool})
	if len(result) != 1 {
		t.Fatalf("want 1 tool, got %d", len(result))
	}
	if result[0]["type"] != "computer" {
		t.Errorf("non-function entry must pass through unchanged, got %+v", result[0])
	}
}

// --- scanResponsesSSE ---

func makeSSEScanner(lines ...string) *bufio.Scanner {
	return bufio.NewScanner(strings.NewReader(strings.Join(lines, "\n")))
}

func TestScanResponsesSSE_TextDelta(t *testing.T) {
	scanner := makeSSEScanner(
		`data: {"type":"response.output_text.delta","delta":"hello ","output_index":0}`,
		`data: {"type":"response.output_text.delta","delta":"world","output_index":0}`,
		`data: [DONE]`,
	)
	a := &Agent{}
	det := NewStreamDetector(ToolFormatUnknown)
	var textBuf strings.Builder
	var out strings.Builder
	tcs, prompt, completion, _, err := a.scanResponsesSSE(context.Background(), scanner, det, map[int]*toolCall{}, &textBuf, &out, time.Time{}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tcs) != 0 {
		t.Errorf("want no tool calls, got %d", len(tcs))
	}
	if prompt != 0 || completion != 0 {
		t.Errorf("want zero token counts, got prompt=%d completion=%d", prompt, completion)
	}
	if textBuf.String() != "hello world" {
		t.Errorf("want textBuf=hello world, got %q", textBuf.String())
	}
}

func TestScanResponsesSSE_FunctionCallAssembled(t *testing.T) {
	scanner := makeSSEScanner(
		`data: {"type":"response.output_item.added","output_index":0,"item":{"type":"function_call","call_id":"call_abc","name":"bash"}}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"{\"command\":"}`,
		`data: {"type":"response.function_call_arguments.delta","output_index":0,"delta":"\"ls\"}"}`,
		`data: [DONE]`,
	)
	a := &Agent{}
	det := NewStreamDetector(ToolFormatUnknown)
	tcs, _, _, _, err := a.scanResponsesSSE(context.Background(), scanner, det, map[int]*toolCall{}, &strings.Builder{}, io.Discard, time.Time{}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(tcs) != 1 {
		t.Fatalf("want 1 tool call, got %d: %+v", len(tcs), tcs)
	}
	tc := tcs[0]
	if tc.ID != "call_abc" || tc.Function.Name != "bash" {
		t.Errorf("unexpected tool call: %+v", tc)
	}
	if tc.Function.Arguments != `{"command":"ls"}` {
		t.Errorf("unexpected arguments: %q", tc.Function.Arguments)
	}
}

func TestScanResponsesSSE_UsageFromResponseCompleted(t *testing.T) {
	scanner := makeSSEScanner(
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":42,"output_tokens":7}}}`,
		`data: [DONE]`,
	)
	a := &Agent{}
	det := NewStreamDetector(ToolFormatUnknown)
	_, prompt, completion, _, err := a.scanResponsesSSE(context.Background(), scanner, det, map[int]*toolCall{}, &strings.Builder{}, io.Discard, time.Time{}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prompt != 42 || completion != 7 {
		t.Errorf("want prompt=42 completion=7, got prompt=%d completion=%d", prompt, completion)
	}
}

// TestScanResponsesSSE_CachedTokensFromInputTokensDetails verifies that
// input_tokens_details.cached_tokens on the response.completed event is
// parsed into the cacheRead return value. This mirrors OpenAI's public
// Responses API docs — not live-verified against a Responses-API provider,
// but safe because the field is simply absent (and ignored) on providers that
// don't report it.
func TestScanResponsesSSE_CachedTokensFromInputTokensDetails(t *testing.T) {
	scanner := makeSSEScanner(
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":619,"output_tokens":17,"input_tokens_details":{"cached_tokens":576}}}}`,
		`data: [DONE]`,
	)
	a := &Agent{}
	det := NewStreamDetector(ToolFormatUnknown)
	_, prompt, completion, cacheRead, err := a.scanResponsesSSE(context.Background(), scanner, det, map[int]*toolCall{}, &strings.Builder{}, io.Discard, time.Time{}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prompt != 619 || completion != 17 {
		t.Errorf("want prompt=619 completion=17, got prompt=%d completion=%d", prompt, completion)
	}
	if cacheRead != 576 {
		t.Errorf("want cacheRead=576, got %d", cacheRead)
	}
}

// TestScanResponsesSSE_NoInputTokensDetails_RegressionGuard verifies that
// when input_tokens_details is absent, cacheRead is 0 and no parse error
// occurs.
func TestScanResponsesSSE_NoInputTokensDetails_RegressionGuard(t *testing.T) {
	scanner := makeSSEScanner(
		`data: {"type":"response.completed","response":{"usage":{"input_tokens":42,"output_tokens":7}}}`,
		`data: [DONE]`,
	)
	a := &Agent{}
	det := NewStreamDetector(ToolFormatUnknown)
	_, prompt, completion, cacheRead, err := a.scanResponsesSSE(context.Background(), scanner, det, map[int]*toolCall{}, &strings.Builder{}, io.Discard, time.Time{}, nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if prompt != 42 || completion != 7 {
		t.Errorf("want prompt=42 completion=7, got prompt=%d completion=%d", prompt, completion)
	}
	if cacheRead != 0 {
		t.Errorf("want cacheRead=0 when input_tokens_details absent, got %d", cacheRead)
	}
}

func TestScanResponsesSSE_SkipsBadJSON(t *testing.T) {
	scanner := makeSSEScanner(
		`data: {"type":"response.output_text.delta","delta":"ok","output_index":0}`,
		`data: {not valid json`,
		`data: [DONE]`,
	)
	a := &Agent{}
	det := NewStreamDetector(ToolFormatUnknown)
	var textBuf strings.Builder
	_, _, _, _, err := a.scanResponsesSSE(context.Background(), scanner, det, map[int]*toolCall{}, &textBuf, io.Discard, time.Time{}, nil)
	if err != nil {
		t.Fatalf("bad JSON line must be skipped, got error: %v", err)
	}
	if textBuf.String() != "ok" {
		t.Errorf("want textBuf=ok after bad-JSON skip, got %q", textBuf.String())
	}
}

// --- inferenceURL with responses API ---

func TestInferenceURL_ResponsesAPIDefaultsToResponsesPath(t *testing.T) {
	a := &Agent{baseURL: "http://localhost:8080", chatPath: "/v1/responses"}
	want := "http://localhost:8080/v1/responses"
	if got := a.inferenceURL(); got != want {
		t.Errorf("want %q, got %q", want, got)
	}
}

// TestScanResponsesSSE_PropagatesMidStreamReadError mirrors
// TestScanSSE_PropagatesMidStreamReadError (scansse_test.go) for the
// Responses API scan loop — a read failure after real data has already
// streamed must still surface via scanner.Err(), unaffected by the
// observability instrumentation (heartbeat goroutine, line counters) added
// around the scan loop.
func TestScanResponsesSSE_PropagatesMidStreamReadError(t *testing.T) {
	sse := `data: {"type":"response.output_text.delta","delta":"partial","output_index":0}` + "\n"
	wantErr := errors.New("stream error: stream ID 39; INTERNAL_ERROR; received from peer")
	r := &errAfterReader{r: strings.NewReader(sse), err: wantErr}

	a := &Agent{}
	scanner := bufio.NewScanner(r)
	det := NewStreamDetector(ToolFormatUnknown)
	var textBuf strings.Builder

	_, _, _, _, err := a.scanResponsesSSE(context.Background(), scanner, det, map[int]*toolCall{}, &textBuf, io.Discard, time.Time{}, nil)
	if !errors.Is(err, wantErr) {
		t.Fatalf("expected scanResponsesSSE to propagate the underlying read error, got %v", err)
	}
	if textBuf.String() != "partial" {
		t.Errorf("expected the content received before the failure to still be accumulated, got %q", textBuf.String())
	}
}
