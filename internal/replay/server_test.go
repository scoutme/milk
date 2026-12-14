package replay

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/session"
)

// postChat sends one chat request and returns the SSE data payloads
// (each `data:` line), in arrival order.
func postChat(t *testing.T, baseURL, lastUser string, stream bool) []string {
	t.Helper()
	body, err := json.Marshal(map[string]any{
		"model":    "replay-test",
		"stream":   stream,
		"messages": []map[string]string{{"role": "user", "content": lastUser}},
	})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Post(baseURL+"/v1/chat/completions", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("post: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(resp.Body)
		t.Fatalf("status = %d, body = %s", resp.StatusCode, raw)
	}
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	if !stream {
		return []string{string(raw)}
	}
	var data []string
	for _, block := range strings.Split(string(raw), "\n\n") {
		for _, line := range strings.Split(block, "\n") {
			if payload, ok := strings.CutPrefix(line, "data: "); ok {
				data = append(data, payload)
			}
		}
	}
	if len(data) == 0 {
		t.Fatalf("no SSE data in response: %q", raw)
	}
	if data[len(data)-1] != "[DONE]" {
		t.Errorf("last payload = %q, want [DONE]", data[len(data)-1])
	}
	return data
}

// decodedStream is the flattened view of one SSE response.
type decodedStream struct {
	content    string
	reasoning  string
	calls      []map[string]any
	finish     string
	didContent bool
}

func decodeStream(t *testing.T, data []string) decodedStream {
	t.Helper()
	var out decodedStream
	for _, payload := range data {
		if payload == "[DONE]" {
			continue
		}
		var chunk struct {
			Choices []struct {
				Delta        map[string]any `json:"delta"`
				FinishReason *string        `json:"finish_reason"`
			} `json:"choices"`
		}
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			t.Fatalf("bad chunk %q: %v", payload, err)
		}
		if len(chunk.Choices) == 0 {
			t.Fatalf("chunk without choices: %q", payload)
		}
		c := chunk.Choices[0]
		if v, ok := c.Delta["content"].(string); ok {
			out.content += v
			out.didContent = true
		}
		if v, ok := c.Delta["reasoning_content"].(string); ok {
			out.reasoning += v
		}
		if raw, ok := c.Delta["tool_calls"].([]any); ok {
			for _, tc := range raw {
				m, _ := tc.(map[string]any)
				out.calls = append(out.calls, m)
			}
		}
		if c.FinishReason != nil {
			out.finish = *c.FinishReason
		}
	}
	return out
}

func startFixtureServer(t *testing.T, pace Pace) *Server {
	t.Helper()
	srv := NewServer(loadFixture(t), pace)
	t.Cleanup(srv.Close)
	return srv
}

func TestServerServesStepsInSequence(t *testing.T) {
	srv := startFixtureServer(t, Pace{Mode: PaceInstant})
	first := loadFixture(t).Turns[0].PromptSent

	// Request 1 → trail step 1: reasoning, text, then tool_calls finish.
	r1 := decodeStream(t, postChat(t, srv.URL(), first, true))
	if r1.reasoning != "I should look first" {
		t.Errorf("r1 reasoning = %q", r1.reasoning)
	}
	if r1.content != "Looking around" {
		t.Errorf("r1 content = %q, want exact recorded text", r1.content)
	}
	if r1.finish != "tool_calls" {
		t.Errorf("r1 finish = %q, want tool_calls", r1.finish)
	}
	if len(r1.calls) != 1 {
		t.Fatalf("r1 calls = %d, want 1", len(r1.calls))
	}
	fn, _ := r1.calls[0]["function"].(map[string]any)
	if r1.calls[0]["id"] != "call_1" || r1.calls[0]["type"] != "function" {
		t.Errorf("r1 call envelope = %#v", r1.calls[0])
	}
	if fn["name"] != "bash" || fn["arguments"] != `{"cmd":"ls"}` {
		t.Errorf("r1 function = %#v, want recorded name/args", fn)
	}

	// Request 2 → trail step 2: two calls, no reasoning.
	r2 := decodeStream(t, postChat(t, srv.URL(), first, true))
	if r2.reasoning != "" || r2.content != "Reading the file" || r2.finish != "tool_calls" {
		t.Errorf("r2 = %+v, want text + tool_calls finish", r2)
	}
	if len(r2.calls) != 2 {
		t.Fatalf("r2 calls = %d, want 2", len(r2.calls))
	}
	if r2.calls[1]["id"] != "call_3" {
		t.Errorf("r2 second call id = %v, want call_3", r2.calls[1]["id"])
	}

	// Request 3 → final step: reasoning + content, finish stop.
	r3 := decodeStream(t, postChat(t, srv.URL(), first, true))
	if r3.reasoning != "sent reasoning copy" || r3.content != "All fixed." || r3.finish != "stop" {
		t.Errorf("r3 = %+v, want final text with stop finish", r3)
	}
	if len(r3.calls) != 0 {
		t.Errorf("r3 has tool_calls, want none")
	}

	// Request 4 → next turn's single trail-less step.
	r4 := decodeStream(t, postChat(t, srv.URL(), "next prompt", true))
	if r4.content != "no trail answer" || r4.finish != "stop" {
		t.Errorf("r4 = %+v, want trail-less final step", r4)
	}

	// Request 5 → end of script.
	r5 := decodeStream(t, postChat(t, srv.URL(), "next prompt", true))
	if r5.content != EndMarker || r5.finish != "stop" {
		t.Errorf("r5 = %+v, want end marker with stop", r5)
	}
	if got := srv.NextIndex(); got != len(srv.steps) {
		t.Errorf("NextIndex = %d, want %d", got, len(srv.steps))
	}
}

