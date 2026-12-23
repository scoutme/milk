package smolagent

import (
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/agent/subprocess"
)

func TestParser_ParseEvents(t *testing.T) {
	input := strings.Join([]string{
		`{"type":"system","session_id":"sess-42"}`,
		`{"type":"system","warning":"mcp connect failed"}`,
		`{"type":"step","number":1,"thought":"need the answer","code":"print(1)"}`,
		`{"type":"step","number":2,"code":"print(2)"}`,
		`{"type":"step","number":3,"thought":"done thinking"}`,
		`{"type":"observation","content":"42"}`,
		`{"type":"observation","content":""}`,
		`{"type":"text_delta","text":"streamed "}`,
		`{"type":"final_answer","text":"The answer is 42"}`,
		`{"type":"final_answer","text":""}`,
		`{"type":"result","is_error":false,"input_tokens":10,"output_tokens":5,"total_cost_usd":0.25}`,
		`not json at all`,
		``,
	}, "\n")

	var out strings.Builder
	res, err := (&Parser{}).Parse(strings.NewReader(input), &out, subprocess.ParseOpts{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	got := out.String()

	if res.SessionID != "sess-42" {
		t.Errorf("SessionID = %q, want sess-42", res.SessionID)
	}
	if !strings.Contains(got, "mcp connect failed") {
		t.Errorf("system warning not displayed: %q", got)
	}
	if strings.Contains(res.Text, "mcp connect failed") {
		t.Errorf("warning must not fold into Text: %q", res.Text)
	}
	for _, want := range []string{"» step 1: need the answer", "```python\nprint(1)\n```",
		"print(2)", "done thinking", "» observation: 42", "streamed ", "The answer is 42"} {
		if !strings.Contains(got, want) {
			t.Errorf("output missing %q:\n%s", want, got)
		}
	}
	if !strings.Contains(res.Text, "The answer is 42") {
		t.Errorf("Text = %q, want final answer folded in", res.Text)
	}
	if res.InputTokens != 10 || res.OutputTokens != 5 || res.TotalCostUSD != 0.25 {
		t.Errorf("tokens/cost not parsed: %+v", res)
	}
	if res.IsError {
		t.Errorf("IsError = true for success result")
	}
	if res.EndsWithQ {
		t.Errorf("EndsWithQ = true, answer has no question mark")
	}
	// Empty observation/final_answer events must be no-ops.
	if strings.Contains(got, "observation: \x1b[0m") {
		t.Errorf("empty observation produced output: %q", got)
	}
}

func TestParser_ErrorResultAndQuestion(t *testing.T) {
	input := strings.Join([]string{
		`{"type":"text_delta","text":"Try again?"}`,
		`{"type":"result","is_error":true,"error":"model exploded"}`,
	}, "\n")
	var out strings.Builder
	res, err := (&Parser{}).Parse(strings.NewReader(input), &out, subprocess.ParseOpts{})
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !res.IsError {
		t.Errorf("IsError = false, want true")
	}
	if !strings.Contains(out.String(), "model exploded") {
		t.Errorf("error message not displayed: %q", out.String())
	}
	if !res.EndsWithQ {
		t.Errorf("EndsWithQ = false, text ends with '?'")
	}
}

func TestParser_DebugLogAndCallbacks(t *testing.T) {
	input := `{"type":"system","session_id":"s"}` + "\n" + `{"type":"final_answer","text":"hi"}` + "\n"
	var out, dbg strings.Builder
	opts := subprocess.ParseOpts{DebugLog: &dbg}
	res, err := (&Parser{}).Parse(strings.NewReader(input), &out, opts)
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if !strings.Contains(dbg.String(), "session_id") || !strings.Contains(dbg.String(), "final_answer") {
		t.Errorf("debug log missing raw lines: %q", dbg.String())
	}
	if res.Text != "hi" {
		t.Errorf("Text = %q", res.Text)
	}
}
