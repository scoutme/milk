package local

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

// Mistral answers 422 ("seed: Extra inputs are not permitted", code 3051) and
// Gemini 400 to a request carrying "seed", so a chat turn must never send it.
func TestStreamCompletion_StrictProviderAcceptsRequest(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["seed"]; ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"message":"seed: Extra inputs are not permitted","param":"seed","code":"3051"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ciao\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	a := NewFromConfig(config.AgentConfig{Name: "mistral", Provider: "bearer", URL: srv.URL, Model: "mistral-small-latest"})
	text, _, _, _, _, err := a.streamCompletion(context.Background(), []Message{{Role: "user", Content: "ciao"}}, nil, io.Discard, 0)
	if err != nil || text != "ciao" {
		t.Fatalf("text = %q, err = %v, want the strict provider to answer", text, err)
	}
}

// Mistral's reasoning models stream content as typed blocks, and a block
// list can carry both the end of the thinking and the first visible text.
// Dropping those chunks lost the start of the answer ("ZUCCHERO" → "CHERO").
func TestStreamCompletion_TypedContentBlocks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range []string{
			`""`, `null`,
			`[{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]}]`,
			`[{"type":"thinking","thinking":[{"type":"text","text":" ok"}]},{"type":"text","text":"ZUC"}]`,
			`"CHERO"`,
		} {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%s}}]}\n\n", c)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	a := NewFromConfig(config.AgentConfig{Name: "mistral", Provider: "bearer", URL: srv.URL, Model: "m"})
	text, _, _, _, reasoning, err := a.streamCompletion(context.Background(), []Message{{Role: "user", Content: "x"}}, nil, io.Discard, 0)
	if err != nil || text != "ZUCCHERO" || reasoning != "hmm ok" {
		t.Fatalf("text = %q, reasoning = %q, err = %v", text, reasoning, err)
	}
}

func TestSummarize_TypedContentBlocks(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, `{"choices":[{"message":{"content":[{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]},{"type":"text","text":"ok"}]}}]}`)
	}))
	defer srv.Close()
	a := NewFromConfig(config.AgentConfig{Name: "mistral", Provider: "bearer", URL: srv.URL, Model: "m"})
	if got, _, err := a.Summarize(context.Background(), "x"); err != nil || got != "ok" {
		t.Fatalf("got %q, err %v", got, err)
	}
}

// Mistral answers 422 to a history message carrying reasoning_content; MiMo
// and DeepSeek want it back.
func TestAcceptedMessages_ReasoningOnlyWhereAccepted(t *testing.T) {
	msgs := []Message{{Role: "assistant", Content: "51", ReasoningContent: "17*3"}}
	mistral := NewFromConfig(config.AgentConfig{Provider: "bearer", URL: "https://api.mistral.ai", Model: "m"})
	if got := mistral.acceptedMessages(msgs); got[0].ReasoningContent != "" || got[0].Content != "51" {
		t.Errorf("mistral: %+v, want the reasoning left out", got[0])
	}
	if msgs[0].ReasoningContent == "" {
		t.Error("the caller's history must not be modified")
	}
	mimo := NewFromConfig(config.AgentConfig{Provider: "bearer", URL: "https://api.xiaomimimo.com", Model: "m"})
	if got := mimo.acceptedMessages(msgs); got[0].ReasoningContent != "17*3" {
		t.Errorf("mimo: %+v, want the reasoning kept", got[0])
	}
}

func TestListModels_ChatOnlyAliasesFoldedCurrentFirst(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		fmt.Fprint(w, `{"data":[
			{"id":"large-4","aliases":["large-latest"],"capabilities":{"completion_chat":true}},
			{"id":"large-latest","aliases":["large-4"],"capabilities":{"completion_chat":true}},
			{"id":"small-2603","aliases":["small-latest"],"capabilities":{"completion_chat":true}},
			{"id":"small-latest","aliases":["small-2603"],"capabilities":{"completion_chat":true}},
			{"id":"ocr","capabilities":{"completion_chat":false}},
			{"id":"x-tts"}, {"id":"plain"}]}`)
	}))
	defer srv.Close()
	ac := config.AgentConfig{Name: "m", Provider: "bearer", URL: srv.URL, Model: "small-latest", APIKey: "k"}
	got, err := NewFromConfig(ac).ListModels(context.Background(), "small-latest")
	if err != nil || fmt.Sprint(got) != "[small-latest large-4 plain]" {
		t.Fatalf("got %v, err %v", got, err)
	}
	ac.APIKey = "bad"
	if _, err := NewFromConfig(ac).ListModels(context.Background(), ""); err == nil {
		t.Error("a rejected key must be an error")
	}
}

// seedDenied errs on denial: an unsent seed only loses retry determinism, a
// rejected request loses the turn. Both the URL family and the model name
// are consulted.
func TestSeedDenied(t *testing.T) {
	tests := []struct {
		name, url, model string
		denied           bool
	}{
		{"mistral host", "https://api.mistral.ai/v1", "m", true},
		{"gemini host", "https://generativelanguage.googleapis.com/v1beta/openai/", "m", true},
		{"mistral model behind a gateway", "http://gw.internal/v1", "mistral-small-latest", true},
		{"magistral model", "http://gw.internal/v1", "magistral-medium", true},
		{"gemini model", "http://gw.internal/v1", "gemini-2.0-flash", true},
		{"neutral", "http://localhost:8080/v1", "milkai-coder", false},
		{"unparseable URL, neutral model", "://bad", "m", false},
	}
	for _, tt := range tests {
		a := NewFromConfig(config.AgentConfig{URL: tt.url, Model: tt.model})
		if got := a.seedDenied(); got != tt.denied {
			t.Errorf("%s: seedDenied = %v, want %v", tt.name, got, tt.denied)
		}
	}
}

// Where seed is allowed the request must carry it — the whole retry-replay
// contract (one seed per budget) rides on it being there.
func TestStreamCompletion_SeedSentWhenAllowed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, ok := body["seed"]; !ok {
			w.WriteHeader(http.StatusUnprocessableEntity)
			fmt.Fprint(w, `{"message":"seed missing"}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ciao\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()

	a := NewFromConfig(config.AgentConfig{Name: "local", Provider: "bearer", URL: srv.URL, Model: "milkai-coder"})
	text, _, _, _, _, err := a.streamCompletion(context.Background(), []Message{{Role: "user", Content: "ciao"}}, nil, io.Discard, 0)
	if err != nil || text != "ciao" {
		t.Fatalf("text = %q, err = %v, want the seeded request to answer", text, err)
	}
}
