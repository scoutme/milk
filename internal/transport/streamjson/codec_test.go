package streamjson

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func baseEvent() *Event {
	return &Event{
		Type:      TypeSystem,
		Subtype:   SubtypeInit,
		SessionID: "sess-1",
		TS:        "2024-01-01T00:00:00Z",
	}
}

func TestEncodeLineCanonical(t *testing.T) {
	ev := baseEvent()
	b, err := EncodeLine(ev)
	if err != nil {
		t.Fatalf("EncodeLine: %v", err)
	}
	if !bytes.HasSuffix(b, []byte("\n")) {
		t.Errorf("line missing trailing newline: %q", b)
	}
	if bytes.Count(b, []byte("\n")) != 1 {
		t.Errorf("want exactly one newline, got %d", bytes.Count(b, []byte("\n")))
	}
	// Compact: no spaces after separators.
	if bytes.Contains(b, []byte(": ")) || bytes.Contains(b, []byte(", ")) {
		t.Errorf("line not compact JSON: %q", b)
	}
	// Round-trips through Decode.
	got, err := Decode(bytes.TrimSuffix(b, []byte("\n")))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if got.Type != TypeSystem || got.Subtype != SubtypeInit || got.SessionID != "sess-1" {
		t.Errorf("round-trip mismatch: %+v", got)
	}
}

func TestEncodeLineMarshalError(t *testing.T) {
	ev := baseEvent()
	ev.Extension = json.RawMessage(`{not valid json`) // invalid RawMessage fails json.Marshal
	if _, err := EncodeLine(ev); err == nil {
		t.Fatal("EncodeLine: want error for invalid extension RawMessage, got nil")
	}
}

func TestDecodeErrors(t *testing.T) {
	if _, err := Decode([]byte(`{"type":"system"}`)); err != nil {
		t.Errorf("valid line: unexpected error %v", err)
	}
	if _, err := Decode([]byte(`{"seq":1}`)); err == nil {
		t.Error("missing type discriminator: want error, got nil")
	}
	if _, err := Decode([]byte(`{not json`)); err == nil {
		t.Error("malformed JSON: want error, got nil")
	}
	if _, err := Decode(nil); err == nil {
		t.Error("empty input: want error, got nil")
	}
	// Error should be wrapped with context.
	_, err := Decode([]byte(`{`))
	if err == nil || !strings.Contains(err.Error(), "streamjson: decode") {
		t.Errorf("error not wrapped: %v", err)
	}
}

func TestEncoderSeqStamping(t *testing.T) {
	var buf bytes.Buffer
	enc := NewEncoder(&buf)
	for i := 0; i < 3; i++ {
		ev := baseEvent()
		ev.Seq = 999 // must be overwritten
		if err := enc.Encode(ev); err != nil {
			t.Fatalf("Encode #%d: %v", i, err)
		}
	}
	dec := NewDecoder(&buf)
	for i := int64(0); i < 3; i++ {
		ev, err := dec.Next()
		if err != nil {
			t.Fatalf("Next #%d: %v", i, err)
		}
		if ev.Seq != i {
			t.Errorf("line %d: seq = %d, want %d", i, ev.Seq, i)
		}
	}
	if _, err := dec.Next(); err != io.EOF {
		t.Errorf("after last line: err = %v, want io.EOF", err)
	}
}

type errWriter struct{ err error }

func (w errWriter) Write([]byte) (int, error) { return 0, w.err }

// Encoder.Encode's marshal-error path: a bad RawMessage fails EncodeLine.
func TestEncoderMarshalError(t *testing.T) {
	enc := NewEncoder(&bytes.Buffer{})
	ev := baseEvent()
	ev.Meta = json.RawMessage(`{broken`)
	if err := enc.Encode(ev); err == nil {
		t.Fatal("Encode with invalid meta: want error, got nil")
	}
}

func TestEncoderWriteError(t *testing.T) {
	want := errors.New("write failed")
	enc := NewEncoder(errWriter{want})
	if err := enc.Encode(baseEvent()); !errors.Is(err, want) {
		t.Errorf("Encode err = %v, want %v", err, want)
	}
}

func TestDecoderSkipsBlankLines(t *testing.T) {
	in := "\n\n" + `{"type":"system","seq":0}` + "\n\n"
	dec := NewDecoder(strings.NewReader(in))
	ev, err := dec.Next()
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if ev.Type != TypeSystem {
		t.Errorf("Type = %q, want system", ev.Type)
	}
	if _, err := dec.Next(); err != io.EOF {
		t.Errorf("err = %v, want io.EOF", err)
	}
}

