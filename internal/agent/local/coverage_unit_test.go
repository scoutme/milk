package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/contextreduce"
	"github.com/scoutme/milk/internal/session"
)

// --- small accessors and option setters -----------------------------------

func TestCoverageAgentAccessors(t *testing.T) {
	a := New("http://example.invalid/", "m1")
	if got := a.ModelName(); got != "m1" {
		t.Errorf("ModelName = %q, want m1", got)
	}
	if got := a.LogRole(); got == "" {
		t.Errorf("LogRole = empty, want a role label")
	}
	a.SetTermWidth(120)
	if a.termWidth != 120 {
		t.Errorf("termWidth = %d, want 120", a.termWidth)
	}
	if a.HasTokenCmd() {
		t.Error("HasTokenCmd = true for fresh agent, want false")
	}
	if n := a.SystemOverheadChars(nil); n <= 0 {
		t.Errorf("SystemOverheadChars(nil) = %d, want > 0", n)
	}
	if n := a.SystemOverheadChars(&session.Session{CWD: t.TempDir()}); n <= 0 {
		t.Errorf("SystemOverheadChars(sess) = %d, want > 0", n)
	}
	c := a.WithCustomPrompt("custom instructions")
	if c.customPrompt != "custom instructions" {
		t.Errorf("WithCustomPrompt did not store text: %q", c.customPrompt)
	}
	// No sigv4 transport: the callback hook is a no-op and must not panic.
	a.WithOnSigV4Refresh(func(error) {})
	// With a sigv4 transport present the callback is wired through.
	b := New("http://example.invalid", "m")
	b.sigv4 = &sigv4Transport{}
	b.WithOnSigV4Refresh(func(error) {})
	if b.sigv4.onRefresh == nil {
		t.Error("WithOnSigV4Refresh did not install callback on sigv4 transport")
	}
}

func TestCoverageAgentCallbackSetters(t *testing.T) {
	a := New("http://example.invalid", "m")
	if got := a.WithUserAsk(func(context.Context, string, []string) (string, bool) { return "", false }); got.userAsk == nil {
		t.Error("WithUserAsk did not store fn")
	}
	if got := a.WithBackgroundUserAsk(func(context.Context, string, string, []string) (string, bool) { return "", false }); got.bgUserAsk == nil {
		t.Error("WithBackgroundUserAsk did not store fn")
	}
	if got := a.WithBackgroundPermissionAsk(func(string, string, string) bool { return false }); got.bgPermAsk == nil {
		t.Error("WithBackgroundPermissionAsk did not store fn")
	}
	if got := a.WithSkipPermissionsFunc(func() bool { return true }); got.skipPermsFn == nil {
		t.Error("WithSkipPermissionsFunc did not store fn")
	}
	if got := a.WithOnOpenFile(func(string) error { return nil }); got.onOpenFile == nil {
		t.Error("WithOnOpenFile did not store fn")
	}
	if got := a.WithOnToolUse(func(string, string, string, map[string]any) {}); got.onToolUse == nil {
		t.Error("WithOnToolUse did not store fn")
	}
	if got := a.WithOnToolResult(func(string, string, string, bool) {}); got.onToolResult == nil {
		t.Error("WithOnToolResult did not store fn")
	}
	if got := a.WithOnResponseSegment(func(string) {}); got.onResponseSegment == nil {
		t.Error("WithOnResponseSegment did not store fn")
	}
	if got := a.WithOnThinking(func(string) {}); got.onThinking == nil {
		t.Error("WithOnThinking did not store fn")
	}
	if got := a.WithTryBestMonitor(nil); got == nil {
		t.Error("WithTryBestMonitor(nil) returned nil agent")
	}
	if got := a.WithLogContext(true); !got.logContext {
		t.Error("WithLogContext(true) did not enable logContext")
	}
	if got := a.WithOtelDir("/tmp/otel"); got.otelDir != "/tmp/otel" {
		t.Errorf("WithOtelDir did not store dir: %q", got.otelDir)
	}
	if got := a.WithDebugLog(io.Discard); got.debugLog == nil {
		t.Error("WithDebugLog did not store writer")
	}
	if got := a.WithReplayIterator(nil); got != a {
		t.Error("WithReplayIterator(nil) should return the receiver unchanged")
	}
}

func TestCoverageAsWorkflowExecutorDelegatesBGAsk(t *testing.T) {
	a := New("http://example.invalid", "m").WithBackgroundPermissionAsk(
		func(jobID, tool, summary string) bool { return tool == "ok" && jobID == "" })
	w := a.AsWorkflowExecutor()
	if !w.workflowRole {
		t.Error("AsWorkflowExecutor: workflowRole not set")
	}
	if !w.skipRepeatCheck {
		t.Error("AsWorkflowExecutor: skipRepeatCheck not set")
	}
	if w.escalationName != "" {
		t.Errorf("AsWorkflowExecutor: escalationName = %q, want empty", w.escalationName)
	}
	if !w.permAsk("ok", "summary") {
		t.Error("AsWorkflowExecutor: permAsk did not delegate to bgPermAsk")
	}
	if w.permAsk("nope", "summary") {
		t.Error("AsWorkflowExecutor: permAsk granted a denied tool")
	}
	// Without a background ask the copied foreground ask is kept as is.
	b := New("http://example.invalid", "m")
	w2 := b.AsWorkflowExecutor()
	if w2.permAsk != nil {
		t.Error("AsWorkflowExecutor: permAsk wired without bgPermAsk")
	}
}

