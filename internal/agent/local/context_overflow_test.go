package local

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/contextreduce"
	"github.com/scoutme/milk/internal/session"
)

func TestParseContextOverflow(t *testing.T) {
	body := []byte(`{"error":{"code":400,"message":"request (171879 tokens) exceeds the available context size (131072 tokens), try increasing it","type":"exceeds_context_size_error","n_prompt_tokens":171879,"n_ctx":131072}}`)
	ov := parseContextOverflow(400, body)
	if ov == nil {
		t.Fatal("expected overflow parsed")
	}
	if ov.promptTokens != 171879 || ov.ctxTokens != 131072 {
		t.Fatalf("wrong numbers: %+v", ov)
	}
	if want := "inference server error 400"; !strings.Contains(ov.Error(), want) {
		t.Fatalf("Error() must keep the plain wording, got %q", ov.Error())
	}
	for name, b := range map[string]string{
		"plain error":      `{"error":{"message":"boom"}}`,
		"under the window": `{"error":{"type":"exceeds_context_size_error","n_prompt_tokens":10,"n_ctx":131072}}`,
		"no numbers":       `{"error":{"type":"exceeds_context_size_error","message":"too big"}}`,
		"not json":         "upstream panic",
	} {
		if got := parseContextOverflow(500, []byte(b)); got != nil {
			t.Errorf("%s: expected nil, got %+v", name, got)
		}
	}
}

func TestTokenDensityCalibration(t *testing.T) {
	a := New("http://invalid", "test-model")
	if got := a.bytesPerToken(); got != bytesPerTokenDefault {
		t.Fatalf("default ratio = %v, want %v", got, bytesPerTokenDefault)
	}
	if est := a.estimatePromptTokens([]Message{{Role: "user", Content: strings.Repeat("x", 1000)}}, nil); est != 250 {
		t.Fatalf("uncalibrated estimate = %d, want 1000/4 = 250", est)
	}
	// A real transcript at 2.2 bytes/token recalibrates the ratio.
	a.noteTokenDensity(2200, 1000)
	if got := a.bytesPerToken(); got < 2.19 || got > 2.21 {
		t.Fatalf("calibrated ratio = %v, want ~2.2", got)
	}
	if est := a.estimatePromptTokens([]Message{{Role: "user", Content: strings.Repeat("x", 2200)}}, nil); est != 1000 {
		t.Fatalf("calibrated estimate = %d, want 2200/2.2 = 1000", est)
	}
	// Images keep the imageEstimateBytes/4 convention, not text density.
	imgs := []Message{{Role: "user", ContentParts: []ContentPart{{ImageURL: &ImageURLPart{URL: "data:image/png;base64,AAAA"}}}}}
	if est := a.estimatePromptTokens(imgs, nil); est != imageEstimateBytes/4 {
		t.Fatalf("image estimate = %d, want %d", est, imageEstimateBytes/4)
	}
	// Tool schemas count toward the estimate too.
	if est := a.estimatePromptTokens(nil, []map[string]any{{"type": "function", "function": map[string]any{"name": "bash"}}}); est <= 0 {
		t.Fatalf("tool schema bytes must be estimated, got %d", est)
	}
	// Tool-call names/arguments ride in Message.ToolCalls, not Content, and
	// must still count — a 100KB write_file argument is 100KB of prompt.
	fresh := New("http://invalid", "test-model")
	calls := []Message{{Role: "assistant", ToolCalls: []toolCall{{ID: "t", Function: toolCallFunction{Name: "bash", Arguments: strings.Repeat("a", 996)}}}}}
	if est := fresh.estimatePromptTokens(calls, nil); est != 250 {
		t.Fatalf("tool-call bytes must be estimated (1000/4 = 250), got %d", est)
	}
	// The ratio is clamped so a pathological sample can't push estimates
	// into either error direction.
	high := New("http://invalid", "test-model")
	high.noteTokenDensity(800_000, 1)
	if got := high.bytesPerToken(); got != bytesPerTokenMax {
		t.Fatalf("clamp max = %v, want %v", got, bytesPerTokenMax)
	}
	low := New("http://invalid", "test-model")
	low.noteTokenDensity(1, 800_000)
	if got := low.bytesPerToken(); got != bytesPerTokenMin {
		t.Fatalf("clamp min = %v, want %v", got, bytesPerTokenMin)
	}
	// Non-positive samples are ignored (e.g. a response with no usage).
	a.noteTokenDensity(-5, 0)
	if got := a.bytesPerToken(); got < 2.19 || got > 2.21 {
		t.Fatalf("bad sample must not move the ratio, got %v", got)
	}
}

