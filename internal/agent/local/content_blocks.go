package local

import (
	"encoding/json"
	"net/url"
	"strings"
)

// contentText is a response's "content": a plain string, or the typed block
// list reasoning models send, whose thinking blocks are kept apart from the
// visible text. Providers disagree on the thinking shape — a plain string
// (Anthropic's and Mistral's wire form), a list of {type,text} objects
// (OpenAI-style), a list of strings — and a chunk must survive all of them:
// a block whose shape is unknown loses its own thinking, never the chunk's
// visible text (a parse error here made scanSSE drop whole chunks, losing
// the start of answers).
type contentText struct {
	Text, Thinking string
}

func (c *contentText) UnmarshalJSON(b []byte) error {
	*c = contentText{}
	if len(b) == 0 || b[0] != '[' {
		return json.Unmarshal(b, &c.Text) // null leaves it empty
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(b, &blocks); err != nil {
		return err
	}
	for _, raw := range blocks {
		var head struct {
			Type     string          `json:"type"`
			Text     string          `json:"text"`
			Thinking json.RawMessage `json:"thinking"`
		}
		if err := json.Unmarshal(raw, &head); err != nil {
			continue // unknown block shape: lose the block, not the chunk
		}
		if head.Type == "text" {
			c.Text += head.Text
		}
		c.Thinking += thinkingText(head.Thinking)
	}
	return nil
}

// thinkingText reads a block's "thinking" payload in the shapes providers
// send: a plain string, a list of {type,text} objects, a list of strings.
// Unknown shapes contribute nothing.
func thinkingText(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	switch {
	case len(s) == 0 || s == "null":
		return ""
	case s[0] == '"':
		// raw is a json.RawMessage that parsed inside the block above: a
		// value starting with " IS a valid JSON string — no error branch
		// exists to cover (the defensive check was removed, not hidden).
		var str string
		_ = json.Unmarshal(raw, &str)
		return str
	case s[0] == '[':
		// ditto: an array payload always unmarshals into []RawMessage.
		var items []json.RawMessage
		_ = json.Unmarshal(raw, &items)
		var out strings.Builder
		for _, it := range items {
			var str string
			if err := json.Unmarshal(it, &str); err == nil {
				out.WriteString(str)
				continue
			}
			var obj struct {
				Text string `json:"text"`
			}
			if err := json.Unmarshal(it, &obj); err == nil {
				out.WriteString(obj.Text)
			}
		}
		return out.String()
	}
	return ""
}

// seedDenied reports whether the provider rejects the request over the
// "seed" field (Mistral 422 "Extra inputs are not permitted", Gemini 400).
// The check errs on denial: an unsent seed only loses retry determinism, a
// rejected request loses the turn — so both the URL family and the model
// name are consulted (a gateway URL alone cannot identify the backend
// behind it).
func (a *Agent) seedDenied() bool {
	if u, err := url.Parse(a.baseURL); err == nil {
		h := strings.ToLower(u.Hostname())
		if strings.HasSuffix(h, "mistral.ai") || h == "generativelanguage.googleapis.com" {
			return true
		}
	}
	m := strings.ToLower(a.model)
	return strings.Contains(m, "mistral") || strings.Contains(m, "magistral") || strings.Contains(m, "gemini")
}

// acceptedMessages is msgs as this provider accepts them: Mistral rejects the
// whole request (422) when a history message carries reasoning_content.
func (a *Agent) acceptedMessages(msgs []Message) []Message {
	u, err := url.Parse(a.baseURL)
	if err != nil || !strings.HasSuffix(u.Hostname(), "mistral.ai") {
		return msgs
	}
	out := append([]Message(nil), msgs...)
	for i := range out {
		out[i].ReasoningContent = ""
	}
	return out
}
