package claude

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// --- ParseAskUserQuestionInput + stringField/boolField --------------------

func TestParseAskUserQuestionInput_Coverage(t *testing.T) {
	if got := ParseAskUserQuestionInput(map[string]any{}); got != nil {
		t.Errorf("missing questions = %#v, want nil", got)
	}
	if got := ParseAskUserQuestionInput(map[string]any{"questions": "nope"}); got != nil {
		t.Errorf("non-list questions = %#v, want nil", got)
	}

	in := map[string]any{"questions": []any{
		map[string]any{
			"question":    "Q1?",
			"header":      "H1",
			"multiSelect": true,
			"options": []any{
				map[string]any{"label": "A", "description": "first"},
				"junk",
				map[string]any{"label": 42},
			},
		},
		"not-a-map",
		map[string]any{"question": 7, "multiSelect": "yes"},
	}}
	got := ParseAskUserQuestionInput(in)
	if len(got) != 2 {
		t.Fatalf("got %d questions, want 2 (non-map entries skipped): %#v", len(got), got)
	}
	q := got[0]
	if q.Question != "Q1?" || q.Header != "H1" || !q.MultiSelect {
		t.Errorf("q1 = %#v", q)
	}
	if len(q.Options) != 2 {
		t.Fatalf("q1 options = %#v, want 2 (junk skipped, label 42 → empty)", q.Options)
	}
	if q.Options[0].Label != "A" || q.Options[0].Description != "first" {
		t.Errorf("opt0 = %#v", q.Options[0])
	}
	if q.Options[1].Label != "" || q.Options[1].Description != "" {
		t.Errorf("opt1 (non-string label) = %#v, want empty fields", q.Options[1])
	}
	if empty := got[1]; empty.Question != "" || empty.Header != "" || empty.MultiSelect {
		t.Errorf("empty question = %#v, want zero fields from stringField/boolField fallbacks", empty)
	}
}

// --- contentBlockText -----------------------------------------------------

func TestContentBlockText_Coverage(t *testing.T) {
	if got := contentBlockText("plain"); got != "plain" {
		t.Errorf("string content = %q", got)
	}
	if got := contentBlockText(42); got != "" {
		t.Errorf("unsupported type = %q, want empty", got)
	}
	blocks := []any{
		map[string]any{"type": "text", "text": "one"},
		map[string]any{"type": "image"},
		map[string]any{"type": "text", "text": ""},
		map[string]any{"type": "text", "text": "two"},
		"junk",
	}
	if got := contentBlockText(blocks); got != "one\ntwo" {
		t.Errorf("block list = %q, want %q", got, "one\ntwo")
	}
}

// --- parseWorkflowTranscriptDir ------------------------------------------

func TestParseWorkflowTranscriptDir_Coverage(t *testing.T) {
	if got := parseWorkflowTranscriptDir("nothing here"); got != "" {
		t.Errorf("no marker = %q, want empty", got)
	}
	if got := parseWorkflowTranscriptDir(map[string]any{}); got != "" {
		t.Errorf("unsupported content = %q, want empty", got)
	}
	marker := workflowLaunchedMarker
	if got := parseWorkflowTranscriptDir(marker + "\nTranscript dir:  /tmp/wf \nmore"); got != "/tmp/wf" {
		t.Errorf("string content dir = %q, want /tmp/wf (trimmed)", got)
	}
	if got := parseWorkflowTranscriptDir(marker + "\nno dir line"); got != "" {
		t.Errorf("marker without dir = %q, want empty", got)
	}
	blocks := []any{
		map[string]any{"type": "image"},
		map[string]any{"type": "text", "text": marker + "\nTranscript dir: /x/y"},
	}
	if got := parseWorkflowTranscriptDir(blocks); got != "/x/y" {
		t.Errorf("block content dir = %q, want /x/y", got)
	}
}

// --- flushResponseSegment -------------------------------------------------