func TestServerPromptMismatchStillServes(t *testing.T) {
	srv := startFixtureServer(t, Pace{Mode: PaceInstant})
	// Wrong prompt entirely: sequence over assertion — step 1 is served.
	r := decodeStream(t, postChat(t, srv.URL(), "a completely different prompt", true))
	if r.finish != "tool_calls" || len(r.calls) != 1 {
		t.Errorf("mismatched prompt response = %+v, want first step served", r)
	}
	if got := srv.NextIndex(); got != 1 {
		t.Errorf("NextIndex = %d, want 1", got)
	}
	// Exact Sent (with milk-context block) matches without warning path.
	r = decodeStream(t, postChat(t, srv.URL(), srv.steps[1].turn.PromptSent, true))
	if r.content != "Reading the file" {
		t.Errorf("second step content = %q", r.content)
	}
}

func TestServerEndOfSequenceKeepsServingEndMarker(t *testing.T) {
	srv := startFixtureServer(t, Pace{Mode: PaceInstant})
	for i := 0; i < 5; i++ { // exhaust the fixture
		postChat(t, srv.URL(), "x", true)
	}
	r := decodeStream(t, postChat(t, srv.URL(), "x", true))
	if r.content != EndMarker || r.finish != "stop" {
		t.Errorf("post-end response = %+v, want end marker + stop", r)
	}
}

func TestServerSyncResponse(t *testing.T) {
	srv := startFixtureServer(t, Pace{Mode: PaceInstant})
	data := postChat(t, srv.URL(), "anything", false)
	if len(data) != 1 {
		t.Fatalf("sync payloads = %d, want 1 JSON body", len(data))
	}
	var resp struct {
		Object  string `json:"object"`
		Choices []struct {
			Message      map[string]any `json:"message"`
			FinishReason string         `json:"finish_reason"`
		} `json:"choices"`
	}
	if err := json.Unmarshal([]byte(data[0]), &resp); err != nil {
		t.Fatalf("sync body: %v", err)
	}
	if resp.Object != "chat.completion" {
		t.Errorf("object = %q", resp.Object)
	}
	if got := resp.Choices[0].FinishReason; got != "tool_calls" {
		t.Errorf("finish = %q, want tool_calls", got)
	}
	if resp.Choices[0].Message["content"] != "Looking around" {
		t.Errorf("message = %#v", resp.Choices[0].Message)
	}
}

func TestServerPaceRateDelaysWrites(t *testing.T) {
	// One 80-char final step at 200 cps ≈ 0.4s of pacing.
	sess := session.Session{
		ID: "paced",
		History: []session.Turn{
			{Role: session.RoleUser, Content: "go", Timestamp: fixtureTime},
			{Role: session.RoleAssistant, Content: strings.Repeat("w", 80), Timestamp: fixtureTime},
		},
	}
	srv := NewServer(buildScript(&sess), Pace{Mode: PaceRate, CharsPerSec: 200})
	defer srv.Close()

	start := time.Now()
	r := decodeStream(t, postChat(t, srv.URL(), "go", true))
	elapsed := time.Since(start)
	if r.finish != "stop" || len(r.content) != 80 {
		t.Fatalf("response = %+v, want 80-char stop step", r)
	}
	if elapsed < 150*time.Millisecond {
		t.Errorf("elapsed = %v, want paced delay (≥150ms)", elapsed)
	}
}