func TestDecoderMalformedLine(t *testing.T) {
	in := `{"type":"system"}` + "\n" + `{oops` + "\n"
	dec := NewDecoder(strings.NewReader(in))
	if _, err := dec.Next(); err != nil {
		t.Fatalf("first line: %v", err)
	}
	if _, err := dec.Next(); err == nil {
		t.Error("malformed second line: want error, got nil")
	}
}

// errReader fails immediately so the scanner surfaces a non-EOF error.
type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestDecoderReaderError(t *testing.T) {
	want := errors.New("read failed")
	dec := NewDecoder(errReader{want})
	if _, err := dec.Next(); !errors.Is(err, want) {
		t.Errorf("Next err = %v, want %v", err, want)
	}
}

func TestDecoderEmptyInputEOF(t *testing.T) {
	dec := NewDecoder(strings.NewReader(""))
	if _, err := dec.Next(); err != io.EOF {
		t.Errorf("empty stream: err = %v, want io.EOF", err)
	}
}

func TestAsAgent(t *testing.T) {
	// Absent → (nil, nil).
	ev := &Event{}
	if a, err := ev.AsAgent(); a != nil || err != nil {
		t.Errorf("absent: got (%v, %v), want (nil, nil)", a, err)
	}
	// String (role-label) form → (nil, nil).
	ev.Agent = json.RawMessage(`"primary"`)
	if a, err := ev.AsAgent(); a != nil || err != nil {
		t.Errorf("string form: got (%v, %v), want (nil, nil)", a, err)
	}
	// Object form → parsed.
	ev.Agent = json.RawMessage(`{"name":"esc","provider":"p","model":"m","role":"escalation","context_window_tokens":42}`)
	a, err := ev.AsAgent()
	if err != nil {
		t.Fatalf("object form: %v", err)
	}
	if a == nil || a.Name != "esc" || a.Provider != "p" || a.Model != "m" || a.Role != "escalation" || a.ContextWindowTokens != 42 {
		t.Errorf("object form: %+v", a)
	}
	// Invalid JSON → error.
	ev.Agent = json.RawMessage(`{nope`)
	if _, err := ev.AsAgent(); err == nil {
		t.Error("invalid JSON: want error, got nil")
	}
	// Non-object, non-string (number) → error.
	ev.Agent = json.RawMessage(`7`)
	if _, err := ev.AsAgent(); err == nil {
		t.Error("number form: want error, got nil")
	}
}

func TestAgentLabel(t *testing.T) {
	ev := &Event{}
	if s, err := ev.AgentLabel(); s != "" || err != nil {
		t.Errorf("absent: got (%q, %v), want (\"\", nil)", s, err)
	}
	ev.Agent = json.RawMessage(`"escalation"`)
	if s, err := ev.AgentLabel(); s != "escalation" || err != nil {
		t.Errorf("string form: got (%q, %v), want (\"escalation\", nil)", s, err)
	}
	ev.Agent = json.RawMessage(`{"name":"x"}`)
	if _, err := ev.AgentLabel(); err == nil {
		t.Error("object form: want error, got nil")
	}
	ev.Agent = json.RawMessage(`{bad`)
	if _, err := ev.AgentLabel(); err == nil {
		t.Error("invalid JSON: want error, got nil")
	}
}

