package local

import (
	"encoding/json"
	"net/url"
	"strings"
)

// contentText is a response's "content": a plain string, or the typed block
// list Mistral's reasoning models send, whose thinking blocks are kept apart
// from the visible text.
type contentText struct {
	Text, Thinking string
}

func (c *contentText) UnmarshalJSON(b []byte) error {
	*c = contentText{}
	if len(b) == 0 || b[0] != '[' {
		return json.Unmarshal(b, &c.Text) // null leaves it empty
	}
	var blocks []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Thinking []struct {
			Text string `json:"text"`
		} `json:"thinking"`
	}
	if err := json.Unmarshal(b, &blocks); err != nil {
		return err
	}
	for _, bl := range blocks {
		if bl.Type == "text" {
			c.Text += bl.Text
		}
		for _, t := range bl.Thinking {
			c.Thinking += t.Text
		}
	}
	return nil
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