// The reduction ladder's pre-provider fallback must use the calibrated
// estimate, not the old chars/4 assumption: at ~2.2 bytes/token the /4
// fallback reported a 4800-byte prompt as 1200 tokens (LevelInstructions)
// when it really was ~2181 (LevelToolsPrune).
func TestReductionLevel_FallbackUsesCalibratedEstimate(t *testing.T) {
	a := New("http://invalid", "test-model").WithContextReduction(config.ContextReductionConfig{}, 2000)
	msgs := []Message{{Role: "user", Content: strings.Repeat("x", 4800)}}

	if got := a.reductionLevel(msgs, nil); got != contextreduce.LevelInstructions {
		t.Fatalf("uncalibrated fallback level = %v, want LevelInstructions (4800/4 = 1200 of 2000)", got)
	}
	a.noteTokenDensity(2200, 1000) // real density 2.2 bytes/token
	if got := a.reductionLevel(msgs, nil); got != contextreduce.LevelToolsPrune {
		t.Fatalf("calibrated fallback level = %v, want LevelToolsPrune (4800/2.2 ≈ 2181 of 2000)", got)
	}
	// A provider-reported size always wins over the estimate.
	a.lastPromptTokens = 50
	if got := a.reductionLevel(msgs, nil); got != contextreduce.LevelNone {
		t.Fatalf("provider-reported size must decide, got %v", got)
	}
	// The pristine (unreduced) message set is estimated — conservative.
	if est := a.estimatePromptTokens(msgs, nil); est <= 2180 {
		t.Fatalf("estimate should stay at calibrated density, got %d", est)
	}
}

// A two-message span below payloadCompactionMinSpan but over
// payloadCompactionMinBytes — one giant tool result — must still qualify for
// summarization: this is the exact shape that overflowed a context window
// while the count-based rule refused to touch it.
func TestCompactForPayloadSize_SmallSpanHugeContent_Summarizes(t *testing.T) {
	srv := summarizeServer("[summary]", 1, 1)
	defer srv.Close()
	agent := New(srv.URL, "test-model")
	sess := &session.Session{ID: "sess-huge-tail"}

	msgs := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "current task"},
		{Role: "assistant", Content: "step", ToolCalls: []toolCall{{ID: "tc0", Function: toolCallFunction{Name: "bash"}}}},
		{Role: "tool", Content: strings.Repeat("x", 60_000), ToolCallID: "tc0"},
	}
	got, _, ok := agent.compactForPayloadSize(context.Background(), sess, msgs, 1)
	if !ok {
		t.Fatal("a 60KB two-message span must qualify for summarization despite the message count")
	}
	if len(got) != 3 {
		t.Fatalf("expected system, user and one summary message, got %d: %+v", len(got), got)
	}
	if !strings.Contains(got[2].Content, "[summary]") {
		t.Fatalf("expected the huge span summarized, got %+v", got[2])
	}

	// The small-small case still declines — payloadCompactionMinSpan stands
	// for spans under the byte threshold.
	small := []Message{
		{Role: "system", Content: "sys"},
		{Role: "user", Content: "current task"},
		{Role: "assistant", Content: "step", ToolCalls: []toolCall{{ID: "tc0", Function: toolCallFunction{Name: "bash"}}}},
		{Role: "tool", Content: "result", ToolCallID: "tc0"},
	}
	if got, _, ok := agent.compactForPayloadSize(context.Background(), sess, small, 1); ok {
		t.Fatalf("small span must still be declined, got %+v", got)
	}
}

// seedPriorTurns is enough prior-turn history for compactForPayloadSize to
// find a span of at least payloadCompactionMinSpan messages.
func seedPriorTurns() []Message {
	return []Message{
		{Role: "user", Content: "old task 1"},
		{Role: "assistant", Content: "old answer 1"},
		{Role: "user", Content: "old task 2"},
		{Role: "assistant", Content: "old answer 2"},
		{Role: "user", Content: "old task 3"},
		{Role: "assistant", Content: "old answer 3"},
	}
}

