package local

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/scoutme/milk/internal/contextreduce"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/session"
)

// Idle prompt-cache re-prime (issue #471, following pi's cache-warmer.ts
// pattern): OpenAI-compatible providers cache the request prefix server-side
// and discount cached tokens, but the cache expires after minutes of idle. A
// session that pauses between turns (thinking, reading, meetings) pays a cold
// cache on the next request even though nothing about the prefix changed.
//
// When the per-agent mode is "auto", a settled turn schedules a replay of
// its last request prefix (same model/messages/tools, max_tokens=1,
// non-streaming) after cacheWarmIdleDelay — cheap enough to matter, timed to
// land before typical provider TTLs (5–10 min). While the session stays idle
// the replay re-arms after each success (pi's cache-warmer.ts max-age
// pattern), bounded by cacheWarmMaxIdle, so the prefix survives pauses of any
// length. The next real turn reads the prefix from cache; the chain is
// cancelled the moment a new turn starts: a real request re-primes the
// prefix by itself.
//
// Config: AgentConfig.CacheWarming ("off" default | "auto"). On the Bedrock
// native path it additionally requires PromptCaching: Bedrock caches only up
// to explicit cachePoint blocks, so without them there is nothing to keep
// warm. There the replay is a non-streaming Converse call with maxTokens=1,
// built by the same converseRequest as the real turn (see
// sendBedrockCacheWarm). Not applicable to clone runs (tool agents, workflow
// executors, background jobs) — only the agent a user is actually waiting on
// warms.
const (
	// cacheWarmIdleDelay is the gap between turn settle and the replay. A
	// little under the common 5-minute provider TTL keeps the prefix hot for
	// a user who returns shortly after the cache would have lapsed.
	cacheWarmIdleDelay = 4 * time.Minute
	// cacheWarmMaxIdle bounds the re-arm chain: replays stop once the
	// session has been continuously idle this long (pi's max-age analog).
	// Covers a lunch break; beyond that the session is likely parked and
	// the replays are waste.
	cacheWarmMaxIdle = 30 * time.Minute
	// cacheWarmMinBodyBytes skips warming for small prefixes: at a few
	// hundred tokens the cold/warm delta is less than the replay costs.
	cacheWarmMinBodyBytes = 2048
	// cacheWarmSendTimeout bounds the replay request itself.
	cacheWarmSendTimeout = 60 * time.Second
)

// cacheWarmState holds the pending replay across the turn boundary. Created
// eagerly by the Agent constructors and held via pointer on Agent: the
// configuration chain (WithMemConfig et al.) shallow-copies the Agent, so the
// turn goroutine fills it, a timer goroutine reads it, and the whole copy tree
// (including background clones) shares the pointer — clones never write (see
// the warmEligible guards).
type cacheWarmState struct {
	mu      sync.Mutex
	timer   *time.Timer
	model   string
	msgs    []Message
	tools   []map[string]any
	bodyLen int
	// idleSince is when the current idle window opened (last turn settle).
	// The re-arm chain runs only while it is non-zero: cancelCacheWarm
	// zeroes it so a send finishing concurrently with a new turn cannot
	// schedule behind it.
	idleSince time.Time
}

// warmUsage is the slice of a non-streaming chat completion response the
// re-prime cares about: how much of the replayed prompt hit cache.
type warmUsage struct {
	Usage struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details,omitempty"`
	} `json:"usage"`
}

func (a *Agent) cacheWarmingMode() string {
	if a.cacheWarming != "auto" {
		return "off"
	}
	return "auto"
}

// warmEligible reports whether this instance may write the idle cache-warm
// state. The Agent configuration chain (WithMemConfig et al.) shallow-copies
// the Agent, so the cacheWarmState pointer is shared across the copies — the
// turn goroutine fills it, a timer goroutine reads it, and background clones
// share the pointer but must never write it. Every write path
// (observeWarmable, armCacheWarm, cancelCacheWarm, ReshapeCacheWarm) guards
// with this: only the agent a user is actually waiting on warms (never
// clones), only while the mode is "auto", and on the Bedrock native path only
// with prompt_caching on (no cachePoints → Bedrock caches nothing).
func (a *Agent) warmEligible() bool {
	if a.cacheWarmingMode() != "auto" {
		return false
	}
	if a.useBedrockNative && !a.promptCaching {
		return false
	}
	return a.jobID == "" && !a.workflowRole && !a.isToolAgent
}

func (a *Agent) cacheWarmDelay() time.Duration {
	if a.warmDelay > 0 {
		return a.warmDelay
	}
	return cacheWarmIdleDelay
}