func TestFlushResponseSegment_Coverage(t *testing.T) {
	var segs []string
	cb := eventCallbacks{onResponseSegment: func(s string) { segs = append(segs, s) }}
	res := &ParseResult{}
	var buf strings.Builder

	// Nil callback must be a no-op.
	flushResponseSegment(res, &buf, eventCallbacks{})
	buf.WriteString("hi")
	flushResponseSegment(res, &buf, eventCallbacks{})
	if len(segs) != 0 {
		t.Fatalf("nil callback forwarded segments: %v", segs)
	}

	// First flush forwards the trimmed segment, second does not repeat it.
	flushResponseSegment(res, &buf, cb)
	if len(segs) != 1 || segs[0] != "hi" {
		t.Fatalf("segments = %v, want [hi]", segs)
	}
	flushResponseSegment(res, &buf, cb)
	if len(segs) != 1 {
		t.Fatalf("repeat flush forwarded again: %v", segs)
	}

	// Stale-high segFlushLen clamps instead of panicking, then recovers.
	res.segFlushLen = 999
	buf.Reset()
	buf.WriteString("x")
	flushResponseSegment(res, &buf, cb)
	if len(segs) != 1 {
		t.Fatalf("clamped flush must not forward: %v", segs)
	}
	buf.WriteString("yz")
	flushResponseSegment(res, &buf, cb)
	if len(segs) != 2 || segs[1] != "yz" {
		t.Fatalf("recovery segments = %v, want [hi yz]", segs)
	}
}

// --- applyUserMessage -----------------------------------------------------

func TestApplyUserMessage_Coverage(t *testing.T) {
	// Nil registry: early return, no panic.
	applyUserMessage(&ParseResult{}, []byte(`{"message":{"content":[]}}`), eventCallbacks{})

	// Malformed JSON: early return.
	applyUserMessage(&ParseResult{}, []byte("garbage"), eventCallbacks{
		toolRegistry: map[string]StreamClosedRecord{},
	})
	// Wrong shape for the struct: unmarshal error, early return.
	applyUserMessage(&ParseResult{}, []byte(`{"message":{"content":"str"}}`), eventCallbacks{
		toolRegistry: map[string]StreamClosedRecord{},
	})

	reg := map[string]StreamClosedRecord{
		"t1": {ToolUseID: "t1", Name: "Bash", Input: map[string]any{"cmd": "ls"}},
	}
	var results [][4]any
	cb := eventCallbacks{
		toolRegistry: reg,
		onToolResult: func(id, name, result string, isError bool) {
			results = append(results, [4]any{id, name, result, isError})
		},
	}

	// Registered tool + "Stream closed" error → denial recorded with Name.
	res := &ParseResult{}
	raw := `{"message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"Stream closed","is_error":true}]}}`
	applyUserMessage(res, []byte(raw), cb)
	if len(res.StreamClosedDenials) != 1 || res.StreamClosedDenials[0].Name != "Bash" {
		t.Fatalf("denials = %#v, want [Bash]", res.StreamClosedDenials)
	}
	if len(results) != 1 || results[0][1] != "Bash" || results[0][3] != true {
		t.Fatalf("onToolResult = %#v", results)
	}

	// Unknown tool_use_id → recorded with just the ID; callback falls back to "tool".
	res2 := &ParseResult{}
	raw2 := `{"message":{"content":[{"type":"tool_result","tool_use_id":"t9","content":"Stream closed","is_error":true}]}}`
	applyUserMessage(res2, []byte(raw2), cb)
	if len(res2.StreamClosedDenials) != 1 || res2.StreamClosedDenials[0].ToolUseID != "t9" ||
		res2.StreamClosedDenials[0].Name != "" {
		t.Fatalf("unknown-id denial = %#v", res2.StreamClosedDenials)
	}
	if results[len(results)-1][1] != "tool" {
		t.Errorf("unknown-id callback name = %v, want fallback \"tool\"", results[len(results)-1][1])
	}

	// Error content that is NOT "Stream closed" → no denial.
	res3 := &ParseResult{}
	raw3 := `{"message":{"content":[{"type":"tool_result","tool_use_id":"t1","content":"boom","is_error":true}]}}`
	applyUserMessage(res3, []byte(raw3), cb)
	if len(res3.StreamClosedDenials) != 0 {
		t.Errorf("non-stream-closed error recorded: %#v", res3.StreamClosedDenials)
	}

	// Non-error workflow launch in block form → pending workflow dir.
	res4 := &ParseResult{}
	raw4 := `{"message":{"content":[
		{"type":"text","content-block":"skipped"},
		{"type":"tool_result","tool_use_id":"t2","is_error":false,
		 "content":[{"type":"text","text":"Workflow launched in background.\nTranscript dir: /tmp/wf"}]}]}}`
	applyUserMessage(res4, []byte(raw4), cb)
	if !res4.HasPendingWorkflow || res4.PendingWorkflowDir != "/tmp/wf" {
		t.Errorf("workflow = %v/%q, want true//tmp/wf", res4.HasPendingWorkflow, res4.PendingWorkflowDir)
	}
	if len(res4.StreamClosedDenials) != 0 {
		t.Errorf("non-error produced denial: %#v", res4.StreamClosedDenials)
	}
	last := results[len(results)-1]
	if last[2] != "Workflow launched in background.\nTranscript dir: /tmp/wf" {
		t.Errorf("block-form callback text = %q", last[2])
	}

	// Callback-less with registry: still records, no panic.
	res5 := &ParseResult{}
	applyUserMessage(res5, []byte(raw), eventCallbacks{toolRegistry: reg})
	if len(res5.StreamClosedDenials) != 1 {
		t.Errorf("no-callback denial = %#v", res5.StreamClosedDenials)
	}
}

