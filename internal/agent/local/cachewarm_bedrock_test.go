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
	"sync"
	"testing"
	"time"
)

// bedrockWarmRecorder captures Converse traffic by endpoint: converse-stream
// is the real turn, plain converse is the idle cache re-prime.
type bedrockWarmRecorder struct {
	mu     sync.Mutex
	real   [][]byte
	warm   [][]byte
	warmCh chan []byte
}

func (r *bedrockWarmRecorder) counts() (real, warm int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.real), len(r.warm)
}

// bedrockWarmServer answers converse-stream with a minimal event stream and
// converse with a JSON response whose usage is warmUsageJSON — the knob the
// stop-condition tests turn.
func bedrockWarmServer(t *testing.T, warmUsageJSON string) (*httptest.Server, *bedrockWarmRecorder) {
	t.Helper()
	rec := &bedrockWarmRecorder{warmCh: make(chan []byte, 8)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.HasSuffix(r.URL.Path, "/converse-stream") {
			rec.mu.Lock()
			rec.real = append(rec.real, body)
			rec.mu.Unlock()
			w.Write(bedrockMetadataFrame(`{"inputTokens":10,"outputTokens":1,"cacheWriteInputTokens":4000}`)) //nolint:errcheck
			w.Write(bedrockMessageStopFrame())                                                                //nolint:errcheck
			return
		}
		rec.mu.Lock()
		rec.warm = append(rec.warm, body)
		rec.mu.Unlock()
		select {
		case rec.warmCh <- body:
		default:
		}
		fmt.Fprintf(w, `{"output":{"message":{"role":"assistant","content":[{"text":"o"}]}},"stopReason":"max_tokens","usage":%s}`, warmUsageJSON)
	}))
	t.Cleanup(srv.Close)
	return srv, rec
}

func bedrockWarmAgent(srvURL string, promptCaching bool) *Agent {
	a := &Agent{
		baseURL:          srvURL,
		model:            "anthropic.claude-haiku-test",
		client:           http.DefaultClient,
		useBedrockNative: true,
		promptCaching:    promptCaching,
		warm:             &cacheWarmState{},
	}
	return a.WithCacheWarming("auto").withCacheWarmMinBytes(1)
}

var bedrockWarmTools = []map[string]any{{
	"type": "function",
	"function": map[string]any{
		"name":        "read_file",
		"description": "Read a file.",
		"parameters":  map[string]any{"type": "object", "properties": map[string]any{"path": map[string]any{"type": "string"}}},
	},
}}

func waitWarm(t *testing.T, rec *bedrockWarmRecorder) bedrockRequest {
	t.Helper()
	select {
	case body := <-rec.warmCh:
		var got bedrockRequest
		if err := json.Unmarshal(body, &got); err != nil {
			t.Fatalf("warm replay body is not a Converse request: %v", err)
		}
		return got
	case <-time.After(3 * time.Second):
		t.Fatal("no Bedrock cache warm replay arrived")
	}
	return bedrockRequest{}
}

// TestCacheWarm_Bedrock_ReplaysSamePrefix is the Bedrock happy path: a real
// converse-stream turn under prompt_caching is snapshotted, and the replay is
// a non-streaming converse call whose tools, system and messages — including
// every cachePoint — are byte-identical to the real request; only
// inferenceConfig.maxTokens=1 is added.
func TestCacheWarm_Bedrock_ReplaysSamePrefix(t *testing.T) {
	srv, rec := bedrockWarmServer(t, `{"inputTokens":3,"outputTokens":1,"cacheReadInputTokens":4000}`)
	a := bedrockWarmAgent(srv.URL, true).
		withCacheWarmDelay(40 * time.Millisecond).
		withCacheWarmMaxIdle(60 * time.Millisecond) // < 2× delay: exactly one replay

	msgs := []Message{
		{Role: "system", Content: strings.Repeat("You are a careful coding agent. ", 20)},
		{Role: "user", Content: "read main.go"},
	}
	if _, _, _, _, _, err := a.bedrockStreamCompletion(context.Background(), msgs, bedrockWarmTools, io.Discard); err != nil {
		t.Fatalf("bedrockStreamCompletion: %v", err)
	}
	a.armCacheWarm()
	warm := waitWarm(t, rec)

	rec.mu.Lock()
	var real bedrockRequest
	if err := json.Unmarshal(rec.real[0], &real); err != nil {
		t.Fatalf("decode real request: %v", err)
	}
	rec.mu.Unlock()

	if real.InferenceConfig != nil {
		t.Errorf("real turn must not carry inferenceConfig (wire unchanged), got %+v", real.InferenceConfig)
	}
	if warm.InferenceConfig == nil || warm.InferenceConfig.MaxTokens != 1 {
		t.Errorf("warm replay must cap output at maxTokens=1, got %+v", warm.InferenceConfig)
	}
	if !reflect.DeepEqual(warm.System, real.System) {
		t.Errorf("warm system diverges from the real request:\nwarm: %+v\nreal: %+v", warm.System, real.System)
	}
	if !reflect.DeepEqual(warm.ToolConfig, real.ToolConfig) {
		t.Errorf("warm toolConfig diverges from the real request")
	}
	// The real request ended on a user turn, so no nudge: messages identical.
	if !reflect.DeepEqual(warm.Messages, real.Messages) {
		t.Errorf("warm messages diverge from the real request:\nwarm: %+v\nreal: %+v", warm.Messages, real.Messages)
	}
	if len(warm.System) < 2 || warm.System[1].CachePoint == nil {
		t.Errorf("warm replay must keep the system cachePoint, got %+v", warm.System)
	}
	time.Sleep(100 * time.Millisecond)
	if _, n := rec.counts(); n != 1 {
		t.Errorf("want exactly 1 replay inside the max-idle window, got %d", n)
	}
}