func (a *Agent) cacheWarmMaxIdleWindow() time.Duration {
	if a.warmMaxIdle > 0 {
		return a.warmMaxIdle
	}
	return cacheWarmMaxIdle
}

func (a *Agent) cacheWarmFloor() int {
	if a.warmMinBytes > 0 {
		return a.warmMinBytes
	}
	return cacheWarmMinBodyBytes
}

func (a *Agent) warmState() *cacheWarmState {
	if a.warm == nil {
		a.warm = &cacheWarmState{}
	}
	return a.warm
}

// WithCacheWarming sets the idle prompt-cache re-prime mode: "auto" enables
// it, anything else (including "") keeps it off (issue #471).
func (a *Agent) WithCacheWarming(mode string) *Agent {
	a.cacheWarming = mode
	return a
}

// withCacheWarmDelay and withCacheWarmMinBytes override the scheduling
// constants in tests.
func (a *Agent) withCacheWarmDelay(d time.Duration) *Agent {
	a.warmDelay = d
	return a
}

func (a *Agent) withCacheWarmMinBytes(n int) *Agent {
	a.warmMinBytes = n
	return a
}

func (a *Agent) withCacheWarmMaxIdle(d time.Duration) *Agent {
	a.warmMaxIdle = d
	return a
}

// observeWarmable records the request streamCompletionOnce is about to send,
// so the replay later can re-prime exactly that prefix. Must see the final
// message slice: the payload-size trim in streamCompletionOnce rewrites
// req.Messages before the request goes out, so callers pass the post-trim
// request and body size.
func (a *Agent) observeWarmable(req chatRequest, bodyLen int) {
	if !a.warmEligible() {
		return
	}
	// Inlined base64 images would be re-uploaded by the replay — too
	// expensive to duplicate, and image attachments are one-off turns.
	if imageDataBytes(req.Messages) > 0 {
		return
	}
	st := a.warmState()
	st.mu.Lock()
	defer st.mu.Unlock()
	st.model = req.Model
	// Copy the slice header contents: runToolLoop appends to msgs as the
	// turn progresses and the replay must hold the sent prefix, not a
	// window into a grown buffer.
	st.msgs = append([]Message(nil), req.Messages...)
	st.tools = req.Tools
	st.bodyLen = bodyLen
}

// ReshapeCacheWarm re-primes the pending replay with the history shape the
// NEXT turn's request will actually carry (issue #471's shape fix).
//
// observeWarmable snapshots the request as the turn sent it — but the next
// turn's request is rebuilt from the persisted session by cmd/milk's history
// builder (sessionToUnifiedMessagesWithBoundary / buildAgentHistoryWithBoundary
// and friends), which re-renders tool trails and shrinks tool results. The
// in-loop snapshot therefore replays a shape the next request never sends, and
// the session-specific cache blocks after tool results stay cold. After the
// turn is persisted the runner rebuilds the next-turn history with that same
// builder and hands it here: the rebuilt history is the post-system slice
// (exactly what the runner passes to Run) and replaces everything after the
// system message, so the replay's prefix is the one the next request sends.
//
// The system message is re-rendered too, from the session as it stands after
// the turn (sess; nil keeps the turn-start message): it is NOT stable across a
// turn boundary — a tool that created or removed a top-level file changes the
// project-map context block, and session state feeds the prompt — and a
// one-byte difference there invalidates the cache for the whole conversation
// behind it. Rendering is at the normal (unreduced) level, which is what a
// next turn starts from absent context pressure; the tool list is the
// snapshot's own, so tool-gated guidance matches the request that was sent.
//
// Known limit, deliberately not papered over: the percept block the runner
// prepends to the history is selected per next prompt (relevance gate), so a
// next prompt that selects different percepts changes message 1 and the
// replay can only re-prime the system prompt + tools in front of it.
//
// No-op unless a snapshot exists, history is empty, or the run is one
// observeWarmable itself skips (clone runs, Bedrock without prompt_caching). The
// cacheWarmMinBodyBytes floor still applies on the reshaped size: a shape that
// shrinks below it drops the pending replay — just as armCacheWarm refuses to
// arm one, a prefix this small is not worth the replay.
func (a *Agent) ReshapeCacheWarm(ctx context.Context, sess *session.Session, history []Message) {
	if !a.warmEligible() {
		return
	}
	if len(history) == 0 || imageDataBytes(history) > 0 {
		return
	}
	st := a.warm
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if len(st.msgs) == 0 {
		return
	}
	sysMsg := st.msgs[0]
	if sess != nil && len(st.tools) > 0 {
		// Same ctx shaping Run applies before it builds the prompt: the
		// project-map block reads its budget from the context.
		rctx := withProjectMapBudget(ctx, projectMapBudget{a.projectMapBudgetFiles, a.projectMapBudgetChars})
		sysMsg = Message{Role: "system", Content: a.newSystemPromptBuilder(rctx, sess, st.tools).render(contextreduce.LevelNone, a.reductionPolicy)}
	}
	msgs := append([]Message{sysMsg}, history...)
	// Recompute bodyLen for the floor check below (and for armCacheWarm's,
	// when a caller reshapes before arming): approximate the replay body the
	// same way sendCacheWarm builds it.
	body, err := json.Marshal(chatRequest{
		Model:          st.model,
		Messages:       msgs,
		Tools:          st.tools,
		Stream:         false,
		MaxTokens:      1,
		Temperature:    0,
		PromptCacheKey: a.promptCacheKeyFor(ctx),
	})
	if err != nil {
		return // keep the old snapshot; the replay would fail to marshal too
	}
	st.msgs = msgs
	st.bodyLen = len(body)
	if st.bodyLen < a.cacheWarmFloor() {
		if st.timer != nil {
			st.timer.Stop()
			st.timer = nil
		}
		st.idleSince = time.Time{}
	}
}