func TestCoverageLogSnippetEdges(t *testing.T) {
	if got := logSnippet("short", 10); got != "short" {
		t.Errorf("logSnippet(short) = %q, want unchanged", got)
	}
	// Cut inside a multi-byte rune: the cut walks back to a rune start.
	if got := logSnippet("日本語", 4); got != "日…" {
		t.Errorf("logSnippet(日本語,4) = %q, want 日…", got)
	}
	if got := logSnippet("abcdef", 3); got != "abc…" {
		t.Errorf("logSnippet(abcdef,3) = %q, want abc…", got)
	}
}

func TestCoverageSignalErrors(t *testing.T) {
	if got := (&EscalationSignal{Reason: "too hard"}).Error(); got != "escalate: too hard" {
		t.Errorf("EscalationSignal.Error = %q", got)
	}
	if got := (&WorkflowStartSignal{Name: "wf"}).Error(); got != "start_workflow: wf" {
		t.Errorf("WorkflowStartSignal.Error = %q", got)
	}
}

func TestCoverageParseImageDataURLFailures(t *testing.T) {
	if _, _, ok := parseImageDataURL("https://example.invalid/img.png"); ok {
		t.Error("http URL should not parse as data URI")
	}
	if _, _, ok := parseImageDataURL("data:image/png;base64,"); ok {
		t.Error("empty payload should not parse")
	}
	if _, _, ok := parseImageDataURL("data:;base64,AAAA"); ok {
		t.Error("empty mime should not parse")
	}
	if _, _, ok := parseImageDataURL("data:image/png,rawdata"); ok {
		t.Error("missing ;base64, marker should not parse")
	}
	mime, b64, ok := parseImageDataURL("data:image/png;base64,iVBORw0KGgo=")
	if !ok || mime != "image/png" || b64 != "iVBORw0KGgo=" {
		t.Errorf("parseImageDataURL ok path: mime=%q b64=%q ok=%v", mime, b64, ok)
	}
}

func TestCoverageToolCallUnmarshalErrorPaths(t *testing.T) {
	var tc toolCall
	if err := json.Unmarshal([]byte("{not json"), &tc); err == nil {
		t.Error("toolCall.UnmarshalJSON: malformed JSON should error")
	}
	var tc2 toolCall
	if err := json.Unmarshal([]byte(`{"function":"not-an-object"}`), &tc2); err == nil {
		t.Error("toolCall.UnmarshalJSON: non-object function should error")
	}
	var tc3 toolCall
	if err := json.Unmarshal([]byte(`{"id":"c1","function":{"name":"bash"}}`), &tc3); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if tc3.Function.Arguments != "" {
		t.Errorf("missing arguments should stay empty, got %q", tc3.Function.Arguments)
	}
	var tc4 toolCall
	if err := json.Unmarshal([]byte(`{"function":{"name":"bash","arguments":null}}`), &tc4); err != nil {
		t.Fatalf("null arguments should not error: %v", err)
	}
	if tc4.Function.Arguments != "" {
		t.Errorf("null arguments should stay empty, got %q", tc4.Function.Arguments)
	}
}

// --- turn context, wire messages -------------------------------------------

func TestCoverageTurnContextHelpers(t *testing.T) {
	ctx := WithTurnContext(context.Background(), "current goal")
	if got := turnContextFromContext(ctx); got != "current goal" {
		t.Errorf("turnContextFromContext = %q", got)
	}
	if got := turnContextFromContext(context.Background()); got != "" {
		t.Errorf("turnContextFromContext(empty) = %q, want empty", got)
	}
	a := New("http://example.invalid", "m")
	if !a.StablePromptLayout() {
		t.Error("fresh agent should use the stable prompt layout")
	}
	var nilA *Agent
	if nilA.StablePromptLayout() {
		t.Error("nil agent should not claim the stable prompt layout")
	}
}

func TestCoverageWireMessagesJoin(t *testing.T) {
	// A demoted system message merges into an adjacent plain-text user message.
	in := []Message{
		{Role: "system", Content: "sys0"},
		{Role: "user", Content: "hi"},
		{Role: "system", Content: "note"},
	}
	out := WireMessages(in)
	if len(out) != 2 {
		t.Fatalf("want 2 messages (demoted one absorbed), got %d", len(out))
	}
	if out[1].Role != "user" || out[1].Content != "hi\n\nnote" {
		t.Errorf("merged demoted message = role %q content %q", out[1].Role, out[1].Content)
	}
	if in[2].Role != "system" {
		t.Error("WireMessages must not mutate its input")
	}
	// Empty previous text: join returns the incoming text.
	out2 := WireMessages([]Message{
		{Role: "system", Content: "sys0"},
		{Role: "user", Content: ""},
		{Role: "system", Content: "note"},
	})
	if out2[1].Content != "note" {
		t.Errorf("join with empty prev = %q, want note", out2[1].Content)
	}
	// Empty incoming text: join returns the previous text.
	out3 := WireMessages([]Message{
		{Role: "system", Content: "sys0"},
		{Role: "user", Content: "hi"},
		{Role: "system", Content: ""},
	})
	if out3[1].Content != "hi" {
		t.Errorf("join with empty incoming = %q, want hi", out3[1].Content)
	}
}