// --- perceptTagPair / consumerHintFrom ------------------------------------

func TestPerceptTagPair_Coverage(t *testing.T) {
	o, c := perceptTagPair("ab1c2d")
	if o != "<milk:percept:ab1c2d>" || c != "</milk:percept:ab1c2d>" {
		t.Errorf("pair = %q/%q", o, c)
	}
	o, c = perceptTagPair("")
	if o != perceptOpenLegacy || c != perceptCloseLegacy {
		t.Errorf("empty nonce pair = %q/%q, want legacy", o, c)
	}
}

func TestConsumerHintFrom_Coverage(t *testing.T) {
	names := []string{"local", "claude"}
	if body, hint := consumerHintFrom("@claude: hi", names); body != "hi" || hint != "claude" {
		t.Errorf("match = %q/%q", body, hint)
	}
	if body, hint := consumerHintFrom("hi", names); body != "hi" || hint != "" {
		t.Errorf("no prefix = %q/%q", body, hint)
	}
	if body, hint := consumerHintFrom("@other: hi", []string{"", "local"}); body != "@other: hi" || hint != "" {
		t.Errorf("empty-name skip = %q/%q", body, hint)
	}
	if body, hint := consumerHintFrom("@local: hi", nil); body != "@local: hi" || hint != "" {
		t.Errorf("nil names = %q/%q", body, hint)
	}
}

// --- stripPerceptTags / stripTagsByPrefix / nextCodeSpanEnd ---------------

func TestStripPerceptTags_Coverage(t *testing.T) {
	if got := stripPerceptTags("  pad  ", ""); got != "pad" {
		t.Errorf("no tags = %q, want trimmed pad", got)
	}
	if got := stripPerceptTags("a <milk:percept:n1>secret</milk:percept:n1> b", "n1"); got != "a  b" {
		t.Errorf("nonce tag = %q", got)
	}
	// Stale nonce (different from current) is still stripped.
	if got := stripPerceptTags("a <milk:percept:old>secret</milk:percept:old> b", "new"); got != "a  b" {
		t.Errorf("stale nonce = %q", got)
	}
	// Code spans pass through untouched.
	span := "keep `x <milk:percept:n1>y</milk:percept:n1> z` end"
	if got := stripPerceptTags(span, ""); got != span {
		t.Errorf("code span = %q, want passthrough", got)
	}
	// Backtick with no closer → rest passes through, trimmed.
	if got := stripPerceptTags("unclosed ` back", ""); got != "unclosed ` back" {
		t.Errorf("unclosed span = %q", got)
	}
	// Open tag after a code span that never closes → whole string passthrough.
	raw := "a ` <milk:percept:n1>x</milk:percept:n1> b"
	if got := stripPerceptTags(raw, ""); got != raw {
		t.Errorf("tag after unclosed span = %q", got)
	}
}

