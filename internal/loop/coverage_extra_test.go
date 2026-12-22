package loop

import (
	"io"
	"log/slog"
	"strings"
	"testing"
)

func TestSetLogger_NilAndValid(t *testing.T) {
	orig := logger
	defer func() { logger = orig }()

	SetLogger(nil) // no-op, must not panic or replace logger
	if logger != orig {
		t.Fatal("SetLogger(nil) must not replace logger")
	}
	l := slog.New(slog.NewTextHandler(io.Discard, nil))
	SetLogger(l)
	if logger != l {
		t.Fatal("SetLogger(l) must replace logger")
	}
}

func TestSignalString_AllAndUnknown(t *testing.T) {
	cases := map[Signal]string{
		SignalResponseRepetition:                "response_repetition",
		SignalTokenVelocity:                     "token_velocity",
		SignalToolCallEcho:                      "tool_call_echo",
		SignalSilentBurn:                        "silent_burn",
		SignalTurnFlood:                         "turn_flood",
		SignalChunkRepetition:                   "chunk_repetition",
		SignalReasoningRepetition:               "reasoning_repetition",
		SignalScatteredChunkRepetition:          "scattered_chunk_repetition",
		SignalScatteredReasoningChunkRepetition: "scattered_reasoning_chunk_repetition",
		SignalReasoningChunkFlood:               "reasoning_chunk_flood",
	}
	for sig, want := range cases {
		if got := sig.String(); got != want {
			t.Errorf("Signal(%d).String() = %q, want %q", int(sig), got, want)
		}
	}
	if got := Signal(999).String(); got != "unknown" {
		t.Errorf("unknown Signal String = %q, want unknown", got)
	}
}

func TestTryBestSignalString(t *testing.T) {
	cases := map[TryBestSignal]string{
		TryBestEditRepeat:   "edit_repeat",
		TryBestBashRetry:    "bash_retry",
		TryBestActionStreak: "action_streak",
	}
	for s, want := range cases {
		if got := s.String(); got != want {
			t.Errorf("TryBestSignal(%d).String() = %q, want %q", int(s), got, want)
		}
	}
	if got := TryBestSignal(42).String(); got != "unknown" {
		t.Errorf("unknown TryBestSignal String = %q, want unknown", got)
	}
}

func TestSimilarity(t *testing.T) {
	if got := Similarity("hello world", "hello world"); got != 1.0 {
		t.Errorf("identical strings similarity = %v, want 1.0", got)
	}
	if got := Similarity("abc def ghi", "xyz uvw rst"); got >= 0.5 {
		t.Errorf("different strings similarity = %v, want low", got)
	}
}

func TestEditSimilarity(t *testing.T) {
	a := "func main() { fmt.Println(\"hello\") }"
	b := "func main() { fmt.Println(\"hello\") }"
	if got := EditSimilarity(a, b); got != 1.0 {
		t.Errorf("identical diffs similarity = %v, want 1.0", got)
	}
	if got := EditSimilarity(a, "completely unrelated text here now"); got == 1.0 {
		t.Errorf("different diffs similarity = 1.0, want < 1.0")
	}
}

func TestCountSimilarEdits(t *testing.T) {
	type edit = struct{ Path, Diff string }
	diff := "this is a long enough diff body for shingles to work properly"
	edits := []edit{
		{Path: "/a.go", Diff: diff},
		{Path: "/a.go", Diff: diff + " extra"},
		{Path: "/b.go", Diff: diff},
		{Path: "/a.go", Diff: "totally different content here"},
	}
	got := CountSimilarEdits(edits, "/a.go", diff, 0.8)
	if got != 2 {
		t.Errorf("CountSimilarEdits = %d, want 2", got)
	}
	if got := CountSimilarEdits(edits, "/missing.go", diff, 0.8); got != 0 {
		t.Errorf("no matching path count = %d, want 0", got)
	}
}

func TestFeedTryBest(t *testing.T) {
	v1 := FeedTryBest(&TryBestVerdict{Signal: TryBestEditRepeat, Message: "m"})
	if v1.Signal != Signal(100) || v1.Confidence != 0.9 || !v1.ShouldInterrupt {
		t.Errorf("edit repeat verdict = %+v", v1)
	}
	if !strings.HasPrefix(v1.Message, "try-best: ") {
		t.Errorf("message = %q, want try-best: prefix", v1.Message)
	}
	v2 := FeedTryBest(&TryBestVerdict{Signal: TryBestBashRetry, Message: "m"})
	if v2.Signal != Signal(101) {
		t.Errorf("bash retry signal = %v, want Signal(101)", v2.Signal)
	}
	v3 := FeedTryBest(&TryBestVerdict{Signal: TryBestActionStreak, Message: "m"})
	if v3.Signal != Signal(102) || v3.Confidence != 0.85 {
		t.Errorf("action streak verdict = %+v", v3)
	}
}

