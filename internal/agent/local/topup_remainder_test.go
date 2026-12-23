package local

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/workflow/board"
)

// finalResponse is a plain non-streaming completion that ends the tool loop
// after a single request (no tool calls).
const finalResponse = `{"choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`

func runAgent(t *testing.T, a *Agent, ctx context.Context) {
	t.Helper()
	if ctx == nil {
		ctx = context.Background()
	}
	var out strings.Builder
	if _, err := a.Run(ctx, nil, "hi", &out, &session.Session{}, nil); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

// --- pure helper branches ----------------------------------------------------

func TestTopUp_ToolResultCutHintProjectMap(t *testing.T) {
	got := toolResultCutHint("project_map")
	if got == "" {
		t.Fatal("project_map hint should not be empty")
	}
}

func TestTopUp_RuneSafeTailLenContinuation(t *testing.T) {
	s := "aéb" // bytes: 'a', 0xC3, 0xA9, 'b'
	// n=2 puts the candidate tail start on 0xA9 (a continuation byte), so
	// runeSafeTailLen must shrink it back to the last rune boundary.
	if got := runeSafeTailLen(s, 2); got != 1 {
		t.Fatalf("runeSafeTailLen(%q, 2) = %d, want 1", s, got)
	}
}

func TestTopUp_ToolCallFailedBashBadJSON(t *testing.T) {
	if toolCallFailed("bash", "not-json") {
		t.Fatal("unparsable bash result must not count as failed")
	}
	if !toolCallFailed("bash", `{"output":"x","exit_code":3}`) {
		t.Fatal("non-zero exit should be a failure")
	}
}

func TestTopUp_ToolHintTextWidthBranches(t *testing.T) {
	tc := toolCall{Function: toolCallFunction{
		Name:      "bash",
		Arguments: `{"command":"ls -la /some/very/long/path/that/keeps/going"}`,
	}}
	// Tiny width: maxSummary clamps to 10 (row: maxSummary < 10).
	if got := toolHintText(tc, 1); !strings.Contains(got, "bash") {
		t.Fatalf("hint = %q, want the tool name", got)
	}
	// Width large enough for a summary but summary longer than maxSummary.
	if got := toolHintText(tc, 30); !strings.Contains(got, "bash") {
		t.Fatalf("hint = %q, want the tool name", got)
	}
}

func TestTopUp_ToolDiffBranches(t *testing.T) {
	if got := toolDiff("bash", "{not json"); got != "" {
		t.Fatalf("bad json diff = %q, want empty", got)
	}
	if got := toolDiff("edit_file", `{"path":"","old_string":"x","new_string":"y"}`); got != "" {
		t.Fatalf("edit without path diff = %q, want empty", got)
	}
	if got := toolDiff("write_file", `{"content":"x"}`); got != "" {
		t.Fatalf("write without path diff = %q, want empty", got)
	}
}

func TestTopUp_SummarizeToolTrailTruncations(t *testing.T) {
	msgs := []Message{
		{Role: "assistant", ToolCalls: []toolCall{{
			Function: toolCallFunction{Name: "bash", Arguments: strings.Repeat("a", 400)},
		}}},
		{Role: "tool", Content: strings.Repeat("b", 500)},
	}
	got := summarizeToolTrailWithHeader(msgs, "resp", "HDR")
	if !strings.Contains(got, "HDR") {
		t.Fatalf("trail = %q, want header", got)
	}
}

func TestTopUp_ResetExecutedKeysSoftInSecondLoop(t *testing.T) {
	executed := map[string]bool{"stale": true}
	readOnly := map[string]int{"stale": 1}
	calls := []toolCall{
		{ID: "1", Function: toolCallFunction{Name: "bash", Arguments: "{}"}},
		{ID: "2", Function: toolCallFunction{Name: "read_file", Arguments: "{}"}},
	}
	outcomes := []toolCallOutcome{{}, {soft: true}}
	resetExecutedKeysAfterStateChange(executed, readOnly, calls, outcomes)
	if !executed["bash\x00{}"] {
		t.Fatalf("executed keys = %v, want the bash key re-armed", executed)
	}
}

func TestTopUp_OldestDroppableSpanTwoPriorTurns(t *testing.T) {
	msgs := []Message{
		{Role: "user", Content: "one"},
		{Role: "assistant", Content: "a"},
		{Role: "user", Content: "two"},
		{Role: "assistant", Content: "b"},
		{Role: "user", Content: "three"},
	}
	start, end, ok := oldestDroppableSpan(msgs, 4)
	if !ok || start != 0 || end != 2 {
		t.Fatalf("span = (%d,%d,%v), want (0,2,true)", start, end, ok)
	}
}

func TestTopUp_IsImageInputRejectionMarker(t *testing.T) {
	if !isImageInputRejection(errors.New("model does not support image input")) {
		t.Fatal("marker error should be recognized")
	}
	if isImageInputRejection(nil) {
		t.Fatal("nil error is not a rejection")
	}
}

func TestTopUp_StripImagePartsBranches(t *testing.T) {
	msgs := []Message{
		// Non-text, non-image part: kept, images == 0 → continue.
		{ContentParts: []ContentPart{{Type: "input_audio"}}},
		// Image-only message with no text: placeholder branch.
		{ContentParts: []ContentPart{{Type: "image_url", ImageURL: &ImageURLPart{URL: "data:image/png;base64,AAAA"}}}},
	}
	stripImageParts(msgs)
	if len(msgs[0].ContentParts) != 1 {
		t.Fatalf("kept part dropped: %+v", msgs[0].ContentParts)
	}
	if msgs[1].Content == "" {
		t.Fatal("placeholder expected for image-only message")
	}
}

func TestTopUp_ImageNewInRequestOutOfRange(t *testing.T) {
	if imageNewInRequest(nil, 0) {
		t.Fatal("empty history: no image is new in request")
	}
}

func TestTopUp_TruncatedReasoningNudgeLong(t *testing.T) {
	got := truncatedReasoningNudge(strings.Repeat("x", 3100))
	if !strings.Contains(got, "cut off") {
		t.Fatalf("nudge = %q", got)
	}
}

func TestTopUp_StreamHasRunnableToolCallInBlock(t *testing.T) {
	det := NewStreamDetector(ToolFormatUnknown)
	// Enter the block but never send the closing delimiter: InBlock stays
	// true while Extract can still parse the accumulated JSON object.
	det.Feed(`{"name":"bash","arguments":"{}"}`)
	if !det.InBlock() {
		t.Fatal("detector should be inside the block")
	}
	if !streamHasRunnableToolCall(det, nil, "") {
		t.Fatal("in-block parseable content is a runnable tool call")
	}
}

func TestTopUp_CollectNativeToolCallsNilEntry(t *testing.T) {
	got := collectNativeToolCalls(map[int]*toolCall{1: nil, 2: {Function: toolCallFunction{Name: "bash", Arguments: "{}"}}})
	if len(got) != 1 || got[0].Function.Name != "bash" {
		t.Fatalf("got %+v, want only the non-nil call", got)
	}
}

func TestTopUp_BackgroundSystemPromptEmptyCwd(t *testing.T) {
	got := backgroundSystemPrompt("", false)
	if !strings.Contains(got, "background research agent") {
		t.Fatalf("prompt = %q", got)
	}
}

// --- permission store branches -------------------------------------------------

func TestTopUp_CheckPermissionStoreGrant(t *testing.T) {
	ps, err := OpenPermStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenPermStore: %v", err)
	}
	if err := ps.Allow("find_files"); err != nil {
		t.Fatalf("Allow: %v", err)
	}
	a := New("http://invalid", "m").WithPermissions(ps, func(tool, summary string) bool {
		t.Fatalf("must not ask for a granted tool %s", tool)
		return false
	})
	allowed, denied := a.checkPermission("find_files", "", "")
	if !allowed || denied != "" {
		t.Fatalf("granted tool: got (%v, %q)", allowed, denied)
	}
}