// estimateTriggeredServer serves tool calls whose dispatch echo is a huge
// name (growing the turn's history without real I/O) and reports honest
// 4-bytes-per-token usage, so lastPromptTokens alone never crosses trigger —
// only the pre-send estimate of the outgoing request can. maxReported tracks
// the largest prompt size the server ever saw; stream request counts prove
// compaction ran before the big content went on the wire.
type estimateTriggeredServer struct {
	streamReqs    atomic.Int32
	nonStreamReqs atomic.Int32
	maxReported   atomic.Int32
	trigger       int32
}

func (s *estimateTriggeredServer) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Stream bool `json:"stream"`
		}
		json.Unmarshal(body, &req) //nolint:errcheck
		promptTokens := int32(len(body) / 4)
		if !req.Stream {
			s.nonStreamReqs.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"[compacted summary]"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
			return
		}
		n := s.streamReqs.Add(1)
		for {
			old := s.maxReported.Load()
			if promptTokens <= old || s.maxReported.CompareAndSwap(old, promptTokens) {
				break
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if n == 1 {
			// ~800KB of new history (assistant tool-call name + dispatch
			// echo) between request 1 and request 2 — the jump no
			// provider-reported number can see coming.
			name := "unknown-tool-" + strings.Repeat("x", 400_000)
			fmt.Fprintf(w, `data: {"choices":[{"delta":{"tool_calls":[{"index":0,"id":"tc1","function":{"name":%q,"arguments":"{}"}}]}}]}`+"\n\n", name)
			fmt.Fprint(w, `data: {"choices":[{"delta":{},"finish_reason":"tool_calls"}]}`+"\n\n")
		} else {
			fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		}
		fmt.Fprintf(w, `data: {"choices":[],"usage":{"prompt_tokens":%d,"completion_tokens":5}}`+"\n\n", promptTokens)
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
}

func (s *estimateTriggeredServer) run(t *testing.T, agent *Agent) []Message {
	t.Helper()
	var out strings.Builder
	history, err := agent.Run(context.Background(), nil, "do the thing", &out, &session.Session{ID: "estimate-compaction"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := s.nonStreamReqs.Load(); got == 0 {
		t.Fatal("estimate crossed the trigger but no compaction ran before the next request")
	}
	if got := s.streamReqs.Load(); got != 2 {
		t.Fatalf("expected the big tool result compacted before the second request (2 stream reqs), got %d", got)
	}
	if got := s.maxReported.Load(); got >= s.trigger {
		t.Fatalf("provider reported %d tokens (>= trigger %d) — the test proves nothing: the provider number, not the estimate, would have fired", got, s.trigger)
	}
	found := false
	for _, m := range history {
		if m.Role == "system" && strings.Contains(m.Content, "[compacted summary]") {
			found = true
		}
	}
	if !found {
		t.Error("compacted summary not spliced into history")
	}
	if last := history[len(history)-1]; !strings.Contains(last.Content, "done") {
		t.Errorf("turn should finish normally, got %q", last.Content)
	}
	return history
}

// The calibrated estimate of the OUTGOING request triggers compaction even
// though every provider-reported prompt size stays below the trigger: the
// reported number is always one request old, and history grew by ~800KB of
// tool output in between (the observed overflow: ~75K reported, then a
// 172K-token request into a 131K window). The 50K trigger sits above the
// static request overhead (tool schemas + prompt) and below the estimate
// after the jump.
func TestRunToolLoop_EstimateTriggeredCompaction_Fires(t *testing.T) {
	srv := &estimateTriggeredServer{trigger: 50_000}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()

	agent := New(ts.URL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 15}).
		WithMaxPayloadBytes(0).
		WithCompactionTrigger(50_000)
	srv.run(t, agent)
}

// Same as above under the "small" context profile (ADR-0113 lean prompt):
// the trigger, the estimator and the recovery all work on whatever prompt
// shape the profile renders — the estimate counts the pristine msgs/tools,
// so a leaner static layer only makes it fire later, never wrong.
func TestRunToolLoop_EstimateTriggeredCompaction_SmallContextProfile(t *testing.T) {
	srv := &estimateTriggeredServer{trigger: 50_000}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()

	agent := New(ts.URL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 15}).
		WithMaxPayloadBytes(0).
		WithCompactionTrigger(50_000).
		WithContextProfile(true, -1)
	if agent.systemPromptTier != "lean" {
		t.Fatalf("small profile should select the lean tier, got %q", agent.systemPromptTier)
	}
	srv.run(t, agent)
}

// Same with the layered reduction ladder active (ADR-0058): the ladder
// shrinks request-scoped copies while the trigger/compaction work on the
// pristine history — the two must coexist without the ladder masking the
// estimate or the compaction fighting the ladder's eases.
func TestRunToolLoop_EstimateTriggeredCompaction_ReductionLadderActive(t *testing.T) {
	srv := &estimateTriggeredServer{trigger: 50_000}
	ts := httptest.NewServer(srv.handler())
	defer ts.Close()

	agent := New(ts.URL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 15}).
		WithMaxPayloadBytes(0).
		WithCompactionTrigger(50_000).
		WithContextReduction(config.ContextReductionConfig{}, 20000)
	srv.run(t, agent)
}