func TestStripTagsByPrefix_Coverage(t *testing.T) {
	if got := stripTagsByPrefix("a <milk:need:n1>req</milk:need:n1> b", needOpenPrefix); got != "a  b" {
		t.Errorf("need tag = %q", got)
	}
	span := "keep `<milk:need:n1>x</milk:need:n1>` span"
	if got := stripTagsByPrefix(span, needOpenPrefix); got != span {
		t.Errorf("code span = %q, want passthrough", got)
	}
	if got := stripTagsByPrefix("unclosed ` here", needOpenPrefix); got != "unclosed ` here" {
		t.Errorf("unclosed span = %q", got)
	}
	if got := stripTagsByPrefix("  plain  ", needOpenPrefix); got != "plain" {
		t.Errorf("plain = %q, want trimmed", got)
	}
}

func TestNextCodeSpanEnd_Coverage(t *testing.T) {
	if got := nextCodeSpanEnd("`abc`", 0); got != 5 {
		t.Errorf("single = %d, want 5", got)
	}
	if got := nextCodeSpanEnd("``abc``", 0); got != 7 {
		t.Errorf("double = %d, want 7", got)
	}
	if got := nextCodeSpanEnd("`abc", 0); got != -1 {
		t.Errorf("unclosed = %d, want -1", got)
	}
	// An inner single backtick inside a double-span does not close it.
	if got := nextCodeSpanEnd("``a`b``", 0); got != 7 {
		t.Errorf("inner tick = %d, want 7", got)
	}
}

// --- tagWriter ------------------------------------------------------------

func TestTagWriter_WriteAndFlush_Coverage(t *testing.T) {
	var out bytes.Buffer
	var bodies []string
	tw := &tagWriter{w: &out, openPrefix: needOpenPrefix, recordNonce: "n1"}
	tw.onTag = func(b string) { bodies = append(bodies, b) }

	// Complete tag: body recorded (nonce matches), tag stripped, tail kept.
	io.WriteString(tw, "hello <milk:need:n1>do it</milk:need:n1> tail")
	tw.flush()
	got := out.String()
	if !strings.Contains(got, "hello") || !strings.Contains(got, "tail") || strings.Contains(got, "<milk:need") {
		t.Errorf("output = %q", got)
	}
	if len(bodies) != 1 || bodies[0] != "do it" {
		t.Errorf("bodies = %v, want [do it]", bodies)
	}

	// Wrong nonce: stripped, no callback.
	out.Reset()
	bodies = nil
	tw = &tagWriter{w: &out, openPrefix: needOpenPrefix, recordNonce: "n1"}
	tw.onTag = func(b string) { bodies = append(bodies, b) }
	io.WriteString(tw, "<milk:need:other>skip</milk:need:other>")
	tw.flush()
	if out.String() != "" || len(bodies) != 0 {
		t.Errorf("wrong nonce: out=%q bodies=%v", out.String(), bodies)
	}

	// Code span: tag inside passes through, no callback.
	out.Reset()
	bodies = nil
	tw = &tagWriter{w: &out, openPrefix: needOpenPrefix, recordNonce: "n1"}
	tw.onTag = func(b string) { bodies = append(bodies, b) }
	io.WriteString(tw, "a `x <milk:need:n1>y</milk:need:n1> z` b")
	tw.flush()
	got = out.String()
	if !strings.Contains(got, "<milk:need:n1>") || len(bodies) != 0 {
		t.Errorf("code span: out=%q bodies=%v", got, bodies)
	}

	// Unclosed tag: prefix flushed at open, body discarded by flush.
	out.Reset()
	tw = &tagWriter{w: &out, openPrefix: needOpenPrefix, recordNonce: "n1"}
	tw.onTag = func(string) { t.Error("unclosed tag must not fire onTag") }
	io.WriteString(tw, "pre <milk:need:n1>body")
	tw.flush()
	if out.String() != "pre " {
		t.Errorf("unclosed out = %q, want %q", out.String(), "pre ")
	}

	// Partial open prefix retained across Writes, completed in the second.
	out.Reset()
	bodies = nil
	tw = &tagWriter{w: &out, openPrefix: needOpenPrefix, recordNonce: "n1"}
	tw.onTag = func(b string) { bodies = append(bodies, b) }
	io.WriteString(tw, "<milk:ne")
	io.WriteString(tw, "ed:n1>ok</milk:need:n1>!")
	tw.flush()
	if out.String() != "!" || len(bodies) != 1 || bodies[0] != "ok" {
		t.Errorf("split write: out=%q bodies=%v", out.String(), bodies)
	}

	// flush() with a buffered non-tag remainder writes it out.
	out.Reset()
	tw = &tagWriter{w: &out, openPrefix: needOpenPrefix, recordNonce: "n1"}
	io.WriteString(tw, "<milk")
	tw.flush()
	if out.String() != "<milk" {
		t.Errorf("flush remainder = %q, want %q", out.String(), "<milk")
	}
}