func TestTopUp_CheckPermissionAskPersistsGrant(t *testing.T) {
	ps, err := OpenPermStore(t.TempDir())
	if err != nil {
		t.Fatalf("OpenPermStore: %v", err)
	}
	a := New("http://invalid", "m").WithPermissions(ps, func(tool, summary string) bool { return true })
	allowed, _ := a.checkPermission("write_file", "x", "")
	if !allowed {
		t.Fatal("ask=yes should grant")
	}
	if !ps.IsAllowed("write_file") {
		t.Fatal("interactive grant should persist")
	}
}

// --- construction / transport branches -----------------------------------------

func TestTopUp_InferenceURLLeadingSlash(t *testing.T) {
	a := New("http://example.invalid", "m")
	a.chatPath = "v1/chat"
	if got, want := a.inferenceURL(), "http://example.invalid/v1/chat"; got != want {
		t.Fatalf("inferenceURL = %q, want %q", got, want)
	}
}

func TestTopUp_NewFromConfigResponsesChatPath(t *testing.T) {
	a := NewFromConfig(config.AgentConfig{Name: "n", URL: "http://example.invalid", Model: "m", APIFormat: "responses"})
	if a.chatPath != "/v1/responses" {
		t.Fatalf("chatPath = %q, want /v1/responses", a.chatPath)
	}
}

func TestTopUp_BuildAgentTransportBedrockEnvFallbacks(t *testing.T) {
	t.Setenv("AWS_ACCESS_KEY_ID", "")
	t.Setenv("AWS_SECRET_ACCESS_KEY", "")
	t.Setenv("AWS_SESSION_TOKEN", "")
	t.Setenv("AWS_REGION", "")
	t.Setenv("AWS_DEFAULT_REGION", "")
	transport, tct, sv4 := buildAgentTransport(config.AgentConfig{
		Provider: "bedrock",
		URL:      "https://bedrock-runtime.eu-central-1.amazonaws.com",
		Model:    "m",
	})
	if transport == nil || sv4 == nil || tct != nil {
		t.Fatalf("got transport=%v sv4=%v tct=%v", transport != nil, sv4 != nil, tct != nil)
	}
	if sv4.region != "eu-central-1" {
		t.Fatalf("region = %q, want eu-central-1 from URL", sv4.region)
	}
}