// The context-overflow recovery: a llama.cpp-style "exceeds the available
// context size" rejection carries the request's true token size; milk
// summarizes older history once and re-sends instead of failing the turn.
func TestRunToolLoop_OverflowRecovery_SummarizesAndResends(t *testing.T) {
	const overflowBody = `{"error":{"code":400,"message":"request (171879 tokens) exceeds the available context size (131072 tokens), try increasing it","type":"exceeds_context_size_error","n_prompt_tokens":171879,"n_ctx":131072}}`
	var streamReqs, nonStreamReqs atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Stream bool `json:"stream"`
		}
		json.Unmarshal(body, &req) //nolint:errcheck
		if !req.Stream {
			nonStreamReqs.Add(1)
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"[compacted summary]"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
			return
		}
		n := streamReqs.Add(1)
		if n == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, overflowBody)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer ts.Close()

	agent := New(ts.URL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 15}).
		WithMaxPayloadBytes(0)
	var out strings.Builder
	history, err := agent.Run(context.Background(), seedPriorTurns(), "do the thing", &out, &session.Session{ID: "overflow-recovery"}, nil)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := streamReqs.Load(); got != 2 {
		t.Fatalf("expected exactly one re-send after the overflow, got %d stream requests", got)
	}
	if got := nonStreamReqs.Load(); got == 0 {
		t.Fatal("expected a summarizing compaction during the recovery")
	}
	found := false
	for _, m := range history {
		if m.Role == "system" && strings.Contains(m.Content, "[compacted summary]") {
			found = true
		}
	}
	if !found {
		t.Error("compacted summary not spliced into history")
	}
	if last := history[len(history)-1]; !strings.Contains(last.Content, "done") {
		t.Errorf("turn should finish normally, got %q", last.Content)
	}
}

// An overflow with nothing summarizable fails the turn cleanly (no resend
// loop) — and the rejection's reported size is learned for the next turn's
// triggers instead of leaving lastPromptTokens stale.
func TestRunToolLoop_OverflowRecovery_NothingToCompact_FailsCleanly(t *testing.T) {
	const overflowBody = `{"error":{"code":400,"message":"request (171879 tokens) exceeds the available context size (131072 tokens), try increasing it","type":"exceeds_context_size_error","n_prompt_tokens":171879,"n_ctx":131072}}`
	var streamReqs atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		streamReqs.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, overflowBody)
	}))
	defer ts.Close()

	agent := New(ts.URL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 15}).
		WithMaxPayloadBytes(0)
	var out strings.Builder
	_, err := agent.Run(context.Background(), nil, "do the thing", &out, &session.Session{ID: "overflow-dead"}, nil)
	if err == nil || !strings.Contains(err.Error(), "exceeds the available context size") {
		t.Fatalf("expected the provider's overflow error, got %v", err)
	}
	if got := streamReqs.Load(); got != 1 {
		t.Fatalf("expected no re-send when nothing can be compacted, got %d requests", got)
	}
	if agent.lastPromptTokens != 171879 {
		t.Fatalf("the rejection's reported size must be learned, got %d", agent.lastPromptTokens)
	}
}