// --- perceptWriter --------------------------------------------------------

func TestPerceptWriter_WriteAndFlush_Coverage(t *testing.T) {
	var out bytes.Buffer
	var got [][2]string
	pw := &perceptWriter{w: &out, recordNonce: "n1", agentNames: []string{"local", "claude"}}
	pw.onPercept = func(content, hint string) { got = append(got, [2]string{content, hint}) }

	// Matching nonce + @local hint: body recorded with hint, tag stripped.
	io.WriteString(pw, "x <milk:percept:n1>@local: remember this</milk:percept:n1> y")
	pw.flush()
	s := out.String()
	if !strings.Contains(s, "x") || !strings.Contains(s, "y") || strings.Contains(s, "<milk:percept") {
		t.Errorf("output = %q", s)
	}
	if len(got) != 1 || got[0][0] != "remember this" || got[0][1] != "local" {
		t.Errorf("onPercept = %v, want [[remember this local]]", got)
	}

	// Wrong nonce: stripped, not recorded.
	out.Reset()
	got = nil
	pw = &perceptWriter{w: &out, recordNonce: "n1", agentNames: []string{"local"}}
	pw.onPercept = func(c, h string) { got = append(got, [2]string{c, h}) }
	io.WriteString(pw, "<milk:percept:old>secret</milk:percept:old>")
	pw.flush()
	if out.String() != "" || len(got) != 0 {
		t.Errorf("wrong nonce: out=%q got=%v", out.String(), got)
	}

	// Empty (whitespace-only) body: stripped, no record.
	out.Reset()
	got = nil
	pw = &perceptWriter{w: &out, recordNonce: "n1"}
	pw.onPercept = func(c, h string) { got = append(got, [2]string{c, h}) }
	io.WriteString(pw, "<milk:percept:n1>   </milk:percept:n1>")
	pw.flush()
	if out.String() != "" || len(got) != 0 {
		t.Errorf("empty body: out=%q got=%v", out.String(), got)
	}

	// Code span passthrough: tag inside backticks untouched, no record.
	out.Reset()
	got = nil
	pw = &perceptWriter{w: &out, recordNonce: "n1"}
	pw.onPercept = func(c, h string) { got = append(got, [2]string{c, h}) }
	io.WriteString(pw, "a `x <milk:percept:n1>y</milk:percept:n1> z` b")
	pw.flush()
	s = out.String()
	if !strings.Contains(s, "<milk:percept:n1>") || len(got) != 0 {
		t.Errorf("code span: out=%q got=%v", s, got)
	}

	// Unclosed tag: open prefix flushed, body discarded by flush.
	out.Reset()
	pw = &perceptWriter{w: &out, recordNonce: "n1"}
	io.WriteString(pw, "pre <milk:percept:n1>body")
	pw.flush()
	if out.String() != "pre " {
		t.Errorf("unclosed out = %q, want %q", out.String(), "pre ")
	}

	// flush() with a buffered non-tag remainder writes it out.
	out.Reset()
	pw = &perceptWriter{w: &out, recordNonce: "n1"}
	io.WriteString(pw, "<milk")
	pw.flush()
	if out.String() != "<milk" {
		t.Errorf("flush remainder = %q, want %q", out.String(), "<milk")
	}
}
