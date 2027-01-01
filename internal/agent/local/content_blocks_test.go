package local

// The content-block parser must survive every thinking shape providers send
// (plain string, list of {type,text} objects, list of strings) and must never
// lose a chunk's visible text to a malformed block — a parse error used to
// make scanSSE drop the whole chunk ("ZUCCHERO" → "CHERO").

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

func TestContentTextShapes(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		text     string
		thinking string
	}{
		{"plain string", `"hello"`, "hello", ""},
		{"empty string", `""`, "", ""},
		{"null", `null`, "", ""},
		{"string thinking", `[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"ok"}]`, "ok", "hmm"},
		{"list-of-objects thinking", `[{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]},{"type":"text","text":"ok"}]`, "ok", "hmm"},
		{"list-of-strings thinking", `[{"type":"thinking","thinking":["a"," ", "b"]}]`, "", "a b"},
		{"thinking accumulates across blocks", `[{"type":"thinking","thinking":"a"},{"type":"thinking","thinking":[{"type":"text","text":"b"}]}]`, "", "ab"},
		{"text only in type-text blocks", `[{"type":"text","text":"one"},{"type":"other","text":"lost"},{"type":"text","text":"two"}]`, "onetwo", ""},
		{"number block skipped, chunk survives", `[42,{"type":"text","text":"ok"}]`, "ok", ""},
		{"unknown thinking shape: block loses thinking only", `[{"type":"thinking","thinking":7,"text":"T"},{"type":"text","text":"ok"}]`, "ok", ""},
		{"null thinking", `[{"type":"thinking","thinking":null},{"type":"text","text":"ok"}]`, "ok", ""},
		{"non-string thinking items ignored", `[{"type":"thinking","thinking":[1,{"text":"x"},"y"]}]`, "", "xy"},
	}
	for _, tt := range tests {
		var c contentText
		if err := json.Unmarshal([]byte(tt.in), &c); err != nil {
			t.Errorf("%s: unmarshal: %v", tt.name, err)
			continue
		}
		if c.Text != tt.text || c.Thinking != tt.thinking {
			t.Errorf("%s: text=%q thinking=%q, want %q / %q", tt.name, c.Text, c.Thinking, tt.text, tt.thinking)
		}
	}
}

// Only a genuinely invalid top-level payload is an error; every block-level
// oddity must stay silent.
func TestContentTextErrors(t *testing.T) {
	for _, in := range []string{`{`, `[`} {
		var c contentText
		if err := json.Unmarshal([]byte(in), &c); err == nil {
			t.Errorf("%s: want an unmarshal error", in)
		}
	}
}

// TestStreamCompletion_ThinkingStringShape: the end-to-end shape the review
// flagged — thinking as a plain string in a typed block, mixed with visible
// text in the same chunk. Both must survive.
func TestStreamCompletion_ThinkingStringShape(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":[{\"type\":\"thinking\",\"thinking\":\"hmm\"},{\"type\":\"text\",\"text\":\"ZUC\"}]}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"CHERO\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	a := NewFromConfig(config.AgentConfig{Name: "magistral", Provider: "bearer", URL: srv.URL, Model: "m"})
	text, _, _, _, reasoning, err := a.streamCompletion(context.Background(), []Message{{Role: "user", Content: "x"}}, nil, io.Discard, 0)
	if err != nil || text != "ZUCCHERO" || reasoning != "hmm" {
		t.Fatalf("text = %q, reasoning = %q, err = %v", text, reasoning, err)
	}
}
