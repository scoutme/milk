package main

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/mockrecorder"
)

// captureStdout redirects os.Stdout for the duration of fn and returns what
// was written. Tests using it must not run in parallel.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	_ = w.Close()
	b, err := io.ReadAll(r)
	_ = r.Close()
	if err != nil {
		t.Fatalf("read captured stdout: %v", err)
	}
	return string(b)
}

// parseNDJSON parses newline-delimited JSON objects from captured output.
func parseNDJSON(t *testing.T, out string) []map[string]any {
	t.Helper()
	var events []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid NDJSON line %q: %v", line, err)
		}
		events = append(events, m)
	}
	return events
}

// resetClaudeFlags resets the claude command globals to known values and
// restores the previous values when the test finishes.
func resetClaudeFlags(t *testing.T) {
	t.Helper()
	oldSession, oldResume := claudeSessionID, claudeResume
	oldFormat, oldPrint := claudeOutputFormat, claudePrint
	oldSkip, oldRecDir := claudeSkipPerms, claudeRecDir
	oldName, oldVerbose := claudeRecName, claudeVerbose
	oldPartials := claudeIncludePartials
	oldAllowed, oldMCP := claudeAllowedTools, claudeMCPConfig
	oldAddDirs := append([]string(nil), claudeAddDirs...)
	oldAppend := append([]string(nil), claudeAppendSysPrompt...)
	t.Cleanup(func() {
		claudeSessionID, claudeResume = oldSession, oldResume
		claudeOutputFormat, claudePrint = oldFormat, oldPrint
		claudeSkipPerms, claudeRecDir = oldSkip, oldRecDir
		claudeRecName, claudeVerbose = oldName, oldVerbose
		claudeIncludePartials = oldPartials
		claudeAllowedTools, claudeMCPConfig = oldAllowed, oldMCP
		claudeAddDirs, claudeAppendSysPrompt = oldAddDirs, oldAppend
	})
	claudeSessionID, claudeResume = "", ""
	claudeOutputFormat, claudePrint = "stream-json", false
	claudeSkipPerms = false
	claudeRecDir = t.TempDir()
	claudeRecName = "test-mock"
	claudeVerbose, claudeIncludePartials = false, false
	claudeAllowedTools, claudeMCPConfig = "", ""
	claudeAddDirs, claudeAppendSysPrompt = nil, nil
}

func TestEmitSystemEvent(t *testing.T) {
	out := captureStdout(t, func() { emitSystemEvent("sess-1") })
	events := parseNDJSON(t, out)
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d (%q)", len(events), out)
	}
	ev := events[0]
	if ev["type"] != "system" || ev["subtype"] != "init" || ev["session_id"] != "sess-1" {
		t.Fatalf("unexpected system event: %#v", ev)
	}
}

func TestEmitTextDeltas(t *testing.T) {
	t.Run("words", func(t *testing.T) {
		out := captureStdout(t, func() { emitTextDeltas("one two three") })
		events := parseNDJSON(t, out)
		if len(events) != 3 {
			t.Fatalf("want 3 delta events, got %d", len(events))
		}
		var texts []string
		for _, ev := range events {
			if ev["type"] != "stream_event" {
				t.Fatalf("unexpected event type: %#v", ev)
			}
			event, _ := ev["event"].(map[string]any)
			delta, _ := event["delta"].(map[string]any)
			if delta["type"] != "text_delta" {
				t.Fatalf("unexpected delta type: %#v", delta)
			}
			text, _ := delta["text"].(string)
			texts = append(texts, text)
		}
		want := []string{"one ", "two ", "three"}
		for i := range want {
			if texts[i] != want[i] {
				t.Errorf("chunk %d = %q, want %q", i, texts[i], want[i])
			}
		}
	})

	t.Run("empty", func(t *testing.T) {
		out := captureStdout(t, func() { emitTextDeltas("   \n ") })
		if out != "" {
			t.Fatalf("want no output for empty text, got %q", out)
		}
	})
}

func TestEmitToolCallEvent(t *testing.T) {
	calls := []mockrecorder.ToolCallRecord{
		{Name: "bash", Args: map[string]any{"command": "echo hi"}},
		{Name: "read", Args: map[string]any{"path": "/tmp/x"}},
	}
	out := captureStdout(t, func() { emitToolCallEvent("sess-2", calls) })
	events := parseNDJSON(t, out)
	if len(events) != 1 {
		t.Fatalf("want 1 event, got %d", len(events))
	}
	ev := events[0]
	if ev["type"] != "assistant" || ev["session_id"] != "sess-2" {
		t.Fatalf("unexpected assistant event: %#v", ev)
	}
	msg, _ := ev["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	if len(content) != 2 {
		t.Fatalf("want 2 content blocks, got %d", len(content))
	}
	first, _ := content[0].(map[string]any)
	if first["type"] != "tool_use" || first["name"] != "bash" || first["id"] != "toolu_mock_0" {
		t.Fatalf("unexpected first block: %#v", first)
	}
	input, ok := first["input"].(map[string]any)
	if !ok || input["command"] != "echo hi" {
		t.Fatalf("unexpected input: %#v", first["input"])
	}
	second, _ := content[1].(map[string]any)
	if second["id"] != "toolu_mock_1" || second["name"] != "read" {
		t.Fatalf("unexpected second block: %#v", second)
	}
}

