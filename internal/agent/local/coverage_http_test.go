package local

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func cannedServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func bodyServer(t *testing.T, status int, body string) *httptest.Server {
	t.Helper()
	return cannedServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

func closedServerAgent(t *testing.T) *Agent {
	t.Helper()
	srv := bodyServer(t, http.StatusOK, "{}")
	a := New(srv.URL, "test-model")
	srv.Close()
	return a
}

func testCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// --- Classify ---------------------------------------------------------------

func TestCoverageClassifyPaths(t *testing.T) {
	t.Run("escalate", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK,
			`{"choices":[{"message":{"content":"Escalate this to an expert"}}],"usage":{"prompt_tokens":10,"completion_tokens":2}}`)
		a := New(srv.URL, "test-model").WithLogContext(true)
		got, err := a.Classify(testCtx(t), "fix my printer")
		if err != nil {
			t.Fatalf("Classify: %v", err)
		}
		if !got {
			t.Error("want escalate=true")
		}
	})
	t.Run("local", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `{"choices":[{"message":{"content":"  handle it locally  "}}]}`)
		got, err := New(srv.URL, "test-model").Classify(testCtx(t), "hello")
		if err != nil {
			t.Fatalf("Classify: %v", err)
		}
		if got {
			t.Error("want escalate=false")
		}
	})
	t.Run("no choices", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `{"choices":[]}`)
		got, err := New(srv.URL, "test-model").Classify(testCtx(t), "hello")
		if err != nil {
			t.Fatalf("Classify: %v", err)
		}
		if got {
			t.Error("empty choices should classify as local")
		}
	})
	t.Run("bad json", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `<html>gateway error</html>`)
		if _, err := New(srv.URL, "test-model").Classify(testCtx(t), "hello"); err == nil {
			t.Error("want decode error for non-JSON body")
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		a := closedServerAgent(t)
		_, err := a.Classify(testCtx(t), "hello")
		if err == nil || !strings.Contains(err.Error(), "inference server unreachable") {
			t.Errorf("want unreachable error, got %v", err)
		}
	})
}

// --- Ping / seedFormatFromModels -------------------------------------------