// compactForOverflow stops compacting once the calibrated estimate fits the
// trigger (window minus output reserve), and reports whether it shrank.
func TestCompactForOverflow_StopsWhenEstimateFits(t *testing.T) {
	srv := summarizeServer("[summary]", 1, 1)
	defer srv.Close()
	agent := New(srv.URL, "test-model").WithCompactionTrigger(1000)
	agent.noteTokenDensity(1000, 1000) // 1 byte/token: bytes ≈ tokens

	msgs := append([]Message{{Role: "system", Content: "sys"}}, seedPriorTurns()...)
	for i := range msgs[1:] {
		msgs[1+i].Content += strings.Repeat("y", 300)
	}
	msgs = append(msgs, Message{Role: "user", Content: "current task"})
	userMsgIdx := len(msgs) - 1

	if est := agent.estimatePromptTokens(msgs, nil); est < 1000 {
		t.Fatalf("test setup broken: estimate %d already under the trigger", est)
	}
	got, _, ok := agent.compactForOverflow(context.Background(), &session.Session{ID: "overflow-fit"}, msgs, userMsgIdx, nil, nil)
	if !ok {
		t.Fatal("expected the recovery to shrink the history")
	}
	if est := agent.estimatePromptTokens(got, nil); est >= 1000 {
		t.Fatalf("expected the estimate under the trigger after compaction, got %d", est)
	}
}

// #608: the calibration a turn learns must survive the runner's per-turn
// agent copies (With* chains copy the struct by value) — with plain value
// fields every turn restarted at the 4-bytes-per-token prose default and
// the estimate ran ~2x optimistic on code/JSON payloads.
func TestTokenDensitySurvivesAgentCopies(t *testing.T) {
	base := New("http://invalid", "test-model")
	turnA := base.WithMaxPayloadBytes(0).WithCompactionTrigger(50_000)
	turnA.noteTokenDensity(2200, 1000) // ~2.2 bytes/token, this turn's copy

	turnB := base.WithMaxPayloadBytes(0) // the next turn's fresh copy
	if got := turnB.bytesPerToken(); got < 2.19 || got > 2.21 {
		t.Fatalf("calibration lost across copies: ratio = %v, want ~2.2", got)
	}
	if got := base.bytesPerToken(); got < 2.19 || got > 2.21 {
		t.Fatalf("calibration must live on the shared density, base ratio = %v", got)
	}
	// Nil density (struct-literal agents) is a no-op, never a panic.
	var none Agent
	none.noteTokenDensity(2200, 1000)
	if got := none.bytesPerToken(); got != bytesPerTokenDefault {
		t.Fatalf("nil density must keep the default ratio, got %v", got)
	}
}

// overflowFitTarget: the recovery's yardstick is the provider's own window,
// with the byte-derived estimate anchored to the rejection (#608).
func TestOverflowFitTarget(t *testing.T) {
	// No rejection, no trigger: no yardstick (take the passes we can).
	if target, scale := overflowFitTarget(nil, 500, 0); target != 0 || scale != 1 {
		t.Errorf("nil/zero = (%d, %v), want (0, 1)", target, scale)
	}
	// No rejection, with trigger: the trigger is the target.
	if target, scale := overflowFitTarget(nil, 500, 1000); target != 1000 || scale != 1 {
		t.Errorf("trigger fallback = (%d, %v), want (1000, 1)", target, scale)
	}
	ov := &contextOverflowError{promptTokens: 200_000, ctxTokens: 100_000}
	// The rejection's window at overflowFitRatio, estimate anchored by the
	// true/estimate ratio (the estimate read half the truth).
	target, scale := overflowFitTarget(ov, 100_000, 1000)
	if target != int64(100_000*overflowFitRatio) {
		t.Errorf("target = %d, want %d", target, int64(100_000*overflowFitRatio))
	}
	if scale != 2.0 {
		t.Errorf("scale = %v, want 2.0", scale)
	}
	// Missing pieces degrade gracefully.
	if target, _ := overflowFitTarget(&contextOverflowError{promptTokens: 5}, 0, 1000); target != 1000 {
		t.Errorf("trigger fallback on missing ctx = %d, want 1000", target)
	}
	if _, scale := overflowFitTarget(ov, 0, 0); scale != 1 {
		t.Errorf("scale without estimate = %v, want 1", scale)
	}
}