func TestTryBestSignalName(t *testing.T) {
	cases := map[Signal]string{
		Signal(100): "try_best_edit_repeat",
		Signal(101): "try_best_bash_retry",
		Signal(102): "try_best_action_streak",
		Signal(7):   "unknown",
	}
	for sig, want := range cases {
		if got := TryBestSignalName(&Verdict{Signal: sig}); got != want {
			t.Errorf("TryBestSignalName(%v) = %q, want %q", sig, got, want)
		}
	}
}

func TestTryBestMonitorReset(t *testing.T) {
	m := NewTryBestMonitor()
	m.RecordToolCall("edit_file", `{"path":"/a.go","new_text":"package main\n\nfunc main() {\n\tfmt.Println(\"hello\")\n}"}`, "", true)
	m.RecordToolCall("bash", `{"command":"go test ./..."}`, "fail", false)
	m.Reset()

	if len(m.edits) != 0 || len(m.bashCalls) != 0 || m.bashRetryCount != 0 {
		t.Fatalf("after Reset: edits=%d bash=%d retries=%d", len(m.edits), len(m.bashCalls), m.bashRetryCount)
	}
	if m.actionKind != "" || m.actionStreak != 0 || m.fired {
		t.Fatalf("after Reset: kind=%q streak=%d fired=%v", m.actionKind, m.actionStreak, m.fired)
	}
	// After reset, detector can fire again.
	editArgs := `{"path":"/a.go","new_text":"package main\n\nfunc main() {\n\tfmt.Println(\"hello\")\n}"}`
	for i := 0; i < tryBestEditMatches; i++ {
		m.RecordToolCall("edit_file", editArgs, "", true)
	}
	if v := m.RecordToolCall("edit_file", editArgs, "", true); v == nil {
		t.Fatal("expected verdict after reset")
	}
}

func TestTryBestUnknownTool_NoVerdict(t *testing.T) {
	m := NewTryBestMonitor()
	if v := m.RecordToolCall("read_file", `{"path":"/a.go"}`, "content", false); v != nil {
		t.Errorf("unexpected verdict for read_file: %+v", v)
	}
}

func TestTruncateStrOverflow(t *testing.T) {
	long := strings.Repeat("x", 250)
	got := truncateStr(long, 200)
	if len([]rune(got)) != 201 { // 200 + ellipsis
		t.Errorf("truncateStr length = %d, want 201", len([]rune(got)))
	}
	if !strings.HasSuffix(got, "…") {
		t.Errorf("truncateStr = %q, want ellipsis suffix", got)
	}
	short := "abc"
	if got := truncateStr(short, 10); got != short {
		t.Errorf("short truncateStr = %q, want unchanged", got)
	}
}

func TestNormaliseDiffBranches(t *testing.T) {
	if got := normaliseDiff("edit_file", `{`); got != "" {
		t.Errorf("invalid JSON normaliseDiff = %q, want empty", got)
	}
	if got := normaliseDiff("edit_file", `{"new_string":"hello world"}`); got != "hello world" {
		t.Errorf("new_string branch = %q", got)
	}
	multi := `{"edits":[{"new_string":"alpha beta"},{"new_string":"gamma delta"}]}`
	if got := normaliseDiff("multiedit", multi); got != "alpha beta gamma delta" {
		t.Errorf("multiedit branch = %q", got)
	}
	if got := normaliseDiff("write_file", `{"content":"file contents here"}`); got != "file contents here" {
		t.Errorf("write_file branch = %q", got)
	}
	if got := normaliseDiff("write_file", `{"nope":1}`); got != "" {
		t.Errorf("missing content branch = %q, want empty", got)
	}
}

func TestNormaliseBashCommand_InvalidJSON(t *testing.T) {
	if got := normaliseBashCommand(`not json`); got != "" {
		t.Errorf("invalid JSON = %q, want empty", got)
	}
	if got := normaliseBashCommand(`{"other":1}`); got != "" {
		t.Errorf("missing command = %q, want empty", got)
	}
}

func TestExtractFilePathVariants(t *testing.T) {
	if got := extractFilePath("edit_file", `{"file_path":"/x/y.go"}`); got != "/x/y.go" {
		t.Errorf("file_path = %q", got)
	}
	if got := extractFilePath("edit_file", `bad`); got != "" {
		t.Errorf("bad JSON = %q, want empty", got)
	}
	if got := extractFilePath("edit_file", `{"other":1}`); got != "" {
		t.Errorf("missing path = %q, want empty", got)
	}
}

func TestDetectorResetAndFeedProgress(t *testing.T) {
	d := New(Config{Enabled: true})
	for i := 0; i < 6; i++ {
		d.FeedChunk("some repeated chunk text here")
	}
	d.FeedProgress() // resets reasoning flood accumulation
	d.Reset()
	d.ResetTurn()
	// Disabled detector: FeedProgress is a no-op, no panic.
	off := New(Config{Enabled: false})
	off.FeedProgress()
}
