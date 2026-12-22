package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/mockrecorder"
)

func TestDefaultRecDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if got, want := defaultRecDir(), filepath.Join(home, ".milk", "mock-recordings"); got != want {
		t.Fatalf("defaultRecDir() = %q, want %q", got, want)
	}

	t.Setenv("HOME", "")
	if got := defaultRecDir(); got != "/tmp/milk-mock" {
		t.Fatalf("defaultRecDir() without HOME = %q, want /tmp/milk-mock", got)
	}
}

func TestBuildTextResponse(t *testing.T) {
	if got := buildTextResponse("hi", ""); got != "response for: hi" {
		t.Fatalf("got %q", got)
	}
	if got := buildTextResponse("hi", "ctx"); got != "response for: hi, context received: ctx" {
		t.Fatalf("got %q", got)
	}
}

func TestParseReasoningOnlyTrigger(t *testing.T) {
	if payload, ok := parseReasoningOnlyTrigger("[reasoning-only:the answer is 42]"); !ok || payload != "the answer is 42" {
		t.Fatalf("got (%q, %v)", payload, ok)
	}
	if _, ok := parseReasoningOnlyTrigger("plain prompt"); ok {
		t.Fatal("want not found for plain prompt")
	}
	if _, ok := parseReasoningOnlyTrigger("[reasoning-only:unclosed"); ok {
		t.Fatal("want not found for unclosed marker")
	}
}

func TestLastUserMessage(t *testing.T) {
	msgs := []map[string]any{
		{"role": "system", "content": "sys"},
		{"role": "assistant", "content": "earlier"},
		{"role": "user", "content": "first question"},
		{"role": "assistant", "content": "answer"},
		{"role": "user", "content": "latest question"},
	}
	if got := lastUserMessage(msgs); got != "latest question" {
		t.Fatalf("got %q", got)
	}
	if got := lastUserMessage(nil); got != "" {
		t.Fatalf("empty messages: got %q", got)
	}
	if got := lastUserMessage([]map[string]any{{"role": "assistant", "content": "only"}}); got != "" {
		t.Fatalf("no user message: got %q", got)
	}
	// Non-string content yields "" for the last user entry.
	if got := lastUserMessage([]map[string]any{{"role": "user", "content": []any{"a"}}}); got != "" {
		t.Fatalf("non-string content: got %q", got)
	}
}

// newTestRecorder returns a recorder writing into a fresh temp dir (also
// returned so tests can inspect the files).
func newTestRecorder(t *testing.T) (*mockrecorder.Recorder, string) {
	t.Helper()
	dir := t.TempDir()
	rec, err := mockrecorder.New("test", dir)
	if err != nil {
		t.Fatalf("mockrecorder.New: %v", err)
	}
	t.Cleanup(func() { _ = rec.Close() })
	return rec, dir
}

// chatBody builds a chat-completions request body.
func chatBody(t *testing.T, stream bool, input string) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"model":    "",
		"stream":   stream,
		"messages": []map[string]any{{"role": "user", "content": input}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestHandleChatCompletionsBadJSON(t *testing.T) {
	rec, _ := newTestRecorder(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("not json"))
	w := httptest.NewRecorder()
	handleChatCompletions(w, req, rec)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", w.Code)
	}
}

func TestServeSyncTextResponse(t *testing.T) {
	rec, dir := newTestRecorder(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody(t, false, "hello")))
	w := httptest.NewRecorder()
	handleChatCompletions(w, req, rec)

	if ct := w.Header().Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content-type = %q", ct)
	}
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v (body %q)", err, w.Body.String())
	}
	if resp["model"] != "mock-model" { // empty model defaults
		t.Fatalf("model = %#v", resp["model"])
	}
	choices, _ := resp["choices"].([]any)
	if len(choices) != 1 {
		t.Fatalf("choices = %#v", resp["choices"])
	}
	choice, _ := choices[0].(map[string]any)
	if choice["finish_reason"] != "stop" {
		t.Fatalf("finish_reason = %#v", choice["finish_reason"])
	}
	msg, _ := choice["message"].(map[string]any)
	// Without a system message, ExtractContextSummary falls back to the user
	// message, so the summary equals the input.
	if msg["content"] != "response for: hello, context received: hello" {
		t.Fatalf("content = %#v", msg["content"])
	}

	b, err := os.ReadFile(filepath.Join(dir, "test-sessions.jsonl"))
	if err != nil {
		t.Fatalf("sessions file: %v", err)
	}
	if !strings.Contains(string(b), "hello") {
		t.Fatalf("sessions file missing turn: %q", b)
	}
	if _, err := os.Stat(filepath.Join(dir, "test-metrics.jsonl")); err != nil {
		t.Fatalf("metrics file: %v", err)
	}
}

