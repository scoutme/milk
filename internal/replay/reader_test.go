package replay

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/session"
)

var fixtureTime = time.Date(2025, 6, 1, 12, 0, 0, 0, time.UTC)

// fixtureSession builds a session exercising every reader rule: kept and
// notice user turns, a trailed assistant turn, and a trail-less one.
func fixtureSession() session.Session {
	return session.Session{
		ID: "replay-fixture",
		History: []session.Turn{
			{
				Role:      session.RoleUser,
				Content:   "fix the bug",
				Sent:      "fix the bug\n<milk-context>ctx block</milk-context>",
				Timestamp: fixtureTime,
			},
			{
				Role:          session.RoleAssistant,
				Content:       "All fixed.",
				Thinking:      "display reasoning copy",
				SentReasoning: "sent reasoning copy",
				Timestamp:     fixtureTime.Add(time.Second),
				Trail: []session.TrailStep{
					{
						Text:      "Looking around",
						Reasoning: "I should look first",
						Calls: []session.TrailCall{
							{ID: "call_1", Name: "bash", Args: `{"cmd":"ls"}`, Result: "main.go"},
						},
					},
					{
						Text: "Reading the file",
						Calls: []session.TrailCall{
							{ID: "call_2", Name: "read_file", Args: `{"path":"main.go"}`, Result: "package main"},
							{ID: "call_3", Name: "grep", Args: `{"pattern":"foo"}`, Result: "1:foo()", Cleared: true},
						},
					},
				},
			},
			// Notice-style user entries: skipped entirely.
			{Role: session.RoleUser, Content: "[shell-finished] exit 0", Timestamp: fixtureTime.Add(2 * time.Second)},
			{Role: session.RoleUser, Content: "[background agent abc123 finished]", Timestamp: fixtureTime.Add(3 * time.Second)},
			{Role: session.RoleUser, Content: "[direct command: ls -la]", Timestamp: fixtureTime.Add(4 * time.Second)},
			{
				Role:      session.RoleUser,
				Content:   "next prompt",
				Sent:      "next prompt<milk-context>more</milk-context>",
				Timestamp: fixtureTime.Add(5 * time.Second),
			},
			{
				Role:      session.RoleAssistant,
				Content:   "no trail answer",
				Thinking:  "trail-less thinking",
				Timestamp: fixtureTime.Add(6 * time.Second),
			},
		},
	}
}

// writeSession marshals sess to a session-shaped JSON file in a temp dir.
func writeSession(t *testing.T, sess session.Session) string {
	t.Helper()
	data, err := json.MarshalIndent(sess, "", "  ")
	if err != nil {
		t.Fatalf("marshal fixture: %v", err)
	}
	path := filepath.Join(t.TempDir(), sess.ID+".json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatalf("write fixture: %v", err)
	}
	return path
}

func loadFixture(t *testing.T) *Script {
	t.Helper()
	s, err := Load(writeSession(t, fixtureSession()))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return s
}

func TestLoadSkipsNoticeUserEntries(t *testing.T) {
	s := loadFixture(t)
	if len(s.Turns) != 2 {
		t.Fatalf("turns = %d, want 2 (notices skipped)", len(s.Turns))
	}
	if got := s.Turns[1].Prompt; got != "next prompt" {
		t.Errorf("second turn prompt = %q, want %q (notice turns must not pair)", got, "next prompt")
	}
}

func TestLoadCapturesSentPrompt(t *testing.T) {
	s := loadFixture(t)
	rt := s.Turns[0]
	if rt.Prompt != "fix the bug" {
		t.Errorf("Prompt = %q, want labelled copy", rt.Prompt)
	}
	want := "fix the bug\n<milk-context>ctx block</milk-context>"
	if rt.PromptSent != want {
		t.Errorf("PromptSent = %q, want exact Sent %q", rt.PromptSent, want)
	}
	if !rt.Timestamp.Equal(fixtureTime) {
		t.Errorf("Timestamp = %v, want user turn time %v", rt.Timestamp, fixtureTime)
	}
}