// --- context reduction ------------------------------------------------------

func TestCoverageContextReductionConfigAndLevels(t *testing.T) {
	base := New("http://example.invalid", "m")
	cp := base.WithContextReduction(config.ContextReductionConfig{
		Mode:                    "auto",
		InstructionThresholdPct: 55,
		ToolCompactThresholdPct: 65,
		ToolPruneThresholdPct:   80,
		InstructionsTrimChars:   2000,
		ProtectedTools:          []string{"bash"},
	}, 100_000)
	if !cp.reductionPolicy.Enabled {
		t.Error("WithContextReduction(auto): policy should be enabled")
	}
	if cp.usedTools == nil {
		t.Error("WithContextReduction: usedTools tracker not initialized")
	}
	if cp.pressureDenominator != 100_000 {
		t.Errorf("pressureDenominator = %d", cp.pressureDenominator)
	}
	off := base.WithContextReduction(config.ContextReductionConfig{Mode: "off"}, 0)
	if off.reductionPolicy.Enabled {
		t.Error("mode off must disable the ladder")
	}
	msgs := []Message{{Role: "user", Content: "hello"}}
	tools := []map[string]any{{"type": "function"}}
	if lvl := off.reductionLevel(msgs, tools); lvl != contextreduce.LevelNone {
		t.Errorf("disabled ladder level = %v, want LevelNone", lvl)
	}
	// Enabled with provider-reported prompt size.
	cp.lastPromptTokens = 95_000
	_ = cp.reductionLevel(msgs, tools)
	// Enabled with only the estimate (no provider report yet).
	cp.lastPromptTokens = 0
	_ = cp.reductionLevel(msgs, tools)
	// Degenerate empty request: no tokens to count.
	if lvl := cp.reductionLevel(nil, nil); lvl != contextreduce.LevelNone {
		t.Errorf("empty request level = %v, want LevelNone", lvl)
	}
}

func TestCoverageLevelName(t *testing.T) {
	cases := map[contextreduce.Level]string{
		contextreduce.LevelNone:         "none",
		contextreduce.LevelInstructions: "instructions",
		contextreduce.LevelToolsCompact: "tools_compact",
		contextreduce.LevelToolsPrune:   "tools_prune",
	}
	for lvl, want := range cases {
		if got := levelName(lvl); got != want {
			t.Errorf("levelName(%v) = %q, want %q", lvl, got, want)
		}
	}
	if got := levelName(contextreduce.Level(42)); got != "none" {
		t.Errorf("levelName(unknown) = %q, want none", got)
	}
}

func TestCoverageToolsContentBytes(t *testing.T) {
	if n := toolsContentBytes([]map[string]any{{"a": 1}}); n <= 0 {
		t.Errorf("toolsContentBytes = %d, want > 0", n)
	}
	// A schema that cannot marshal contributes nothing rather than failing.
	if n := toolsContentBytes([]map[string]any{{"bad": make(chan int)}, {"ok": 1}}); n <= 0 {
		t.Errorf("toolsContentBytes with one bad schema = %d, want > 0 from the good one", n)
	}
}

// --- trails -----------------------------------------------------------------

func TestCoverageTrailAccessorsAndSentFromMessages(t *testing.T) {
	a := New("http://example.invalid", "m")
	a.turnSent = "the sent prompt"
	a.turnFinalReasoning = "the reasoning"
	if got := a.TurnSent(); got != "the sent prompt" {
		t.Errorf("TurnSent = %q", got)
	}
	if got := a.TurnFinalReasoning(); got != "the reasoning" {
		t.Errorf("TurnFinalReasoning = %q", got)
	}

	msgs := []Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "ok", ReasoningContent: "think"},
	}
	sent, fr := sentFromMessages(msgs, 0)
	if sent != "hi" || fr != "think" {
		t.Errorf("sentFromMessages = (%q, %q), want (hi, think)", sent, fr)
	}
	// Out-of-range indices replay nothing.
	if s, r := sentFromMessages(msgs, 5); s != "" || r != "" {
		t.Errorf("sentFromMessages(5) = (%q, %q), want empty", s, r)
	}
	if s, r := sentFromMessages(msgs, -1); s != "" || r != "" {
		t.Errorf("sentFromMessages(-1) = (%q, %q), want empty", s, r)
	}
	// Multipart user content cannot be replayed verbatim.
	multipart := []Message{
		{Role: "user", Content: "look", ContentParts: []ContentPart{{Type: "text", Text: "look"}}},
		{Role: "assistant", Content: "done"},
	}
	if s, _ := sentFromMessages(multipart, 0); s != "" {
		t.Errorf("multipart user sent = %q, want empty", s)
	}
	// Final message carrying tool calls is not the turn's final answer.
	withTools := []Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", ToolCalls: []toolCall{{ID: "c1", Type: "function", Function: toolCallFunction{Name: "bash"}}}},
	}
	if _, r := sentFromMessages(withTools, 0); r != "" {
		t.Errorf("final reasoning with tool calls = %q, want empty", r)
	}
	// Oversized reasoning is dropped entirely.
	long := []Message{
		{Role: "user", Content: "hi"},
		{Role: "assistant", Content: "ok", ReasoningContent: strings.Repeat("x", (128<<10)+1)},
	}
	if _, r := sentFromMessages(long, 0); r != "" {
		t.Errorf("oversized final reasoning = %q, want empty", r)
	}
}