func TestServeSyncModelEchoed(t *testing.T) {
	rec, _ := newTestRecorder(t)
	body := `{"model":"gpt-test","messages":[{"role":"user","content":"hi"}]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(body))
	w := httptest.NewRecorder()
	handleChatCompletions(w, req, rec)
	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp["model"] != "gpt-test" {
		t.Fatalf("model = %#v", resp["model"])
	}
}

func TestServeSyncToolCall(t *testing.T) {
	rec, _ := newTestRecorder(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(chatBody(t, false, `[tool:bash,{"command":"echo hi"}]`)))
	w := httptest.NewRecorder()
	handleChatCompletions(w, req, rec)

	var resp map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	choices, _ := resp["choices"].([]any)
	choice, _ := choices[0].(map[string]any)
	if choice["finish_reason"] != "tool_calls" {
		t.Fatalf("finish_reason = %#v", choice["finish_reason"])
	}
	msg, _ := choice["message"].(map[string]any)
	if msg["content"] != nil {
		t.Fatalf("content should be nil, got %#v", msg["content"])
	}
	tcs, _ := msg["tool_calls"].([]any)
	if len(tcs) != 1 {
		t.Fatalf("tool_calls = %#v", msg["tool_calls"])
	}
	tc, _ := tcs[0].(map[string]any)
	fn, _ := tc["function"].(map[string]any)
	if fn["name"] != "bash" {
		t.Fatalf("function = %#v", fn)
	}
	if args, _ := fn["arguments"].(string); !strings.Contains(args, "echo hi") {
		t.Fatalf("arguments = %#v", fn["arguments"])
	}
}

func TestServeSSEText(t *testing.T) {
	rec, dir := newTestRecorder(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody(t, true, "hello world")))
	w := httptest.NewRecorder()
	handleChatCompletions(w, req, rec)

	if ct := w.Header().Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content-type = %q", ct)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"content":"response "`) {
		t.Fatalf("missing content chunk in %q", body)
	}
	if !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("missing final chunk in %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("missing [DONE] in %q", body)
	}
	if _, err := os.Stat(filepath.Join(dir, "test-sessions.jsonl")); err != nil {
		t.Fatalf("turn not recorded: %v", err)
	}
}

func TestServeSSEToolCall(t *testing.T) {
	rec, _ := newTestRecorder(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(chatBody(t, true, `[tool:bash,{"command":"echo hi"}]`)))
	w := httptest.NewRecorder()
	handleChatCompletions(w, req, rec)

	body := w.Body.String()
	if !strings.Contains(body, `"tool_calls"`) {
		t.Fatalf("missing tool_calls in %q", body)
	}
	if !strings.Contains(body, `"finish_reason":"tool_calls"`) {
		t.Fatalf("missing tool finish chunk in %q", body)
	}
	if !strings.Contains(body, `"name":"bash"`) {
		t.Fatalf("missing tool name in %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("missing [DONE] in %q", body)
	}
}

func TestServeSSEReasoningOnly(t *testing.T) {
	rec, _ := newTestRecorder(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions",
		strings.NewReader(chatBody(t, true, "[reasoning-only:the answer is 42]")))
	w := httptest.NewRecorder()
	handleChatCompletions(w, req, rec)

	body := w.Body.String()
	if !strings.Contains(body, `"reasoning_content"`) {
		t.Fatalf("missing reasoning_content in %q", body)
	}
	if strings.Contains(body, `"content":"`) {
		t.Fatalf("content channel should stay empty in %q", body)
	}
	if !strings.Contains(body, `"finish_reason":"stop"`) {
		t.Fatalf("missing stop chunk in %q", body)
	}
	if !strings.Contains(body, "data: [DONE]") {
		t.Fatalf("missing [DONE] in %q", body)
	}
}

// nonFlushingWriter implements http.ResponseWriter without http.Flusher.
type nonFlushingWriter struct {
	header http.Header
	code   int
	buf    bytes.Buffer
}

func (w *nonFlushingWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}

func (w *nonFlushingWriter) Write(b []byte) (int, error) { return w.buf.Write(b) }

func (w *nonFlushingWriter) WriteHeader(code int) { w.code = code }

func TestServeSSEWithoutFlusher(t *testing.T) {
	rec, _ := newTestRecorder(t)
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(chatBody(t, true, "hello")))
	w := &nonFlushingWriter{}
	handleChatCompletions(w, req, rec)
	if w.code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", w.code)
	}
	if !strings.Contains(w.buf.String(), "streaming not supported") {
		t.Fatalf("body = %q", w.buf.String())
	}
}

// TestRunServerInvalidPort exercises runServer up to (and including) the
// ListenAndServe failure path. Port -1 makes net.Listen fail immediately
// with "invalid port", so no socket is ever bound and nothing blocks.
func TestRunServerInvalidPort(t *testing.T) {
	oldPort, oldName := serverPort, serverName
	oldProvider, oldRecDir := serverProvider, serverRecDir
	t.Cleanup(func() {
		serverPort, serverName = oldPort, oldName
		serverProvider, serverRecDir = oldProvider, oldRecDir
	})
	serverPort = -1
	serverName = "test"
	serverProvider = "openai"
	serverRecDir = t.TempDir()

	var err error
	out := captureStdout(t, func() { err = runServer(nil, nil) })
	if err == nil {
		t.Fatal("runServer: want error for invalid port, got nil")
	}
	if !strings.Contains(err.Error(), "invalid port") {
		t.Fatalf("runServer error = %v, want invalid port", err)
	}
	if !strings.Contains(out, "listening on :-1") {
		t.Fatalf("stdout = %q", out)
	}
	if _, err := os.Stat(filepath.Join(serverRecDir, "test-sessions.jsonl")); err != nil {
		t.Fatalf("recorder files not created: %v", err)
	}
}