func TestEmitResultEvent(t *testing.T) {
	t.Run("text result", func(t *testing.T) {
		out := captureStdout(t, func() { emitResultEvent("sess-3", "the answer", false) })
		events := parseNDJSON(t, out)
		if len(events) != 1 {
			t.Fatalf("want 1 event, got %d", len(events))
		}
		ev := events[0]
		if ev["type"] != "result" || ev["subtype"] != "success" {
			t.Fatalf("unexpected result event: %#v", ev)
		}
		if ev["result"] != "the answer" || ev["session_id"] != "sess-3" || ev["is_error"] != false {
			t.Fatalf("unexpected result fields: %#v", ev)
		}
		usage, _ := ev["usage"].(map[string]any)
		if usage["input_tokens"] != float64(10) || usage["output_tokens"] != float64(20) {
			t.Fatalf("unexpected usage: %#v", usage)
		}
	})

	t.Run("tool call result is empty", func(t *testing.T) {
		out := captureStdout(t, func() { emitResultEvent("sess-4", "should be discarded", true) })
		events := parseNDJSON(t, out)
		if len(events) != 1 {
			t.Fatalf("want 1 event, got %d", len(events))
		}
		if events[0]["result"] != "" {
			t.Fatalf("want empty result for tool call, got %#v", events[0]["result"])
		}
	})
}

func TestWriteNDJSON(t *testing.T) {
	out := captureStdout(t, func() { writeNDJSON(map[string]any{"a": 1, "b": "x"}) })
	if strings.Count(strings.TrimSpace(out), "\n") != 0 {
		t.Fatalf("want a single line, got %q", out)
	}
	events := parseNDJSON(t, out)
	if len(events) != 1 || events[0]["a"] != float64(1) || events[0]["b"] != "x" {
		t.Fatalf("unexpected output: %#v", events)
	}
}