func TestCoverageTrailRetentionOrDefault(t *testing.T) {
	if r := (TrailRetention{}).orDefault(); r != DefaultTrailRetention {
		t.Errorf("zero retention = %+v, want default %+v", r, DefaultTrailRetention)
	}
	if r := (TrailRetention{High: 100}).orDefault(); r.Low != 40 {
		t.Errorf("High-only retention Low = %d, want 40", r.Low)
	}
	if r := (TrailRetention{High: 100, Low: 500}).orDefault(); r.Low != 40 {
		t.Errorf("Low>High retention Low = %d, want 40", r.Low)
	}
	if r := (TrailRetention{High: 100, Low: 50}).orDefault(); r.High != 100 || r.Low != 50 {
		t.Errorf("sane retention mangled: %+v", r)
	}
}

func TestCoverageNarrateTrails(t *testing.T) {
	empty := [][]session.TrailStep{nil, {}}
	out := NarrateTrails(empty, "peer")
	if len(out) != 2 {
		t.Fatalf("want 2 replays, got %d", len(out))
	}
	if out[0].Messages != nil || out[1].Messages != nil {
		t.Error("empty trails should produce no narration")
	}

	trails := [][]session.TrailStep{
		nil,
		{
			{
				Text: "working on it",
				Calls: []session.TrailCall{
					{ID: "c1", Name: "bash", Args: `{"command":"ls"}`, Result: "file.txt"},
					{ID: "c2", Name: "read_file", Args: `{"path":"a"}`, Result: ""},
				},
			},
		},
	}
	out = NarrateTrails(trails, "peer")
	if len(out) != 2 {
		t.Fatalf("want 2 replays, got %d", len(out))
	}
	if len(out[1].Messages) == 0 {
		t.Fatal("expanded trail produced no narration")
	}
	body := out[1].Messages[0].Content
	for _, want := range []string{"[peer]: working on it", "[peer called bash(", "[peer called read_file(", clearedResultPlaceholder} {
		if !strings.Contains(body, want) {
			t.Errorf("narration missing %q:\n%s", want, body)
		}
	}
	if out[1].Messages[0].Role != "system" || out[1].Messages[0].Speaker != "peer" {
		t.Errorf("narration message = role %q speaker %q", out[1].Messages[0].Role, out[1].Messages[0].Speaker)
	}

	// Tiny retention: old trails collapse to a manifest, newest stay expanded.
	many := make([][]session.TrailStep, 0, 6)
	for i := 0; i < 6; i++ {
		many = append(many, []session.TrailStep{{
			Text: fmt.Sprintf("step %d", i),
			Calls: []session.TrailCall{
				{ID: fmt.Sprintf("c%d", i), Name: "bash", Args: `{"command":"true"}`, Result: strings.Repeat("r", 64)},
			},
		}})
	}
	out = NarrateTrailsWith(many, "peer", TrailRetention{High: 10, Low: 5})
	if out[0].Note == "" {
		t.Errorf("oldest trail should collapse to a manifest, got %+v", out[0])
	}
	if len(out[len(out)-1].Messages) == 0 {
		t.Errorf("newest trail should stay expanded, got %+v", out[len(out)-1])
	}
	if _, err := json.Marshal(out[len(out)-1].Messages); err != nil {
		t.Errorf("narration messages not serializable: %v", err)
	}
}

// --- background manager plumbing -------------------------------------------

func TestCoverageJobTimeoutError(t *testing.T) {
	err := &jobTimeoutError{timeout: 3 * time.Second, err: context.DeadlineExceeded}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Error("jobTimeoutError should satisfy errors.Is(DeadlineExceeded)")
	}
	if !errors.Is(err, err.err) {
		t.Error("jobTimeoutError should unwrap to its cause")
	}
	if got := err.Error(); !strings.Contains(got, "timed out after 3s") {
		t.Errorf("jobTimeoutError.Error = %q", got)
	}
}