func TestAsMessageAndMessageText(t *testing.T) {
	// Absent → both (nil/"", nil).
	ev := &Event{}
	if m, err := ev.AsMessage(); m != nil || err != nil {
		t.Errorf("absent AsMessage: (%v, %v)", m, err)
	}
	if s, err := ev.MessageText(); s != "" || err != nil {
		t.Errorf("absent MessageText: (%q, %v)", s, err)
	}
	// String form (system/error): AsMessage → nil, MessageText → value.
	ev.Message = json.RawMessage(`"all good"`)
	if m, err := ev.AsMessage(); m != nil || err != nil {
		t.Errorf("string form AsMessage: (%v, %v), want (nil, nil)", m, err)
	}
	if s, err := ev.MessageText(); s != "all good" || err != nil {
		t.Errorf("string form MessageText: (%q, %v)", s, err)
	}
	// Object form: AsMessage → parsed, MessageText → error.
	ev.Message = json.RawMessage(`{"id":"m1","role":"assistant","content":[{"type":"text","text":"hi"}]}`)
	m, err := ev.AsMessage()
	if err != nil {
		t.Fatalf("object form: %v", err)
	}
	if m == nil || m.ID != "m1" || m.Role != "assistant" || len(m.Content) != 1 || m.Content[0].Text != "hi" {
		t.Errorf("object form: %+v", m)
	}
	if _, err := ev.MessageText(); err == nil {
		t.Error("MessageText on object form: want error, got nil")
	}
	// Malformed JSON → errors on both accessors.
	ev.Message = json.RawMessage(`{broken`)
	if _, err := ev.AsMessage(); err == nil {
		t.Error("malformed AsMessage: want error, got nil")
	}
	if _, err := ev.MessageText(); err == nil {
		t.Error("malformed MessageText: want error, got nil")
	}
	// Object form whose nested free-form field is invalid JSON → error.
	ev.Message = json.RawMessage(`{"role":"assistant","content":[{"type":"tool_use","input":{broken}]}`)
	if _, err := ev.AsMessage(); err == nil {
		t.Error("nested invalid input: want error, got nil")
	}
}

func TestSetMessageRoundTrip(t *testing.T) {
	ev := &Event{}
	// Object form.
	want := &Message{
		ID:   "m9",
		Role: "assistant",
		Content: []ContentBlock{
			{Type: "text", Text: "hello"},
			{Type: "tool_use", ID: "t1", Name: "bash", Input: json.RawMessage(`{"cmd":"ls"}`)},
		},
	}
	if err := ev.SetMessageObject(want); err != nil {
		t.Fatalf("SetMessageObject: %v", err)
	}
	got, err := ev.AsMessage()
	if err != nil {
		t.Fatalf("AsMessage: %v", err)
	}
	if got == nil || got.ID != want.ID || len(got.Content) != 2 || got.Content[1].Name != "bash" {
		t.Errorf("round-trip mismatch: %+v", got)
	}
	// String form overwrites the object form.
	if err := ev.SetMessageText("plain"); err != nil {
		t.Fatalf("SetMessageText: %v", err)
	}
	if s, err := ev.MessageText(); s != "plain" || err != nil {
		t.Errorf("MessageText = (%q, %v)", s, err)
	}
	if m, err := ev.AsMessage(); m != nil || err != nil {
		t.Errorf("AsMessage after SetMessageText: (%v, %v), want (nil, nil)", m, err)
	}
	// Marshal failures: free-form RawMessage inside content is invalid JSON.
	bad := &Message{Role: "assistant", Content: []ContentBlock{
		{Type: "tool_use", Input: json.RawMessage(`{broken`)},
	}}
	if err := ev.SetMessageObject(bad); err == nil {
		t.Error("SetMessageObject with invalid input: want error, got nil")
	}
	// (SetMessageText always succeeds for a plain string — covered above.)
}

func TestDecodeEncodeRoundTripRawFields(t *testing.T) {
	// Free-form RawMessage fields must survive verbatim.
	line := `{"type":"stream_event","session_id":"s","seq":3,"ts":"2024-01-01T00:00:00Z",` +
		`"event":{"type":"tool_args_delta","tool_use_id":"t1","partial_json":"{\"a\":1}",` +
		`"extension":{"vendor":"x"}},"extension":{"k":[1,2]},"_meta":{"m":true}}`
	ev, err := Decode([]byte(line))
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	if ev.Event == nil || ev.Event.ToolUseID != "t1" || ev.Event.PartialJSON != `{"a":1}` {
		t.Errorf("stream payload: %+v", ev.Event)
	}
	if !bytes.Equal(ev.Extension, json.RawMessage(`{"k":[1,2]}`)) {
		t.Errorf("extension not preserved: %s", ev.Extension)
	}
	if !bytes.Equal(ev.Meta, json.RawMessage(`{"m":true}`)) {
		t.Errorf("_meta not preserved: %s", ev.Meta)
	}
	out, err := EncodeLine(ev)
	if err != nil {
		t.Fatalf("EncodeLine: %v", err)
	}
	ev2, err := Decode(bytes.TrimSuffix(out, []byte("\n")))
	if err != nil {
		t.Fatalf("re-Decode: %v", err)
	}
	if !bytes.Equal(ev2.Extension, ev.Extension) || !bytes.Equal(ev2.Meta, ev.Meta) {
		t.Errorf("round-trip lost reserved fields:\n%q\n%q", ev2.Extension, ev2.Meta)
	}
}