// The rejection calibrates the estimator against exactly the bytes that were
// sent — one 400 is enough to teach the ratio (#608).
func TestRunToolLoop_OverflowRecovery_RejectionCalibrates(t *testing.T) {
	const overflowBody = `{"error":{"code":400,"message":"request (171879 tokens) exceeds the available context size (131072 tokens), try increasing it","type":"exceeds_context_size_error","n_prompt_tokens":171879,"n_ctx":131072}}`
	var streamReqs atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Stream bool `json:"stream"`
		}
		json.Unmarshal(body, &req) //nolint:errcheck
		if !req.Stream {
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprint(w, `{"choices":[{"message":{"content":"[compacted summary]"}}],"usage":{"prompt_tokens":1,"completion_tokens":1}}`)
			return
		}
		if streamReqs.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, overflowBody)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer ts.Close()

	agent := New(ts.URL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 15}).
		WithMaxPayloadBytes(0)
	var out strings.Builder
	if _, err := agent.Run(context.Background(), seedPriorTurns(), "do the thing", &out, &session.Session{ID: "overflow-calibrates"}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if agent.estDensity.ratio() <= 0 {
		t.Fatal("the rejection must calibrate the estimator (no samples recorded)")
	}
	if got := agent.bytesPerToken(); got == bytesPerTokenDefault {
		t.Fatalf("ratio still at the prose default after a rejection with ground truth: %v", got)
	}
}

// The overflow recovery's degrade path (#608): when the summarize-based
// compaction declines (the summarization call fails), the oldest history is
// dropped until the rejection's own window is respected — the turn
// completes on the re-send instead of dying with the raw 400.
func TestRunToolLoop_OverflowRecovery_DropOldestFallback(t *testing.T) {
	const overflowBody = `{"error":{"code":400,"message":"request (171879 tokens) exceeds the available context size (131072 tokens), try increasing it","type":"exceeds_context_size_error","n_prompt_tokens":171879,"n_ctx":131072}}`
	var streamReqs, summarizeReqs atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			Stream bool `json:"stream"`
		}
		json.Unmarshal(body, &req) //nolint:errcheck
		if !req.Stream {
			summarizeReqs.Add(1)
			w.WriteHeader(http.StatusInternalServerError) // summarize declines
			return
		}
		if streamReqs.Add(1) == 1 {
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, overflowBody)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, `data: {"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5}}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer ts.Close()

	agent := New(ts.URL, "test-model").
		WithMemConfig(MemConfig{MaxToolIterations: 15}).
		WithMaxPayloadBytes(0)
	var out strings.Builder
	history, err := agent.Run(context.Background(), seedPriorTurns(), "do the thing", &out, &session.Session{ID: "overflow-drop-fallback"}, nil)
	if err != nil {
		t.Fatalf("Run must degrade, not die: %v", err)
	}
	if got := streamReqs.Load(); got != 2 {
		t.Fatalf("expected exactly one re-send after the drop, got %d stream requests", got)
	}
	if summarizeReqs.Load() == 0 {
		t.Fatal("the summarize path must have been tried first")
	}
	if last := history[len(history)-1]; !strings.Contains(last.Content, "done") {
		t.Errorf("turn should finish normally, got %q", last.Content)
	}
}

// dropOldestToFit drops whole prior turns (keeping the protected user
// message addressable), stops at the provider-anchored target, and reports
// whether anything went.
func TestDropOldestToFit_UnitsAndIdx(t *testing.T) {
	agent := New("http://invalid", "test-model")
	msgs := append([]Message{{Role: "system", Content: "sys"}}, seedPriorTurns()...)
	for i := range msgs[1:] {
		msgs[1+i].Content += strings.Repeat("y", 400)
	}
	msgs = append(msgs, Message{Role: "user", Content: "current task"})
	userMsgIdx := len(msgs) - 1

	ov := &contextOverflowError{promptTokens: 200_000, ctxTokens: 4_000} // tiny window: force drops
	got, idx, ok := agent.dropOldestToFit(msgs, userMsgIdx, nil, ov)
	if !ok {
		t.Fatal("expected drops")
	}
	if idx < 0 || idx >= len(got) || got[idx].Role != "user" {
		t.Fatalf("userMsgIdx must track the protected user message, idx=%d len=%d", idx, len(got))
	}
	if len(got) >= len(msgs) {
		t.Fatalf("history must shrink, %d -> %d messages", len(msgs), len(got))
	}
	if got[len(got)-1].Content != "current task" {
		t.Errorf("the current task must survive, got %q", got[len(got)-1].Content)
	}

	// Nothing droppable: report false, unchanged.
	only := []Message{{Role: "system", Content: "sys"}, {Role: "user", Content: "task"}}
	if _, _, ok := agent.dropOldestToFit(only, 1, nil, ov); ok {
		t.Error("no droppable unit must report false")
	}
}