func TestCoverageSafeJobRunPanic(t *testing.T) {
	res, _, err := safeJobRun(context.Background(), "job_9", io.Discard,
		func(context.Context, string, io.Writer) (string, session.TokenUsage, error) {
			panic("boom")
		})
	if res != "" {
		t.Errorf("panicking job returned result %q", res)
	}
	if err == nil || !strings.Contains(err.Error(), "panic in background job job_9") ||
		!strings.Contains(err.Error(), "boom") {
		t.Errorf("panic not converted to error: %v", err)
	}
}

func TestCoverageManagerSettersAndPending(t *testing.T) {
	m := NewManager(context.Background(), 0)
	if cap(m.sem) != 1 {
		t.Errorf("NewManager(0) semaphore cap = %d, want 1", cap(m.sem))
	}
	if got := m.PendingCount(); got != 0 {
		t.Errorf("PendingCount on fresh manager = %d", got)
	}
	m.SetOnStart(func(*Job) {})
	m.SetHeartbeatInterval(5 * time.Millisecond)
	m.SetOnDone(func(*Job) {})
	m.SetOnBatchDone(func() {})
	m.SetJobTimeout(time.Second)
	m.SetSoftDeadlineMin(0)
	m.SetStateFile(filepath.Join(t.TempDir(), "state.json"))
}

func TestCoverageTruncateRunes(t *testing.T) {
	if got := truncateRunes("short", 10); got != "short" {
		t.Errorf("truncateRunes short = %q", got)
	}
	if got := truncateRunes("abcdefgh", 3); got != "abc…" {
		t.Errorf("truncateRunes = %q, want abc…", got)
	}
	if got := truncateRunes("日本語", 2); got != "日本…" {
		t.Errorf("truncateRunes multibyte = %q, want 日本…", got)
	}
}

func TestCoverageDescribeBackgroundJobs(t *testing.T) {
	m := NewManager(context.Background(), 2)
	a := New("http://example.invalid", "m")
	a.SetBackgroundManager(m)

	s, err := a.describeBackgroundJobs("")
	if err != nil {
		t.Fatalf("empty manager: %v", err)
	}
	if !strings.Contains(s, "no background agent jobs yet") {
		t.Errorf("empty manager description = %q", s)
	}
	if _, err := a.describeBackgroundJobs("job_missing"); !errors.Is(err, ErrJobUnknown) {
		t.Errorf("unknown id err = %v, want ErrJobUnknown", err)
	}

	ok := m.Spawn("research", "do the research task", "primary", "model-x",
		func(context.Context, string, io.Writer) (string, session.TokenUsage, error) {
			return "all done", session.TokenUsage{Prompt: 3}, nil
		})
	fail := m.Spawn("broken", "fail loudly", "primary", "model-x",
		func(context.Context, string, io.Writer) (string, session.TokenUsage, error) {
			return "partial", session.TokenUsage{}, errors.New("kaput")
		})
	waitJob(t, ok)
	waitJob(t, fail)

	s, err = a.describeBackgroundJobs(ok.ID)
	if err != nil {
		t.Fatalf("describe ok job: %v", err)
	}
	for _, want := range []string{ok.ID, "completed", "research", "task: do the research task", "all done"} {
		if !strings.Contains(s, want) {
			t.Errorf("ok job description missing %q:\n%s", want, s)
		}
	}

	s, err = a.describeBackgroundJobs(fail.ID)
	if err != nil {
		t.Fatalf("describe failed job: %v", err)
	}
	for _, want := range []string{fail.ID, "failed", "error: kaput", "partial"} {
		if !strings.Contains(s, want) {
			t.Errorf("failed job description missing %q:\n%s", want, s)
		}
	}

	// A still-running job reports elapsed time and no result yet.
	block := make(chan struct{})
	running := m.Spawn("slow", "wait for it", "primary", "model-x",
		func(context.Context, string, io.Writer) (string, session.TokenUsage, error) {
			<-block
			return "late", session.TokenUsage{}, nil
		})
	s, err = a.describeBackgroundJobs(running.ID)
	if err != nil {
		t.Fatalf("describe running job: %v", err)
	}
	for _, want := range []string{"running for", "result: (not finished)"} {
		if !strings.Contains(s, want) {
			t.Errorf("running job description missing %q:\n%s", want, s)
		}
	}
	close(block)
	waitJob(t, running)

	// The list form renders every job with a terminal snippet.
	s, err = a.describeBackgroundJobs("")
	if err != nil {
		t.Fatalf("list jobs: %v", err)
	}
	for _, want := range []string{ok.ID, fail.ID, running.ID, "(status_background_agent with a job_id shows one job in full)"} {
		if !strings.Contains(s, want) {
			t.Errorf("job list missing %q:\n%s", want, s)
		}
	}
	if got := m.PendingCount(); got != 3 {
		t.Errorf("PendingCount after 3 finishes = %d, want 3", got)
	}
}

func waitJob(t *testing.T, j *Job) {
	t.Helper()
	select {
	case <-j.done:
	case <-time.After(10 * time.Second):
		t.Fatalf("job %s did not finish in time", j.ID)
	}
}

// --- permissions ------------------------------------------------------------