// CacheWarmMessages returns a copy of the messages the idle replay would send
// right now (nil when none is pending or cache warming is off). Diagnostic and
// test seam: it lets the wire-equivalence test compare the primed prefix with
// the next turn's real request instead of re-deriving it.
func (a *Agent) CacheWarmMessages() []Message {
	if a == nil || a.warm == nil {
		return nil
	}
	st := a.warm
	st.mu.Lock()
	defer st.mu.Unlock()
	return append([]Message(nil), st.msgs...)
}

// cancelCacheWarm drops a pending replay. Called at turn start: the real
// request about to go out re-primes the prefix on its own.
func (a *Agent) cancelCacheWarm() {
	if !a.warmEligible() {
		return
	}
	st := a.warm
	if st == nil {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.timer != nil {
		st.timer.Stop()
		st.timer = nil
	}
	st.idleSince = time.Time{}
}

// armCacheWarm schedules the single idle replay after a successfully settled
// turn. One replay per turn at most: re-arming replaces any earlier timer.
func (a *Agent) armCacheWarm() {
	if !a.warmEligible() {
		return
	}
	st := a.warmState()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.bodyLen < a.cacheWarmFloor() || len(st.msgs) == 0 {
		return
	}
	if st.timer != nil {
		st.timer.Stop()
	}
	st.idleSince = time.Now()
	st.timer = time.AfterFunc(a.cacheWarmDelay(), a.sendCacheWarm)
}

// sendCacheWarm replays the recorded prefix with max_tokens=1, non-streaming.
// Runs on the timer goroutine with its own timeout context: the turn's context
// is long gone by the time a replay is due. The transport-specific send
// (chat completions or Bedrock Converse) reports whether the replay landed;
// only a landed replay is counted and re-arms the chain.
func (a *Agent) sendCacheWarm() {
	st := a.warm
	if st == nil {
		return
	}
	st.mu.Lock()
	model, msgs, tools, bodyLen := st.model, st.msgs, st.tools, st.bodyLen
	st.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), cacheWarmSendTimeout)
	defer cancel()

	var landed bool
	if a.useBedrockNative {
		landed = a.sendBedrockCacheWarm(ctx, msgs, tools, bodyLen)
	} else {
		landed = a.sendChatCacheWarm(ctx, model, msgs, tools, bodyLen)
	}
	if !landed {
		return
	}
	obs.Inc(ctx, inferenceScope, "milk.inference.cache_warm",
		attribute.String("model", a.model),
		attribute.String("agent", a.logRole()))

	// Re-arm while the session stays idle, bounded by the max-idle window.
	// The mutex check against idleSince (cleared by cancelCacheWarm) keeps a
	// replay that raced a new turn start from scheduling behind it.
	st.mu.Lock()
	if !st.idleSince.IsZero() && time.Since(st.idleSince)+a.cacheWarmDelay() <= a.cacheWarmMaxIdleWindow() {
		st.timer = time.AfterFunc(a.cacheWarmDelay(), a.sendCacheWarm)
	}
	st.mu.Unlock()
}