func TestTopUp_BuildAgentTransportTokenCmdAndHeaders(t *testing.T) {
	transport, tct, sv4 := buildAgentTransport(config.AgentConfig{
		URL:      "http://example.invalid",
		Model:    "m",
		TokenCmd: "echo tok",
		Headers:  map[string]string{"X-Test": "1"},
	})
	if tct == nil || sv4 != nil || transport == nil {
		t.Fatalf("got tct=%v sv4=%v transport=%v", tct != nil, sv4 != nil, transport != nil)
	}
}

// --- HTTP call error paths -------------------------------------------------------

func TestTopUp_SummarizeLogContextAndBadURL(t *testing.T) {
	srv := bodyServer(t, 200, `{"choices":[{"message":{"content":"summary"}}],"usage":{"prompt_tokens":1,"completion_tokens":2}}`)
	a := New(srv.URL, "m").WithLogContext(true)
	got, usage, err := a.Summarize(testCtx(t), "some text")
	if err != nil || got != "summary" || usage.Prompt != 1 {
		t.Fatalf("Summarize = (%q, %+v, %v)", got, usage, err)
	}

	bad := New("http://bad\x00host", "m")
	if _, _, err := bad.Summarize(context.Background(), "x"); err == nil {
		t.Fatal("invalid URL should fail request construction")
	}
}

func TestTopUp_ClassifyBadURL(t *testing.T) {
	bad := New("http://bad\x00host", "m")
	if _, err := bad.Classify(context.Background(), "hi"); err == nil {
		t.Fatal("invalid URL should fail request construction")
	}
}

func TestTopUp_SeedFormatFromModelsUnreachable(t *testing.T) {
	a := closedServerAgent(t)
	a.seedFormatFromModels(testCtx(t))
	if a.detectedFormat != ToolFormatUnknown {
		t.Fatalf("detectedFormat = %v, want unknown after failed fetch", a.detectedFormat)
	}
}

// --- system prompt builder + Run branches ------------------------------------------

func TestTopUp_SystemPromptBuilderLeanCurrentNeed(t *testing.T) {
	srv := bodyServer(t, 200, finalResponse)
	mem, err := memory.NewStore(t.TempDir(), "")
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	a := New(srv.URL, "m").WithContextProfile(true, 0)
	if !a.smallContextLeanRules() {
		t.Fatal("expected lean rules profile")
	}
	var out strings.Builder
	if _, err := a.Run(context.Background(), nil, "hi", &out, &session.Session{}, mem); err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestTopUp_RunMergesLimitsAndToolAgentExclusions(t *testing.T) {
	srv := bodyServer(t, 200, finalResponse)
	a := New(srv.URL, "m").WithUnavailableTools("write_file")
	a.limits = &config.AgentLimits{ExcludedTools: []string{"find_files"}}
	a = a.WithToolAgentRole().WithMCPToolSet(fakeMCPSet{})
	runAgent(t, a, nil)
}

func TestTopUp_RunBoardContext(t *testing.T) {
	srv := bodyServer(t, 200, finalResponse)
	a := New(srv.URL, "m")
	ctx := board.With(context.Background(), board.New(""))
	runAgent(t, a, ctx)
}

func TestTopUp_RunDropsPendingImages(t *testing.T) {
	srv := bodyServer(t, 200, finalResponse)
	a := New(srv.URL, "m")
	a.SetPendingImageParts([]ContentPart{{
		Type:     "image_url",
		ImageURL: &ImageURLPart{URL: "data:image/png;base64,AAAA"},
	}})
	runAgent(t, a, nil)
}

func TestTopUp_RunBackgroundPeerGuidance(t *testing.T) {
	srv := bodyServer(t, 200, finalResponse)
	a := New(srv.URL, "m").
		WithToolAgentEntries([]config.AgentToolEntry{{Agent: "peer"}})
	a.SetBackgroundAgentResolver(func(ctx context.Context, name string) (*Agent, error) {
		return New(srv.URL, "m"), nil
	})
	a.SetBackgroundManager(&Manager{})
	runAgent(t, a, nil)
}

// fakeMCPSet is a minimal mcpToolSet implementation.
type fakeMCPSet struct{}

func (fakeMCPSet) Schemas(ctx context.Context) []map[string]any {
	return []map[string]any{{
		"type": "function",
		"function": map[string]any{
			"name":        "fake_mcp_tool",
			"description": "x",
			"parameters":  map[string]any{"type": "object"},
		},
	}}
}

func (fakeMCPSet) Dispatch(ctx context.Context, toolName, argsJSON string) (string, []string, bool) {
	return "", nil, false
}