func TestCoveragePermStoreGrants(t *testing.T) {
	ps, err := OpenPermStore(filepath.Join(t.TempDir(), "proj"))
	if err != nil {
		t.Fatalf("OpenPermStore: %v", err)
	}
	if ps.IsAllowed("Bash") {
		t.Error("fresh store should have no grants")
	}
	if err := ps.Allow("Bash"); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	if !ps.IsAllowed("bash") {
		t.Error("grant should match case-insensitively")
	}
	if err := ps.Allow("bash"); err != nil {
		t.Fatalf("duplicate Allow: %v", err)
	}
	tools := ps.AllowedTools()
	if len(tools) != 1 || tools[0] != "Bash" {
		t.Errorf("AllowedTools = %v, want [Bash]", tools)
	}

	// A second store for another cwd starts empty (different hash path).
	ps2, err := OpenPermStore(filepath.Join(t.TempDir(), "other-proj"))
	if err != nil {
		t.Fatalf("OpenPermStore: %v", err)
	}
	if got := ps2.AllowedTools(); len(got) != 0 {
		t.Errorf("second store grants = %v, want none", got)
	}

	// Unreadable store (path is a directory): reads degrade to no grants.
	if err := os.MkdirAll(ps2.path, 0o700); err != nil {
		t.Fatalf("mkdir over store path: %v", err)
	}
	if ps2.IsAllowed("Bash") {
		t.Error("unreadable store should report no grants")
	}
	if err := os.RemoveAll(ps2.path); err != nil {
		t.Fatalf("cleanup: %v", err)
	}
	// Corrupt store: JSON errors degrade to no grants, not a panic.
	if err := os.WriteFile(ps2.path, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt store: %v", err)
	}
	if ps2.IsAllowed("Bash") {
		t.Error("corrupt store should report no grants")
	}
	if got := ps2.AllowedTools(); len(got) != 0 {
		t.Errorf("corrupt store AllowedTools = %v, want none", got)
	}
}

// --- edit matching helpers --------------------------------------------------