func TestCoveragePingSeedsFormatFromModels(t *testing.T) {
	var healthHits, modelsHits int
	srv := cannedServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			healthHits++
			w.WriteHeader(http.StatusOK)
		case "/v1/models":
			modelsHits++
			_, _ = io.WriteString(w, `{"data":[{"id":"gemma-4-27b-it"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	a := New(srv.URL, "test-model")
	if err := a.Ping(testCtx(t)); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if healthHits != 1 {
		t.Errorf("health hits = %d, want 1", healthHits)
	}
	if a.detectedFormat != ToolFormatGemmaSpecial {
		t.Errorf("detectedFormat = %v, want GemmaSpecial from model id", a.detectedFormat)
	}
	// Already seeded: the second Ping skips the models lookup entirely.
	if err := a.Ping(testCtx(t)); err != nil {
		t.Fatalf("second Ping: %v", err)
	}
	if modelsHits != 1 {
		t.Errorf("models hits = %d, want 1 (seed skipped once confirmed)", modelsHits)
	}
}

func TestCoveragePingSkipHealthCheck(t *testing.T) {
	var healthHits, modelsHits int
	srv := cannedServer(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/health":
			healthHits++
		case "/v1/models":
			modelsHits++
			_, _ = io.WriteString(w, `{"data":[{"id":"mistral-7b"}]}`)
		default:
			http.NotFound(w, r)
		}
	})
	a := New(srv.URL, "test-model")
	a.skipHealthCheck = true
	if err := a.Ping(testCtx(t)); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	if healthHits != 0 {
		t.Errorf("health hits = %d, want 0 when skipHealthCheck", healthHits)
	}
	if modelsHits != 1 || a.detectedFormat != ToolFormatBracketCalls {
		t.Errorf("models hits = %d format = %v, want seeded bracket format", modelsHits, a.detectedFormat)
	}
}

func TestCoveragePingErrorPaths(t *testing.T) {
	// Unreachable server.
	a := closedServerAgent(t)
	err := a.Ping(testCtx(t))
	if err == nil || !strings.Contains(err.Error(), "inference server unreachable at") {
		t.Errorf("want unreachable health error, got %v", err)
	}
	// Malformed base URL: request construction fails.
	b := New("http://bad\nhost", "test-model")
	if err := b.Ping(testCtx(t)); err == nil {
		t.Error("want error from malformed URL")
	}
	b.seedFormatFromModels(testCtx(t)) // must swallow the request error quietly
	// Bedrock-native agents skip both the health check and the seed.
	c := New("http://example.invalid", "test-model")
	c.useBedrockNative = true
	c.skipHealthCheck = true
	if err := c.Ping(testCtx(t)); err != nil {
		t.Errorf("bedrock Ping: %v", err)
	}
}

func TestCoverageSeedFormatFromModelsDegenerate(t *testing.T) {
	t.Run("bad json", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `not json`)
		a := New(srv.URL, "test-model")
		a.seedFormatFromModels(testCtx(t))
		if a.detectedFormat != ToolFormatUnknown {
			t.Errorf("format = %v, want unknown after bad JSON", a.detectedFormat)
		}
	})
	t.Run("empty data", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `{"data":[]}`)
		a := New(srv.URL, "test-model")
		a.seedFormatFromModels(testCtx(t))
		if a.detectedFormat != ToolFormatUnknown {
			t.Errorf("format = %v, want unknown after empty data", a.detectedFormat)
		}
	})
	t.Run("no hint match", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `{"data":[{"id":"totally-unknown-model"}]}`)
		a := New(srv.URL, "test-model")
		a.seedFormatFromModels(testCtx(t))
		if a.detectedFormat != ToolFormatUnknown {
			t.Errorf("format = %v, want unknown for hint-less model id", a.detectedFormat)
		}
	})
}

// --- Summarize --------------------------------------------------------------

func TestCoverageSummarizePaths(t *testing.T) {
	t.Run("success with usage", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK,
			`{"choices":[{"message":{"content":"  a short summary  "}}],"usage":{"prompt_tokens":11,"completion_tokens":4}}`)
		text, usage, err := New(srv.URL, "test-model").Summarize(testCtx(t), "long conversation")
		if err != nil {
			t.Fatalf("Summarize: %v", err)
		}
		if text != "a short summary" {
			t.Errorf("text = %q", text)
		}
		if usage.Prompt != 11 || usage.Completion != 4 {
			t.Errorf("usage = %+v", usage)
		}
	})
	t.Run("no usage", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `{"choices":[{"message":{"content":"sum"}}]}`)
		text, usage, err := New(srv.URL, "test-model").Summarize(testCtx(t), "x")
		if err != nil {
			t.Fatalf("Summarize: %v", err)
		}
		if text != "sum" || usage.Prompt != 0 || usage.Completion != 0 {
			t.Errorf("text=%q usage=%+v", text, usage)
		}
	})
	t.Run("no choices", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `{"choices":[]}`)
		_, _, err := New(srv.URL, "test-model").Summarize(testCtx(t), "x")
		if err == nil || !strings.Contains(err.Error(), "no choices") {
			t.Errorf("want no-choices error, got %v", err)
		}
	})
	t.Run("bad json", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `nope`)
		if _, _, err := New(srv.URL, "test-model").Summarize(testCtx(t), "x"); err == nil {
			t.Error("want decode error")
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		a := closedServerAgent(t)
		_, _, err := a.Summarize(testCtx(t), "x")
		if err == nil || !strings.Contains(err.Error(), "inference server unreachable") {
			t.Errorf("want unreachable error, got %v", err)
		}
	})
	t.Run("unsupported providers", func(t *testing.T) {
		bedrock := New("http://example.invalid", "m")
		bedrock.useBedrockNative = true
		if _, _, err := bedrock.Summarize(testCtx(t), "x"); !errors.Is(err, ErrCompactionUnsupported) {
			t.Errorf("bedrock Summarize err = %v, want ErrCompactionUnsupported", err)
		}
		responses := New("http://example.invalid", "m")
		responses.useResponsesAPI = true
		if _, _, err := responses.Summarize(testCtx(t), "x"); !errors.Is(err, ErrCompactionUnsupported) {
			t.Errorf("responses Summarize err = %v, want ErrCompactionUnsupported", err)
		}
	})
}

// --- Responses API ----------------------------------------------------------

func newResponsesAgent(baseURL string) *Agent {
	a := New(baseURL, "test-model")
	a.useResponsesAPI = true
	a.chatPath = "/v1/responses"
	return a
}

func TestCoverageResponsesClassifyPaths(t *testing.T) {
	t.Run("escalate", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK,
			`{"output":[{"type":"message","content":[{"type":"output_text","text":" Escalate now"}]}],`+
				`"usage":{"input_tokens":5,"output_tokens":1}}`)
		got, err := newResponsesAgent(srv.URL).Classify(testCtx(t), "hello")
		if err != nil {
			t.Fatalf("responsesClassify: %v", err)
		}
		if !got {
			t.Error("want escalate=true")
		}
	})
	t.Run("local", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK,
			`{"output":[{"type":"message","content":[{"type":"output_text","text":"keep it local"}]}]}`)
		got, err := newResponsesAgent(srv.URL).Classify(testCtx(t), "hello")
		if err != nil {
			t.Fatalf("responsesClassify: %v", err)
		}
		if got {
			t.Error("want escalate=false")
		}
	})
	t.Run("non message output", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `{"output":[{"type":"reasoning","content":[]}]}`)
		got, err := newResponsesAgent(srv.URL).Classify(testCtx(t), "hello")
		if err != nil {
			t.Fatalf("responsesClassify: %v", err)
		}
		if got {
			t.Error("non-message output should classify as local")
		}
	})
	t.Run("non text content", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK,
			`{"output":[{"type":"message","content":[{"type":"refusal","text":"Escalate"}]}]}`)
		got, err := newResponsesAgent(srv.URL).Classify(testCtx(t), "hello")
		if err != nil {
			t.Fatalf("responsesClassify: %v", err)
		}
		if got {
			t.Error("non-output_text content should classify as local")
		}
	})
	t.Run("bad json", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, `nope`)
		if _, err := newResponsesAgent(srv.URL).Classify(testCtx(t), "hello"); err == nil {
			t.Error("want decode error")
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, "{}")
		a := newResponsesAgent(srv.URL)
		srv.Close()
		_, err := a.Classify(testCtx(t), "hello")
		if err == nil || !strings.Contains(err.Error(), "inference server unreachable") {
			t.Errorf("want unreachable error, got %v", err)
		}
	})
}

func TestCoverageResponsesStreamCompletion(t *testing.T) {
	t.Run("text and usage", func(t *testing.T) {
		srv := cannedServer(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/v1/responses" {
				t.Errorf("unexpected path %q", r.URL.Path)
			}
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w,
				"data: {\"type\":\"response.output_text.delta\",\"delta\":\"Hello\",\"output_index\":0}\n\n"+
					"data: {\"type\":\"response.output_text.delta\",\"delta\":\" world\",\"output_index\":0}\n\n"+
					"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":42,\"output_tokens\":7,\"input_tokens_details\":{\"cached_tokens\":12}}}}\n\n"+
					"data: [DONE]\n\n")
		})
		a := newResponsesAgent(srv.URL)
		var gotSize int64
		a = a.WithOnRequestSize(func(n int64) { gotSize = n })
		type tok struct {
			prompt, completion, cacheRead int64
		}
		var gotTok *tok
		a = a.WithOnTokens(func(model, role string, prompt, completion, cacheRead, cacheCreation int64, timing StreamTiming) {
			gotTok = &tok{prompt, completion, cacheRead}
		})
		text, _, tcs, emptyFallback, _, err := a.responsesStreamCompletion(
			testCtx(t),
			[]Message{{Role: "user", Content: "hi"}},
			[]map[string]any{{"type": "function", "function": map[string]any{"name": "bash"}}},
			io.Discard)
		if err != nil {
			t.Fatalf("responsesStreamCompletion: %v", err)
		}
		if text != "Hello world" {
			t.Errorf("text = %q", text)
		}
		if emptyFallback {
			t.Error("text response should not flag emptyFallback")
		}
		if len(tcs) != 0 {
			t.Errorf("tool calls = %d, want 0", len(tcs))
		}
		if gotSize <= 0 {
			t.Errorf("onRequestSize never fired: %d", gotSize)
		}
		if gotTok == nil {
			t.Fatal("onTokens never fired")
		}
		if gotTok.prompt != 30 || gotTok.completion != 7 || gotTok.cacheRead != 12 {
			t.Errorf("tokens = %+v, want prompt=30 completion=7 cacheRead=12", gotTok)
		}
	})
	t.Run("tool call", func(t *testing.T) {
		srv := cannedServer(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w,
				"data: {\"type\":\"response.output_item.added\",\"output_index\":0,\"item\":{\"type\":\"function_call\",\"call_id\":\"call_1\",\"name\":\"bash\"}}\n\n"+
					"data: {\"type\":\"response.function_call_arguments.delta\",\"output_index\":0,\"delta\":\"{\\\"command\\\":\\\"ls\\\"}\"}\n\n"+
					"data: {\"type\":\"response.completed\",\"response\":{\"usage\":{\"input_tokens\":9,\"output_tokens\":3}}}\n\n"+
					"data: [DONE]\n\n")
		})
		text, _, tcs, _, _, err := newResponsesAgent(srv.URL).responsesStreamCompletion(
			testCtx(t), []Message{{Role: "user", Content: "hi"}}, nil, io.Discard)
		if err != nil {
			t.Fatalf("responsesStreamCompletion: %v", err)
		}
		if len(tcs) != 1 || tcs[0].Function.Name != "bash" {
			t.Fatalf("tool calls = %+v", tcs)
		}
		if tcs[0].Function.Arguments != `{"command":"ls"}` {
			t.Errorf("arguments = %q", tcs[0].Function.Arguments)
		}
		_ = text
	})
	t.Run("empty completion", func(t *testing.T) {
		srv := cannedServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
		})
		text, _, tcs, emptyFallback, _, err := newResponsesAgent(srv.URL).responsesStreamCompletion(
			testCtx(t), []Message{{Role: "user", Content: "hi"}}, nil, io.Discard)
		if err != nil {
			t.Fatalf("responsesStreamCompletion: %v", err)
		}
		if !emptyFallback {
			t.Errorf("empty stream should flag emptyFallback (text=%q tcs=%d)", text, len(tcs))
		}
	})
	t.Run("http error", func(t *testing.T) {
		srv := bodyServer(t, http.StatusInternalServerError, "boom")
		_, _, _, _, _, err := newResponsesAgent(srv.URL).responsesStreamCompletion(
			testCtx(t), []Message{{Role: "user", Content: "hi"}}, nil, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "inference server error 500") {
			t.Errorf("want http error, got %v", err)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		srv := bodyServer(t, http.StatusOK, "{}")
		a := newResponsesAgent(srv.URL)
		srv.Close()
		_, _, _, _, _, err := a.responsesStreamCompletion(
			testCtx(t), []Message{{Role: "user", Content: "hi"}}, nil, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "inference server unreachable") {
			t.Errorf("want unreachable error, got %v", err)
		}
	})
}
