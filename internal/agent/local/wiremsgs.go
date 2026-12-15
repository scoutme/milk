package local

import "encoding/json"

// Wire-level system-message normalization.
//
// Milk records mid-conversation notes as role "system" messages: compaction
// summaries, "[milk] … omitted" markers, the other agent's narrated tool
// trail and cross-agent turns. Lenient servers accept that anywhere. Strict
// chat templates do not — Qwen's raises "System message must be at the
// beginning", Gemma and Mistral reject or reorder — and the failure surfaces
// as an HTTP 500 on the whole request, long after the message was built.
//
// Rather than teach every producer about every template, the OpenAI-compatible
// wire encoding makes the one rule the strict templates share true: a system
// message is only ever first. Every other system message is sent as a user
// message (its text already carries the "[milk] …" / "[name …]" framing), and
// is merged into an adjacent plain-text user message so the sequence does not
// grow consecutive same-role turns that alternation-checking templates also
// reject.
//
// The transform lives in chatRequest.MarshalJSON, so the live request, the
// payload-trim re-marshals and both idle cache re-prime replays go through the
// same bytes: the replay's prefix stays exactly the next request's prefix.
// Session history and the in-memory message list are never modified — only
// the encoding changes — and a request with no non-leading system message
// marshals byte-for-byte as before.

// wireMessages returns msgs as they go on the OpenAI-compatible wire: system
// messages after index 0 become user messages, merged into an adjacent
// plain-text user message when there is one. msgs itself is not modified; when
// nothing needs rewriting it is returned as is.
func wireMessages(msgs []Message) []Message {
	needs := false
	for i := 1; i < len(msgs); i++ {
		if msgs[i].Role == "system" {
			needs = true
			break
		}
	}
	if !needs {
		return msgs
	}

	out := make([]Message, 0, len(msgs))
	// lastDemoted: the last message in out is, or absorbed, a demoted system
	// message. Merging is limited to those: user messages that were already
	// adjacent keep their historical wire shape.
	lastDemoted := false
	for i, m := range msgs {
		demoted := i > 0 && m.Role == "system"
		if demoted {
			m.Role = "user"
		}
		if m.Role == "user" && len(out) > 0 && (demoted || lastDemoted) {
			prev := &out[len(out)-1]
			// Multipart (image) messages are never merged — their text part
			// is the model prompt.
			if prev.Role == "user" &&
				len(prev.ContentParts) == 0 && len(m.ContentParts) == 0 &&
				len(prev.ToolCalls) == 0 && len(m.ToolCalls) == 0 {
				prev.Content = joinWireText(prev.Content, m.Content)
				lastDemoted = true
				continue
			}
		}
		out = append(out, m)
		lastDemoted = demoted
	}
	return out
}

// WireMessages is wireMessages for callers outside the package: a diagnostic
// and test seam (like CacheWarmMessages) for comparing a message list with the
// bytes an OpenAI-compatible request actually carries.
func WireMessages(msgs []Message) []Message { return wireMessages(msgs) }

func joinWireText(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}

// MarshalJSON encodes the request with wireMessages applied to Messages.
// The alias type drops this method so the embedded encode does not recurse;
// every other field marshals exactly as the struct tags say.
func (r chatRequest) MarshalJSON() ([]byte, error) {
	type plain chatRequest
	p := plain(r)
	p.Messages = wireMessages(r.Messages)
	return json.Marshal(p)
}