// sendChatCacheWarm is the OpenAI-compatible replay: the recorded chat
// request with stream=false, max_tokens=1.
func (a *Agent) sendChatCacheWarm(ctx context.Context, model string, msgs []Message, tools []map[string]any, bodyLen int) bool {
	body, err := json.Marshal(chatRequest{
		Model:          model,
		Messages:       a.acceptedMessages(msgs),
		Tools:          tools,
		Stream:         false,
		MaxTokens:      1,
		Temperature:    0,
		PromptCacheKey: a.promptCacheKeyFor(ctx),
	})
	if err != nil {
		return false
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.inferenceURL(), bytes.NewReader(body))
	if err != nil {
		return false
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := a.client.Do(httpReq)
	if err != nil {
		a.logDebug("cache warm replay failed", "err", err.Error())
		return false
	}
	defer resp.Body.Close()

	var usage warmUsage
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&usage)
	cached := int64(-1)
	if usage.Usage.PromptTokensDetails != nil {
		cached = usage.Usage.PromptTokensDetails.CachedTokens
	}
	if resp.StatusCode != http.StatusOK {
		a.logWarn("cache warm replay rejected",
			"status", resp.StatusCode, "model", a.model, "prompt_bytes", bodyLen)
		return false
	}
	a.logInfo("cache warm replay sent",
		"model", a.model, "prompt_bytes", bodyLen,
		"prompt_tokens", usage.Usage.PromptTokens,
		"cached_tokens", cached)
	return true
}

// cacheWarmBedrockNudge is the user message appended when the settled
// history ends on an assistant turn. Converse treats a trailing assistant
// message as a prefill, which some models reject; a short user message keeps
// the replay a plain turn. It sits AFTER every cachePoint, so it never
// becomes part of the cached prefix the next real request reads.
const cacheWarmBedrockNudge = "."

// sendBedrockCacheWarm is the Bedrock native replay: a non-streaming Converse
// call with maxTokens=1, built by converseRequest from the recorded messages
// and tools — the same conversion and cachePoint placement as the real turn,
// so the breakpoints it reads (and refreshes) are the ones the next turn's
// request reads. Bedrock's prompt cache has a short, provider-stated TTL
// (5 minutes on Claude models) that each cache read resets; the 4-minute
// cadence lands inside it.
//
// Two stop conditions beyond transport errors, both lessons from the live
// Bedrock probe: a replay that reports neither a cache read nor a cache
// write means this prefix is not being cached at all (below the model's
// minimum cacheable size, or caching unsupported for this model/region) —
// every further replay would be billed at full input price for nothing — and
// a content-filter / guardrail stop means the replay did not do its job and
// would not on retry either. Both end the chain with a warning.
func (a *Agent) sendBedrockCacheWarm(ctx context.Context, msgs []Message, tools []map[string]any, bodyLen int) bool {
	req := a.converseRequest(msgs, tools)
	if n := len(req.Messages); n > 0 && req.Messages[n-1].Role == "assistant" {
		for _, b := range req.Messages[n-1].Content {
			if b.ToolUse != nil {
				// An unanswered tool call cannot be followed by a plain
				// user message; a settled turn never ends this way.
				a.logDebug("cache warm replay skipped: history ends on a tool call", "provider", "bedrock")
				return false
			}
		}
		req.Messages = append(req.Messages, bedrockMessage{
			Role:    "user",
			Content: []bedrockContentBlock{{Text: cacheWarmBedrockNudge}},
		})
	}
	req.InferenceConfig = &bedrockInferenceConfig{MaxTokens: 1}

	body, err := json.Marshal(req)
	if err != nil {
		return false
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.converseEndpoint(false), bytes.NewReader(body))
	if err != nil {
		return false
	}
	httpReq.Header.Set("Content-Type", "application/json")

	resp, err := a.client.Do(httpReq)
	if err != nil {
		a.logDebug("cache warm replay failed", "provider", "bedrock", "err", err.Error())
		return false
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		a.logWarn("cache warm replay rejected",
			"provider", "bedrock", "status", resp.StatusCode, "model", a.model, "prompt_bytes", bodyLen)
		return false
	}
	var result bedrockConverseResponse
	_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result)
	read, write := result.Usage.CacheReadInputTokens, result.Usage.CacheWriteInputTokens

	switch result.StopReason {
	case "content_filtered", "guardrail_intervened":
		a.logWarn("cache warm replay stopped by provider filter — warming stopped for this idle window",
			"provider", "bedrock", "model", a.model, "stop_reason", result.StopReason)
		return false
	}
	if read == 0 && write == 0 {
		a.logWarn("cache warm replay hit no prompt cache — prefix not cacheable here, warming stopped for this idle window",
			"provider", "bedrock", "model", a.model, "prompt_bytes", bodyLen,
			"prompt_tokens", result.Usage.InputTokens)
		return false
	}
	a.logInfo("cache warm replay sent",
		"provider", "bedrock", "model", a.model, "prompt_bytes", bodyLen,
		"prompt_tokens", result.Usage.InputTokens,
		"cached_tokens", read,
		"cache_write_tokens", write,
		"stop_reason", result.StopReason)
	return true
}