func TestReadSysPromptFiles(t *testing.T) {
	dir := t.TempDir()
	p1 := filepath.Join(dir, "one.txt")
	p2 := filepath.Join(dir, "two.txt")
	if err := os.WriteFile(p1, []byte("  first summary \n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p2, []byte("second summary"), 0o644); err != nil {
		t.Fatal(err)
	}
	got := readSysPromptFiles([]string{p1, filepath.Join(dir, "missing.txt"), p2})
	want := "first summary\nsecond summary"
	if got != want {
		t.Fatalf("readSysPromptFiles = %q, want %q", got, want)
	}
	if out := readSysPromptFiles(nil); out != "" {
		t.Fatalf("readSysPromptFiles(nil) = %q, want empty", out)
	}
	if out := readSysPromptFiles([]string{filepath.Join(dir, "missing.txt")}); out != "" {
		t.Fatalf("missing file should yield empty string, got %q", out)
	}
}

// runClaudeCaptured runs runClaude with the given args under captured stdout.
func runClaudeCaptured(t *testing.T, args []string) string {
	t.Helper()
	return captureStdout(t, func() {
		if err := runClaude(claudeCmd, args); err != nil {
			t.Errorf("runClaude returned error: %v", err)
		}
	})
}

func TestRunClaudePlainPrompt(t *testing.T) {
	resetClaudeFlags(t)
	claudeSessionID = "fixed-session"

	out := runClaudeCaptured(t, []string{"hello", "world"})
	events := parseNDJSON(t, out)
	if len(events) != 2 {
		t.Fatalf("want system+result events, got %d: %q", len(events), out)
	}
	if events[0]["type"] != "system" || events[0]["session_id"] != "fixed-session" {
		t.Fatalf("unexpected first event: %#v", events[0])
	}
	res := events[1]
	if res["type"] != "result" {
		t.Fatalf("unexpected second event: %#v", res)
	}
	if text, _ := res["result"].(string); !strings.Contains(text, "response for: hello world") {
		t.Fatalf("result text = %#v", res["result"])
	}

	// The turn must be recorded in the temp recording dir.
	sessions := filepath.Join(claudeRecDir, claudeRecName+"-sessions.jsonl")
	b, err := os.ReadFile(sessions)
	if err != nil {
		t.Fatalf("sessions file: %v", err)
	}
	if !strings.Contains(string(b), "hello world") {
		t.Fatalf("sessions file missing input: %q", b)
	}
	metrics := filepath.Join(claudeRecDir, claudeRecName+"-metrics.jsonl")
	if _, err := os.Stat(metrics); err != nil {
		t.Fatalf("metrics file: %v", err)
	}
}

func TestRunClaudeSessionIDPrecedence(t *testing.T) {
	t.Run("resume wins over session-id", func(t *testing.T) {
		resetClaudeFlags(t)
		claudeSessionID = "orig"
		claudeResume = "resumed-1"
		out := runClaudeCaptured(t, []string{"hi"})
		events := parseNDJSON(t, out)
		if events[0]["session_id"] != "resumed-1" {
			t.Fatalf("session_id = %#v, want resumed-1", events[0]["session_id"])
		}
	})

	t.Run("generated when unset", func(t *testing.T) {
		resetClaudeFlags(t)
		out := runClaudeCaptured(t, []string{"hi"})
		events := parseNDJSON(t, out)
		sid, _ := events[0]["session_id"].(string)
		if !strings.HasPrefix(sid, "mock-") {
			t.Fatalf("session_id = %q, want mock- prefix", sid)
		}
	})
}

func TestRunClaudeIncludePartials(t *testing.T) {
	resetClaudeFlags(t)
	claudeIncludePartials = true
	claudeSessionID = "partial-session"

	out := runClaudeCaptured(t, []string{"alpha beta"})
	events := parseNDJSON(t, out)
	if len(events) != 6 { // system + 4 word deltas + result
		t.Fatalf("want 6 events, got %d: %q", len(events), out)
	}
	for i := 1; i <= 4; i++ {
		if events[i]["type"] != "stream_event" {
			t.Fatalf("event %d = %#v, want stream_event", i, events[i])
		}
	}
	if events[5]["type"] != "result" {
		t.Fatalf("last event = %#v", events[5])
	}
}

func TestRunClaudeToolCall(t *testing.T) {
	resetClaudeFlags(t)
	claudeSessionID = "tool-session"

	out := runClaudeCaptured(t, []string{`[tool:bash,{"command":"echo hi"}]`})
	events := parseNDJSON(t, out)
	if len(events) != 3 { // system + assistant + result
		t.Fatalf("want 3 events, got %d: %q", len(events), out)
	}
	if events[1]["type"] != "assistant" {
		t.Fatalf("second event = %#v", events[1])
	}
	msg, _ := events[1]["message"].(map[string]any)
	content, _ := msg["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("want 1 content block, got %d", len(content))
	}
	block, _ := content[0].(map[string]any)
	if block["name"] != "bash" {
		t.Fatalf("block = %#v", block)
	}
	if events[2]["type"] != "result" || events[2]["result"] != "" {
		t.Fatalf("result event = %#v", events[2])
	}
}

func TestRunClaudeSystemPromptFiles(t *testing.T) {
	resetClaudeFlags(t)
	p := filepath.Join(t.TempDir(), "sys.txt")
	if err := os.WriteFile(p, []byte("SUMMARY-CONTEXT-XYZ"), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeAppendSysPrompt = []string{p}
	claudeSessionID = "ctx-session"

	out := runClaudeCaptured(t, []string{"question"})
	events := parseNDJSON(t, out)
	if len(events) != 2 {
		t.Fatalf("want 2 events, got %d", len(events))
	}
	text, _ := events[1]["result"].(string)
	if !strings.Contains(text, "context received: SUMMARY-CONTEXT-XYZ") {
		t.Fatalf("result = %q", text)
	}
}

func TestRunClaudeReadsPromptFromStdin(t *testing.T) {
	resetClaudeFlags(t)
	claudeSessionID = "stdin-session"

	f := filepath.Join(t.TempDir(), "stdin.txt")
	if err := os.WriteFile(f, []byte("prompt from stdin\nsecond line\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fh, err := os.Open(f)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = fh
	t.Cleanup(func() {
		os.Stdin = old
		_ = fh.Close()
	})

	out := runClaudeCaptured(t, nil)
	events := parseNDJSON(t, out)
	if len(events) != 2 {
		t.Fatalf("want 2 events, got %d: %q", len(events), out)
	}
	text, _ := events[1]["result"].(string)
	if !strings.Contains(text, "prompt from stdin\nsecond line") {
		t.Fatalf("result = %q", text)
	}
}

func TestRunClaudeRecorderErrorStillEmits(t *testing.T) {
	resetClaudeFlags(t)
	claudeSessionID = "recerr-session"
	// Point the recorder at a path that cannot be created (a regular file).
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	claudeRecDir = filepath.Join(blocker, "nested")

	out := runClaudeCaptured(t, []string{"still works"})
	events := parseNDJSON(t, out)
	if len(events) != 2 {
		t.Fatalf("want 2 events despite recorder failure, got %d: %q", len(events), out)
	}
	if events[1]["type"] != "result" {
		t.Fatalf("result event = %#v", events[1])
	}
}