// TestCacheWarm_Bedrock_SettledShapeEndsOnUserNudge pins the settled-history
// replay (after ReshapeCacheWarm): the history ends on the assistant's final
// answer, so the replay appends a short user message — AFTER the cachePoints,
// which stay on the last two history messages, i.e. on the prefix the next
// real request (history + new user message) will read.
func TestCacheWarm_Bedrock_SettledShapeEndsOnUserNudge(t *testing.T) {
	srv, rec := bedrockWarmServer(t, `{"inputTokens":3,"outputTokens":1,"cacheReadInputTokens":4000}`)
	a := bedrockWarmAgent(srv.URL, true).
		withCacheWarmDelay(40 * time.Millisecond).
		withCacheWarmMaxIdle(60 * time.Millisecond)

	sys := Message{Role: "system", Content: strings.Repeat("stable system prompt ", 20)}
	if _, _, _, _, _, err := a.bedrockStreamCompletion(context.Background(), []Message{sys, {Role: "user", Content: "q"}}, nil, io.Discard); err != nil {
		t.Fatalf("bedrockStreamCompletion: %v", err)
	}
	settled := []Message{
		{Role: "user", Content: "q"},
		{Role: "assistant", Content: "the answer"},
	}
	a.ReshapeCacheWarm(context.Background(), nil, settled)
	a.armCacheWarm()
	warm := waitWarm(t, rec)

	if n := len(warm.Messages); n != 3 {
		t.Fatalf("want history (2) + nudge (1) = 3 messages, got %d: %+v", n, warm.Messages)
	}
	nudge := warm.Messages[2]
	if nudge.Role != "user" || len(nudge.Content) != 1 || nudge.Content[0].Text != cacheWarmBedrockNudge {
		t.Errorf("trailing message must be the bare user nudge, got %+v", nudge)
	}
	for i, m := range warm.Messages[:2] {
		last := m.Content[len(m.Content)-1]
		if last.CachePoint == nil {
			t.Errorf("history message %d must carry its cachePoint (the prefix the next turn reads), got %+v", i, m.Content)
		}
	}
}

// TestCacheWarm_Bedrock_RequiresPromptCaching: without prompt_caching the
// request has no cachePoints, Bedrock caches nothing, and a replay would be
// billed at full input price for no effect — so nothing is snapshotted.
func TestCacheWarm_Bedrock_RequiresPromptCaching(t *testing.T) {
	srv, rec := bedrockWarmServer(t, `{"inputTokens":3,"outputTokens":1}`)
	a := bedrockWarmAgent(srv.URL, false).withCacheWarmDelay(20 * time.Millisecond)

	msgs := []Message{{Role: "system", Content: "s"}, {Role: "user", Content: "q"}}
	if _, _, _, _, _, err := a.bedrockStreamCompletion(context.Background(), msgs, nil, io.Discard); err != nil {
		t.Fatalf("bedrockStreamCompletion: %v", err)
	}
	a.armCacheWarm()
	if got := a.CacheWarmMessages(); got != nil {
		t.Errorf("no snapshot expected without prompt_caching, got %d messages", len(got))
	}
	time.Sleep(80 * time.Millisecond)
	if _, n := rec.counts(); n != 0 {
		t.Errorf("want no replay without prompt_caching, got %d", n)
	}
}

// TestCacheWarm_Bedrock_StopConditions: a replay that lands but reports no
// cache activity at all (prefix not cacheable) or a filter stop must end the
// chain; a replay that reads from cache re-arms it.
func TestCacheWarm_Bedrock_StopConditions(t *testing.T) {
	cases := []struct {
		name      string
		usage     string
		stop      string
		wantWarms int
	}{
		{"cache read re-arms", `{"inputTokens":3,"outputTokens":1,"cacheReadInputTokens":4000}`, "max_tokens", 2},
		{"no cache activity stops", `{"inputTokens":4000,"outputTokens":1}`, "max_tokens", 1},
		{"content filter stops", `{"inputTokens":3,"outputTokens":0,"cacheReadInputTokens":4000}`, "content_filtered", 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			warms := 0
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body) //nolint:errcheck
				if strings.HasSuffix(r.URL.Path, "/converse-stream") {
					w.Write(bedrockMessageStopFrame()) //nolint:errcheck
					return
				}
				mu.Lock()
				warms++
				mu.Unlock()
				fmt.Fprintf(w, `{"output":{"message":{"role":"assistant","content":[]}},"stopReason":%q,"usage":%s}`, tc.stop, tc.usage)
			}))
			defer srv.Close()

			a := bedrockWarmAgent(srv.URL, true).
				withCacheWarmDelay(40 * time.Millisecond).
				withCacheWarmMaxIdle(100 * time.Millisecond) // room for exactly 2 sends (40+40 ≤ 100 < 80+40)
			msgs := []Message{{Role: "system", Content: strings.Repeat("s", 400)}, {Role: "user", Content: "q"}}
			if _, _, _, _, _, err := a.bedrockStreamCompletion(context.Background(), msgs, nil, io.Discard); err != nil {
				t.Fatalf("bedrockStreamCompletion: %v", err)
			}
			a.armCacheWarm()
			time.Sleep(300 * time.Millisecond)
			mu.Lock()
			defer mu.Unlock()
			if warms != tc.wantWarms {
				t.Errorf("want %d replays, got %d", tc.wantWarms, warms)
			}
		})
	}
}
