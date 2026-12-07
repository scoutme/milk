package local

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/scoutme/milk/internal/obs"
)

// TestPromptCacheKeyFor_SessionGated pins issue #509's two rules: the key is
// sent only when the agent opts in ("session"), and it is never invented —
// no session bound to the turn means no key, exactly like the memory
// metrics' labeling rule.
func TestPromptCacheKeyFor_SessionGated(t *testing.T) {
	sidCtx := obs.ContextWithSessionID(context.Background(), "sess-42")
	cases := []struct {
		name, mode string
		ctx        context.Context
		want       string
	}{
		{"default (off)", "", context.Background(), ""},
		{"off", "off", sidCtx, ""},
		{"session with bound session", "session", sidCtx, "sess-42"},
		{"session is trimmed and case-insensitive", " Session ", sidCtx, "sess-42"},
		{"session without a bound session invents nothing", "session", context.Background(), ""},
	}
	for _, c := range cases {
		a := &Agent{cacheAffinity: c.mode}
		if got := a.promptCacheKeyFor(c.ctx); got != c.want {
			t.Errorf("%s: key = %q, want %q", c.name, got, c.want)
		}
	}
}

// TestChatRequest_PromptCacheKeyOmitEmpty pins byte-stability: with no key
// the request marshals exactly as before the field existed (omitempty), and
// with one it carries prompt_cache_key — OpenAI's spelling, adopted by
// Mistral and compatible gateways.
func TestChatRequest_PromptCacheKeyOmitEmpty(t *testing.T) {
	req := chatRequest{Model: "m", Temperature: 1.0}
	plain, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "prompt_cache_key") {
		t.Errorf("off/empty must not emit the field; got %s", plain)
	}
	req.PromptCacheKey = "sess-42"
	keyed, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(keyed), `"prompt_cache_key":"sess-42"`) {
		t.Errorf("session key missing from request body: %s", keyed)
	}
}

// TestResponsesRequest_PromptCacheKeyOmitEmpty: same field, same rule, on
// the Responses API path (same wire spelling there).
func TestResponsesRequest_PromptCacheKeyOmitEmpty(t *testing.T) {
	req := responsesRequest{Model: "m", Temperature: 0.2}
	plain, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "prompt_cache_key") {
		t.Errorf("off/empty must not emit the field; got %s", plain)
	}
	req.PromptCacheKey = "sess-42"
	keyed, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(keyed), `"prompt_cache_key":"sess-42"`) {
		t.Errorf("session key missing from responses body: %s", keyed)
	}
}

// TestCacheWarmReplay_CarriesPromptCacheKey runs the real replay path over
// the wire (issue #509): a re-prime must be keyed exactly like the turns it
// protects, or the provider sees two different keys for one prefix.
func TestCacheWarmReplay_CarriesPromptCacheKey(t *testing.T) {
	var mu sync.Mutex
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = b
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"ok"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
	}))
	defer srv.Close()

	a := New(srv.URL, "test-model")
	a.cacheAffinity = "session"
	ctx := obs.ContextWithSessionID(context.Background(), "sess-42")
	if ok := a.sendChatCacheWarm(ctx, "test-model", []Message{{Role: "user", Content: "hi"}}, nil, 16); !ok {
		t.Fatal("sendChatCacheWarm reported failure")
	}
	mu.Lock()
	got := string(body)
	mu.Unlock()
	if !strings.Contains(got, `"prompt_cache_key":"sess-42"`) {
		t.Errorf("warm replay must carry the session key; body: %s", got)
	}

	// And the off path stays byte-identical: same call without the mode.
	a2 := New(srv.URL, "test-model")
	if ok := a2.sendChatCacheWarm(ctx, "test-model", []Message{{Role: "user", Content: "hi"}}, nil, 16); !ok {
		t.Fatal("sendChatCacheWarm reported failure (off agent)")
	}
	mu.Lock()
	got = string(body)
	mu.Unlock()
	if strings.Contains(got, "prompt_cache_key") {
		t.Errorf("off agent must send no cache key; body: %s", got)
	}
}