func TestLoadTrailBecomesStepsThenFinalText(t *testing.T) {
	s := loadFixture(t)
	steps := s.Turns[0].Steps
	if len(steps) != 3 {
		t.Fatalf("steps = %d, want 3 (2 trail steps + final)", len(steps))
	}
	// Step 1: trail step with reasoning, text and calls.
	if steps[0].Reasoning != "I should look first" || steps[0].Text != "Looking around" {
		t.Errorf("step 0 = %+v, want reasoning+text from trail", steps[0])
	}
	if len(steps[0].Calls) != 1 || steps[0].Calls[0].Name != "bash" || steps[0].Calls[0].Result != "main.go" {
		t.Errorf("step 0 calls = %+v, want recorded bash call", steps[0].Calls)
	}
	// Step 2: trail step without reasoning, two calls.
	if steps[1].Reasoning != "" || steps[1].Text != "Reading the file" {
		t.Errorf("step 1 = %+v, want text-only trail step", steps[1])
	}
	if len(steps[1].Calls) != 2 {
		t.Fatalf("step 1 calls = %d, want 2", len(steps[1].Calls))
	}
	if !steps[1].Calls[1].Cleared || steps[1].Calls[1].Result != "1:foo()" {
		t.Errorf("step 1 call 2 = %+v, want cleared call with recorded result", steps[1].Calls[1])
	}
	// Step 3: final text, no calls, SentReasoning preferred over Thinking.
	if len(steps[2].Calls) != 0 {
		t.Errorf("final step has %d calls, want 0", len(steps[2].Calls))
	}
	if steps[2].Text != "All fixed." {
		t.Errorf("final step text = %q, want %q", steps[2].Text, "All fixed.")
	}
	if steps[2].Reasoning != "sent reasoning copy" {
		t.Errorf("final step reasoning = %q, want SentReasoning", steps[2].Reasoning)
	}
}

func TestLoadTraillessTurnIsSingleFinalStep(t *testing.T) {
	s := loadFixture(t)
	steps := s.Turns[1].Steps
	if len(steps) != 1 {
		t.Fatalf("steps = %d, want 1 for trail-less turn", len(steps))
	}
	if steps[0].Text != "no trail answer" || len(steps[0].Calls) != 0 {
		t.Errorf("step = %+v, want final text only", steps[0])
	}
	if steps[0].Reasoning != "trail-less thinking" {
		t.Errorf("reasoning = %q, want Thinking fallback", steps[0].Reasoning)
	}
}

func TestScriptCallsFlattenedInOrder(t *testing.T) {
	s := loadFixture(t)
	calls := s.Calls()
	want := []string{"main.go", "package main", "1:foo()"}
	if len(calls) != len(want) {
		t.Fatalf("calls = %d, want %d", len(calls), len(want))
	}
	for i, w := range want {
		if calls[i].Result != w {
			t.Errorf("call[%d].Result = %q, want %q", i, calls[i].Result, w)
		}
	}
	if calls[0].ID != "call_1" || calls[2].ID != "call_3" {
		t.Errorf("call IDs out of order: %q … %q", calls[0].ID, calls[2].ID)
	}
}

func TestLoadErrors(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Error("Load(missing) = nil error, want failure")
	}
	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(bad); err == nil {
		t.Error("Load(malformed) = nil error, want failure")
	}
}

func TestLoadIDResolvesPrefix(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	dir := filepath.Join(root, "sessions")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(fixtureSession())
	if err != nil {
		t.Fatal(err)
	}
	full := "11111111-2222-3333-4444-555555555555"
	if err := os.WriteFile(filepath.Join(dir, full+".json"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := LoadID(full)
	if err != nil {
		t.Fatalf("LoadID(exact): %v", err)
	}
	if len(s.Turns) != 2 {
		t.Errorf("exact load turns = %d, want 2", len(s.Turns))
	}
	s, err = LoadID("11111111")
	if err != nil {
		t.Fatalf("LoadID(prefix): %v", err)
	}
	if len(s.Turns) != 2 {
		t.Errorf("prefix load turns = %d, want 2", len(s.Turns))
	}
	if _, err = LoadID("nope"); err == nil {
		t.Error("LoadID(no match) = nil error, want failure")
	}
}

// A path reference loads from wherever the file lives — the showcase runs
// the subject under its own config root, where the source id would not
// resolve (session stores are root-scoped).
func TestLoadID_AbsPathReference(t *testing.T) {
	// Deliberately NOT inside session.Dir(): a different root entirely.
	other := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	data, err := json.Marshal(fixtureSession())
	if err != nil {
		t.Fatal(err)
	}
	src := filepath.Join(other, "aaaa1111-session.json")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		t.Fatal(err)
	}

	s, err := LoadID(src)
	if err != nil {
		t.Fatalf("LoadID(abs path): %v", err)
	}
	if len(s.Turns) != 2 {
		t.Errorf("path load turns = %d, want 2", len(s.Turns))
	}
	if _, err := LoadID(filepath.Join(other, "missing.json")); err == nil {
		t.Error("LoadID(missing path) = nil error, want failure")
	}
}