func TestCoverageUnescapeCStyle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"plain text", "plain text"},
		{`line1\nline2`, "line1\nline2"},
		{"tab\there", "tab\there"},
		{`quote\"end`, `quote"end`},
		{`back\\slash`, `back\slash`},
		{`carriage\rreturn`, "carriage\rreturn"},
		{`unknown \x escape`, `unknown \x escape`},
		{`trailing backslash \`, `trailing backslash \`},
		{``, ``},
	}
	for _, c := range cases {
		if got := unescapeCStyle(c.in); got != c.want {
			t.Errorf("unescapeCStyle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestCoverageWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "f.txt")
	if err := writeFileAtomic(path, []byte("one"), 0o644); err != nil {
		t.Fatalf("write new file: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "one" {
		t.Errorf("content = %q, want one", data)
	}
	// Overwrite: content changes, the existing file keeps its mode.
	if err := writeFileAtomic(path, []byte("two"), 0o600); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	if data, _ := os.ReadFile(path); string(data) != "two" {
		t.Errorf("content = %q, want two", data)
	}
	if info, err := os.Stat(path); err != nil {
		t.Fatalf("stat: %v", err)
	} else if info.Mode().Perm() != 0o644 {
		t.Errorf("perm = %v, want kept 0644", info.Mode().Perm())
	}
	// Temp-file creation fails: parent is a regular file, not a directory.
	notADir := filepath.Join(dir, "afile")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if err := writeFileAtomic(filepath.Join(notADir, "child.txt"), []byte("data"), 0o600); err == nil {
		t.Error("write under a regular-file parent should fail")
	}
}

// --- tool parsing -----------------------------------------------------------

func TestCoverageGemmaSpecialToolCalls(t *testing.T) {
	// NOTE: the accepted opening token per reGemmaSpecial is `<|tool_call>` —
	// see TestCoverageGemmaDocumentedTokenNotMatched for the doc/regex
	// discrepancy this package carries (documented, deliberately not fixed).
	content := `<|tool_call>call:read_file{path: "/tmp/a.txt", limit: 5}<tool_call|>`
	calls := extractToolCalls(content)
	if len(calls) != 1 {
		t.Fatalf("want 1 call, got %d: %+v", len(calls), calls)
	}
	if calls[0].Function.Name != "read_file" {
		t.Errorf("name = %q", calls[0].Function.Name)
	}
	var args map[string]any
	if err := json.Unmarshal([]byte(calls[0].Function.Arguments), &args); err != nil {
		t.Fatalf("arguments not valid JSON: %v (%q)", err, calls[0].Function.Arguments)
	}
	if args["path"] != "/tmp/a.txt" {
		t.Errorf("path arg = %v", args["path"])
	}
	if calls[0].ID == "" || calls[0].Type != "function" {
		t.Errorf("call envelope = %+v", calls[0])
	}

	// Gemma's <|"|> escape for embedded quotes.
	quoted := `<|tool_call>call:echo{text: <|"|>hi<|"|>}<tool_call|>`
	qcalls := extractToolCalls(quoted)
	if len(qcalls) != 1 {
		t.Fatalf("want 1 quoted call, got %d", len(qcalls))
	}
	if !strings.Contains(qcalls[0].Function.Arguments, `"hi"`) {
		t.Errorf("quote escape not decoded: %q", qcalls[0].Function.Arguments)
	}

	// Multiple calls in one message.
	multi := content + "\n" + `<|tool_call>call:bash{command: "ls"}<tool_call|>`
	if got := extractToolCalls(multi); len(got) != 2 {
		t.Errorf("want 2 calls, got %d", len(got))
	}

	// Unparsable gemma block falls through to the generic JSON scanner (nothing found).
	bad := `<|tool_call>call:broken{not json at all}<tool_call|>`
	if got := extractToolCalls(bad); len(got) != 0 {
		t.Errorf("broken gemma block yielded %d calls: %+v", len(got), got)
	}
	// Direct parse: invalid args report failure.
	if _, ok := parseGemmaMatch("x", "{oops"); ok {
		t.Error("parseGemmaMatch accepted invalid JSON")
	}
	if tc, ok := parseGemmaMatch("x", `{a: 1}`); !ok || !strings.Contains(tc.Function.Arguments, `"a"`) {
		t.Errorf("parseGemmaMatch unquoted key: ok=%v args=%q", ok, tc.Function.Arguments)
	}
}

// TestCoverageGemmaDocumentedTokenNotMatched documents a suspected bug
// (NOT fixed, per task constraints): the doc comment on reGemmaSpecial shows
// the Gemma 4 tool-call token as `<|tool_call|>call:<name>{...}<tool_call|>`,
// but the compiled pattern requires `<|tool_call>` (no `|` before the `>`).
// Output in the documented form is therefore never recognized by
// extractGemmaSpecial and falls through to the generic JSON scanner. If the
// documented form is the real Gemma 4 wire format, Gemma tool calls are being
// dropped in production.
func TestCoverageGemmaDocumentedTokenNotMatched(t *testing.T) {
	documented := `<|tool_call|>call:read_file{path: "/tmp/a.txt"}<tool_call|>`
	if calls := extractGemmaSpecial(documented); len(calls) != 0 {
		t.Errorf("documented token form parsed as %d calls — update this test and the regex if the bug is fixed", len(calls))
	}
}

// --- toolsearch helpers -----------------------------------------------------

func TestCoverageStringSliceAndSchemaRef(t *testing.T) {
	if got := stringSlice([]string{"a", "b"}); len(got) != 2 || got[0] != "a" {
		t.Errorf("stringSlice([]string) = %v", got)
	}
	if got := stringSlice([]any{"a", 1, "b"}); len(got) != 2 || got[1] != "b" {
		t.Errorf("stringSlice([]any) = %v", got)
	}
	if got := stringSlice(42); got != nil {
		t.Errorf("stringSlice(other) = %v, want nil", got)
	}

	root := map[string]any{
		"defs": map[string]any{
			"Foo": map[string]any{"type": "object"},
		},
		"a/b": "escaped",
	}
	if resolveSchemaRef("https://example.invalid/schema.json", root) != nil {
		t.Error("remote ref should resolve to nil")
	}
	asRoot := func(v any, label string) {
		m, ok := v.(map[string]any)
		if !ok || m["a/b"] != "escaped" {
			t.Errorf("%s should resolve to root, got %v", label, v)
		}
	}
	asRoot(resolveSchemaRef("#", root), "#")
	asRoot(resolveSchemaRef("#/", root), "#/")
	if got := resolveSchemaRef("#/defs/Foo", root); got == nil {
		t.Error("#/defs/Foo should resolve")
	}
	if got := resolveSchemaRef("#/defs/Missing", root); got != nil {
		t.Error("missing key should resolve to nil")
	}
	if got := resolveSchemaRef("#/defs/Foo/type", root); got != "object" {
		t.Errorf("leaf ref = %v", got)
	}
	if got := resolveSchemaRef("#/defs/Foo/type/deeper", root); got != nil {
		t.Error("traversing a non-map should resolve to nil")
	}
	if got := resolveSchemaRef("#/a~1b", root); got != "escaped" {
		t.Errorf("~1 escape ref = %v", got)
	}
}

func TestCoverageSlimRuleText(t *testing.T) {
	a := New("http://example.invalid", "m")
	if got := a.slimRuleText(nil); got != "" {
		t.Errorf("slimRuleText outside small profile = %q, want empty", got)
	}
	small := New("http://example.invalid", "m")
	small.smallContext = true
	small.customPrompt = "custom line"
	got := small.slimRuleText(&session.Session{CWD: t.TempDir()})
	if got == "" {
		t.Fatal("slimRuleText for small profile is empty")
	}
	for _, want := range []string{"custom line"} {
		if !strings.Contains(got, want) {
			t.Errorf("slimRuleText missing %q", want)
		}
	}
}

// --- session transcript formatting -----------------------------------------

func TestCoverageAppendTurnVariants(t *testing.T) {
	var b strings.Builder
	appendTurn(&b, session.Turn{Role: session.RoleUser, Content: "hello"})
	appendTurn(&b, session.Turn{Role: session.RoleAssistant, Agent: session.Agent("primary"), Content: "hi there"})
	appendTurn(&b, session.Turn{Role: session.RoleAssistant, Agent: session.Agent("primary"),
		ToolCalls: []session.ToolCall{{Name: "bash", Arguments: `{"command":"ls"}`}}})
	appendTurn(&b, session.Turn{Role: session.RoleToolResult, Content: strings.Repeat("x", 400)})
	appendTurn(&b, session.Turn{Role: session.Role("unknown-role"), Content: "ignored"})
	got := b.String()
	for _, want := range []string{"User: hello", "primary: hi there", "[primary tool call: bash]", "... (truncated)"} {
		if !strings.Contains(got, want) {
			t.Errorf("appendTurn output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "ignored") {
		t.Errorf("unknown role should be skipped:\n%s", got)
	}
}

func TestCoverageAppendTurnCompactVariants(t *testing.T) {
	var b strings.Builder
	appendTurnCompact(&b, session.Turn{Role: session.RoleUser, Content: "hello"}, 1)
	appendTurnCompact(&b, session.Turn{Role: session.RoleAssistant, Agent: session.Agent("primary"), Content: "hi"}, 2)
	appendTurnCompact(&b, session.Turn{Role: session.RoleAssistant, Agent: session.Agent("primary"),
		ToolCalls: []session.ToolCall{{Name: "bash"}, {Name: "grep"}}}, 3)
	appendTurnCompact(&b, session.Turn{Role: session.RoleToolResult, Content: strings.Repeat("y", 200)}, 4)
	appendTurnCompact(&b, session.Turn{Role: session.RoleAssistant, Agent: session.Agent("primary"),
		Content: strings.Repeat("z", 200)}, 5)
	appendTurnCompact(&b, session.Turn{Role: session.Role("weird"), Content: "nope"}, 6)
	got := b.String()
	for _, want := range []string{
		"[1] User: hello",
		"[2] primary: hi",
		"[3] primary: [tool calls: bash, grep]",
		"[4] [tool result] ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("appendTurnCompact output missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "nope") {
		t.Errorf("unknown role should be skipped:\n%s", got)
	}
	// Long content is cut at the context-summary budget.
	if strings.Count(got, "z") > contextSummaryChars+10 {
		t.Errorf("long assistant content not truncated:\n%s", got)
	}
}

func TestCoverageIntArg(t *testing.T) {
	cases := []struct {
		v    any
		want int
	}{
		{float64(3), 3},
		{int(4), 4},
		{"5", 5},
		{"not-a-number", 0},
		{true, 0},
		{nil, 0},
	}
	for _, c := range cases {
		args := map[string]any{"n": c.v}
		if got := intArg(args, "n"); got != c.want {
			t.Errorf("intArg(%#v) = %d, want %d", c.v, got, c.want)
		}
	}
	if got := intArg(map[string]any{}, "missing"); got != 0 {
		t.Errorf("intArg(missing) = %d, want 0", got)
	}
}

func TestCoverageExpandTilde(t *testing.T) {
	if got := expandTilde("/abs/path"); got != "/abs/path" {
		t.Errorf("absolute path changed: %q", got)
	}
	home, err := os.UserHomeDir()
	want := "~/proj"
	if err == nil {
		want = home + "/proj"
	}
	if got := expandTilde("~/proj"); got != want {
		t.Errorf("expandTilde(~/proj) = %q, want %q", got, want)
	}
}

// --- jobstore ---------------------------------------------------------------

func TestCoverageWriteJobStateFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	writeJobStateFile(path, []jobRecord{{ID: "job_1", Label: "lbl", Status: JobCompleted}})
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("state file not written: %v", err)
	}
	if !strings.Contains(string(data), "job_1") {
		t.Errorf("state file missing record: %s", data)
	}

	// MkdirAll fails: parent is a regular file.
	notADir := filepath.Join(dir, "file")
	if err := os.WriteFile(notADir, []byte("x"), 0o600); err != nil {
		t.Fatalf("setup: %v", err)
	}
	writeJobStateFile(filepath.Join(notADir, "sub.json"), nil) // must not panic

	// Temp write fails: "<path>.tmp" is a directory.
	blocked := filepath.Join(dir, "blocked.json")
	if err := os.Mkdir(blocked+".tmp", 0o700); err != nil {
		t.Fatalf("setup: %v", err)
	}
	writeJobStateFile(blocked, nil) // must not panic
	if _, err := os.Stat(blocked); !os.IsNotExist(err) {
		t.Errorf("blocked write should not create the file, stat err = %v", err)
	}

	// Rename fails: destination path is an existing directory.
	destDir := filepath.Join(dir, "destdir")
	if err := os.Mkdir(destDir, 0o700); err != nil {
		t.Fatalf("setup: %v", err)
	}
	writeJobStateFile(destDir, nil) // must not panic
}
