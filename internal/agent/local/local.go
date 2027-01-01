package local

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"go.opentelemetry.io/otel/attribute"

	"github.com/scoutme/milk/internal/ansi"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/contextreduce"
	"github.com/scoutme/milk/internal/diff"
	"github.com/scoutme/milk/internal/escalation"
	"github.com/scoutme/milk/internal/imageprep"
	"github.com/scoutme/milk/internal/instructions"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/tags"
	"github.com/scoutme/milk/internal/workflow"
)

const inferenceScope = "github.com/scoutme/milk"

// defaultMaxToolIterations is what a zero-valued MemConfig.MaxToolIterations
// resolves to — milk's config layer always passes an explicit value (see
// config.AgentMaxToolIterations: max(20, window/4096), or 40 when the window
// is unknown); negative means unlimited.
const defaultMaxToolIterations = 40

// iterationBudgetExhaustedMarker prefixes the fallback message when
// runToolLoop exhausts maxIter without producing a final response. Kept
// distinct from the loop-detectors' own "[turn terminated..." messages so a
// consumer (notably internal/workflow/interp's isBudgetExhaustedTurn) can
// tell "ran out of budget, possibly still making progress" apart from "a
// detector concluded this was a stuck loop and killed it."
const iterationBudgetExhaustedMarker = "[budget exhausted: exceeded the maximum tool-call iteration limit without a final response — this may reflect a task that needed more iterations, not necessarily a stuck loop]"

// streamIdleLogInterval is how often scanSSE's heartbeat goroutine checks
// whether the stream has gone idle (no new SSE line) and, if so, logs it.
// Chosen well under the ~10+ minute hangs observed in practice so a live
// tail of milk.log shows a hang happening in near-real-time instead of going
// silent for the whole duration.
const streamIdleLogInterval = 20 * time.Second

// EscalationSignal is returned when the local model requests escalation to the escalation agent.
type EscalationSignal struct {
	Reason string
}

func (e *EscalationSignal) Error() string {
	return "escalate: " + e.Reason
}

// WorkflowStartSignal is returned when the model requests milk's native
// /workflow engine via the start_workflow tool. Mirrors EscalationSignal's
// pattern exactly: internal/agent/local has no access to the bubbletea model
// that actually launches a workflow (cmd/milk/workflow_cmd.go), so the tool
// call can't act itself — it returns this signal, which propagates up
// through Run() the same way EscalationSignal does, for cmd/milk's dispatch
// layer to catch and act on. Roles not present in Roles default to
// "escalation" (matching the interactive /workflow wizard's own blank-input
// default) — a tool call can't answer wizard prompts, so every role must be
// resolved one way or another before the workflow can actually launch.
type WorkflowStartSignal struct {
	Name  string
	Task  string
	Roles map[string]string
}

func (w *WorkflowStartSignal) Error() string {
	return "start_workflow: " + w.Name
}

// ContentPart is one element of a multipart message content array, as used by
// the OpenAI vision API. A text part carries a string; an image_url part carries
// a data URI in ImageURL.URL.
type ContentPart struct {
	Type     string        `json:"type"`
	Text     string        `json:"text,omitempty"`
	ImageURL *ImageURLPart `json:"image_url,omitempty"`
}

// ImageURLPart is the payload of a ContentPart with type "image_url".
type ImageURLPart struct {
	URL string `json:"url"`
	// Detail is OpenAI's optional image-detail hint ("low" | "high" |
	// "auto"). Empty omits it — the provider picks its default.
	Detail string `json:"detail,omitempty"`
}

// parseImageDataURL splits an image_url value of the form
// "data:<mime>;base64,<payload>" into its MIME type and base64 payload.
// ok is false for anything else (a http(s) URL, a malformed URI).
func parseImageDataURL(url string) (mime, b64 string, ok bool) {
	rest, found := strings.CutPrefix(url, "data:")
	if !found {
		return "", "", false
	}
	mime, b64, found = strings.Cut(rest, ";base64,")
	if !found || mime == "" || b64 == "" {
		return "", "", false
	}
	return mime, b64, true
}

// Message is the wire format for an OpenAI-compatible chat message.
// When ContentParts is non-nil, the outbound JSON payload uses an array for
// the "content" field (OpenAI vision format). Otherwise a plain string is used.
// ContentParts is never serialised to session history — only Content is persisted.
//
// Role is the wire role sent to the inference API (user/assistant/system/tool).
// Speaker is the actual agent role that produced this message (primary,
// escalation, designer, generator, evaluator, tool, etc.). Speaker is not
// serialized to the wire payload — it is used by history builders to label
// turns so the receiving agent can identify who said what.
type Message struct {
	Role             string        `json:"role"`
	Speaker          string        `json:"-"` // actual agent role; not serialized to wire
	Content          string        `json:"content,omitempty"`
	ReasoningContent string        `json:"reasoning_content,omitempty"` // MiMo/DeepSeek deep thinking; preserved across turns
	ToolCallID       string        `json:"tool_call_id,omitempty"`
	ToolCalls        []toolCall    `json:"tool_calls,omitempty"`
	ContentParts     []ContentPart `json:"-"` // not persisted; used only for outbound API payload
}

// MarshalJSON serialises a Message to JSON.
// When ContentParts is non-nil, the "content" field is emitted as an array;
// otherwise it is emitted as a plain string (omitempty).
func (m Message) MarshalJSON() ([]byte, error) {
	if len(m.ContentParts) > 0 {
		type messageMultipart struct {
			Role             string        `json:"role"`
			Content          []ContentPart `json:"content"`
			ReasoningContent string        `json:"reasoning_content,omitempty"`
			ToolCallID       string        `json:"tool_call_id,omitempty"`
			ToolCalls        []toolCall    `json:"tool_calls,omitempty"`
		}
		return json.Marshal(messageMultipart{
			Role:             m.Role,
			Content:          m.ContentParts,
			ReasoningContent: m.ReasoningContent,
			ToolCallID:       m.ToolCallID,
			ToolCalls:        m.ToolCalls,
		})
	}
	type messagePlain struct {
		Role             string     `json:"role"`
		Content          string     `json:"content,omitempty"`
		ReasoningContent string     `json:"reasoning_content,omitempty"`
		ToolCallID       string     `json:"tool_call_id,omitempty"`
		ToolCalls        []toolCall `json:"tool_calls,omitempty"`
	}
	return json.Marshal(messagePlain{
		Role:             m.Role,
		Content:          m.Content,
		ReasoningContent: m.ReasoningContent,
		ToolCallID:       m.ToolCallID,
		ToolCalls:        m.ToolCalls,
	})
}

// ReplayIterator serves recorded tool results when milk runs with --replay
// (zero-LLM session playback): dispatchOneTool consults it instead of
// executing, so a re-recorded clip never touches the workspace. The concrete
// implementation lives in internal/replay (cmd/milk wires it at startup).
type ReplayIterator interface {
	Next(callName string) (string, bool)
}

type toolCall struct {
	ID       string           `json:"id"`
	Index    int              `json:"index,omitempty"` // streaming-only; omitted when serialising history
	Type     string           `json:"type"`
	Function toolCallFunction `json:"function"`

	// displaced holds earlier calls that shared this call's stream index —
	// streaming-only bookkeeping for accumulateNativeToolCalls, never
	// serialised.
	displaced []toolCall
	// orphans holds nameless argument fragments dropped when a later header
	// took over this index — kept only to corroborate recovered leaked calls.
	orphans []string
}

func (tc *toolCall) UnmarshalJSON(data []byte) error {
	var raw struct {
		ID       *string          `json:"id"`
		Index    int              `json:"index,omitempty"`
		Type     *string          `json:"type"`
		Function toolCallFunction `json:"function"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.ID != nil {
		tc.ID = *raw.ID
	}
	tc.Index = raw.Index
	if raw.Type != nil {
		tc.Type = *raw.Type
	}
	tc.Function = raw.Function
	return nil
}

type toolCallFunction struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

func (f *toolCallFunction) UnmarshalJSON(data []byte) error {
	var raw struct {
		Name      *string         `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	if raw.Name != nil {
		f.Name = *raw.Name
	}
	if len(raw.Arguments) == 0 || string(raw.Arguments) == "null" {
		return nil
	}
	var arguments string
	if err := json.Unmarshal(raw.Arguments, &arguments); err == nil {
		f.Arguments = arguments
		return nil
	}
	f.Arguments = string(raw.Arguments)
	return nil
}

type chatRequest struct {
	Model         string           `json:"model"`
	Messages      []Message        `json:"messages"`
	Tools         []map[string]any `json:"tools,omitempty"`
	Stream        bool             `json:"stream"`
	StreamOptions *struct {
		IncludeUsage bool `json:"include_usage"`
	} `json:"stream_options,omitempty"`
	// Seed keeps replay deterministic: one seed for the whole retry budget,
	// so a replay is byte-identical to the request the backend dropped — the
	// property the retry relies on. Omitted for providers that reject the
	// field outright (Mistral 422, Gemini 400) — see seedDenied.
	Seed        int64   `json:"seed,omitempty"`
	Temperature float64 `json:"temperature"`
	// MaxTokens caps completion length; omitted when 0 so ordinary requests
	// marshal byte-for-byte as before. Set to 1 by the cache re-prime
	// (issue #471).
	MaxTokens int `json:"max_tokens,omitempty"`
	// PromptCacheKey opts into the provider's session-keyed prompt caching
	// (issue #509 — OpenAI's field, adopted by Mistral and compatible
	// gateways). Omitted when empty so requests marshal byte-for-byte as
	// before; set only when the agent's cache_affinity is "session" and a
	// session ID is bound to the turn.
	PromptCacheKey string `json:"prompt_cache_key,omitempty"`
}

type streamChunk struct {
	Choices []struct {
		Delta struct {
			Content          contentText `json:"content"`
			ReasoningContent string      `json:"reasoning_content"`
			ToolCalls        []toolCall  `json:"tool_calls"`
		} `json:"delta"`
		FinishReason string `json:"finish_reason"`
	} `json:"choices"`
	Usage *struct {
		PromptTokens        int64 `json:"prompt_tokens"`
		CompletionTokens    int64 `json:"completion_tokens"`
		PromptTokensDetails *struct {
			CachedTokens int64 `json:"cached_tokens"`
			ImageTokens  int64 `json:"image_tokens"`
		} `json:"prompt_tokens_details,omitempty"`
	} `json:"usage,omitempty"`
}

// StreamTiming captures one completion request's streaming timing for
// throughput (tok/s) measurement: TTFT is request-send → first output delta
// (content, reasoning, or tool-call args), Decode is the generation window
// (first output delta → last output delta — tool execution and other
// between-request time is deliberately excluded, so a slow tool call cannot
// dilute the rate). Either is zero when the request produced no output
// deltas or the path reports no timing.
type StreamTiming struct {
	TTFT   time.Duration
	Decode time.Duration
}

// MemConfig holds the memory-related config values that the local agent uses at
// runtime to gate memory tool results and instruction re-injection.
type MemConfig struct {
	ResultMaxBytes       int  // max bytes of a memory tool result appended to context; 0 = unlimited
	ToolResultMaxBytes   int  // max bytes of any other tool result (bash, read_file, …) appended to context; 0 = unlimited
	ReinjectionTurns     int  // re-inject instruction after N local turns; 0 = disabled
	ReinjectionBytes     int  // re-inject instruction after N bytes of local output; 0 = disabled
	RelevanceGateEnabled bool // apply keyword relevance filter to get_memory results
	MaxToolIterations    int  // max consecutive tool-call cycles per turn; 0 = use default (40); negative = unlimited (limits.max_tool_iterations: -1)
	// ToolOutputDir is where the full output of a result cut by
	// ToolResultMaxBytes is saved so the model can read the rest; "" disables.
	ToolOutputDir string
}

// agentRoleForMetrics returns "escalation" when the agent is configured as the
// escalation target, "primary" otherwise. Used as the OTel "agent" label.
func agentRoleForMetrics(escalationName string) string {
	if escalationName != "" {
		return "escalation"
	}
	return "primary"
}

// canEscalate reports whether this agent instance has a real escalation path
// to hand off to: a background job's run closure just records *local.EscalationSignal
// as a plain job failure (ADR-0043 deliberately gives background jobs no
// escalation path at all — "escalate" is excluded from their tool schema
// for the same reason); a stateless tool-agent call (RunToolCall) has no
// session/runner behind it to escalate into either (see its own defense-in-depth
// comment in cmd/milk/runner.go); and a workflow step's EscalationSignal
// would reach the interpreter without any handling for it. Forced escalation
// (loopRecoveryAction, the doom-loop gate) must check this before ever
// returning an EscalationSignal, or it would silently degrade to a confusing
// result in all three of those contexts instead of the plain
// crop/nudge/terminate ladder those contexts already handle correctly.
func (a *Agent) canEscalate() bool {
	return !a.workflowRole && a.jobID == "" && !a.isToolAgent && !a.toolUnavailable("escalate")
}

// smallContextLeanRules reports whether the small context profile runs on
// a tier without the family guidance, so the profile's compact replacements
// (currentNeedGuidanceLean) apply.
func (a *Agent) smallContextLeanRules() bool {
	return a.smallContext && !includeFamilyGuidance(a.systemPromptTier)
}

// toolUnavailable reports whether name was marked unservable for this turn
// (WithUnavailableTools, ADR-0113).
func (a *Agent) toolUnavailable(name string) bool {
	for _, n := range a.unavailableTools {
		if n == name {
			return true
		}
	}
	return false
}

// nudge returns a recovery reminder as this turn may send it: without its
// escalate() point when escalation can't happen here, so the model is never
// told to call a tool it does not have.
func (a *Agent) nudge(text string) string {
	if a.canEscalate() {
		return text
	}
	return stripEscalateHint(text)
}

// logRole returns the OTel "agent" label for this instance: the plain
// primary/escalation role tag, suffixed ":subagent" on a background-job
// clone — so a job's inference traffic is attributed to the job, not to the
// parent role's turns (which used to make triage blame the parent for a
// job's failures and token spikes). Tool-agent clones (stateless agent-as-tool
// calls) get a ":toolagent" suffix and workflow step executors a ":workflow"
// suffix for the same reason: their requests are separate conversations, and
// folding their token totals into the parent role's sums inflated both the
// usage displays and the ctx:x/y context-size estimate.
func (a *Agent) logRole() string {
	if a.jobID != "" {
		return agentRoleForMetrics(a.escalationName) + ":subagent"
	}
	if a.workflowRole {
		return agentRoleForMetrics(a.escalationName) + ":workflow"
	}
	if a.isToolAgent {
		return agentRoleForMetrics(a.escalationName) + ":toolagent"
	}
	return agentRoleForMetrics(a.escalationName)
}

// usageRole is logRole refined for token/latency attribution: a workflow step
// executor's traffic is tagged with the workflow role the turn runs as
// ("primary:workflow:worker"), so a run's cost splits per role instead of
// landing in one "workflow" bucket. The suffix keeps the prefix queries
// (SessionTokensByRolePrefix) working, and the role set is the definition's own.
func (a *Agent) usageRole(ctx context.Context) string {
	role := a.logRole()
	if a.workflowRole {
		if wr := workflow.TurnRoleFrom(ctx); wr != "" {
			role += ":" + wr
		}
	}
	return role
}

// ModelName returns this agent's configured model identifier, for callers
// outside the package that need to attribute token usage (e.g. a compaction
// summarization call made from cmd/milk/main.go).
func (a *Agent) ModelName() string { return a.model }

// LogRole returns the same role string logRole uses internally for
// token-usage attribution, exported so an external caller recording usage
// for a call it made via an exported method (e.g. Summarize) can tag it
// consistently with how the agent tags its own turns.
func (a *Agent) LogRole() string { return a.logRole() }

// jobAttrs returns obs key/value attributes tagging the originating
// background job ID — spliced into log calls via logWarn/logDebug/logInfo
// (or directly as the sole variadic argument, e.g. obs.LogPayload) — or nil
// for ordinary turns, which have no job to attribute traffic to.
func (a *Agent) jobAttrs() []any {
	if a.jobID == "" {
		return nil
	}
	return []any{"job", a.jobID}
}

// sessionLogAttrs returns obs key/value attributes tagging the originating
// session ID for a plain-text log line, or nil when sessionID is empty (e.g.
// a background job's synthetic session, which has no real session to
// attribute to — jobAttrs covers that case instead). Deliberately not used
// as an OTel *metric* attribute: a session ID is unbounded cardinality
// (one new value per session, forever), which would make a counter's time
// series grow without bound — fine for a text log line, not for a metric.
func sessionLogAttrs(sessionID string) []any {
	if sessionID == "" {
		return nil
	}
	return []any{"session_id", sessionID}
}

// toolResultLogHead is how much of a tool result the "tool result" debug line
// carries: enough to see what a failing or surprising call returned (an exit
// code, an error message) without copying file contents into the log.
const toolResultLogHead = 240

// sessionAttrs is sessionLogAttrs for a possibly-nil session.
func sessionAttrs(sess *session.Session) []any {
	if sess == nil {
		return nil
	}
	return sessionLogAttrs(sess.ID)
}

// logSnippet returns at most n bytes of s, cut on a rune boundary, with an
// ellipsis when it cut.
func logSnippet(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// logWarn, logDebug and logInfo mirror obs.Warn/Debug/Info but splice in
// this agent's job-tagging attrs (see jobAttrs). Go forbids mixing literal
// variadic arguments with a trailing slice spread, so log calls that carry
// job tags route through these helpers instead of obs directly.
func (a *Agent) logWarn(msg string, kv ...any) {
	obs.Warn(msg, append(kv, a.jobAttrs()...)...)
}

// logWarnCtx is logWarn plus the session ID carried by ctx (obs's
// ContextWithSessionID, stashed at turn entry by the TUI and ACP hosts) —
// so every plain milk.log WARN line fired during a turn is attributable to
// its session even in a multi-session process (issue #455 remainder; the
// OTel resource already carries service.instance.id/pid for cross-process
// attribution). A missing/empty session id adds nothing.
func (a *Agent) logWarnCtx(ctx context.Context, msg string, kv ...any) {
	var sess []any
	if ctx != nil {
		sess = sessionLogAttrs(obs.SessionIDFromContext(ctx))
	}
	a.logWarn(msg, append(kv, sess...)...)
}

// logWarnSess is logWarn for call sites that have no ctx in scope (the SSE
// scanner) but thread the turn's session ID through as a parameter. Same
// attribution contract as logWarnCtx: empty id adds nothing.
func (a *Agent) logWarnSess(sessionID, msg string, kv ...any) {
	a.logWarn(msg, append(kv, sessionLogAttrs(sessionID)...)...)
}

func (a *Agent) logDebug(msg string, kv ...any) {
	obs.Debug(msg, append(kv, a.jobAttrs()...)...)
}

// logDebugCtx is logDebug plus the session ID carried by ctx (obs's
// ContextWithSessionID) — the logWarnCtx contract applied to debug lines,
// so turn-path diagnostics (context reduction, tool image prep, stream
// reads) are attributable to their session in a multi-session milk.log
// (issue #455 remainder; the derive-from-session tooling needs it). A
// missing/empty session id adds nothing.
func (a *Agent) logDebugCtx(ctx context.Context, msg string, kv ...any) {
	var sess []any
	if ctx != nil {
		sess = sessionLogAttrs(obs.SessionIDFromContext(ctx))
	}
	a.logDebug(msg, append(kv, sess...)...)
}

// logDebugSess is logDebug for call sites with no ctx in scope (the SSE
// scanner) that thread the turn's session ID through as a parameter. Same
// attribution contract as logDebugCtx: empty id adds nothing.
func (a *Agent) logDebugSess(sessionID, msg string, kv ...any) {
	a.logDebug(msg, append(kv, sessionLogAttrs(sessionID)...)...)
}

func (a *Agent) logInfo(msg string, kv ...any) {
	obs.Info(msg, append(kv, a.jobAttrs()...)...)
}

// BackgroundAgentResolver returns the agent a spawn_background_agent job
// should fork for the named peer (one of the caller's agent-tool entries).
type BackgroundAgentResolver func(ctx context.Context, agentName string) (*Agent, error)

// ToolAgentDispatcher is called when the agent issues an agent_* tool call.
// agentName is the unsanitised agent name (e.g. "aider", not "agent_aider").
// images, when non-empty, are images the calling agent itself couldn't attach
// (not vision-configured) that it is forwarding for the target tool-agent to
// see instead — the target's own vision configuration still gates whether it
// actually attaches them or drops them with a note.
type ToolAgentDispatcher func(ctx context.Context, agentName, request string, images []ContentPart, out io.Writer) (string, error)

// Agent is a local LLM agent backed by any OpenAI-compatible inference server,
// or the AWS Bedrock Converse API when useBedrockNative is true.
type Agent struct {
	baseURL          string
	model            string
	chatPath         string // inference path; defaults to "/v1/chat/completions"
	otelDir          string
	skipHealthCheck  bool        // true for remote providers that have no /health endpoint (e.g. Bedrock)
	useBedrockNative bool        // true when provider = "bedrock"; uses Converse API instead of /v1/chat/completions
	useResponsesAPI  bool        // true when api_format = "responses"; uses OpenAI Responses API instead of Chat Completions
	skipRepeatCheck  bool        // true when acting as the escalation target: the repeated-prompt check must not fire
	selfName         string      // this agent's own name (e.g. "gemma-local"), injected into the system prompt
	escalationName   string      // non-empty when acting as escalation target; used in the role-aware system prompt
	workflowRole     bool        // true when acting as a workflow step executor: neutral system prompt, no escalation framing
	isToolAgent      bool        // true when invoked stateless via RunToolCall (agent-as-tool): no escalate tool — there's no session/runner for it to escalate into
	skipPerms        bool        // true when dangerously_skip_permissions is on: bypass all tool prompts
	skipPermsFn      func() bool // live counterpart of skipPerms; see WithSkipPermissionsFunc
	// permModeFn answers tool asks from the session allow-all/deny-all mode
	// (issue #302) — consulted before the persistent grant store, so an
	// allow-all answer never leaves a persistent grant behind. nil = no
	// session mode. Concurrency-safe by contract (WithPermissionModeFunc).
	permModeFn func() (decided bool, allow bool)
	// bgPermAsk lets background jobs forked from this agent ask for tool
	// permission; see WithBackgroundPermissionAsk. nil = jobs never ask.
	bgPermAsk func(jobID, tool, summary string) bool
	// safetyAsk is the doom-loop gate's confirmation channel for unattended
	// contexts (background jobs, workflow steps); see WithSafetyAsk and
	// SafetyOutcome. nil = those contexts fail closed without asking anyone.
	safetyAsk func(jobID, tool, summary string) SafetyOutcome
	permStore *PermStore
	permAsk   func(tool, summary string) bool // returns true if user allows; nil = deny all (non-TUI)
	// userAsk answers an ask_user tool call — the agent's one way to ask the
	// human a clarifying question mid-turn (issue #249). ok=false means
	// nobody answered (the surfaces were silent). nil = ask_user unavailable.
	userAsk func(ctx context.Context, question string, options []string) (string, bool)
	// bgUserAsk is the unattended variant (background jobs, workflow steps):
	// same question race, bounded by the timed answer so a silent ask can
	// never hang a job's concurrency slot; see WithBackgroundUserAsk.
	bgUserAsk func(ctx context.Context, jobID, question string, options []string) (string, bool)
	// bashAllowedPatterns is AgentConfig.BashAllowedPatterns: bash command
	// prefixes pre-approved without a grant/ask, checked in checkPermission
	// before the PermStore/permAsk flow (permissions.go's matchesBashPattern).
	bashAllowedPatterns []string
	// postEditCommand is AgentConfig.PostEditCommand: an optional shell
	// command run after every successful edit_file/write_file, with its
	// output appended to the tool result (the post-edit feedback of
	// toolset-review G2). Empty = disabled.
	postEditCommand string
	onOpenFile      func(path string) error // opens a file in the editor; nil = deny (non-TUI)
	client          *http.Client
	// backgroundClient is a separate *http.Client — its own connection pool,
	// its own auth-wrapper state (token cache, sigv4 credentials) — used for
	// spawn_background_agent jobs instead of client. Background jobs run
	// concurrently with the foreground agent and with each other; sharing one
	// http.Client (and therefore one HTTP/2 connection) between them turned
	// out to trigger stream resets (INTERNAL_ERROR) against at least one
	// provider under exactly that concurrency. nil for agents not built via
	// NewFromConfig (e.g. bare New(), used by tests) — cloneForBackground
	// falls back to client in that case.
	backgroundClient *http.Client
	detectedFormat   ToolFormat         // confirmed format from last tool-bearing turn
	tokenCmd         *tokenCmdTransport // non-nil when token_cmd is configured; used for eager pre-fetch
	sigv4            *sigv4Transport    // non-nil for Bedrock; used to wire the onRefresh callback
	tagNonce         string
	agentNames       []string // [primaryName, escalationName] for consumer-hint parsing
	onNeed           func(string)
	onPercept        func(content, consumerHint string)
	memCfg           MemConfig
	// memCaller overrides the memory-visibility consumer used by this agent's
	// memory tool calls (get_memory/list_memory): tool-agents and background
	// clones inherit their invoker's visibility instead of role-deriving it —
	// see memoryCaller()/WithMemoryCaller (issue #172 gap 2).
	memCaller    memory.Consumer
	memCallerSet bool // true when WithMemoryCaller was used — distinguishes an explicit ConsumerAll ("") override from "not set"
	logContext   bool // when true, log full request payload at DEBUG level
	// onTokens is an optional callback fired after each inference call with real
	// token counts, including cache-read/cache-creation counts when the provider
	// reports them, plus that request's streaming timing (see StreamTiming) for
	// throughput measurement. Used to persist usage into the session without
	// coupling the agent to the session package. The first six parameters
	// mirror session.AddTokensFull so callers can pass through 1:1.
	onTokens func(model, role string, prompt, completion, cacheRead, cacheCreation int64, timing StreamTiming)
	// onRequestSize is an optional callback fired with the exact marshaled
	// size (bytes) of the outgoing request payload, once per inference call,
	// right before it is sent — the live counterpart to onTokens's
	// post-response counts, letting callers show an accurate in-flight
	// context-size estimate instead of guessing from the input prompt alone.
	onRequestSize func(bytes int64)
	// debugLog receives every raw SSE line from the HTTP stream when non-nil,
	// including lines that are skipped or fail JSON parsing.
	debugLog io.Writer
	// toolAgentEntries is the list of peer agents available as tools for this agent.
	toolAgentEntries []config.AgentToolEntry
	// toolAgentDispatcher is called when the agent issues an agent_* tool call.
	toolAgentDispatcher ToolAgentDispatcher
	// bgAgentResolver lets spawn_background_agent fork a configured peer
	// (an agent-tool entry) instead of this agent. nil = fork self only.
	bgAgentResolver BackgroundAgentResolver
	// backgroundManager, when set, makes spawn_background_agent available
	// (ADR-0043) and receives its calls. nil for background jobs themselves
	// (RunBackgroundTask never sets it), enforcing the depth-1 fork cap.
	backgroundManager *Manager
	// onToolUse is called just before each tool is dispatched, with the tool
	// call's id (toolCall.ID — stable across the use/result pair, unlike
	// pairing by name or call order), the tool name, a short human-readable
	// summary of its key argument, and the raw parsed argument map.
	onToolUse func(id, name, summary string, rawInput map[string]any)
	// onToolResult is called just after each tool finishes, with the same id
	// passed to onToolUse, the tool name, its result content (the same string
	// stored as the tool message), and whether the result is an error
	// (isToolError's authoritative check, not a caller-side heuristic).
	onToolResult func(id, name, result string, isError bool)
	// onToolCallView lets a host take over the transcript rendering of a tool
	// call (the TUI's fold container, cmd/milk/toolblocks.go): it receives the
	// run's output writer — so the host can tell a main turn's stream from a
	// job/workflow buffer — the call id, name, the untruncated argument
	// summary, the raw argument JSON, the inline file diff ("" when none) and
	// the exact hint line bytes printToolLine would have streamed.
	// Returning true suppresses this call's streamed hint and diff (the host
	// rendered them itself); false keeps the stream untouched (jobs, buffers).
	onToolCallView func(out io.Writer, id, name, summary, argsJSON, diff, hintText string) bool
	// onToolCallDone is the result-side twin: it fires alongside onToolResult
	// with the run's output writer, the call id, its result and the error flag.
	// Returning true marks the host as having delivered the outcome; false
	// means the host did not (wrong stream) and the caller may ignore it — the
	// callback has no stream side effects of its own.
	onToolCallDone func(out io.Writer, id, result string, isError bool) bool
	// onResponseSegment is called with each contiguous chunk of assistant text
	// as it completes — once per tool-calling round before its tools dispatch,
	// and once more with the final round's text.
	onResponseSegment func(string)
	// onThinking is called on reasoning_content tokens from reasoning models
	// (Qwen thinking, DeepSeek-R1, etc.). Mirrors the Claude CLI's onThinking.
	onThinking func(string)
	// onReasoningPromoted is called when a completion streamed its entire
	// answer through reasoning_content with an empty content channel, and
	// that reasoning text is promoted to become the turn's actual final
	// answer (see streamCompletion's emptyFallback handling). The caller
	// should discard any reasoning/thinking text already accumulated for
	// this turn so it isn't also persisted as a duplicate of the answer.
	onReasoningPromoted func()
	// onRetract is called when the turn's final response is rewritten after
	// it streamed — currently when a turn ends on unparsed tool-call markup
	// (see stripUnparsedToolMarkup): from is exactly what streamed out live,
	// to is the replacement that gets persisted. Hosts that mirrored the
	// live stream (the TUI) use it to repair their transcript, so raw
	// markup is never the transcript's final state even when history is
	// already clean. Optional; background-job clones deliberately leave it
	// nil (their output lives in livebuf, not the transcript).
	onRetract func(from, to string)
	// mcpToolSet holds connected MCP servers whose tools are exposed to this agent.
	// Nil when no MCP servers are configured for this agent.
	mcpToolSet mcpToolSet
	// termWidth is the current terminal width used to truncate tool hint lines.
	// 0 means no truncation.
	termWidth int
	// customPrompt is an optional pre-rendered prompt text prepended to the
	// default system prompt. Set via WithCustomPrompt after Render().
	customPrompt string
	// taskStore is an optional task tracker. When non-nil, the agent exposes
	// create_task/update_task/list_tasks/complete_task tools.
	taskStore TaskStore
	// toolTimeout is the per-individual-tool timeout. 0 means no per-tool limit.
	// Each tool call in a batch gets its own context derived from this timeout.
	toolTimeout time.Duration

	// streamNoDataTimeout cancels a chat-completions request that produces no
	// SSE data event for this long; 0 means defaultStreamNoDataTimeout.
	streamNoDataTimeout time.Duration
	// pendingImageParts holds multipart ContentParts to inject into the next user
	// message. Set by SetPendingImageParts before Run; cleared after one use.
	pendingImageParts []ContentPart
	// limits holds the per-agent tool whitelist/blacklist configuration.
	// Nil means no filtering (all tools exposed).
	limits *config.AgentLimits
	// maxPayloadBytes is the maximum HTTP request body size (bytes).
	// When the marshaled chatRequest exceeds this limit, message history
	// is trimmed further before sending. 0 means no limit.
	maxPayloadBytes int
	// payloadCompactionThreshold is how many consecutive payload-size trims
	// within a single turn trigger compactForPayloadSize's one-shot
	// summarizing compaction instead of continuing to only hard-drop oldest
	// content on every request. Mirrors maxPayloadBytes' convention: the
	// default (config.DefaultPayloadTrimCompactionThreshold) is baked in at
	// construction (New/NewFromConfig), and <= 0 disables the compaction
	// fallback (the per-request hard-drop trim keeps running unmodified).
	payloadCompactionThreshold int
	// compactTriggerTokens is the prompt size (tokens) at which a running turn
	// compacts its own history, compared against the provider-reported prompt
	// size of the previous request (lastPromptTokens) and the calibrated
	// estimate of the outgoing one (estimatePromptTokens). 0 disables the
	// token-based trigger (the payload-size one still applies).
	compactTriggerTokens int
	// lastPromptTokens is the previous request's total prompt size as the
	// provider reported it (cached tokens included) — from a successful
	// response's usage block, or from the rejection body of a
	// context-overflow error (see context_overflow.go).
	lastPromptTokens int64
	// estDensity holds the running calibration totals for the
	// bytes-per-token ratio estimatePromptTokens applies (see
	// reduction.go): every successful response — and every context-overflow
	// rejection — teaches the agent what its request bytes actually cost in
	// provider-reported tokens, which the hard-coded 4-bytes-per-token
	// assumption gets wrong on tool-heavy or binary transcripts. A pointer
	// (the toolUseTracker pattern), so what one turn learns survives the
	// runner's per-turn agent copies: with plain value fields every turn
	// restarted uncalibrated and the estimate ran ~2x optimistic on
	// code/JSON payloads (#608).
	estDensity *tokenDensity
	// reductionPolicy and pressureDenominator drive the layered context
	// reduction ladder (issue #236): which static layers — instructions,
	// then tool schemas — shrink at what context pressure before the
	// history-compaction layers are reached. pressureDenominator is the
	// context window minus the output reserve; 0 (or policy disabled)
	// turns the ladder off. See reduction.go.
	reductionPolicy     contextreduce.Policy
	pressureDenominator int
	// usedTools tracks the tool names observed in use this session, shared
	// across With*/cloneForBackground shallow copies (pointer field — see
	// toolUseTracker in reduction.go).
	usedTools *toolUseTracker
	// turnTrail is the tool activity of the latest Run, captured when the
	// tool loop exits (see TurnTrail).
	turnTrail []session.TrailStep
	// turnSent / turnFinalReasoning are the latest Run's user message as sent
	// and its final reply's reasoning, captured with turnTrail for verbatim
	// replay (ADR-0112).
	turnSent           string
	turnFinalReasoning string
	// smallContext is the "small" context profile (ADR-0113, set by
	// WithContextProfile): lean prompt with the memory guidance kept,
	// tool_search engaged search-only with a slim pin set.
	smallContext bool
	// keepMemoryGuidance keeps the memory-tool guidance block at a tier that
	// otherwise drops family guidance (the small profile's lean tier).
	keepMemoryGuidance bool
	// unavailableTools are removed from the schema for this agent because
	// nothing in this setup can serve them (ADR-0113): "escalate" without an
	// explicitly configured escalation agent, "start_workflow" without a
	// workflow host. Set by WithUnavailableTools.
	unavailableTools []string
	// escalateAfterRecoveries is how many loop-recovery events, summed
	// across all detector types within a single turn, force an escalation
	// instead of continuing to nudge the same model. Mirrors
	// payloadCompactionThreshold's convention: default baked in at
	// construction, <= 0 disables. Never takes effect for a workflow-role
	// turn, a background job, or a stateless tool-agent call — none of
	// those have a real escalation path to hand off to (see
	// loopRecoveryAction's canEscalate).
	escalateAfterRecoveries int
	// systemPromptTier selects the verbosity level of the system prompt.
	// Valid values: "minimal", "standard" (default), "full". Empty = "standard".
	systemPromptTier string
	// toolDescTier selects the tool-schema description diet (issue #462):
	// ""/"full" (default) verbatim, "compact" first-sentence-capped,
	// "lean" compact + parameter descriptions dropped. Stable config
	// (AgentConfig.ToolDescriptionTier).
	toolDescTier string
	// cacheAffinity stamps the provider cache key (issue #509): "session"
	// sends prompt_cache_key = session ID on the OpenAI-compat paths.
	cacheAffinity string
	// toolSearchMode/toolSearchPin/toolSearchStubCap are the deferred-tool
	// config (issue #480, AgentConfig.ToolSearch*): "auto" turns the wire
	// into pinned full schemas + tool_search + stubs, pin lists extra
	// always-full names, and the stub cap bounds the stub listing (raw
	// config value — 0 resolves to config.DefaultToolSearchStubCap and a
	// negative value to no stubs at apply time, see
	// effectiveToolSearchStubCap). Stable config — copied by
	// cloneForBackground.
	toolSearchMode    string
	toolSearchPin     []string
	toolSearchUnpin   []string
	toolSearchStubCap int
	// toolSearchMinSavings is the raw AgentConfig.ToolSearchMinSavings: 0
	// resolves to config.DefaultToolSearchMinSavings, negative always engages
	// (see effectiveToolSearchMinSavings).
	toolSearchMinSavings int
	// toolSearch is the session-wide tool_search state (loaded set + wire
	// info), a pointer field shared across With*/cloneForBackground shallow
	// copies — the toolUseTracker pattern (see toolsearch.go).
	toolSearch *toolSearchStore

	// replayIt answers tool calls from a recorded session when milk runs
	// with --replay (zero-LLM playback): dispatch consults it before any
	// real tool, so a re-recorded clip executes nothing. nil = normal.
	replayIt ReplayIterator // promptLayoutClassic opts out of the stable prompt layout
	// (AgentConfig.PromptLayout == "classic"): per-turn dynamic context stays
	// in the system prompt / leading history instead of the user message's
	// <milk-context> block. Default false = stable (see turncontext.go).
	promptLayoutClassic bool
	// cacheWarming is the idle prompt-cache re-prime mode (issue #471):
	// "auto" re-primes the prefix after a settled turn, anything else keeps
	// it off. State lives in warm. Stable config (AgentConfig.CacheWarming).
	cacheWarming string
	warm         *cacheWarmState
	// warmDelay/warmMinBytes/warmMaxIdle override the scheduling constants
	// in tests.
	warmDelay    time.Duration
	warmMinBytes int
	warmMaxIdle  time.Duration
	// firstPayload holds the first assembled request's composition (nil
	// until the first Run assembles one) — issue #462's meter. A pointer
	// to the atomic: the shallow-copy helpers (WithMCPToolSet,
	// cloneForBackground, …) copy the Agent struct, and a non-pointer
	// atomic.Pointer would trip vet's copylocks; sharing one slot across
	// copies is also the wanted semantics (one agent, one prefix).
	firstPayload *atomic.Pointer[PayloadInfo]
	// projectMapContext is the pushed project-structure mode (ADR-0081):
	// ""/"minimal" (default) framing + top-level tree per turn, "off" tool
	// only, "full" a budgeted Aider-style map per turn. Stable config
	// (AgentConfig.ProjectMapContext) — copied by cloneForBackground.
	projectMapContext config.ProjectMapMode
	// projectMapBudgetFiles/Chars are the window-derived project_map default
	// caps (config.Config.AgentContextWindowTokens via WithProjectMapBudget);
	// zero = unwired → the package constants. Stable config — copied by
	// cloneForBackground.
	projectMapBudgetFiles int
	projectMapBudgetChars int
	// disableProjectInstructions turns off loading the target repo's
	// AGENTS.md/CLAUDE.md into the system prompt (AgentConfig.DisableProjectInstructions).
	disableProjectInstructions bool
	// promptCaching enables AWS Bedrock's explicit cachePoint prompt caching
	// (AgentConfig.PromptCaching). Only meaningful when useBedrockNative is
	// true; ignored otherwise. EXPERIMENTAL — see AgentConfig.PromptCaching.
	promptCaching bool
	// supportsVision mirrors AgentConfig.Vision — gates whether an MCP tool
	// result's image content (e.g. a screenshot) is attached to a follow-up
	// message. False by default: an unsupported endpoint hard-errors the
	// whole turn rather than ignoring the image part.
	supportsVision bool
	// tryBest is an optional tool-level loop detector that tracks near-identical
	// edits, retried failing bash commands, and non-progressing action streaks.
	// When non-nil, RecordToolCall is called after each tool completes and
	// CheckActionStreak after each tool-calling round.
	tryBest TryBestRecorder
	// reasoningNgram is a streaming-level detector that catches periodic
	// repetition in reasoning content (e.g. "I'm done → let me check → I'm
	// done → let me check").  Created lazily on first use; nil when disabled.
	reasoningNgram *reasoningNgramMonitor
	// reasoningNgramTriggered is set to true by scanSSE when the n-gram
	// monitor detects repetition during streaming.  The main loop checks
	// this flag after streamCompletion returns.
	reasoningNgramTriggered bool
	// malformedToolCallTriggered is set by streamCompletionOnce when a
	// response ended with finish_reason "tool_calls" (or a dangling nameless
	// tool-call fragment) but yielded no runnable call, and a retry is still
	// available. malformedToolCallRetries counts those retries within a turn.
	malformedToolCallTriggered bool
	malformedToolCallRetries   int
	// malformedToolCallNudge is the nudge Run() sends for the pending retry;
	// a stream cut off mid-reasoning gets one carrying the lost reasoning.
	malformedToolCallNudge string
	// claimGuardFired is set once the completion-claim guard (claim_guard.go)
	// has re-asked in the current turn; it fires at most once per Run.
	claimGuardFired bool
	// jobID tags this instance as a background-job clone (set by
	// RunBackgroundTask): every obs log line and metric label it emits
	// carries the job ID and a ":subagent" role tag (see logRole/jobAttrs),
	// and its per-request token counts are excluded from stream-level
	// obs.RecordTokens — the job's totals are recorded once, complete, at
	// drain time under "<role>:subagent" (recording at both levels
	// double-counted and mis-tagged them as the parent role).
	jobID string
	// bgInbox receives follow-up input delivered to a running background job
	// (send_background_agent — issue #250); runToolLoop drains it at
	// iteration boundaries and injects each message as a user message. nil
	// everywhere except a background-job clone.
	bgInbox chan string
	// steerDrain pops user input queued while this session's turn was
	// running (issue #441 — mid-turn steering): runToolLoop calls it at
	// every model-request boundary and before a would-be-final round,
	// injecting each returned string as a user message so the model
	// integrates new elements into the SAME turn instead of the user
	// cancelling and re-sending. nil everywhere it is not wired —
	// background clones drop it (cloneForBackground's explicit list) and
	// agent-as-tool runners never receive it (buildToolRunner's selective
	// wiring), because neither owns the session queue it would pop.
	steerDrain func() []string
}

// TryBestRecorder is the interface for the try-best loop detector.
// Defined here to avoid importing internal/loop directly.
type TryBestRecorder interface {
	RecordToolCall(toolName, argsJSON, result string, exitOK bool) *TryBestVerdict
	CheckActionStreak() *TryBestVerdict
	Reset()
}

// TryBestVerdict mirrors loop.TryBestVerdict to avoid an import cycle.
type TryBestVerdict struct {
	Signal   int
	Message  string
	FilePath string
}

// mcpToolSet is the subset of mcp.ToolSet used by the agent, defined as an
// interface to avoid an import cycle between internal/agent/local and internal/mcp.
type mcpToolSet interface {
	Schemas(ctx context.Context) []map[string]any
	Dispatch(ctx context.Context, toolName, argsJSON string) (string, []string, bool)
}

// AsEscalationTarget returns a shallow copy of the agent configured for the
// escalation role: skipRepeatCheck is set (the escalation agent must handle
// prompts the primary already tried) and escalationName is stored for the
// role-aware system prompt. name is the human-readable escalation agent name
// shown in the TUI (e.g. "haiku-aws").
func (a *Agent) AsEscalationTarget(name string) *Agent {
	copy := *a
	copy.skipRepeatCheck = true
	copy.selfName = name
	copy.escalationName = name
	return &copy
}

// AsWorkflowExecutor returns a shallow copy of the agent configured for use as
// a workflow step executor (designer, generator, evaluator). The copy receives a
// neutral system prompt — no escalation framing, no session orientation, no
// repeated-prompt guard — so the role-specific instructions in the workflow
// prompt are not overridden by routing-level concerns.
func (a *Agent) AsWorkflowExecutor() *Agent {
	copy := *a
	copy.workflowRole = true
	copy.skipRepeatCheck = true
	copy.escalationName = ""
	// A workflow step runs unattended: its tool asks go through the bounded
	// background ask (all surfaces + the timed answer — ADR-0052), never the
	// open-ended foreground prompt that would trap the input line until
	// somebody notices. With no background ask wired the step keeps the
	// copied foreground ask (tests, non-interactive embeddings deny instead).
	if a.bgPermAsk != nil {
		copy.permAsk = func(tool, summary string) bool {
			return a.bgPermAsk("", tool, summary)
		}
	}
	return &copy
}

// WithToolAgentEntries returns a shallow copy of the agent configured with
// the given peer-agent tool entries. These entries are passed to schemas() so
// the LLM can call peer agents as tools.
func (a *Agent) WithToolAgentEntries(entries []config.AgentToolEntry) *Agent {
	copy := *a
	copy.toolAgentEntries = entries
	return &copy
}

// WithToolAgentRole returns a shallow copy of the agent marked as a stateless
// tool-agent (invoked via RunToolCall by a peer agent's agent_<name> call).
// This excludes the "escalate" tool from its schema: there is no session or
// escalation runner behind a one-shot tool call for it to escalate into, so
// exposing the tool would let the model request an escalation that can only
// hard-fail the whole call (mirrors RunBackgroundTask's bgLimits pattern).
func (a *Agent) WithToolAgentRole() *Agent {
	copy := *a
	copy.isToolAgent = true
	return &copy
}

// WithMCPToolSet returns a shallow copy of the agent configured with the given
// MCP tool set. The tool set's Schemas() are appended to the agent's tool list
// and its Dispatch() is called for any mcp_* tool name before falling through
// to built-in tools.
func (a *Agent) WithMCPToolSet(ts mcpToolSet) *Agent {
	copy := *a
	copy.mcpToolSet = ts
	return &copy
}

// SetTermWidth updates the terminal width used for tool hint truncation.
// Should be called whenever the TUI receives a WindowSizeMsg.
func (a *Agent) SetTermWidth(w int) {
	a.termWidth = w
}

// SetToolAgentDispatcher wires the callback that is invoked when the agent
// issues an agent_* tool call.
func (a *Agent) SetToolAgentDispatcher(fn ToolAgentDispatcher) {
	a.toolAgentDispatcher = fn
}

// SetBackgroundAgentResolver lets spawn_background_agent take an optional
// "agent" argument naming one of this agent's agent-tool peers; fn builds the
// peer the job forks. Passing nil keeps the tool fork-self-only.
func (a *Agent) SetBackgroundAgentResolver(fn BackgroundAgentResolver) {
	a.bgAgentResolver = fn
}

// backgroundPeerNames lists the peers spawn_background_agent may fork: the
// enabled agent-tool entries, when a resolver is wired.
func (a *Agent) backgroundPeerNames() []string {
	if a.bgAgentResolver == nil || a.backgroundManager == nil {
		return nil
	}
	var names []string
	for _, e := range a.toolAgentEntries {
		if e.IsEnabled() && !strings.EqualFold(e.Agent, a.selfName) {
			names = append(names, e.Agent)
		}
	}
	return names
}

// SetBackgroundManager makes spawn_background_agent available to this agent
// (ADR-0043) and routes its calls to m. Passing nil disables the tool again.
func (a *Agent) SetBackgroundManager(m *Manager) {
	a.backgroundManager = m
}

// WithTagCallbacks returns a shallow copy of the agent configured to intercept
// <milk:need:NONCE> and <milk:percept:NONCE> tags in the response stream.
// nonce must match the value injected into the system prompt via NeedInstruction/MemoryInstruction.
// primaryName and escalationName are used to parse @<name>: consumer-hint prefixes in percept bodies.
func (a *Agent) WithTagCallbacks(nonce, primaryName, escalationName string, onNeed func(string), onPercept func(content, consumerHint string)) *Agent {
	copy := *a
	copy.tagNonce = nonce
	copy.agentNames = []string{primaryName, escalationName}
	copy.onNeed = onNeed
	copy.onPercept = onPercept
	return &copy
}

// WithMemConfig returns a shallow copy of the agent configured with the given
// memory-management parameters. Call after New/NewFromConfig before running.
func (a *Agent) WithMemConfig(mc MemConfig) *Agent {
	copy := *a
	copy.memCfg = mc
	return &copy
}

// WithMemoryCaller returns a shallow copy of the agent whose memory tool calls
// use the given visibility consumer (own tag plus shared percepts) instead of
// the role-derived default. Used by agent-as-tool tool-agents and background
// subagent clones — see the memCaller field.
func (a *Agent) WithMemoryCaller(c memory.Consumer) *Agent {
	copy := *a
	copy.memCaller = c
	copy.memCallerSet = true
	return &copy
}

// memoryCaller returns the memory-visibility consumer for this agent's memory
// tool calls: the explicit override when set (tool-agents, background clones),
// otherwise derived from the role — the escalation target sees
// ConsumerEscalation + shared, everything else sees ConsumerLocal + shared.
// This is what get_memory/list_memory visibility is computed from
// (issue #172 gap 2 — previously hardcoded to ConsumerLocal).
func (a *Agent) memoryCaller() memory.Consumer {
	if a.memCallerSet {
		return a.memCaller
	}
	if a.escalationName != "" {
		return memory.ConsumerEscalation
	}
	return memory.ConsumerLocal
}

// WithCustomPrompt returns a shallow copy of the agent with a pre-rendered
// custom prompt prepended to the default system prompt on every Run call.
// Pass the output of agentprompt.Render; pass "" to clear.
func (a *Agent) WithCustomPrompt(text string) *Agent {
	copy := *a
	copy.customPrompt = text
	return &copy
}

// WithTaskStore returns a shallow copy of the agent wired to the given task
// store. When non-nil, the agent exposes create_task, update_task, list_tasks,
// and complete_task tools.
func (a *Agent) WithTaskStore(ts TaskStore) *Agent {
	copy := *a
	copy.taskStore = ts
	return &copy
}

// WithToolTimeout returns a shallow copy of the agent with the per-tool timeout
// set. 0 means no per-tool timeout. Each individual tool call in a batch
// receives its own context cancelled after this duration.
// SetPendingImageParts stores ContentParts to be injected into the next user
// message as a multipart vision payload. The parts are consumed (cleared)
// after a single Run call so they do not affect subsequent turns.
//
// This writes the instance field, so it is safe only for single-threaded
// callers (the REPL's own turns, direct tests). Callers whose agent is
// SHARED between goroutines — workflow parallel_group items, background
// jobs racing a live turn (issue #297) — must pass parts per call via
// WithImageParts instead: nothing is written to the Agent at all.
func (a *Agent) SetPendingImageParts(parts []ContentPart) {
	a.pendingImageParts = parts
}

type imagePartsKey struct{}

// WithImageParts returns ctx carrying multipart vision content parts for
// exactly the call that runs with it. This is the concurrency-safe path for
// callers sharing one *Agent between goroutines (issue #297): local.Run
// consumes the value from its own ctx — the instance is never written, and
// two overlapping calls can carry different (or no) parts without racing.
// Non-local runners ignore the value; the vision gate inside Run applies
// unchanged ("vision": true attaches, otherwise drops with a note).
func WithImageParts(ctx context.Context, parts []ContentPart) context.Context {
	return context.WithValue(ctx, imagePartsKey{}, parts)
}

// ImagePartsFromContext reports whether ctx carries per-call vision parts
// (WithImageParts). Exported so callers — and tests — can assert what a
// given call will send.
func ImagePartsFromContext(ctx context.Context) ([]ContentPart, bool) {
	parts, ok := ctx.Value(imagePartsKey{}).([]ContentPart)
	return parts, ok
}

// takeImageParts resolves this call's vision parts: ctx parts win — they are
// per-call state for shared-agent concurrency — and the instance field is
// only the single-threaded fallback, consumed once here.
func (a *Agent) takeImageParts(ctx context.Context) []ContentPart {
	if parts, ok := ImagePartsFromContext(ctx); ok {
		return parts
	}
	parts := a.pendingImageParts
	a.pendingImageParts = nil
	return parts
}

func (a *Agent) WithToolTimeout(d time.Duration) *Agent {
	copy := *a
	copy.toolTimeout = d
	return &copy
}

// WithMaxPayloadBytes sets the maximum HTTP request body size in bytes.
// When the marshaled chatRequest exceeds this limit, message history is
// trimmed further before sending. 0 disables the check.
func (a *Agent) WithMaxPayloadBytes(n int) *Agent {
	copy := *a
	copy.maxPayloadBytes = n
	return &copy
}

// WithCompactionTrigger sets the prompt size (tokens) at which a running
// turn summarizes its own older history. See compactTriggerTokens.
func (a *Agent) WithCompactionTrigger(tokens int) *Agent {
	copy := *a
	copy.compactTriggerTokens = tokens
	return &copy
}

// WithProjectMapBudget derives project_map's default caps from the agent's
// resolved context window (0 = unknown → the historical defaults) and wires
// them onto the ctx for every tool call and pushed block of a run. See
// projectMapDeriveBudget for the formula; call-site max_files/max_chars args
// and the hard caps still override per call.
func (a *Agent) WithProjectMapBudget(window int) *Agent {
	b := projectMapDeriveBudget(window)
	copy := *a
	copy.projectMapBudgetFiles = b.files
	copy.projectMapBudgetChars = b.chars
	return &copy
}

// WithContextProfile applies the context profile resolved from config
// (ADR-0113). small selects the "small" profile for every key the agent
// config leaves unset: system_prompt_tier "lean" with the memory guidance
// kept, tool_search stubs off (deferred tools reachable by search only) and
// the slim pin set. minSavings is config.AgentToolSearchMinSavings — the
// window-relative engagement threshold (-1 = always under the small profile).
func (a *Agent) WithContextProfile(small bool, minSavings int) *Agent {
	copy := *a
	copy.smallContext = small
	if minSavings != 0 {
		copy.toolSearchMinSavings = minSavings
	}
	if small {
		if strings.TrimSpace(copy.systemPromptTier) == "" {
			copy.systemPromptTier = "lean"
			copy.keepMemoryGuidance = true
		}
		if copy.toolSearchStubCap == 0 {
			copy.toolSearchStubCap = -1
		}
	}
	return &copy
}

// WithUnavailableTools removes tools nothing in this setup can serve from the
// agent's schema (ADR-0113). Removing "escalate" also switches the primary
// role text to its single-agent form, which never mentions escalation.
func (a *Agent) WithUnavailableTools(names ...string) *Agent {
	copy := *a
	copy.unavailableTools = append([]string(nil), names...)
	return &copy
}

// soloPrimary reports whether this agent runs as a primary with no
// escalation target to hand off to.
func (a *Agent) soloPrimary() bool {
	if a.escalationName != "" || a.workflowRole {
		return false
	}
	for _, n := range a.unavailableTools {
		if n == "escalate" {
			return true
		}
	}
	return false
}

// WithPayloadCompactionThreshold sets how many consecutive payload-size
// trims within a single turn trigger a one-shot summarizing compaction. See
// payloadCompactionThreshold's field doc.
func (a *Agent) WithPayloadCompactionThreshold(n int) *Agent {
	copy := *a
	copy.payloadCompactionThreshold = n
	return &copy
}

// WithEscalateAfterRecoveries sets how many loop-recovery events within a
// single turn force an escalation. See escalateAfterRecoveries' field doc.
func (a *Agent) WithEscalateAfterRecoveries(n int) *Agent {
	copy := *a
	copy.escalateAfterRecoveries = n
	return &copy
}

// WithPostEditCommand sets the shell command run after every successful
// edit_file/write_file, with its output appended to the tool result
// (AgentConfig.PostEditCommand; toolset-review G2). Pass "" to disable.
func (a *Agent) WithPostEditCommand(cmd string) *Agent {
	copy := *a
	copy.postEditCommand = cmd
	return &copy
}

// SystemOverheadChars returns an estimate of the character overhead that Run
// will add as system messages on top of the history slice: the role system
// prompt and the memory instruction block (when re-injection is due). Callers
// can subtract this from their message-budget before trimming history to avoid
// silent overruns.
func (a *Agent) SystemOverheadChars(sess *session.Session) int {
	cwd := ""
	if sess != nil {
		cwd = sess.CWD
	}
	// Match Run's framing selection so the budget estimate reflects the
	// prompt actually sent (the owned-conversation variant differs in length).
	n := len(buildSystemPromptOpts(cwd, a.selfName, a.escalationName, a.workflowRole, a.systemPromptTier, a.disableProjectInstructions, 0, a.ownsConversationFromStart(sess), a.soloPrimary()))
	// No tag instruction overhead for local HTTP agents — they use injected tools.
	return n
}

// HasTokenCmd reports whether this agent uses a token_cmd for authentication.
func (a *Agent) HasTokenCmd() bool { return a.tokenCmd != nil }

// WarmToken eagerly pre-fetches the Bearer token when token_cmd is configured.
// It returns an error if the command fails, nil otherwise (including when no
// token_cmd is set). Calling it in a background goroutine lets the TUI start
// immediately while the token is fetched concurrently.
func (a *Agent) WarmToken() error {
	if a.tokenCmd == nil {
		return nil
	}
	_, err := a.tokenCmd.getToken()
	return err
}

// WithOnSigV4Refresh registers a callback that is called after each automatic
// mid-turn Bedrock credential renewal attempt. err is nil on success.
// No-op when the agent is not a Bedrock/SigV4 agent.
func (a *Agent) WithOnSigV4Refresh(fn func(err error)) {
	if a.sigv4 != nil {
		a.sigv4.onRefresh = fn
	}
}

func New(baseURL, model string) *Agent {
	return &Agent{
		baseURL:    strings.TrimRight(baseURL, "/"),
		model:      model,
		client:     &http.Client{},
		warm:       &cacheWarmState{},
		estDensity: &tokenDensity{},
	}
}

// inferenceURL returns the full URL for the chat/completions endpoint.
// chatPath defaults to "/v1/chat/completions" when empty.
func (a *Agent) inferenceURL() string {
	p := a.chatPath
	if p == "" {
		p = "/v1/chat/completions"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return a.baseURL + p
}

// NewFromConfig creates an Agent from an AgentConfig.
func NewFromConfig(ac config.AgentConfig) *Agent {
	transport, tct, sv4 := buildAgentTransport(ac)
	// A second, fully independent transport chain — see buildAgentTransport's
	// doc comment for why backgroundClient can't just share client.
	bgTransport, _, _ := buildAgentTransport(ac)

	if strings.ToLower(strings.TrimSpace(ac.Provider)) == "bedrock" {
		return &Agent{
			baseURL:                    strings.TrimRight(ac.URL, "/"),
			model:                      ac.Model,
			chatPath:                   ac.ChatPath,
			skipHealthCheck:            true,
			useBedrockNative:           true,
			client:                     &http.Client{Transport: transport},
			backgroundClient:           &http.Client{Transport: bgTransport},
			sigv4:                      sv4,
			limits:                     ac.Limits,
			systemPromptTier:           ac.SystemPromptTier,
			toolDescTier:               config.EffectiveToolDescriptionTier(ac.ToolDescriptionTier),
			cacheAffinity:              ac.CacheAffinity,
			toolSearchMode:             ac.ToolSearch,
			toolSearchPin:              ac.ToolSearchPin,
			toolSearchMinSavings:       ac.ToolSearchMinSavings,
			toolSearchUnpin:            ac.ToolSearchUnpin,
			toolSearchStubCap:          ac.ToolSearchStubCap,
			toolSearch:                 newToolSearchStore(),
			promptLayoutClassic:        !ac.StablePromptLayout(),
			cacheWarming:               ac.CacheWarming,
			projectMapContext:          ac.ProjectMapContext,
			disableProjectInstructions: ac.DisableProjectInstructions,
			bashAllowedPatterns:        ac.BashAllowedPatterns,
			postEditCommand:            ac.PostEditCommand,
			promptCaching:              ac.PromptCaching,
			supportsVision:             ac.Vision,
			maxPayloadBytes:            config.DefaultMaxPayloadBytes,
			payloadCompactionThreshold: config.DefaultPayloadTrimCompactionThreshold,
			escalateAfterRecoveries:    config.DefaultEscalateAfterRecoveries,
			usedTools:                  newToolUseTracker(),
			firstPayload:               new(atomic.Pointer[PayloadInfo]),
			warm:                       &cacheWarmState{},
		}
	}

	useResponses := strings.ToLower(strings.TrimSpace(ac.APIFormat)) == "responses"
	chatPath := ac.ChatPath
	if useResponses && chatPath == "" {
		chatPath = "/v1/responses"
	}
	return &Agent{
		baseURL:                    strings.TrimRight(ac.URL, "/"),
		model:                      ac.Model,
		selfName:                   ac.Name,
		chatPath:                   chatPath,
		tokenCmd:                   tct,
		useResponsesAPI:            useResponses,
		skipHealthCheck:            useResponses, // remote API providers typically have no /health
		client:                     &http.Client{Transport: transport},
		backgroundClient:           &http.Client{Transport: bgTransport},
		limits:                     ac.Limits,
		systemPromptTier:           ac.SystemPromptTier,
		toolDescTier:               config.EffectiveToolDescriptionTier(ac.ToolDescriptionTier),
		cacheAffinity:              ac.CacheAffinity,
		toolSearchMode:             ac.ToolSearch,
		toolSearchPin:              ac.ToolSearchPin,
		toolSearchMinSavings:       ac.ToolSearchMinSavings,
		toolSearchUnpin:            ac.ToolSearchUnpin,
		toolSearchStubCap:          ac.ToolSearchStubCap,
		toolSearch:                 newToolSearchStore(),
		promptLayoutClassic:        !ac.StablePromptLayout(),
		cacheWarming:               ac.CacheWarming,
		projectMapContext:          ac.ProjectMapContext,
		disableProjectInstructions: ac.DisableProjectInstructions,
		bashAllowedPatterns:        ac.BashAllowedPatterns,
		postEditCommand:            ac.PostEditCommand,
		supportsVision:             ac.Vision,
		maxPayloadBytes:            config.DefaultMaxPayloadBytes,
		payloadCompactionThreshold: config.DefaultPayloadTrimCompactionThreshold,
		escalateAfterRecoveries:    config.DefaultEscalateAfterRecoveries,
		usedTools:                  newToolUseTracker(),
		firstPayload:               new(atomic.Pointer[PayloadInfo]),
		warm:                       &cacheWarmState{},
	}
}

// buildAgentTransport constructs the full RoundTripper chain (base transport
// plus whatever auth layers ac requires) from scratch. Called twice by
// NewFromConfig — once for the agent's own client, once for
// backgroundClient — so each gets its own connection pool and its own
// auth-wrapper state (token cache, sigv4 credentials) rather than sharing
// either. sv4 is returned as both the transport (bedrock) and the field
// Agent.sigv4 needs for WithOnSigV4Refresh; tct is nil for bedrock.
func buildAgentTransport(ac config.AgentConfig) (transport http.RoundTripper, tct *tokenCmdTransport, sv4 *sigv4Transport) {
	inner := buildBaseTransport(ac)
	transport = inner

	if strings.ToLower(strings.TrimSpace(ac.Provider)) == "bedrock" {
		service := ac.AWSService
		if service == "" {
			service = "bedrock"
		}
		// Credentials: explicit config takes precedence, then env vars.
		keyID := ac.AWSKeyID
		if keyID == "" {
			keyID = os.Getenv("AWS_ACCESS_KEY_ID")
		}
		secret := ac.AWSSecret
		if secret == "" {
			secret = os.Getenv("AWS_SECRET_ACCESS_KEY")
		}
		token := ac.AWSToken
		if token == "" {
			token = os.Getenv("AWS_SESSION_TOKEN")
		}
		region := ac.AWSRegion
		if region == "" {
			region = os.Getenv("AWS_REGION")
		}
		if region == "" {
			region = os.Getenv("AWS_DEFAULT_REGION")
		}
		if region == "" {
			region = regionFromBedrockURL(ac.URL)
		}
		sv4 = &sigv4Transport{
			inner:      inner,
			region:     region,
			service:    service,
			refreshCmd: ac.AWSRefreshCmd,
			creds:      sigv4Creds{keyID: keyID, secret: secret, token: token},
		}
		return sv4, nil, sv4
	}
	// provider == "", "local", or a Bearer-token provider (OpenRouter,
	// Together.ai, Groq, GitHub Models, …).
	//
	// Azure OpenAI workaround: Azure uses "api-key" header + a non-standard URL path instead
	// of Bearer auth. Use provider="" or "local", set url to the full deployment endpoint,
	// and add {"api-key": "<key>"} to headers. A dedicated azure provider with URL
	// templating is tracked in GitHub Issues.

	// Layer token refresh or static Bearer, then extra headers.
	if ac.TokenCmd != "" {
		// token_cmd takes precedence: use a refreshing transport so short-lived
		// tokens (e.g. "gh auth token") are re-fetched on 401/403.
		tct = &tokenCmdTransport{inner: transport, cmd: ac.TokenCmd}
		transport = tct
	} else if key := ac.ResolvedAPIKey(); key != "" {
		transport = &headerTransport{
			inner:   transport,
			headers: map[string]string{"Authorization": "Bearer " + key},
		}
	}
	// Extra headers (e.g. Copilot editor headers, Azure api-key) on top.
	if len(ac.Headers) > 0 {
		headers := make(map[string]string)
		for k, v := range ac.Headers {
			headers[k] = v
		}
		transport = &headerTransport{inner: transport, headers: headers}
	}
	return transport, tct, nil
}

// buildBaseTransport returns an http.RoundTripper with TLS configured per ac.
// Falls back to a fresh clone of http.DefaultTransport's settings when no TLS
// overrides are set — never the http.DefaultTransport singleton itself, since
// that would give every such Agent (and both transports built for one Agent
// by buildAgentTransport) the same shared connection pool.
func buildBaseTransport(ac config.AgentConfig) http.RoundTripper {
	if !ac.TLSSkipVerify && ac.TLSCACert == "" {
		return http.DefaultTransport.(*http.Transport).Clone()
	}
	tlsCfg := &tls.Config{InsecureSkipVerify: ac.TLSSkipVerify} //nolint:gosec
	if ac.TLSCACert != "" {
		pem, err := os.ReadFile(ac.TLSCACert)
		if err == nil {
			pool := x509.NewCertPool()
			pool.AppendCertsFromPEM(pem)
			tlsCfg.RootCAs = pool
		}
	}
	return &http.Transport{TLSClientConfig: tlsCfg}
}

// WithPermissions wires the permission store and ask callback into the agent.
// permStore may be nil (no persistence). ask is called when a tool requires
// a permission prompt; it returns true if the user allows. When ask is nil,
// all prompts are denied (appropriate for non-interactive single-prompt mode).
func (a *Agent) WithPermissions(ps *PermStore, ask func(tool, summary string) bool) *Agent {
	a.permStore = ps
	a.permAsk = ask
	return a
}

// WithUserAsk returns a copy whose ask_user tool asks fn — the three-source
// question race (ADR-0052's ask layer with a question instead of a
// permission): direct input and remote oversight, no timed answer — a
// foreground question waits for a human. fn blocks until someone answers or
// ctx ends; ok=false is "nobody answered". nil leaves ask_user unavailable
// (non-interactive embedders), where the tool fails with a clear error like
// open_file does.
func (a *Agent) WithUserAsk(fn func(ctx context.Context, question string, options []string) (string, bool)) *Agent {
	copy := *a
	copy.userAsk = fn
	return &copy
}

// WithBackgroundUserAsk returns a copy whose unattended contexts (background
// jobs, workflow steps) can ask through fn — the full background question
// flow: every surface plus the timed "no answer" at the deadline (ADR-0052).
// fn must be safe for concurrent use and must return rather than block
// forever. jobID attributes the question to the job ("" for a workflow step).
// nil = unattended contexts cannot ask and say so.
func (a *Agent) WithBackgroundUserAsk(fn func(ctx context.Context, jobID, question string, options []string) (string, bool)) *Agent {
	copy := *a
	copy.bgUserAsk = fn
	return &copy
}

// WithSkipPermissions returns a copy of the agent with the skip-permissions flag set.
// When true, all tool permission checks are bypassed without prompting.
func (a *Agent) WithSkipPermissions(skip bool) *Agent {
	copy := *a
	copy.skipPerms = skip
	return &copy
}

// WithBackgroundPermissionAsk returns a copy whose background jobs can ask for
// tool permission through fn (which receives the job's ID). Without it a job
// is denied anything not already granted: the foreground ask blocks on a
// prompt the user has no reason to expect. An embedder that can attribute
// the question to the job and bound the wait (ACP) supplies fn; it must be
// safe for concurrent use and must return rather than block forever.
func (a *Agent) WithBackgroundPermissionAsk(fn func(jobID, tool, summary string) bool) *Agent {
	copy := *a
	copy.bgPermAsk = fn
	return &copy
}

// SafetyOutcome is how an unattended safety confirmation (the doom-loop
// gate) resolved; the gate picks its termination wording from it so the
// transcript never claims an answer that didn't happen (ADR-0052).
type SafetyOutcome int

const (
	// SafetyUnreachable: no ask surface existed at all (no local UI, no
	// remote oversight) — fail closed without waiting.
	SafetyUnreachable SafetyOutcome = iota
	// SafetyApproved: a human — or a default-allow timed answer — let it
	// continue.
	SafetyApproved
	// SafetyDeclined: a real answer (local or remote) denied it.
	SafetyDeclined
	// SafetyTimedOut: no answer arrived before the deadline and the
	// configured timed default denied it.
	SafetyTimedOut
)

// WithSafetyAsk returns a copy whose doom-loop gate can confirm an unattended
// safety event (background job, workflow step) through fn — the full ask
// flow: every surface including the main TUI prompt queue, plus the timed
// answer that bounds the wait (ADR-0052). fn must be safe for concurrent use
// and must return rather than block forever. SafetyUnreachable (no surface
// at all) fails the gate closed exactly as before; unattended contexts never
// escalate on a decline (see canEscalate) — a decline simply terminates the
// turn.
func (a *Agent) WithSafetyAsk(fn func(jobID, tool, summary string) SafetyOutcome) *Agent {
	copy := *a
	copy.safetyAsk = fn
	return &copy
}

// WithSkipPermissionsFunc returns a copy whose permission checks also consult
// fn on every tool call, so the setting can change while the agent is live
// (ACP's /skip-permissions). fn is called from turn and background-job
// goroutines and must be safe for concurrent use.
func (a *Agent) WithSkipPermissionsFunc(fn func() bool) *Agent {
	copy := *a
	copy.skipPermsFn = fn
	return &copy
}

// WithPermissionModeFunc returns a copy whose permission checks also consult
// fn — the host's session allow-all/deny-all mode (issue #302). fn is asked
// before the persistent grant store and before any prompt: (true, true)
// grants with no grant written, (true, false) denies with the usual
// "was denied by user" error, (false, _) falls through to the normal chain.
// fn is called from turn and background-job goroutines and must be safe for
// concurrent use. The doom-loop safety gate never consults it.
func (a *Agent) WithPermissionModeFunc(fn func() (decided bool, allow bool)) *Agent {
	copy := *a
	copy.permModeFn = fn
	return &copy
}

// WithOnOpenFile registers a callback that opens a file in the editor (TUI-side).
// When nil, open_file calls are rejected with a clear error.
func (a *Agent) WithOnOpenFile(fn func(path string) error) *Agent {
	a.onOpenFile = fn
	return a
}

// WithOnRetract registers a callback invoked when a turn's streamed response
// is replaced by a clean one (see the onRetract field). Optional.
func (a *Agent) WithOnRetract(fn func(from, to string)) *Agent {
	a.onRetract = fn
	return a
}

// WithOnTokens registers a callback invoked after each inference call with the
// model name, agent role, real prompt/completion/cache token counts, and the
// request's streaming timing (see StreamTiming).
func (a *Agent) WithOnTokens(fn func(model, role string, prompt, completion, cacheRead, cacheCreation int64, timing StreamTiming)) *Agent {
	a.onTokens = fn
	return a
}

// WithOnRequestSize registers a callback invoked with the marshaled request
// payload size (bytes) right before each inference call is sent.
func (a *Agent) WithOnRequestSize(fn func(bytes int64)) *Agent {
	a.onRequestSize = fn
	return a
}

// WithOnToolUse returns a shallow copy of the agent that calls fn just before
// each tool is dispatched. id is the tool call's id (toolCall.ID); name is
// the tool name; summary is the short human-readable argument summary
// produced by toolArgSummary; rawInput is the parsed argument map.
func (a *Agent) WithOnToolUse(fn func(id, name, summary string, rawInput map[string]any)) *Agent {
	copy := *a
	copy.onToolUse = fn
	return &copy
}

// WithOnToolResult returns a shallow copy of the agent that calls fn just
// after each tool finishes dispatching, with the same id passed to
// WithOnToolUse's callback, its result content, and whether it's an error.
func (a *Agent) WithOnToolResult(fn func(id, name, result string, isError bool)) *Agent {
	copy := *a
	copy.onToolResult = fn
	return &copy
}

// WithSteerDrain returns a shallow copy of the agent whose tool loop drains
// fn at every model-request boundary (issue #441): whatever the host's busy
// input queue hands back is injected as plain user messages into the SAME
// turn. fn pops-and-returns everything it delivers — the host owns the
// receipt/echo side (the loop writes no transcript of its own). nil fn
// disables steering. Session turn agents only.
func (a *Agent) WithSteerDrain(fn func() []string) *Agent {
	copy := *a
	copy.steerDrain = fn
	return &copy
}

// WithOnToolCallView returns a shallow copy of the agent that offers each
// tool call to fn before dispatch, letting the host take over its transcript
// rendering (see the field's doc). The bool return decides whether the
// streamed hint/diff for that call is suppressed.
func (a *Agent) WithOnToolCallView(fn func(out io.Writer, id, name, summary, argsJSON, diff, hintText string) bool) *Agent {
	copy := *a
	copy.onToolCallView = fn
	return &copy
}

// WithOnToolCallDone returns a shallow copy of the agent that delivers each
// tool outcome to fn alongside onToolResult (see the field's doc).
func (a *Agent) WithOnToolCallDone(fn func(out io.Writer, id, result string, isError bool) bool) *Agent {
	copy := *a
	copy.onToolCallDone = fn
	return &copy
}

// WithOnResponseSegment returns a shallow copy of the agent that calls fn
// with each contiguous chunk of assistant text as it completes.
func (a *Agent) WithOnResponseSegment(fn func(string)) *Agent {
	copy := *a
	copy.onResponseSegment = fn
	return &copy
}

// WithOnThinking sets the callback fired on reasoning_content tokens from
// reasoning models (Qwen thinking, DeepSeek-R1, etc.).
func (a *Agent) WithOnThinking(fn func(string)) *Agent {
	copy := *a
	copy.onThinking = fn
	return &copy
}

// WithOnReasoningPromoted sets the callback fired when a turn's reasoning
// text is promoted to become the final answer (see onReasoningPromoted).
func (a *Agent) WithOnReasoningPromoted(fn func()) *Agent {
	copy := *a
	copy.onReasoningPromoted = fn
	return &copy
}

// WithTryBestMonitor sets the tool-level loop detector. When set, the monitor
// is called after each tool completes and after each tool-calling round.
func (a *Agent) WithTryBestMonitor(m TryBestRecorder) *Agent {
	copy := *a
	copy.tryBest = m
	return &copy
}

// WithLogContext enables full request payload logging at DEBUG level.
func (a *Agent) WithLogContext(v bool) *Agent {
	a.logContext = v
	return a
}

// WithOtelDir sets the otel directory so the agent can offer get_metrics.
// WithReplayIterator returns a shallow copy whose tool calls are answered
// from a recorded session (--replay) instead of executing against the
// workspace. Nil returns the agent unchanged.
func (a *Agent) WithReplayIterator(it ReplayIterator) *Agent {
	if it == nil {
		return a
	}
	cp := *a
	cp.replayIt = it
	return &cp
}

func (a *Agent) WithOtelDir(dir string) *Agent {
	a.otelDir = dir
	return a
}

// WithDebugLog returns a shallow copy of the agent that writes every raw SSE
// line from the HTTP stream to w, including skipped and unparseable lines.
func (a *Agent) WithDebugLog(w io.Writer) *Agent {
	copy := *a
	copy.debugLog = w
	return &copy
}

// systemPromptRulesCore is the behavioral restraint half of the shared rules
// block: tool-call discipline, the completion-claim verification rule and the
// act-first principle. Every non-minimal tier receives it verbatim — "lean"
// is built from this segment (see system_prompt_lean.go), so a rule changed
// here changes every tier at once.
const systemPromptRulesCore = `Rules:
- When you need to run a command, read, write, or edit a file, list a directory, or fetch a URL, call the appropriate tool. Never guess or hallucinate the result.
- To create or overwrite a file use write_file. To make a targeted change to an existing file use edit_file. Never refuse file operations or tell the user to do them manually.
- To find files by name or pattern (e.g. "*_test.go", "*.md", "Makefile") use find_files — never use grep for this. Use grep only to search inside file contents.
- list_dir shows only the top level of a directory; never conclude that files or subdirectories are absent based solely on a list_dir result. To check whether files of a given type exist anywhere in the project, use find_files with the working directory as root.
- After issuing a tool call, stop. Do not describe what the result might be. Wait for the actual output. Do not narrate or summarize between individual tool calls in a multi-step sequence — keep issuing tool calls silently until the task is done.
- Do not announce that you have "the full picture" or are "ready to start" and then keep investigating: either make the edit now, or make the next read. When a change is decided, put its content directly in the edit_file/write_file call — never draft the full code or file text in your reasoning first and write it a second time in the tool call. Never write a tool call as literal markup text or inside your reasoning; only a proper tool call runs.
- Once you have no more tool calls left to make for the current task, you MUST end the turn with a short text response for the user. Never let a turn end with only tool calls and no reply — always close out with at least a brief summary of what you did or found.
- Before reporting a task complete, verify the claim with a fresh tool call in this turn — grep for what should no longer exist, re-read what you changed, run the check you are citing. Never report "fixed", "done", or "no remaining occurrences" from memory. Match the check to the claim's scope: "no remaining occurrences" needs a case-insensitive search (grep -i or equivalent) over the whole file or worktree; if your check was narrower (case-sensitive, one file, one line), report the narrower fact — never a broader absolute.
- Never claim to have performed an action in this turn (merged, launched, written, committed, pushed, recorded, removed, deployed, configured — any state-changing verb, examples not exhaustive) unless this turn contains the tool call whose output proves it. In a turn with no tool calls you must not claim to have done anything at all: answer from context, cite which earlier tool output already establishes the fact, ask a question, or plan.`

// systemPromptToolboxMeta are the milk-toolbox protocol mandates (goal
// tracking, history-label hygiene, observability lookup) — "standard"/"full"
// only; "lean" drops them (the harness enforces their behavior and the A/B
// measured the mandate prose as wander-inducing bulk).
const systemPromptToolboxMeta = `
- Call get_metrics when the user asks about memory usage, percept counts, observability status, or metric values.
**MANDATORY — current_need**: When the user states a new goal, task, or shifts focus to a new objective → call current_need NOW with a one-sentence summary. Do not wait, do not ask for confirmation. Update it again whenever the goal changes mid-session. Only summarize a goal the user actually stated in words — never invent or infer one from an image/attachment alone. If the user's turn has no accompanying text stating a goal (e.g. an image-only paste), leave current_need unchanged.
- Do NOT reproduce history labels (e.g. "[name as role]", "[user]") in your responses. These labels exist in the conversation history as metadata to help you understand who said what.`

// systemPromptActFirst is the act-first rule: never bounce work back to the
// user that the tree can answer. Kept at "lean" — restraint, not protocol.
const systemPromptActFirst = `
- The working directory is provided below. NEVER ask the user to provide a project, files, or code when the working directory is available. When the user says "this project", "here", "the code", "take a look", or anything that implies a codebase without reducing one, call list_dir on the working directory immediately, then read relevant files. Always act first, ask only if the working directory alone is genuinely insufficient.`

// systemPromptToolboxProtocols are the milk-toolbox protocols: GitHub
// plumbing, the git provenance protocol, table-rendering rules and config
// write safety — "standard"/"full" only; "lean" keeps a distilled commit-
// honesty line alone (see system_prompt_lean.go).
const systemPromptToolboxProtocols = `
- For GitHub issues, pull requests, and repo data, use bash with the gh CLI (e.g. "gh issue list", "gh issue view 42", "gh pr list"). Never ask the user to look these up manually.
**MANDATORY — git operations**: Before executing any git commit, push, or merge, follow this exact protocol:
1. Call bash with "git status" and "git diff --stat HEAD" to see what is staged or changed.
2. Call get_session_context with agent: "primary" to check whether the primary agent performed those changes in this session.
3. Call get_session_context with agent: "escalation" to check whether the escalation agent made those changes.
4. Only proceed with a commit if step 2 OR step 3 returned clear context that explains the changes and their purpose. Use that context to write an accurate commit message.
5. If neither step 2 nor step 3 returns relevant context, STOP. Do not commit. Tell the user: "I found no session context explaining these changes — please tell me what they are for before I commit." Never invent a commit message for changes you cannot account for.
- ` + escalation.TableGuidance + `
- To manage milk's own configuration (agents, MCP servers, memory, routing, etc.), call milk_config_help(topic) for docs instead of guessing config.json's schema. To write changes use bash with "milk config mcp add|remove|assign|unassign ..." or "milk config agent add|remove ..." — ` + escalation.ConfigWriteWarning

// systemPromptShared is the role-independent core: tool rules, memory rules,
// file/directory conventions, and git protocol. Both primary and escalation
// agents receive this verbatim at "standard"/"full"; "lean" receives the
// restraint segments only (see system_prompt_lean.go).
const systemPromptShared = systemPromptRulesCore + systemPromptToolboxMeta + systemPromptActFirst + systemPromptToolboxProtocols

// Role framings and role tails are shared by the standard builder and the
// "lean" tier's buildLeanBase: the role directives the A/B measured as
// restraint mechanisms (vague-reference discipline, escalation scope, the
// unknown-recent-work fabrication guard) stay byte-identical across tiers and
// cannot drift apart.
const (
	primaryFraming = `You are %s, acting as the primary agent in a multi-agent system.`

	primaryRoleTail = `
- If the user uses vague references ("it", "this", "that", "the file", "what we discussed") or if you see a placeholder like "[escalation]: (N turns omitted)", call get_session_context to retrieve the omitted context. Use the agent role and turn count from the placeholder (e.g. agent: "escalation", last_n: 14). Do not guess what the user is referring to — check first.
- Use escalate only for architectural design, complex multi-file refactoring, or tasks beyond your capabilities.
**MANDATORY — unknown recent work**: If the user references any past action, change, or artifact you have no direct memory of — including words like "that fix", "the changes", "what you did", "the PR", "that refactor", "the feature", or any named code entity you cannot recall — you MUST call get_session_context with agent: "escalation" BEFORE generating any response. Do not guess, summarise, or attempt to answer without checking first. After retrieving context: (1) if the work was done by the escalation agent, immediately respond "That was done by the escalation agent — do you want me to escalate so it can continue with full context?" and offer escalate. (2) if no relevant context is found, say so explicitly and ask the user to clarify. Never fabricate a summary of work you did not perform.`

	// primaryRoleTailSolo is primaryRoleTail for a primary whose escalate is
	// unavailable (ADR-0113): the same context-retrieval and no-fabrication
	// rules, without the escalate tool or the escalation agent's history.
	// It names only get_session_context, which is always registered; the
	// memory guidance carries the get_memory rule when memory is wired.
	primaryRoleTailSolo = `
- If the user uses vague references ("it", "this", "that", "the file", "what we discussed"), call get_session_context to retrieve the earlier conversation. Do not guess what the user is referring to — check first.
**MANDATORY — unknown recent work**: If the user references any past action, change, or artifact you have no direct memory of, call get_session_context BEFORE answering. If nothing relevant is found, say so explicitly and ask the user to clarify. Never fabricate a summary of work you did not perform.`

	escalationOwnedFraming = `You are %s, acting as the escalation agent in a multi-agent system. This conversation is yours from the start — every turn in it is your own work, with no other agent's hand-off to integrate. It is your own working context: continue as the owner of this work and don't recap unless asked.`

	escalationOwnedRoleTail = `
- If the user refers to something without enough context, call get_session_context to retrieve shared history instead of guessing.
- You are the escalation target — do not attempt to escalate further.
**MANDATORY — unknown recent work**: If the user references any past action, change, or artifact you have no direct memory of, you MUST call get_session_context BEFORE generating any response to confirm what happened. If no context is found, say so and ask the user to clarify. Never fabricate a summary of work you did not perform.`

	escalationHandoffFraming = `You are %s, acting as the escalation agent in a multi-agent system. The primary agent has handed off this task because it exceeds its capabilities. You have access to the full shared session history — the complete conversation, including the tool activity behind every result. It is your own working context: continue as the owner of this work and don't recap unless asked.`

	escalationHandoffRoleTail = `
- If the user refers to something without enough context, call get_session_context to retrieve shared history. Prefer agent: "primary" to see what the primary agent did, or agent: "escalation" for your own prior turns.
- You are the escalation target — do not attempt to escalate further.
**MANDATORY — unknown recent work**: If the user references any past action, change, or artifact you have no direct memory of, you MUST call get_session_context with agent: "primary" BEFORE generating any response to check whether the primary agent performed it. If no context is found, say so and ask the user to clarify. Never fabricate a summary of work you did not perform.`
)

// systemPromptWorkflow is used for workflow step executors (designer, generator,
// evaluator). No escalation framing, no session orientation — the workflow
// prompt provides all role-specific instructions.
const systemPromptWorkflow = `You are a coding and shell automation assistant.

` + systemPromptShared

// projectMapGuidance is appended to the system prompt whenever the
// project_map tool is registered (issue #324): the tool's whole point is
// cheap orientation, so steer agents to it before they pay for read_file
// exploration. Never mandate a tool the agent doesn't have (issue #172).
const projectMapGuidance = `- To orient in an unfamiliar codebase, call project_map first: one cheap call returns the file tree with symbols and signatures (never bodies). Prefer it over reading files just to learn what they define; follow up with targeted read_file/grep on what matters.`

// systemPromptSharedFull is additional verbose guidance appended when
// system_prompt_tier is "full".
const systemPromptSharedFull = `Additional guidance:
- When editing code, always read the target file first to confirm the current content before making changes.
- Prefer targeted edits (edit_file) over full rewrites (write_file) unless the change is pervasive.
- After a bash command, read any output files or re-read the edited file to verify the result before proceeding.
- When searching for a symbol or pattern, prefer grep with recursive=true over a sequence of individual read_file calls.
- Use find_files to locate files by name or extension before attempting to read them by guessed path.
- If a bash command returns a non-zero exit code, diagnose the error before retrying.`

// backgroundPeerGuidance is appended after backgroundAgentGuidance when the
// agent may also fork a configured peer (the "agent" argument).
const backgroundPeerGuidance = `spawn_background_agent normally forks you; set its optional "agent" argument to run the job on one of your agent_* peers instead — that peer's model, tools and MCP servers, not yours. Use it when the research is hard enough that a stronger or differently-equipped peer is worth it (see that peer's tool description for when). The peer starts with no context, so the task must be fully self-contained, and unlike calling agent_<name> directly, you do not wait for it.`

// backgroundAgentGuidance is appended to the system prompt whenever
// spawn_background_agent is available (a.backgroundManager != nil, checked
// at the call site rather than threaded through buildSystemPrompt — see
// Run). Modeled on Claude Code's own fork/Task tool discipline: prefer
// forking over reading everything into your own context, and don't guess
// at a result before the completion notification actually arrives.
const backgroundAgentGuidance = `spawn_background_agent's main value is keeping your own context small: delegate research to a forked copy of yourself instead of reading a large amount of code or exploring many files directly yourself. Keep each spawned task narrow and self-contained, and give it concrete pointers — specific file paths, what you've already ruled out, exactly what question it should answer — so it doesn't waste work rediscovering things you already know; it has no access to your conversation. You will be told when each one finishes — do not guess or fabricate its result before that, and do not poll; continue other work or respond to the user in the meantime. Spawning has a cost the description doesn't spell out, so check the scope first: fork only when the research is genuinely broad — you cannot name every file you would read up front — or when you will keep working on different things meanwhile; for a bounded lookup where you already know the sources, just read them yourself. And never spawn a job while doing the same investigation yourself — pick one lane; both paying to answer the same question is the waste this tool exists to avoid.`

// taskToolGuidance is appended to the system prompt whenever the task tools
// are available (a.taskStore != nil, checked at the call site the same way
// as backgroundAgentGuidance — see Run). Bare tool availability alone
// doesn't reliably get used without being told when it's expected — the
// same reasoning behind Claude Code's own TodoWrite guidance — so this
// spells out the "when" as well as an explicit "skip it" case, to avoid
// overcorrecting into creating a task for every trivial request.
const (
	maxReminderTasks      = 15
	maxReminderTitleChars = 100
)

// openTasksReminder renders the session's unfinished tasks as a trailing
// system-reminder on the user message, or "" when there are none. Without it
// an agent whose context was trimmed (or whose turn was cut short) has no way
// to know the tasks exist, re-plans the same work and creates duplicates.
func openTasksReminder(ts TaskStore) string {
	if ts == nil {
		return ""
	}
	all, err := ts.List(false)
	if err != nil {
		return ""
	}
	var b strings.Builder
	n := 0
	for _, t := range all {
		if t.Status == "done" {
			continue
		}
		n++
		if n > maxReminderTasks {
			continue
		}
		title := t.Title
		if len(title) > maxReminderTitleChars {
			title = title[:maxReminderTitleChars] + "…"
		}
		fmt.Fprintf(&b, "- %s [%s] %s\n", t.ID, t.Status, title)
	}
	if n == 0 {
		return ""
	}
	if n > maxReminderTasks {
		fmt.Fprintf(&b, "(+%d more — list_tasks shows all)\n", n-maxReminderTasks)
	}
	return "\n\n<system-reminder>Open tasks for this session (do not re-create them; update_task/complete_task as you finish each, and mark finished ones done):\n" + b.String() + "</system-reminder>"
}

const taskToolGuidance = `create_task/update_task/list_tasks/complete_task track multi-step work outside your own context — unlike your conversation history, tasks survive context trimming, fresh-start resets, and hand-offs between primary and escalation. Use them for a request that will span several turns or tool calls: break the work into tasks up front, mark each in_progress/done as you go, and call list_tasks if you need to recover what's left. Skip them for anything you can finish in one turn — creating a task for a trivial, single-step request just adds noise.`

// memoryToolGuidance is appended to the system prompt whenever the memory
// tools are registered (mem != nil at the call site, checked the same way as
// backgroundAgentGuidance/taskToolGuidance — see Run). It used to be baked
// into systemPromptShared unconditionally, which mandated forget_memory et al.
// even for tool-agents and background subagents that had no memory tools at
// all — the exact "mandate without tool" incident from issue #172. The tool
// contract described here must stay in sync with internal/memory.Schemas.
// currentNeedGuidanceLean is the small context profile's one-line form of
// the standard tier's current_need mandate (ADR-0113): the lean tier drops
// the family guidance, which left a small model's goal — the memory panel's
// "current need" and the turn context's goal line — never set. Kept to one
// sentence, and scoped to goal turns, so a turn that only hands over facts
// still goes to record_memory.
const currentNeedGuidanceLean = `- When the user states a new goal or shifts to a new objective, call current_need with a one-sentence summary of it. A turn that only gives information is not a new goal.`

const memoryToolGuidance = `**MANDATORY — memory tool actions**: The following require immediate tool calls with NO preamble or confirmation:
  - User asks about past context or preferences → call get_memory NOW before responding.
  - User states a durable preference, decision, or fact → call record_memory NOW. Omit "consumer" to share the fact with both agents (default); set consumer: "primary" or "escalation" only when it's relevant to just that agent.
  - User says "forget", "remove", "delete" about a percept (by ID, #ID, or description) → call forget_memory NOW. It accepts id (an ID, "#"-prefixed ID, or a one-match description), ids (several such targets in one call), or pattern (deletes every matching percept) — the same matching as the /forget command. Never say "done" or confirm the action without actually calling the tool.
Percepts hold only durable knowledge — user preferences and decisions, project constraints, environment facts — things a future session must know and cannot re-derive. Never record transient information: task progress, run results, issue/PR status, "done/fixed/merged" milestones, or anything mid-flight. Task state belongs to update_task/complete_task; outcomes live in the transcript, GitHub, or the code. When in doubt, don't record.`

// buildSystemPrompt constructs the role-aware system prompt.
// selfName is this agent's configured name (e.g. "gemma-local", "claude").
// escalationName is non-empty when this agent is acting as the escalation target.
// tier controls prompt verbosity: "minimal" omits tool-use instructions and
// reasoning guidance; "standard" is the default; "full" adds extra guidance.
// Empty tier is treated as "standard".
// disableProjectInstructions turns off appending the target repo's
// AGENTS.md/CLAUDE.md content (see internal/instructions).
func buildSystemPrompt(cwd, selfName, escalationName string, workflowRole bool, tier string, disableProjectInstructions bool) string {
	return buildSystemPromptOpts(cwd, selfName, escalationName, workflowRole, tier, disableProjectInstructions, 0, false, false)
}

// ownsConversationFromStart reports whether this agent is the escalation
// target in a session that contains no primary-agent work at all — a
// conversation pinned to the escalation agent from the first turn. There is
// no hand-off to narrate in such a session: the whole history is this agent's
// own work, and the hand-off framing must not claim otherwise (see the
// escalation case in buildSystemPromptOpts).
func (a *Agent) ownsConversationFromStart(sess *session.Session) bool {
	if a.escalationName == "" || sess == nil {
		return false
	}
	return !session.PrimaryEverActive(sess) && sess.EscalationBrief == ""
}

// buildSystemPromptOpts is buildSystemPrompt with two extra knobs:
// projInstructionsTrim > 0 head+tail-trims the project-instructions
// (AGENTS.md/CLAUDE.md) block instead of appending it whole — the
// instruction-layer reduction of issue #236's ladder (contextreduce.TrimBlock);
// 0 keeps the block unchanged. ownedFromStart selects the escalation role's
// owned-conversation framing: when the session holds no primary-agent work
// there is no hand-off to narrate, and asserting one primes the model to
// re-present its own earlier turns as received material.
func buildSystemPromptOpts(cwd, selfName, escalationName string, workflowRole bool, tier string, disableProjectInstructions bool, projInstructionsTrim int, ownedFromStart, soloPrimary bool) string {
	roleTail := primaryRoleTail
	if soloPrimary {
		roleTail = primaryRoleTailSolo
	}
	// Normalise tier.
	switch tier {
	case "minimal", "lean", "full":
		// keep
	default:
		tier = "standard"
	}

	// The shared rules block is included for "standard" and "full" but omitted
	// for "minimal" (role framing only).
	sharedBlock := ""
	if tier != "minimal" {
		sharedBlock = "\n\n" + systemPromptShared
	}

	var base string
	if tier == "lean" {
		base = buildLeanBase(selfName, escalationName, workflowRole, ownedFromStart, roleTail)
	} else {
		switch {
		case workflowRole:
			if tier == "minimal" {
				base = "You are a coding and shell automation assistant."
			} else {
				base = systemPromptWorkflow
			}
		case escalationName != "":
			// Escalation role: selfName == escalationName here.
			//
			// Two framings, keyed to what actually happened in the session rather
			// than to the role alone. The hand-off narrative is only true when the
			// primary agent produced work (or handed off with a brief): narrating it
			// in a session that started pinned to the escalation agent frames the
			// agent's own earlier turns as received material — the recap
			// amplification ("What was implemented…") the context-parity work chased.
			if ownedFromStart {
				if tier == "minimal" {
					base = fmt.Sprintf(
						escalationOwnedFraming,
						selfName,
					)
				} else {
					base = fmt.Sprintf(
						escalationOwnedFraming+
							sharedBlock+escalationOwnedRoleTail,
						selfName,
					)
				}
			} else if tier == "minimal" {
				base = fmt.Sprintf(
					escalationHandoffFraming,
					selfName,
				)
			} else {
				base = fmt.Sprintf(
					escalationHandoffFraming+
						sharedBlock+escalationHandoffRoleTail,
					selfName,
				)
			}
		default:
			if tier == "minimal" {
				base = fmt.Sprintf(
					primaryFraming,
					selfName,
				)
			} else {
				base = fmt.Sprintf(
					primaryFraming+
						sharedBlock+roleTail,
					selfName,
				)
			}
		}

	}

	// Append extra verbose guidance for "full" tier.
	if tier == "full" {
		base += "\n\n" + systemPromptSharedFull
	}

	// Current date, injected into the prompt core for every tier (including
	// "minimal") and every role, so the context-reduction ladder (ADR-0058)
	// can step tiers down without dropping it. Rendered per turn from
	// time.Now() — date-granularity by design, see escalation.DateLine for the
	// prompt-cache rationale (docs/adr/0060-inject-current-date.md).
	base += "\n\n" + escalation.DateLine(time.Now())

	if cwd == "" {
		return base
	}
	base += "\n\nWorking directory: " + cwd
	if !disableProjectInstructions {
		if block := instructions.Block(cwd, true); block != "" {
			if projInstructionsTrim > 0 {
				block = contextreduce.TrimBlock(block, projInstructionsTrim)
			}
			base += "\n\n" + block
		}
	}
	return base
}

// normalizePrompt lowercases and collapses whitespace for repetition comparison.
func normalizePrompt(s string) string {
	return strings.ToLower(strings.TrimSpace(strings.Join(strings.Fields(s), " ")))
}

// repetitionScore scores how much the user is repeating userPrompt in recent
// history and returns whether escalation should trigger.
//
// Algorithm: collect the last 10 user messages from history. For each one that
// matches the current prompt, add 1/distance to the score, where distance is
// the 1-based position counting back from the current turn through user turns
// only (the immediately preceding user turn has distance 1, the one before
// that distance 2, etc.). If the accumulated score ≥ 0.9, escalation fires.
//
// Examples (→ = match, · = no match, rightmost = most recent user turn):
//
//	· → · ·   score = 1/2 = 0.5  → no escalation
//	· · → ·   score = 1/3       → no escalation
//	· → → ·   score = 1/2 + 1/3 = 0.83  → no escalation
//	→ · → ·   score = 1/2 + 1/4 = 0.75  → no escalation
//	· → · →   score = 1/1 + 1/3 = 1.33  → escalate
//	→ →       score = 1/1 + 1/2 = 1.5   → escalate
//	· ·  →    score = 1/1 = 1.0  → escalate (immediate repeat)
//
// This check lives here rather than in the router because it requires []Message
// history — the local agent's internal wire format. The router only sees the
// raw prompt string and session metadata; it has no per-model turn history to
// compare against.
const minRepeatCheckLen = 20  // minimum characters
const minRepeatCheckWords = 3 // minimum words (OR condition with minRepeatCheckLen)

const repetitionWindow = 10     // number of recent user turns to consider
const repetitionThreshold = 0.9 // escalate when score exceeds this

// shouldInjectMemoryInstruction returns true when the memory/need instruction
// block should be appended to the local agent's messages for this turn.
// Always injects when no turn has been recorded yet. On subsequent turns,
// injects when the turn-count or byte-volume threshold is crossed.
func (a *Agent) shouldInjectMemoryInstruction(sess *session.Session) bool {
	if sess == nil {
		return true
	}
	injectedAt := sess.LocalMemoryInstructionInjectedAt
	if injectedAt == 0 {
		return true // first time
	}
	turnThreshold := a.memCfg.ReinjectionTurns
	byteThreshold := a.memCfg.ReinjectionBytes
	if turnThreshold == 0 && byteThreshold == 0 {
		return false
	}
	turnsSince := sess.LocalTurnCount() - (injectedAt - 1)
	if turnThreshold > 0 && turnsSince >= turnThreshold {
		return true
	}
	bytesSince := sess.LocalOutputBytesSince(injectedAt - 1)
	if byteThreshold > 0 && bytesSince >= byteThreshold {
		return true
	}
	return false
}

// BackgroundFollowupPrompt is the synthetic input cmd/milk submits to
// trigger a real follow-up turn once a spawn_background_agent wave or job
// has finished (ADR-0043) — see maybeAutoFollowupBackgroundJobs. Exported so
// the dispatch site and syntheticPrompts below always reference the exact
// same string; a mismatch would silently defeat the whitelist.
const BackgroundFollowupPrompt = "(Background research agents have finished — review their results above and continue.)"

// syntheticPrompts are milk-generated prompts that must never trip
// isRepeatedPrompt below. That check exists to catch a human repeating
// themselves out of frustration and escalate on their behalf — but a fixed,
// milk-generated string recurring across multiple completed background-agent
// waves looks identical to that pattern from the outside, and would trigger
// a bogus self-escalation that has nothing to do with the user actually
// repeating anything.
var syntheticPrompts = map[string]bool{
	BackgroundFollowupPrompt: true,
}

func isRepeatedPrompt(history []Message, userPrompt string, skipFirstUserTurns int) bool {
	if syntheticPrompts[userPrompt] {
		return false
	}
	norm := normalizePrompt(userPrompt)
	if len(norm) < minRepeatCheckLen && len(strings.Fields(norm)) < minRepeatCheckWords {
		return false
	}

	// Collect the last repetitionWindow user messages, most-recent last.
	// skipFirstUserTurns allows the caller to exclude history prior to a
	// /primary switch so those turns don't count toward the repetition window.
	// Strip the "[user to <agent>]" prefix that sessionToUnifiedMessages adds
	// so that raw prompts can be matched against history entries.
	var userMsgs []string
	skipped := 0
	for _, m := range history {
		if m.Role == "user" {
			if skipped < skipFirstUserTurns {
				skipped++
				continue
			}
			raw := m.Content
			if i := strings.Index(raw, "] "); i > 0 && strings.HasPrefix(raw, "[user to ") {
				raw = raw[i+2:]
			}
			userMsgs = append(userMsgs, normalizePrompt(raw))
		}
	}
	if len(userMsgs) > repetitionWindow {
		userMsgs = userMsgs[len(userMsgs)-repetitionWindow:]
	}

	// Walk backwards (distance 1 = most recent user turn).
	var score float64
	for i := len(userMsgs) - 1; i >= 0; i-- {
		distance := len(userMsgs) - i // 1-based: 1 = most recent
		if userMsgs[i] == norm {
			score += 1.0 / float64(distance)
			if score >= repetitionThreshold {
				return true
			}
		}
	}
	return false
}

// newSystemPromptBuilder assembles the turn's system prompt components
// (sysPromptBuilder) at LevelNone. It is the one place Run builds the system
// message, factored out so the idle cache-warm reshape (ReshapeCacheWarm) can
// re-render exactly what the NEXT turn will send: the prompt depends on state a
// settled turn may have changed (the project-map context block reads the
// working tree, ownedFromStart reads the session), so reusing the turn-start
// message would prime a prefix the next request no longer carries. tools is the
// turn's final schema list — guidance blocks are gated on which tools exist.
func (a *Agent) newSystemPromptBuilder(ctx context.Context, sess *session.Session, tools []map[string]any) *sysPromptBuilder {
	// Assemble the system prompt from its components (sysPromptBuilder) so
	// the layered context-reduction ladder (issue #236, reduction.go) can
	// rebuild it at lower fidelity mid-turn without string surgery. At
	// LevelNone render reproduces exactly the previous concatenation.
	spb := &sysPromptBuilder{
		cwd:                        sess.CWD,
		selfName:                   a.selfName,
		escalationName:             a.escalationName,
		workflowRole:               a.workflowRole,
		tier:                       a.systemPromptTier,
		disableProjectInstructions: a.disableProjectInstructions,
		custom:                     a.customPrompt,
		ownedFromStart:             a.ownsConversationFromStart(sess),
		soloPrimary:                a.soloPrimary(),
		// The tool_search policy line (issue #480) is read from the shared
		// session store — set by the wire assembly (setWireInfo) — so the
		// cache-warm reshape (ReshapeCacheWarm, which re-renders through
		// here without a wire pass) reproduces it byte-exactly. Classic
		// layout only (sysPromptLine): the stable layout carries the line
		// in the <milk-context> block instead. Empty when tool_search is
		// off or nothing is deferred.
		toolSearchLine: a.sysPromptLine(),
	}
	if a.backgroundManager != nil {
		if includeFamilyGuidance(a.systemPromptTier) {
			spb.guidance = append(spb.guidance, backgroundAgentGuidance)
		}
		if len(a.backgroundPeerNames()) > 0 {
			if includeFamilyGuidance(a.systemPromptTier) {
				spb.guidance = append(spb.guidance, backgroundPeerGuidance)
			}
		}
	}
	if a.taskStore != nil {
		if includeFamilyGuidance(a.systemPromptTier) {
			spb.guidance = append(spb.guidance, taskToolGuidance)
		}
	}
	// The memory-tool mandate is included only when the memory tools actually
	// survived schema construction + limits filtering — never mandate a tool
	// the agent doesn't have (issue #172).
	if hasToolNamed(tools, "get_memory") {
		if includeFamilyGuidance(a.systemPromptTier) || a.keepMemoryGuidance {
			spb.guidance = append(spb.guidance, memoryToolGuidance)
		}
	}
	if a.smallContextLeanRules() && hasToolNamed(tools, "current_need") {
		spb.guidance = append(spb.guidance, currentNeedGuidanceLean)
	}
	if hasToolNamed(tools, "board_claim") {
		if includeFamilyGuidance(a.systemPromptTier) {
			spb.guidance = append(spb.guidance, boardToolGuidance)
		}
	}
	if hasToolNamed(tools, "project_map") {
		spb.guidance = append(spb.guidance, projectMapGuidance)
	}
	// Pushed project-structure context (ADR-0081, project_map_context):
	// "minimal" (default) appends the framing + top-level tree, "full" a
	// budgeted symbol map rebuilt per turn (à la Aider's repo map), "off"
	// nothing. Rides the guidance list so the reduction ladder's first
	// level sheds it with the other optional static layers under pressure.
	// Under the stable layout the block rides the user message instead (Run), so
	// the system prompt — the head of the cached prefix — stays constant while
	// the working tree changes.
	if a.promptLayoutClassic {
		if blk := projectMapContextBlock(ctx, sess.CWD, sess.CWD, a.projectMapContext, hasToolNamed(tools, "project_map")); blk != "" {
			spb.guidance = append(spb.guidance, blk)
		}
	}
	return spb
}

// Run executes a prompt with the given conversation history, streaming tokens
// to out. Returns an EscalationSignal error if the model requests escalation.
// history is the prior turns only — it must NOT contain the current userPrompt
// turn (dispatch adds it to sess.History only after Run returns).
func (a *Agent) Run(ctx context.Context, history []Message, userPrompt string, out io.Writer, sess *session.Session, mem *memory.Store) ([]Message, error) {
	defer func() { a.reasoningNgram = nil }()
	if history == nil {
		history = []Message{}
	}

	// Escalate immediately if the user is repeating the same question.
	// Skipped when this agent is acting as the escalation target: by definition
	// it must handle prompts the primary agent already tried.
	var skipFirst int
	if sess != nil {
		skipFirst = sess.RepetitionBaselineLocalTurns
	}
	if !a.skipRepeatCheck && !a.toolUnavailable("escalate") && isRepeatedPrompt(history, userPrompt, skipFirst) {
		obs.Inc(ctx, inferenceScope, "milk.router.escalation_signals",
			attribute.String("reason", "repeated_prompt"),
		)
		return history, &EscalationSignal{Reason: "user repeated the same question without expressing satisfaction"}
	}

	effLimits := a.limits
	if len(a.unavailableTools) > 0 {
		merged := &config.AgentLimits{ExcludedTools: append([]string(nil), a.unavailableTools...)}
		if a.limits != nil {
			merged.IncludedTools = a.limits.IncludedTools
			merged.ExcludedTools = append(append([]string(nil), a.limits.ExcludedTools...), a.unavailableTools...)
		}
		effLimits = merged
	}
	if a.isToolAgent {
		// Excludes start_workflow alongside escalate for the same reason: a
		// stateless agent-as-tool call has no session/turn for
		// WorkflowStartSignal's caller (cmd/milk's dispatch layer) to attach
		// a launched workflow to.
		base := effLimits
		effLimits = &config.AgentLimits{ExcludedTools: []string{"escalate", "start_workflow"}}
		if base != nil {
			effLimits.IncludedTools = base.IncludedTools
			effLimits.ExcludedTools = append(append([]string{}, base.ExcludedTools...), "escalate", "start_workflow")
		}
	}
	ctx = withProjectMapBudget(ctx, projectMapBudget{a.projectMapBudgetFiles, a.projectMapBudgetChars})
	tools := schemas(mem, a.otelDir, sess, a.toolAgentEntries, a.taskStore, effLimits)
	applyProjectMapSchemaBudget(tools, projectMapBudget{a.projectMapBudgetFiles, a.projectMapBudgetChars})
	// Board tools are per-call (registered only when this turn's ctx carries
	// a shared workflow board — Definition.Board, issue #197), assembled
	// after filterTools like the other dynamic backing-store tools and
	// pre-marked observed so ADR-0058 pruning keeps them for the run.
	// Background jobs (RunBackgroundTask) deliberately don't call this path.
	var boardRun bool
	tools, boardRun = appendBoardToolsForCtx(tools, ctx)
	if boardRun {
		for _, n := range boardToolNames {
			a.noteToolUsed(n)
		}
	}
	if a.mcpToolSet != nil {
		tools = append(tools, a.mcpToolSet.Schemas(ctx)...)
	}
	if a.backgroundManager != nil {
		tools = append(tools, spawnBackgroundAgentSchema(a.backgroundPeerNames()), cancelBackgroundAgentSchema(),
			statusBackgroundAgentSchema(), waitBackgroundAgentSchema(), sendBackgroundAgentSchema())
	}
	// Tool-description diet (issue #462): config-gated, applied once here so
	// every schema source (built-ins, board, MCP, background) is covered and
	// never re-ordered or dropped. ""/"full" returns the input untouched.
	preDietTools := tools
	tools = applyToolDescDiet(tools, a.toolDescTier)
	// Deferred tools (issue #480): when tool_search is "auto", the non-pinned
	// tail is replaced by stubs and the tool_search tool inserted. The
	// pre-diet list carries the full schemas the search index and the
	// dispatch-time validation read. The runtime rides the context
	// (withToolSearch) so only this Run's dispatch is intercepted —
	// background jobs and tool-agent runners never carry it. Off (or
	// nothing deferred) leaves the wire byte-identical.
	var tsLine string
	if a.toolSearchAuto() {
		var tsRT *toolSearchRuntime
		tools, tsRT = a.applyToolSearch(tools, preDietTools, history, a.slimRuleText(sess))
		if tsRT != nil {
			ctx = withToolSearch(ctx, tsRT)
			if !a.smallContext { // the small profile carries it in the system prompt (sysPromptLine)
				tsLine = tsRT.store.promptLine()
			}
		}
	}

	spb := a.newSystemPromptBuilder(ctx, sess, tools)
	systemPrompt := spb.render(contextreduce.LevelNone, a.reductionPolicy)
	msgs := []Message{{Role: "system", Content: systemPrompt}}
	msgs = append(msgs, history...)
	// Local HTTP agents have milk's tool dispatch loop available — record_memory and
	// current_need are injected as tools. Tag-based instruction injection is only for
	// external-process agents (CLI, subprocess) that cannot receive injected tools.
	// Consumed once, up front, regardless of path below — pendingImages is a
	// local copy from here on, so it never leaks into a later, unrelated
	// turn. Per-call ctx parts (WithImageParts, issue #297) win over the
	// instance field, which is only the single-threaded fallback.
	pendingImages := a.takeImageParts(ctx)

	// Stable layout: per-turn dynamic context (project orientation, percepts,
	// goal, hand-off orientation) leads the NEW user message in one
	// <milk-context> block, behind everything the provider can have cached.
	var ctxBlock, ctxBlockReduced string
	if !a.promptLayoutClassic {
		turnCtx := turnContextFromContext(ctx)
		pm := projectMapContextBlock(ctx, sess.CWD, sess.CWD, a.projectMapContext, hasToolNamed(tools, "project_map"))
		block := turnContextBlock
		if a.smallContext {
			block = turnContextBlockTrailing // the user's text leads (ADR-0113)
		}
		ctxBlock = block(pm, turnCtx, tsLine)
		ctxBlockReduced = block(turnCtx, tsLine)
		spb.userBlockFull, spb.userBlockReduced = ctxBlock, ctxBlockReduced
	}

	modelPrompt := userPrompt
	if a.jobID == "" && !a.workflowRole && !a.isToolAgent {
		modelPrompt += openTasksReminder(a.taskStore)
	}
	if a.smallContext {
		modelPrompt += ctxBlock
	} else {
		modelPrompt = ctxBlock + modelPrompt
	}
	userMsg := Message{Role: "user", Content: modelPrompt}
	if len(pendingImages) > 0 {
		if a.supportsVision {
			// Build a multipart message: text part + image parts.
			userMsg.ContentParts = append([]ContentPart{{Type: "text", Text: modelPrompt}}, pendingImages...)
		} else if len(a.toolAgentEntries) > 0 {
			// Sending an image_url part to a non-vision endpoint is a hard API
			// error ("No endpoints found that support image input"), not a
			// graceful no-op. This agent has tool-agents available, though —
			// keep pendingImages around (passed to executeToolCalls below) so
			// an agent_<name> call this turn can forward them to a
			// vision-capable tool-agent instead of the model trying (and
			// failing) to see them itself.
			userMsg.Content = modelPrompt + fmt.Sprintf(
				"\n\n<system-reminder>%d image attachment(s) are pending. This agent (%s) is not configured for vision input and cannot see them directly — call one of your agent_* tool-agents (if any is vision-capable) and the image(s) will be forwarded to it automatically.</system-reminder>",
				len(pendingImages), a.model)
		} else {
			userMsg.Content = modelPrompt + fmt.Sprintf(
				"\n\n<system-reminder>%d image attachment(s) were dropped — this agent (%s) is not configured for vision input. Set \"vision\": true on its entry in %s if the model actually supports image input.</system-reminder>",
				len(pendingImages), a.model, config.ConfigPathLabel())
			pendingImages = nil // nothing can use them this turn — don't forward stale images to an unrelated later tool call
		}
	}
	msgs = append(msgs, userMsg)
	userMsgIdx := len(msgs) - 1 // index of the user message that started this turn
	// The request about to go out re-primes the prompt cache itself — any
	// idle replay scheduled by the previous turn is now redundant (issue #471).
	a.cancelCacheWarm()
	// First-request payload composition (issue #462's meter): recorded once,
	// before the tool loop starts re-sending this prefix.
	a.noteFirstPayload(systemPrompt, msgs, tools)

	if a.tagNonce != "" {
		if a.onNeed != nil {
			out = &tags.TagWriter{W: out, OpenPrefix: tags.NeedOpenPrefix, OnTag: a.onNeed, RecordNonce: a.tagNonce}
		}
		if a.onPercept != nil {
			out = &tags.PerceptWriter{W: out, OnPercept: a.onPercept, RecordNonce: a.tagNonce, AgentNames: a.agentNames}
		}
	}

	res, err := a.runToolLoop(ctx, msgs, tools, out, sess, mem, userPrompt, userMsgIdx, pendingImages, spb)
	if err == nil {
		// Turn settled: schedule the single idle cache re-prime (issue #471).
		a.armCacheWarm()
	}
	return res, err
}

// runToolLoop is the iterative tool-calling core shared by Run (a full,
// session-attached turn) and RunBackgroundTask (a scoped, stateless
// background job spawned via spawn_background_agent — see ADR-0043). Callers
// are responsible for building msgs (including the system prompt and the
// leading user message at userMsgIdx) and the tools schema list; this method
// owns only the streaming/tool-dispatch/loop-detection loop itself.
// pendingImages carries images the caller's own turn couldn't attach directly
// (non-vision agent) for a possible agent_<name> tool-agent call to forward;
// nil for RunBackgroundTask, which has no image-attachment path of its own.
// spb holds the system-prompt components so the layered context-reduction
// ladder can rebuild msgs[0] at lower fidelity (issue #236); nil for callers
// whose prompt is already minimal (RunBackgroundTask) — the tool-side layers
// still apply there.
func (a *Agent) runToolLoop(ctx context.Context, msgs []Message, tools []map[string]any, out io.Writer, sess *session.Session, mem *memory.Store, userPrompt string, userMsgIdx int, pendingImages []ContentPart, spb *sysPromptBuilder) ([]Message, error) {
	// msgs and userMsgIdx change during the loop (compaction, appends); the
	// deferred capture reads their final values.
	defer func() {
		a.turnTrail = TrailFromMessages(msgs, userMsgIdx)
		a.turnSent, a.turnFinalReasoning = sentFromMessages(msgs, userMsgIdx)
	}()
	// Duplicate-detector memory (issue #256), both scoped to "since the last
	// state change" (resetExecutedKeysAfterStateChange clears them whenever a
	// batch may have changed the world): executedKeys tracks state-capable
	// calls exactly — one identical repeat is evidence — while readOnlyCounts
	// counts read-only call occurrences, evidence only past
	// readOnlyRepeatLimit.
	executedKeys := map[string]bool{}
	readOnlyCounts := map[string]int{}
	var lastReasoningText string // track across iterations for the max-iter fallback
	var streak streakState       // reasoning/tool-call loop detection
	var textLoop textLoopTracker // output-text loop detection
	var duplicateRecoveryCount int
	var textLoopRecoveryCount int
	var lastToolCallSignature string
	var consecutiveIdenticalToolCalls int
	var payloadTrimCountThisTurn int
	var overflowRecoveries int // context-overflow summarize-and-resend events this turn (see context_overflow.go)
	var totalRecoveryCount int // aggregate across all detector types, for forced escalation (see loopRecoveryAction)
	ngram := newReasoningNgramMonitor()
	ngramRecoveryCount := 0
	a.reasoningNgram = ngram
	a.reasoningNgramTriggered = false
	a.malformedToolCallTriggered = false
	a.malformedToolCallRetries = 0
	a.claimGuardFired = false

	tokenCompactRetryAt := 0 // iteration index before which a failed token compaction is not retried
	wrapUpDone := false      // turn-deadline wrap-up (deadlineWrapUpReminder) fires at most once per turn
	maxIter := a.memCfg.MaxToolIterations
	if maxIter == 0 {
		maxIter = defaultMaxToolIterations
	}
	// maxIter < 0 = unlimited (the config resolver's -1 signal, mapped to the
	// negative sentinel by the runner): the loop then only ends on a final
	// response, a loop detector, or the turn timeout.
	for i := 0; maxIter < 0 || i < maxIter; i++ {
		// Follow-up input delivered to a running background job (issue #250,
		// send_background_agent): drained at iteration boundaries and
		// injected as user messages, so a job can react mid-task — "fix the
		// green ball" without respawning. nil (every non-job loop) skips.
		msgs = drainFollowups(msgs, a.bgInbox)

		// Mid-turn steering (issue #441): user input queued while THIS turn
		// runs drains at the same boundary — after the previous round's
		// tool results, before the next request — so the model integrates it
		// into the running turn (the Claude Code-style queue-while-working
		// flow). nil steerDrain (background clones, tool agents, CLI-backed
		// agents) skips.
		msgs, _ = a.drainSteer(ctx, msgs)

		// Liveness + graceful wrap-up (issue #305): every iteration boundary
		// is real activity for the host's idle watchdog (a turn that keeps
		// iterating is not stalled), and a wrap-up signal — the opt-in turn
		// deadline — forces one final text-only round here, the deadline
		// sibling of the max-iteration path below.
		activityNotify(ctx)()
		if ch := turnWrapUp(ctx); ch != nil && !wrapUpDone {
			select {
			case <-ch:
				wrapUpDone = true
				if !a.workflowRole {
					msgs = append(msgs, Message{Role: "user", Content: deadlineWrapUpReminder})
					tools = nil
				}
			default:
			}
		}

		if i == maxIter-1 && !a.workflowRole {
			// Last allowed iteration: force a real closing summary instead of
			// silently exhausting the budget. Without this, every max-iteration
			// hit falls through to the mechanical tool-trail dump below with no
			// model-authored explanation at all.
			msgs = append(msgs, Message{Role: "user", Content: maxIterSummaryReminder})
			tools = nil
		}

		// Proactive payload-size compaction: streamCompletionOnce's own
		// per-request trim only ever shrinks a throwaway copy of msgs for
		// one outgoing HTTP call — it never shrinks msgs itself, so the same
		// oversized condition recurs every iteration for the rest of a long
		// turn (see docs/internal/analysis/session-2026-10-01-primary-overload-analysis.md).
		// messagesContentBytes is a cheap heuristic for *whether to check at
		// all*; the exact marshaled-byte trim in streamCompletionOnce still
		// runs on every request regardless, as the final safety net.
		if a.maxPayloadBytes > 0 && messagesContentBytes(msgs) > a.maxPayloadBytes {
			payloadTrimCountThisTurn++
			if a.payloadCompactionThreshold > 0 && payloadTrimCountThisTurn >= a.payloadCompactionThreshold {
				if compacted, idx, ok := a.compactForPayloadSize(ctx, sess, msgs, userMsgIdx); ok {
					msgs, userMsgIdx = compacted, idx
					payloadTrimCountThisTurn = 0
					a.lastPromptTokens = 0
				}
			}
		}

		// Token-based compaction: the provider told us how big the previous
		// request really was, which is what the window is measured in —
		// bytes only approximate it, and the byte trim hard-drops instead of
		// summarizing. Compacting here, with headroom left for the next tool
		// result, is what keeps a long turn from losing its early work to a
		// blunt trim or an overflow error. estimatePromptTokens joins the
		// trigger because the provider's number is always one request old:
		// history that grew by a huge tool result since the last response
		// used to sail past both the trigger and the window before anything
		// measured it (see context_overflow.go).
		if a.compactTriggerTokens > 0 && i >= tokenCompactRetryAt {
			estTokens := a.estimatePromptTokens(msgs, tools)
			if a.lastPromptTokens >= int64(a.compactTriggerTokens) || estTokens >= int64(a.compactTriggerTokens) {
				if compacted, idx, ok := a.compactForPayloadSize(ctx, sess, msgs, userMsgIdx); ok {
					a.logWarnCtx(ctx, "context at compaction threshold, summarized older history",
						"model", a.model, "agent", a.logRole(),
						"prompt_tokens", a.lastPromptTokens, "estimated_tokens", estTokens, "trigger_tokens", a.compactTriggerTokens)
					msgs, userMsgIdx = compacted, idx
					payloadTrimCountThisTurn = 0
				} else {
					tokenCompactRetryAt = i + tokenCompactBackoff
				}
				a.lastPromptTokens = 0
			}
		}

		// Layered context reduction (issue #236): when the request is
		// pressing against the context window, shrink the static layers —
		// instructions first, then tool schemas — before the history
		// compaction above becomes necessary. Recomputed every iteration from
		// the pristine msgs/tools (never mutated) — and after the compaction
		// blocks, so a request built in an iteration whose compaction fired
		// carries the compacted history: the compaction used to land one
		// request late (reqMsgs was taken before it ran), the oversize
		// request still went out, and that is exactly how a 172K-token prompt
		// reached a 131K window. A layer also eases back by itself once
		// compaction or tool output frees room.
		reqMsgs, reqTools := msgs, tools
		if level := a.reductionLevel(msgs, tools); level > contextreduce.LevelNone {
			reqTools = a.reduceTools(tools, level)
			if spb != nil {
				reqMsgs = make([]Message, len(msgs))
				copy(reqMsgs, msgs)
				reqMsgs[0] = Message{Role: "system", Content: spb.render(level, a.reductionPolicy)}
				// The optional project orientation lives in the user message
				// under the stable layout; shed it with the other optional layers.
				if level >= contextreduce.LevelInstructions && userMsgIdx > 0 && userMsgIdx < len(reqMsgs) && reqMsgs[userMsgIdx].Role == "user" {
					reqMsgs[userMsgIdx] = swapUserBlock(reqMsgs[userMsgIdx], spb.userBlockFull, spb.userBlockReduced)
				}
			}
			obs.Inc(ctx, inferenceScope, "milk.inference.context_reduction",
				attribute.String("layer", levelName(level)),
				attribute.String("model", a.model),
				attribute.String("agent", a.logRole()),
			)
			a.logDebugCtx(ctx, "context reduction active", "layer", levelName(level), "model", a.model, "prompt_tokens", a.lastPromptTokens)
		}

		resp, fallbackRaw, toolCalls, emptyFallback, reasoningText, err := a.streamCompletionRetrying(ctx, reqMsgs, reqTools, out, userMsgIdx)
		if err != nil {
			// Context-overflow recovery (context_overflow.go): the provider
			// rejected the request as larger than its window. Summarize older
			// history until the calibrated estimate fits again and re-send,
			// instead of failing a turn whose every later attempt would carry
			// the same oversize payload. Runs on the pristine msgs, so the
			// reduction ladder (which only ever shrinks request-scoped copies)
			// recomputes from the compacted history on the retry.
			var overflow *contextOverflowError
			if errors.As(err, &overflow) && overflowRecoveries < maxOverflowRecoveries {
				if compacted, idx, ok := a.compactForOverflow(ctx, sess, msgs, userMsgIdx, tools, overflow); ok {
					overflowRecoveries++
					msgs, userMsgIdx = compacted, idx
					payloadTrimCountThisTurn = 0
					a.lastPromptTokens = 0
					a.logWarnCtx(ctx, "context overflow reported by provider, summarized older history and re-sending",
						"model", a.model, "agent", a.logRole(),
						"prompt_tokens", overflow.promptTokens, "ctx_tokens", overflow.ctxTokens)
					obs.Inc(ctx, inferenceScope, "milk.inference.context_overflow_recovered",
						attribute.String("model", a.model),
						attribute.String("agent", agentRoleForMetrics(a.escalationName)),
					)
					continue
				}
				// The summarize-based recovery declined (no span it would
				// touch, or the summarization call failed). Degrade instead
				// of dying on the same oversize payload (#608): drop the
				// oldest history until the rejection's own numbers say the
				// request fits, and re-send.
				if dropped, idx, ok := a.dropOldestToFit(msgs, userMsgIdx, tools, overflow); ok {
					overflowRecoveries++
					msgs, userMsgIdx = dropped, idx
					payloadTrimCountThisTurn = 0
					a.lastPromptTokens = 0
					a.logWarnCtx(ctx, "context overflow: no summarizable span, dropped oldest history and re-sending",
						"model", a.model, "agent", a.logRole(),
						"prompt_tokens", overflow.promptTokens, "ctx_tokens", overflow.ctxTokens)
					obs.Inc(ctx, inferenceScope, "milk.inference.context_overflow_recovered",
						attribute.String("model", a.model),
						attribute.String("agent", agentRoleForMetrics(a.escalationName)),
					)
					continue
				}
				// Nothing left to summarize or drop: fail loudly — the
				// decline used to be silent, the turn just died with the raw
				// 400 and no trace of why no recovery ran.
				a.logWarnCtx(ctx, "context overflow: nothing left to summarize or drop, failing the turn",
					"model", a.model, "agent", a.logRole(),
					"prompt_tokens", overflow.promptTokens, "ctx_tokens", overflow.ctxTokens)
			}
			return msgs, err
		}
		lastReasoningText = reasoningText

		// Streaming n-gram detection: if the reasoning content contained
		// periodic repetition (e.g. "I'm done → let me check → I'm done"),
		// the n-gram monitor flagged it during streaming.  Uses a separate
		// recovery counter and n-gram-specific prompts (emphasise "vary your
		// wording" rather than "change tool").
		// a.reasoningNgramTriggered can never be true here for workflow
		// executors: the monitor is never fed for them (see scanSSE) because
		// reasoning naturally repeats when the model works on the same
		// problem across workflow passes.
		if a.reasoningNgramTriggered {
			a.reasoningNgramTriggered = false
			ngram.Reset()
			ngramRecoveryCount++
			totalRecoveryCount++
			var terminated, escalate bool
			msgs, terminated, escalate = a.loopRecoveryAction(ctx, msgs, userMsgIdx, ngramRecoveryCount, ngramMaxRecovery,
				recoveryNgramRemind, a.nudge(recoveryNgramReplan),
				"the model was stuck in a reasoning repetition loop and could not self-recover after multiple attempts",
				"reasoning n-gram", reasoningText, sess.ID, totalRecoveryCount, 0)
			if escalate {
				return msgs, &EscalationSignal{Reason: fmt.Sprintf("primary model required %d loop recoveries in a single turn (last: reasoning n-gram)", totalRecoveryCount)}
			}
			if terminated {
				return msgs, nil
			}
			continue
		}

		if a.malformedToolCallTriggered {
			a.malformedToolCallTriggered = false
			a.malformedToolCallRetries++
			nudge := malformedToolCallNudge
			if a.malformedToolCallNudge != "" {
				nudge, a.malformedToolCallNudge = a.malformedToolCallNudge, ""
			}
			msgs = append(msgs, Message{Role: "user", Content: nudge})
			continue
		}

		if len(toolCalls) == 0 {
			// No tool calls: either a final text response, or the model emitting EOS
			// after completing its tool loop (empty response). Both are terminal.
			if emptyFallback {
				// The model produced no final summary of its own. Fall back to a
				// digest of this turn's tool calls and their results (msgs already
				// holds the full trajectory) so the turn still persists to session
				// history with something useful to resume from, instead of the
				// blank/near-blank text streamCompletion returned. A
				// reasoning-only completion after real tool activity is a
				// legitimate terminal state (the model finished with only a
				// summary), not a loop — it falls through to the same
				// terminal return as any other final response, below.
				resp = summarizeToolTrail(msgs, resp)
			} else if clean, found := stripUnparsedToolMarkup(resp); found {
				// The server leaked a tool call as text instead of a usable
				// tool_calls entry, so the turn is ending on markup rather
				// than an answer. Persisting that verbatim would leave the
				// next turn with neither the turn's work nor a clean history
				// (the markup is replayed to the model and can prime it to
				// repeat the format) — swap it for the tool trail.
				a.logWarn("turn ended on unparsed tool-call markup",
					"model", a.model, "agent", a.logRole(), "session_id", sess.ID)
				markup := resp
				resp = summarizeToolTrailWithHeader(msgs, clean, unparsedToolCallTrailHeader)
				if resp == "" {
					resp = unparsedToolCallNoActionNote
				}
				// The raw markup already streamed out live (the TUI
				// transcript has it) — hand the host the exact retraction so
				// it can replace what it showed with the clean response.
				if a.onRetract != nil {
					a.onRetract(markup, resp)
				}
			}
			if a.onResponseSegment != nil && resp != "" {
				a.onResponseSegment(resp)
			}
			msgs = append(msgs, Message{Role: "assistant", Content: resp, ReasoningContent: reasoningText})
			// Structural backstop for the completion-claim prompt rules: an
			// absolute "nothing remains" (or "case-insensitive") claim with no
			// case-insensitive search after the last edit, or a performed-action
			// claim from a turn with no tool calls at all, is re-asked once —
			// see claim_guard.go. Costs one iteration; past the budget the
			// turn ends as before.
			if !a.claimGuardFired && (maxIter < 0 || i+1 < maxIter) {
				nudge, why := "", ""
				switch {
				case unverifiedStateClaim(msgs[:len(msgs)-1], userMsgIdx, resp):
					nudge, why = claimGuardStateNudge, "performed-action claim from a no-tool turn"
				case unverifiedClaim(msgs[:len(msgs)-1], userMsgIdx, resp):
					nudge, why = claimGuardNudge, "completion claim not backed by a case-insensitive search"
				}
				if nudge != "" {
					a.claimGuardFired = true
					a.logWarnCtx(ctx, why+", re-asking",
						"model", a.model, "agent", a.logRole(), "session_id", sess.ID)
					msgs = append(msgs, Message{Role: "user", Content: nudge})
					continue
				}
			}
			// Mid-turn steering (issue #441): the model finished without tool
			// calls while the host's queue holds input typed during this very
			// response — keep the same turn alive: drain the queue and go
			// around again instead of returning, so a steered continuation
			// request carries the answer-so-far plus the new input. Each
			// continuation costs one iteration of the budget like any other
			// round; past the budget nothing is popped, so the queue survives
			// and the host promotes it to the next turn as before.
			if maxIter < 0 || i+1 < maxIter {
				if n, delivered := a.drainSteer(ctx, msgs); delivered > 0 {
					msgs = n
					continue
				}
			}
			return msgs, nil
		}

		// Hard doom-loop gate: 3 *consecutive* iterations issuing the exact
		// same tool-call batch (order-sensitive, exact-match — unlike the
		// nudge-based detector below, which fires on any repeat of a call
		// seen anywhere earlier in the turn) is treated as a safety event
		// needing confirmation, not another self-recovery nudge. Applies to
		// every tool, not just write/mutate ones — 3 identical calls in a
		// row has no legitimate read-only explanation either. Similarly to
		// MiMo-Code's doom_loop mechanism: ask for confirmation — the
		// interactive surface in a live turn, remote oversight (the user's
		// phone) in an unattended one — and fail closed when there is nobody
		// to ask at all, rather than risking an unattended runaway loop.
		sig := toolCallBatchSignature(toolCalls) // never "" here: toolCalls is non-empty past the check above
		if sig == lastToolCallSignature {
			consecutiveIdenticalToolCalls++
		} else {
			consecutiveIdenticalToolCalls = 1
		}
		lastToolCallSignature = sig
		if consecutiveIdenticalToolCalls >= doomLoopThreshold {
			unattended := a.workflowRole || a.jobID != ""
			var finalResp, outcome string
			escalateDenied := false
			switch {
			case unattended:
				// Unattended context (background job, workflow step): the
				// ask surfaces everywhere — the main TUI prompt queue and
				// remote oversight — bounded by the timed answer (ADR-0052),
				// instead of blocking work nobody is watching or failing
				// closed without asking. Only when no surface exists at all
				// does it fail closed immediately. No real escalation path
				// exists here either — see canEscalate's doc comment — so a
				// decline stays a plain termination regardless of
				// canEscalate().
				safety := SafetyUnreachable
				if a.safetyAsk != nil {
					safety = a.safetyAsk(a.jobID, "doom_loop", doomLoopAskSummary)
				}
				switch safety {
				case SafetyApproved:
					outcome = "approved"
				case SafetyDeclined:
					finalResp = "[turn terminated: the model repeated the exact same tool call 3 times in a row and the user declined to let it continue]"
					outcome = "terminated_denied"
				case SafetyTimedOut:
					finalResp = "[turn terminated: the model repeated the exact same tool call 3 times in a row and no answer arrived before the deadline, so the turn was stopped instead of risking an unattended runaway loop]"
					outcome = "terminated_timeout"
				default:
					finalResp = "[turn terminated: the model repeated the exact same tool call 3 times in a row and this context has no way to ask for confirmation, so the turn was stopped instead of risking an unattended runaway loop]"
					outcome = "terminated_fail_closed"
				}
			case a.permAsk == nil:
				// No ask callback at all (non-interactive embedding): same
				// fail-closed termination (see canEscalate's doc comment).
				finalResp = "[turn terminated: the model repeated the exact same tool call 3 times in a row and this context has no way to ask for confirmation, so the turn was stopped instead of risking an unattended runaway loop]"
				outcome = "terminated_fail_closed"
			case !a.permAsk("doom_loop", doomLoopAskSummary):
				// A denial is itself a strong signal that the primary model
				// isn't handling this task well — escalate to a more
				// capable agent instead of just giving up, when a real
				// escalation path exists for this turn.
				if a.canEscalate() {
					escalateDenied = true
					outcome = "escalated"
				} else {
					finalResp = "[turn terminated: the model repeated the exact same tool call 3 times in a row and the user declined to let it continue]"
					outcome = "terminated_denied"
				}
			default:
				outcome = "approved"
			}
			doomLoopRole := agentRoleForMetrics(a.escalationName)
			a.logWarn("doom loop gate fired",
				append([]any{"model", a.model, "agent", doomLoopRole, "outcome", outcome}, sessionLogAttrs(sess.ID)...)...)
			obs.Inc(ctx, inferenceScope, "milk.loop.recovery",
				attribute.String("model", a.model),
				attribute.String("agent", doomLoopRole),
				attribute.String("detector", "doom_loop"),
				attribute.String("outcome", outcome),
			)
			if escalateDenied {
				return msgs, &EscalationSignal{Reason: "the model repeated the exact same tool call 3 times in a row and the user declined to let it continue"}
			}
			if finalResp != "" {
				if a.onResponseSegment != nil {
					a.onResponseSegment(finalResp)
				}
				msgs = append(msgs, Message{Role: "assistant", Content: finalResp, ReasoningContent: reasoningText})
				return msgs, nil
			}
			// Approved: let it continue, but reset the streak so an
			// immediate 4th repeat asks again instead of sailing through.
			consecutiveIdenticalToolCalls = 0
		}

		// Deduplicate: if every tool call in this turn was already executed with
		// the same arguments, the model is stuck in a loop.  Nudge it to change
		// approach (similarly to MiMo-Code's repeated-step nudge) instead of
		// terminating immediately.  Only terminate after max recovery attempts.
		//
		// Applies to workflow executors too: a literal repeat of a write-tool
		// call with identical arguments is unambiguous evidence of a stuck
		// loop in any calling context — unlike the reasoning-based detectors
		// below, it has no legitimate cross-pass false-positive case.
		//
		// Evidence standard (issue #256): a repeat only counts while nothing
		// could have changed in between. Read-only calls (isReadOnlyTool) are
		// never evidence in a mixed batch — re-reading is always legitimate
		// (read-edit-verify, cross-referencing, context refresh) — and a pure
		// read-only batch is evidence only after readOnlyRepeatLimit identical
		// executions with no state change in between (see
		// resetExecutedKeysAfterStateChange: file edits AND any bash call reset
		// the memory, since state changes made through bash — git checkout,
		// gh pr merge, … — used to make legitimate re-checks look like loops).
		hasTracked := false
		unseen := false
		for _, tc := range toolCalls {
			if isReadOnlyTool(tc.Function.Name) {
				continue
			}
			hasTracked = true
			if !executedKeys[tc.Function.Name+"\x00"+tc.Function.Arguments] {
				unseen = true
			}
		}
		var allSeen bool
		if hasTracked {
			allSeen = !unseen // mixed batch: read-only members never block the match
		} else {
			// Pure read-only batch: cheap and legitimate to repeat, so only a
			// literal repeat of every call readOnlyRepeatLimit times over (with
			// no state change in between) is evidence of a loop.
			allSeen = true
			for _, tc := range toolCalls {
				if readOnlyCounts[tc.Function.Name+"\x00"+tc.Function.Arguments] < readOnlyRepeatLimit {
					allSeen = false
					break
				}
			}
		}
		if allSeen {
			duplicateRecoveryCount++
			totalRecoveryCount++
			var terminated, escalate bool
			msgs, terminated, escalate = a.loopRecoveryAction(ctx, msgs, userMsgIdx, duplicateRecoveryCount, duplicateToolMaxRecovery,
				recoveryDuplicateToolMild, a.nudge(recoveryDuplicateToolStrong),
				"the model kept repeating the same tool call and could not self-recover after multiple attempts",
				"duplicate tool call", reasoningText, sess.ID, totalRecoveryCount, 0)
			if escalate {
				return msgs, &EscalationSignal{Reason: fmt.Sprintf("primary model required %d loop recoveries in a single turn (last: duplicate tool call)", totalRecoveryCount)}
			}
			if terminated {
				return msgs, nil
			}
			continue
		}
		duplicateRecoveryCount = 0

		if a.onResponseSegment != nil && resp != "" {
			a.onResponseSegment(resp)
		}

		var toolErr error
		var batchOutcomes []toolCallOutcome
		msgs, batchOutcomes, toolErr = a.executeToolCalls(ctx, msgs, toolCalls, fallbackRaw, userPrompt, out, sess, mem, reasoningText, pendingImages)
		if toolErr != nil {
			return msgs, toolErr
		}

		// Track executed keys from what actually ran (issue #480 follow-up):
		// a corrective soft outcome — held refusal, schema echo, tool_search
		// result — never executed the tool, so its identical re-call (the
		// teach-inline design's prescribed next step) must not count as a
		// duplicate loop. State-capable calls are tracked exactly (one
		// identical repeat is evidence); read-only calls only accumulate
		// occurrence counts for the pure-read threshold above (issue #256).
		for i, tc := range toolCalls {
			if i < len(batchOutcomes) && batchOutcomes[i].soft {
				continue
			}
			key := tc.Function.Name + "\x00" + tc.Function.Arguments
			if isReadOnlyTool(tc.Function.Name) {
				readOnlyCounts[key]++
				continue
			}
			executedKeys[key] = true
		}

		// The doom-loop streak counts consecutive identical batches. A
		// corrective outcome delivered new information (schema, hold
		// notice), so an identical follow-up is expected progression, not a
		// runaway — reset the streak or the designed re-call is terminated
		// as a repeat (the eval probe terminated 3/3 turns on exactly this).
		for _, o := range batchOutcomes {
			if o.soft {
				consecutiveIdenticalToolCalls = 0
				break
			}
		}

		// Forget earlier calls once the batch may have changed the world
		// (file writes, or any bash call — its effects are opaque), so a
		// verification command re-run after an edit/commit/merge is never a
		// "repeat" (issue #256).
		resetExecutedKeysAfterStateChange(executedKeys, readOnlyCounts, toolCalls, batchOutcomes)

		// Loop streak detection: reasoning models (mimo-v2.5, DeepSeek) can
		// get stuck producing near-identical reasoning that drives
		// slightly-varying tool calls. Exact duplicate detection (executedKeys)
		// misses this; reasoning-hash comparison catches it.
		// Skipped for workflow executors: the workflow interpreter handles
		// retries and recovery at a higher level.
		if !a.workflowRole {
			if key := stepKeyFromIteration(reasoningText, toolCalls); streak.tracker.recordStep(key) {
				streak.recoveryCount++
				totalRecoveryCount++
				var terminated, escalate bool
				msgs, terminated, escalate = a.loopRecoveryAction(ctx, msgs, userMsgIdx, streak.recoveryCount, 2,
					recoveryNudgeMild, a.nudge(recoveryNudgeStrong),
					"the model was stuck repeating the same reasoning/tool-call pattern and could not self-recover after multiple attempts",
					"loop streak", reasoningText, sess.ID, totalRecoveryCount, streakTriggerCount)
				if escalate {
					return msgs, &EscalationSignal{Reason: fmt.Sprintf("primary model required %d loop recoveries in a single turn (last: loop streak)", totalRecoveryCount)}
				}
				if terminated {
					return msgs, nil
				}
			} else {
				streak.recoveryCount = 0
				ngram.Reset()
				// Don't reset ngramRecoveryCount here — it tracks
				// n-gram detections independently of loop streak.
				// Resetting it allowed the model to loop indefinitely:
				// n-gram fires → recovery nudge → streak doesn't fire
				// (because n-gram cropped the messages) → count reset
				// → n-gram fires again → never terminates.
			}
		}

		// Text-loop detection: if the model's output text (not reasoning)
		// is identical across consecutive steps, inject a recovery nudge.
		// textLoop.recordStep is a self-maintaining rolling window (it
		// trims to the last textLoopTriggerCount entries itself) — it must
		// NOT be reset here after firing. Doing so would clear the window,
		// making the very next call return false and immediately zero
		// textLoopRecoveryCount in the else branch below, so the count
		// could never advance past 1 and the turn would nudge forever
		// instead of ever terminating.
		// Skipped for workflow executors: the workflow interpreter handles
		// retries and recovery at a higher level.
		if !a.workflowRole && resp != "" {
			if textLoop.recordStep(resp) {
				textLoopRecoveryCount++
				totalRecoveryCount++
				var terminated, escalate bool
				msgs, terminated, escalate = a.loopRecoveryAction(ctx, msgs, userMsgIdx, textLoopRecoveryCount, textLoopMaxRecovery,
					recoveryNudgeMild, a.nudge(recoveryNudgeStrong),
					"the model kept repeating identical output text and could not self-recover after multiple attempts",
					"text loop", reasoningText, sess.ID, totalRecoveryCount, textLoopTriggerCount)
				if escalate {
					return msgs, &EscalationSignal{Reason: fmt.Sprintf("primary model required %d loop recoveries in a single turn (last: text loop)", totalRecoveryCount)}
				}
				if terminated {
					return msgs, nil
				}
			} else {
				textLoopRecoveryCount = 0
			}
		}
	}

	// The model never stopped calling tools long enough to produce a final
	// response. Same fallback as the other terminal paths above — synthesize a
	// digest of the turn's tool activity instead of discarding the whole
	// trajectory behind a bare error (the caller only keeps updatedHistory
	// when err is nil, so returning an error here used to drop the tool
	// trail entirely, not just the summary).
	a.logWarnCtx(ctx, "exceeded maximum tool iterations", "model", a.model,
		"agent", a.logRole(), "max_iter", maxIter)
	// iterationBudgetExhaustedMarker distinguishes "ran out of iteration
	// budget while still making distinct tool calls" from a genuine stuck
	// loop (the doom-loop gate and the other detectors above all produce
	// their own "[turn terminated..." text). The workflow interpreter
	// (isBudgetExhaustedTurn in internal/workflow/interp) checks for this
	// marker specifically so it doesn't lump a budget-exhausted step in
	// with a loop-detector kill under the same "terminated by loop
	// detection" message — see
	// docs/internal/analysis/prompt-context-management-review.md §8 rec #10.
	resp := iterationBudgetExhaustedMarker + "\n\n" + summarizeToolTrail(msgs, "")
	if a.onResponseSegment != nil && resp != "" {
		a.onResponseSegment(resp)
	}
	msgs = append(msgs, Message{Role: "assistant", Content: resp, ReasoningContent: lastReasoningText})
	return msgs, nil
}

// drainFollowups appends any follow-up input queued for a running background
// job (send_background_agent — issue #250) to msgs as user messages, one per
// queued item, in delivery order. A nil inbox (every loop except a
// background-job clone) is a no-op.
func drainFollowups(msgs []Message, inbox chan string) []Message {
	for inbox != nil {
		select {
		case follow := <-inbox:
			msgs = append(msgs, Message{Role: "user", Content: backgroundFollowupPrefix + follow})
		default:
			return msgs
		}
	}
	return msgs
}

// drainSteer injects everything the host's busy-input queue holds as plain
// user messages (issue #441): at the iteration boundary that follows a tool
// round, or — at the terminal no-tool-calls branch — right after the
// response that was streaming when the input was queued. It returns the
// appended messages plus how many were delivered, so the terminal caller can
// distinguish an empty drain (fall through to return) from a delivering one
// (go around again). A nil steerDrain is the common case and costs nothing.
func (a *Agent) drainSteer(ctx context.Context, msgs []Message) ([]Message, int) {
	if a.steerDrain == nil {
		return msgs, 0
	}
	queued := a.steerDrain()
	for _, text := range queued {
		msgs = append(msgs, Message{Role: "user", Content: text})
	}
	if len(queued) > 0 {
		obs.Inc(ctx, inferenceScope, "milk.steer.delivered",
			attribute.Int("count", len(queued)),
			attribute.String("model", a.model),
			attribute.String("agent", a.logRole()),
		)
	}
	return msgs, len(queued)
}

// backgroundFollowupPrefix marks a send_background_agent message when it is
// injected into a running job's conversation (issue #250), so the model
// reads it as new input from outside — not as its own output or the
// original task.
const backgroundFollowupPrefix = "[Follow-up input from the user (send_background_agent) — factor it into your work on the task]\n"

// wait_background_agent's timeout bounds (issue #250): a default that fits
// the "genuinely blocked, nothing else to do" case and a hard cap well under
// the job timeout — waiting is not how a job's result is normally consumed.
const (
	defaultWaitBackgroundAgentTimeout = 60 * time.Second
	maxWaitBackgroundAgentTimeout     = 10 * time.Minute
)

// describeBackgroundJobs renders status_background_agent's output: one
// job's full detail when id is non-empty (ErrJobUnknown otherwise), else a
// one-line-per-job listing. Results are shown in full for the detail view
// (oversized tool results spill to a file like everywhere else) and
// snippeted for the listing.
func (a *Agent) describeBackgroundJobs(id string) (string, error) {
	mgr := a.backgroundManager
	if id != "" {
		job, ok := mgr.Job(id)
		if !ok {
			return "", ErrJobUnknown
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%s [%s] %q\n", job.ID, job.Status, job.Label)
		fmt.Fprintf(&b, "task: %s\n", truncateRunes(job.Task, 500))
		if job.Status == JobRunning {
			fmt.Fprintf(&b, "running for %s\n", time.Since(job.StartedAt).Round(time.Second))
		} else {
			dur := ""
			if !job.EndedAt.IsZero() {
				dur = fmt.Sprintf(" after %s", job.EndedAt.Sub(job.StartedAt).Round(time.Second))
			}
			fmt.Fprintf(&b, "%s%s\n", job.Status, dur)
		}
		if job.Err != nil {
			fmt.Fprintf(&b, "error: %v\n", job.Err)
		}
		switch {
		case job.Result != "":
			fmt.Fprintf(&b, "result:\n%s", job.Result)
		case job.Status == JobRunning:
			b.WriteString("result: (not finished)\n")
		}
		return b.String(), nil
	}
	jobs := mgr.Jobs()
	if len(jobs) == 0 {
		return "no background agent jobs yet — spawn one with spawn_background_agent", nil
	}
	var b strings.Builder
	for _, job := range jobs {
		line := fmt.Sprintf("%s [%s] %q", job.ID, job.Status, job.Label)
		if job.Status == JobRunning {
			line += fmt.Sprintf(" — running for %s", time.Since(job.StartedAt).Round(time.Second))
		} else {
			snippet := truncateRunes(strings.TrimSpace(job.Result), 160)
			if job.Err != nil {
				snippet = truncateRunes(job.Err.Error(), 160)
			}
			if snippet != "" {
				line += " — " + snippet
			}
		}
		b.WriteString(line + "\n")
	}
	b.WriteString("(status_background_agent with a job_id shows one job in full)")
	return b.String(), nil
}

// backgroundSystemPrompt returns the system prompt for a background job
// spawned via spawn_background_agent (ADR-0043): a scoped, self-contained
// research task with no awareness of any parent conversation. hasMemoryTools
// mirrors whether the job's schema list actually carries the memory tools
// (mem != nil at the call site) — the prompt must never mandate tools the
// agent doesn't have (issue #172).
func backgroundSystemPrompt(cwd string, hasMemoryTools bool) string {
	base := "You are a background research agent forked to answer one self-contained question. " +
		"You have no knowledge of any parent conversation beyond the task given to you. " +
		"Investigate using your tools and produce a concise, complete written answer — this is the only thing that will be reported back. " +
		"Optionally, if it's useful for the caller to know at a glance, end your answer with a machine-readable tag on its own final line: " +
		`<result status="ok|error|partial" files_touched="path1,path2"/> — omit it entirely when it doesn't add anything (e.g. a pure research/lookup task that touched no files).`
	if hasMemoryTools {
		base += "\n\n" +
			"Memory tools (record_memory, get_memory, list_memory, forget_memory) are available: query memory before re-deriving already-known facts, " +
			"and record_memory any durable fact this task establishes that future sessions would need. " +
			"Record knowledge, not outcomes: this task's progress, results, and milestones are your answer, not percepts — never record transient state. " +
			"You see only percepts targeted at your role or shared with everyone. " +
			"Never edit the memory store's files directly — always use the tools."
	}
	if cwd == "" {
		return base
	}
	return base + "\n\nWorking directory: " + cwd
}

// backgroundResultTagRE matches the optional trailing structured-result tag
// a background job's answer may end with (see backgroundSystemPrompt).
// Attributes are optional and may appear in any order.
var backgroundResultTagRE = regexp.MustCompile(`(?is)\s*<result\s+([^>]*?)/?>\s*$`)
var backgroundResultAttrRE = regexp.MustCompile(`(\w+)="([^"]*)"`)

// ParseBackgroundResult splits a background job's raw answer into its
// display text and the optional structured tag's fields (see
// backgroundSystemPrompt), for cmd/milk's drainBackgroundJobs to surface
// alongside the free-form text instead of requiring the caller to parse
// prose. status and filesTouched are "" when the tag is absent or a field
// wasn't set — never an error condition, since the tag is opt-in.
func ParseBackgroundResult(raw string) (text, status, filesTouched string) {
	m := backgroundResultTagRE.FindStringSubmatchIndex(raw)
	if m == nil {
		return raw, "", ""
	}
	text = strings.TrimSpace(raw[:m[0]])
	attrs := raw[m[2]:m[3]]
	for _, am := range backgroundResultAttrRE.FindAllStringSubmatch(attrs, -1) {
		switch am[1] {
		case "status":
			status = am[2]
		case "files_touched":
			filesTouched = am[2]
		}
	}
	return text, status, filesTouched
}

// runBackgroundTaskWithRetry wraps RunBackgroundTask with the same transient
// network/stream-error retry (HTTP/2 stream reset or GOAWAY) that ordinary
// turns and tool-agent calls already get via workflow.IsRetryableTurnError —
// without it, a background job (which may have been running for minutes)
// was permanently lost to a single upstream hiccup instead of silently
// retrying through it like every other call site of this same error class.
// A retried attempt writes into the same out as the attempt(s) before it, so
// an attached viewer sees the retry happen rather than losing the earlier
// output — that's intentional, not an oversight.
func (a *Agent) runBackgroundTaskWithRetry(ctx context.Context, jobID string, inbox chan string, cwd, task, contextSummary string, out io.Writer, mem *memory.Store) (string, session.TokenUsage, error) {
	return retryBackgroundTask(ctx, jobID, a.model, a.retryPolicy(), func() (string, session.TokenUsage, error) {
		return a.RunBackgroundTask(ctx, jobID, inbox, cwd, task, contextSummary, out, mem)
	})
}

// retryBackgroundTask is runBackgroundTaskWithRetry's retry loop, factored
// out as a closure-taking function (mirroring cmd/milk's retryToolCall) so
// the retry behavior itself is testable without a real HTTP/2 stream error.
// policy is the resolved per-agent retry policy (issue #391).
func retryBackgroundTask(ctx context.Context, jobID, model string, policy workflow.RetryPolicy, fn func() (string, session.TokenUsage, error)) (string, session.TokenUsage, error) {
	for attempt := 0; ; attempt++ {
		result, tokens, err := fn()
		if err == nil || attempt >= policy.Max || !workflow.IsRetryableTurnError(err) {
			return result, tokens, err
		}
		obs.Warn("background job: transient error, retrying",
			"job", jobID, "model", model, "attempt", attempt+1, "max_attempts", policy.Max, "err", err)
		select {
		case <-time.After(policy.Backoff(attempt)):
		case <-ctx.Done():
			return "", tokens, ctx.Err()
		}
	}
}

// RunBackgroundTask runs a scoped, stateless background job spawned via the
// spawn_background_agent tool (ADR-0043): a fresh tool loop with no session
// recording and no memory/percept injection. Depth is capped at 1 — the
// tool list omits agent_<name>, spawn_background_agent (neither is ever
// added to a background job's schema list in the first place, since this
// method builds it independently of Run's), and escalate (filtered out
// below, since it is otherwise unconditionally present).
//
// Token usage is accumulated locally rather than fed to a.onTokens, so a
// background job's tokens are never mis-attributed to the spawning agent's
// own "primary"/"escalation" session totals — the caller (the job manager,
// via dispatch.go) is responsible for recording the returned usage under
// the "<role>:subagent" convention once the job completes.
//
// contextSummary is non-empty only when the model opted in via
// spawn_background_agent's full_context parameter — the spawning agent's
// own sess.LastLocalSummary (already sanitized and budget-capped for
// exactly this kind of hand-off, see session.Session's doc comment),
// injected as extra orientation. Deliberately reuses that existing capped
// summary rather than snapshotting the raw, unbounded conversation array
// the way OpenCode/MiMo-Code's ForkContext otherwise does — see
// docs/internal/analysis/prompt-context-management-review.md §9.3: this is inspired by that
// mechanism, scoped down to fit milk's existing isolation-by-default safety
// posture rather than a port of it.
func (a *Agent) RunBackgroundTask(ctx context.Context, jobID string, inbox chan string, cwd, task, contextSummary string, out io.Writer, mem *memory.Store) (string, session.TokenUsage, error) {
	// Operate on an isolated clone, not a directly. A background job is
	// spawned into its own goroutine (see Manager.Spawn) and can easily
	// still be running when the parent agent starts its very next turn on
	// the same *Agent — mutating shared fields like onTokens or
	// reasoningNgram directly on a would race with that turn. Cloning gives
	// every field its own memory; reassignments below only ever touch bg's
	// copy. cloneForBackground additionally silences bg's live-UI callbacks
	// so this job's internal tool activity never surfaces in the parent's
	// transcript — only its final distilled result does, once the caller
	// drains the completed Job.
	bg := a.cloneForBackground()
	// Tag the clone with its Manager-assigned job ID: every obs line and
	// metric label it emits carries the ID (and a ":subagent" role), so a
	// job's requests can be reconstructed from milk.log without guessing
	// which of several concurrent jobs produced them.
	bg.jobID = jobID
	// Follow-up input for this job (send_background_agent — issue #250) is
	// drained by the tool loop at iteration boundaries.
	bg.bgInbox = inbox
	if ask := a.bgPermAsk; ask != nil {
		bg.permAsk = func(tool, summary string) bool { return ask(jobID, tool, summary) }
	}

	usage := session.TokenUsage{Model: bg.model, Agent: bg.logRole()}
	bg.onTokens = func(_, _ string, prompt, completion, cacheRead, cacheCreation int64, timing StreamTiming) {
		usage.Prompt += prompt
		usage.Completion += completion
		usage.CacheRead += cacheRead
		usage.CacheCreation += cacheCreation
		usage.TTFTSeconds += timing.TTFT.Seconds()
		usage.DecodeSeconds += timing.Decode.Seconds()
		if timing.TTFT > 0 || timing.Decode > 0 {
			usage.Requests++
		}
	}

	// Excludes start_workflow alongside escalate: ADR-0043 caps background
	// jobs at depth 1 and keeps them self-contained/stateless — spawning a
	// full checkpointed, TUI-orchestrated workflow from inside one doesn't
	// fit that model, and bgSess below has no real session ID for
	// WorkflowStartSignal's caller to attach a launch to anyway.
	bgLimits := &config.AgentLimits{ExcludedTools: []string{"escalate", "start_workflow"}}
	if bg.limits != nil {
		bgLimits.IncludedTools = bg.limits.IncludedTools
		bgLimits.ExcludedTools = append(append([]string{}, bg.limits.ExcludedTools...), "escalate", "start_workflow")
	}
	bgSess := &session.Session{CWD: cwd}
	ctx = withProjectMapBudget(ctx, projectMapBudget{bg.projectMapBudgetFiles, bg.projectMapBudgetChars})
	tools := schemas(mem, bg.otelDir, bgSess, nil, nil, bgLimits)
	applyProjectMapSchemaBudget(tools, projectMapBudget{bg.projectMapBudgetFiles, bg.projectMapBudgetChars})
	if bg.mcpToolSet != nil {
		tools = append(tools, bg.mcpToolSet.Schemas(ctx)...)
	}

	msgs := []Message{{Role: "system", Content: backgroundSystemPrompt(cwd, hasToolNamed(tools, "get_memory"))}}
	if contextSummary != "" {
		msgs = append(msgs, Message{
			Role:    "system",
			Content: "[Context from the agent that spawned you — its own recent activity, for extra background beyond the task below]\n" + contextSummary,
		})
	}
	userMsg := Message{Role: "user", Content: task}
	// Images the spawner attached ride the job's first message as multipart
	// vision parts — a user-spawned job used to silently ignore them. The
	// vision gate below (via runToolLoop) treats them exactly like a turn's.
	userImages, _ := ImagePartsFromContext(ctx)
	if len(userImages) > 0 {
		userMsg.Content = ""
		userMsg.ContentParts = append([]ContentPart{{Type: "text", Text: task}}, userImages...)
	}
	msgs = append(msgs, userMsg)
	userMsgIdx := len(msgs) - 1

	resultMsgs, err := bg.runToolLoop(ctx, msgs, tools, out, bgSess, mem, task, userMsgIdx, userImages, nil)
	if err != nil {
		// Preserve partial work: resultMsgs holds the whole tool trajectory
		// up to the failure. Returning its best answer (instead of "") keeps
		// whatever the job had already produced visible in Job.Result — the
		// job record, panel and drain note — even though the job failed.
		return backgroundPartialResult(resultMsgs), usage, err
	}
	if len(resultMsgs) == 0 {
		return "", usage, nil
	}
	return resultMsgs[len(resultMsgs)-1].Content, usage, nil
}

// backgroundPartialResult extracts the best available partial answer from a
// tool-loop trajectory that ended in an error: the last real assistant text —
// the conclusions the model had already formed — kept *alongside* a digest of
// the tool activity (so "what had it already found/looked at" survives a
// mid-tooling failure), or "" when neither exists. Salvage (ADR-0068, issue
// #271): before this, a trajectory with assistant text returned only that
// text and dropped the trail, and one without returned only the trail — a
// hard-timed-out job lost one half of its work either way.
func backgroundPartialResult(msgs []Message) string {
	last := lastAssistantText(msgs)
	trail := summarizeToolTrail(msgs, "")
	switch {
	case last == "":
		return trail
	case trail == "":
		return last
	default:
		return last + "\n\n" + trail
	}
}

// lastAssistantText returns the most recent non-empty assistant message
// content in a tool-loop trajectory — what the model had already written
// when the loop was cut off.
func lastAssistantText(msgs []Message) string {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" && msgs[i].Content != "" {
			return msgs[i].Content
		}
	}
	return ""
}

// cloneForBackground returns an independent Agent for a spawn_background_agent
// job (ADR-0043) to run concurrently on its own goroutine, built from an
// explicit field list rather than `c := *a`.
//
// This matters, not just for style: a plain struct copy reads every field of
// a in one operation, including ones Run/runToolLoop/scanSSE mutate in place
// on the instance itself (reasoningNgram, reasoningNgramTriggered,
// detectedFormat, pendingImageParts) — exactly the fields a concurrently
// running parent turn on the same *Agent would be writing at that moment.
// Reading them at all, even just to immediately overwrite them afterward,
// already races. Naming only the fields known to be stable configuration
// (set once, before Run is ever called) avoids ever reading the mutable
// ones from a.
//
// Fields intentionally left at zero value: everything above, plus every
// live-UI/session-adjacent callback (onToolUse, onResponseSegment, ...) —
// a background job's internal tool activity must never surface in the
// parent conversation's transcript or status bar — and workflowRole, so a
// background job spawned from a workflow step still gets full loop
// detection (it is not itself a workflow step in the interpreter's sense).
func (a *Agent) cloneForBackground() *Agent {
	// Use the dedicated background transport chain (own connection pool, own
	// auth-wrapper state) when available. Falls back to sharing a.client for
	// agents not built via NewFromConfig (bare New(), used by tests) — those
	// have no backgroundClient to isolate with in the first place.
	client := a.backgroundClient
	if client == nil {
		client = a.client
	}
	return &Agent{
		baseURL:          a.baseURL,
		model:            a.model,
		chatPath:         a.chatPath,
		otelDir:          a.otelDir,
		skipHealthCheck:  a.skipHealthCheck,
		useBedrockNative: a.useBedrockNative,
		useResponsesAPI:  a.useResponsesAPI,
		escalationName:   a.escalationName, // read-only after construction; used for the usage.Agent role tag
		skipPerms:        a.skipPerms,
		skipPermsFn:      a.skipPermsFn, // concurrency-safe by contract
		permModeFn:       a.permModeFn,  // concurrency-safe by contract (WithPermissionModeFunc)
		bgPermAsk:        a.bgPermAsk,
		safetyAsk:        a.safetyAsk, // concurrency-safe by contract (WithSafetyAsk)
		permStore:        a.permStore, // shared, but already designed for concurrent access (concurrent tool-call batches use it today)
		// permAsk deliberately NOT copied. It blocks synchronously on a
		// plain channel receive (readLineLabeled's <-respCh in cmd/milk)
		// with no context-awareness at all — a background job asking an
		// unattributed "Allow? [Y/n]" the user has no reason to expect
		// would hang forever waiting for a human who doesn't know to
		// answer it, permanently holding its Manager concurrency slot.
		// With permAsk nil, checkPermission denies cleanly instead of
		// asking: already-granted tools (via the shared permStore above,
		// or skipPerms) still work; anything else fails fast with a
		// tool-result error the model can react to, never hangs.
		// (RunBackgroundTask installs a context-aware ask instead when the
		// embedder supplied one via WithBackgroundPermissionAsk.)
		client: client,
		// tokenCmd/sigv4 deliberately NOT copied: they're convenience
		// pointers to the *foreground* client's auth wrappers, used only for
		// eager token pre-fetch and wiring the UI refresh callback — neither
		// is ever called on a background clone, and the wrappers actually
		// signing the clone's requests live inside backgroundClient's own
		// transport chain instead.
		memCfg:          a.memCfg,
		logContext:      a.logContext,
		mcpToolSet:      a.mcpToolSet,
		toolTimeout:     a.toolTimeout,
		limits:          a.limits,
		maxPayloadBytes: a.maxPayloadBytes,
		promptCaching:   a.promptCaching,
		postEditCommand: a.postEditCommand,
		// supportsVision is stable config (AgentConfig.Vision); without it the
		// clone's vision gate misfired — a background job with image parts
		// always took the "not configured for vision" drop branch, with a
		// notice that blamed the wrong configuration.
		supportsVision: a.supportsVision,
		// projectMapContext is stable config like supportsVision: without it
		// a background job would lose its pushed orientation block mid-task.
		projectMapContext: a.projectMapContext,
		// The window-derived project_map defaults are stable config too:
		// without them a background job's project_map calls fall back to the
		// historical constants instead of the parent's derived ones.
		projectMapBudgetFiles: a.projectMapBudgetFiles,
		projectMapBudgetChars: a.projectMapBudgetChars,
		// Resolve the memory-visibility consumer now: a background job is a
		// fork of the spawning agent and sees the same percepts it does
		// (issue #172).
		memCaller:    a.memoryCaller(),
		memCallerSet: true,
	}
}

// SideEffectingTool reports whether a tool call changes state outside the
// conversation (files, shell, network writes), as opposed to only reading.
func SideEffectingTool(name string) bool { return toolNeedsPermission(name) }

// toolNeedsPermission reports whether a tool requires user approval before execution.
// Read-only and internal tools are always permitted; side-effecting tools require a grant.
func toolNeedsPermission(name string) bool {
	switch name {
	case "bash", "write_file", "edit_file", "multiedit", "delete_file", "move_file", "web_fetch", "http_get", "http_request":
		return true
	}
	return false
}

// checkPermission returns true if the tool may proceed. It checks skipPerms,
// then bashAllowedPatterns (bash only, commandArg is its "command" argument —
// empty for every other tool), then the persistent store, then (if needed)
// asks the user interactively and persists the answer. denied is returned as
// a toolResult string when false.
func (a *Agent) checkPermission(tool, summary, commandArg string) (allowed bool, denied string) {
	if tool == "bash" && len(a.bashAllowedPatterns) > 0 && matchesBashPattern(commandArg, a.bashAllowedPatterns) {
		obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_grants",
			attribute.String("name", tool),
			attribute.String("source", "bash_allowed_pattern"),
		)
		obs.Inc(context.Background(), inferenceScope, "milk.tools.outcomes",
			attribute.String("name", tool),
			attribute.String("outcome", "granted"),
		)
		return true, ""
	}
	if a.skipPerms || (a.skipPermsFn != nil && a.skipPermsFn()) {
		obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_grants",
			attribute.String("name", tool), attribute.String("source", "skip_perms"))
		obs.Inc(context.Background(), inferenceScope, "milk.tools.outcomes",
			attribute.String("name", tool), attribute.String("outcome", "granted"))
		return true, ""
	}
	// Session allow-all/deny-all mode (issue #302): answered before the
	// grant store and before any prompt, so an allow-all turn never writes a
	// persistent grant and a deny-all turn never asks.
	if a.permModeFn != nil {
		if decided, allow := a.permModeFn(); decided {
			if allow {
				obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_grants",
					attribute.String("name", tool), attribute.String("source", "session_mode"))
				obs.Inc(context.Background(), inferenceScope, "milk.tools.outcomes",
					attribute.String("name", tool), attribute.String("outcome", "granted"))
				return true, ""
			}
			obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_denials",
				attribute.String("name", tool))
			obs.Inc(context.Background(), inferenceScope, "milk.tools.outcomes",
				attribute.String("name", tool), attribute.String("outcome", "denied"))
			return false, toolResult{Error: "tool " + tool + " was denied by user"}.String()
		}
	}
	if a.permStore != nil && a.permStore.IsAllowed(tool) {
		obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_grants",
			attribute.String("name", tool),
			attribute.String("source", "store"),
		)
		obs.Inc(context.Background(), inferenceScope, "milk.tools.outcomes",
			attribute.String("name", tool),
			attribute.String("outcome", "granted"),
		)
		return true, ""
	}
	if a.permAsk == nil {
		// Non-interactive mode: deny and surface a clear error.
		obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_denials",
			attribute.String("name", tool),
		)
		obs.Inc(context.Background(), inferenceScope, "milk.tools.outcomes",
			attribute.String("name", tool),
			attribute.String("outcome", "denied"),
		)
		return false, toolResult{Error: "tool " + tool + " requires permission — run interactively or enable skip-permissions"}.String()
	}
	if a.permAsk(tool, summary) {
		if a.permStore != nil {
			a.permStore.Allow(tool) //nolint:errcheck
		}
		obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_grants",
			attribute.String("name", tool),
			attribute.String("source", "interactive"),
		)
		return true, ""
	}
	obs.Inc(context.Background(), inferenceScope, "milk.tools.permission_denials",
		attribute.String("name", tool),
	)
	return false, toolResult{Error: "tool " + tool + " was denied by user"}.String()
}

// executeToolCalls dispatches all tool calls and appends the results to msgs.
// Always uses the structured OpenAI tool_calls wire format — the server's chat
// template renders it into the model-specific markup (<tool_call>, etc.) and
// wraps tool results in <tool_response> automatically.
// isMemoryReadTool returns true for memory tools whose results are injected into
// the local context and therefore subject to the byte-cap limit.
// hasToolNamed reports whether a built tool-schema list contains the named
// tool. Used to keep system-prompt mandates in lockstep with the tools the
// agent actually got (post filterTools/limits) — issue #172.
func hasToolNamed(tools []map[string]any, name string) bool {
	for _, t := range tools {
		if f, ok := t["function"].(map[string]any); ok {
			if n, ok := f["name"].(string); ok && n == name {
				return true
			}
		}
	}
	return false
}

func isMemoryReadTool(name string) bool {
	return name == "get_memory" || name == "list_memory"
}

// isSessionContextTool returns true for tools whose results can be very large
// (full session history) and must be capped before being stored in history.
func isSessionContextTool(name string) bool {
	return name == "get_session_context" || name == "search_signals" || name == "export_session"
}

const sessionContextResultMaxBytes = 8000 // ~2000 tokens, enough for recent context summary

// capToolResult truncates the output field of a toolResult JSON string so
// that the total content size stays within maxBytes.
// When maxBytes is 0 the result is returned unchanged.
func capToolResult(result string, maxBytes int) string {
	return capToolResultHint(result, maxBytes, "")
}

// toolResultCutHint says how to get at what a capped result omitted — a cut
// the model cannot recover from reads as "that is all there is" and sends it
// re-running the same command.
func toolResultCutHint(tool string) string {
	switch tool {
	case "read_file":
		return "use read_file with offset/limit to read the omitted lines"
	case "bash":
		return "re-run with head/tail/grep/sed -n to see the omitted part"
	case "project_map":
		return "narrow with path= or raise max_chars/max_files to see the omitted part"
	}
	return ""
}

// capToolResultHint is capToolResult with a recovery hint appended to the
// omission marker.
func capToolResultHint(result string, maxBytes int, hint string) string {
	if maxBytes <= 0 {
		return result
	}
	var r toolResult
	if err := json.Unmarshal([]byte(result), &r); err != nil || r.Output == "" {
		return result
	}
	if len(r.Output) <= maxBytes {
		return result
	}
	r.Output = truncateHeadAndTailHint(r.Output, maxBytes, hint)
	b, err := json.Marshal(r)
	if err != nil {
		return result
	}
	return string(b)
}

// truncateHeadAndTail keeps both the start and the end of s within maxBytes,
// with an omission marker in between, instead of a head-only cut. Shell,
// build, and test output typically carries its most important signal (an
// error, a failing assertion, an exit status) at the end — a head-only
// truncation silently drops exactly that.
func truncateHeadAndTail(s string, maxBytes int) string {
	return truncateHeadAndTailHint(s, maxBytes, "")
}

// truncateHeadAndTailHint is truncateHeadAndTail with an optional recovery
// hint inside the omission marker. The hint is dropped when it would eat a
// meaningful share of a small budget.
func truncateHeadAndTailHint(s string, maxBytes int, hint string) string {
	if len(s) <= maxBytes {
		return s
	}
	marker := fmt.Sprintf("\n... (%d bytes omitted) ...\n", len(s)-maxBytes)
	if hint != "" {
		if withHint := fmt.Sprintf("\n... (%d bytes omitted — %s) ...\n", len(s)-maxBytes, hint); len(withHint) <= maxBytes/8 {
			marker = withHint
		}
	}
	budget := maxBytes - len(marker)
	if budget <= 0 {
		return runeSafeHead(s, max(maxBytes, 0))
	}
	headLen := runeSafeLen(s, (budget+1)/2)
	tailLen := runeSafeTailLen(s, budget-headLen)
	return s[:headLen] + marker + s[len(s)-tailLen:]
}

// runeSafeHead returns the first n bytes of s, pulled back to the nearest
// preceding UTF-8 rune boundary so a multi-byte character is never split.
func runeSafeHead(s string, n int) string {
	return s[:runeSafeLen(s, n)]
}

// runeSafeLen pulls a candidate byte length back to the nearest preceding
// UTF-8 rune boundary within s.
func runeSafeLen(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return n
}

// runeSafeTailLen pulls a candidate tail length back (i.e. shrinks it) so
// that the resulting tail slice s[len(s)-n:] starts on a UTF-8 rune boundary.
func runeSafeTailLen(s string, n int) int {
	if n >= len(s) {
		return len(s)
	}
	start := len(s) - n
	for start < len(s) && !utf8.RuneStart(s[start]) {
		start++
	}
	return len(s) - start
}

// toolCallOutcome holds the result of executing one tool call.
type toolCallOutcome struct {
	msg      Message
	escalate bool
	reason   string
	// soft marks a corrective guidance result from the tool_search
	// interception (deferred-tool refusal, schema echo, tool_search
	// output): the tool never ran and the workspace world is unchanged,
	// so ADR-0062's cancel-on-failure must not treat it as a batch
	// failure. Found by the tool_search Phase 2 A/B: a guessed
	// delete_file refusal used to cancel the sibling tool_search call
	// that would have resolved it, sending the model into a retry loop.
	soft bool
	// workflowStart is set by the start_workflow tool — see WorkflowStartSignal.
	workflowStart *WorkflowStartSignal
	// images carries data: URIs from an MCP tool result (e.g. a screenshot);
	// executeToolCalls turns these into a synthetic follow-up user message,
	// since tool-role content must stay plain text on the OpenAI-compat wire.
	images []string
}

func (a *Agent) executeToolCalls(ctx context.Context, msgs []Message, toolCalls []toolCall, _ string, userPrompt string, out io.Writer, sess *session.Session, mem *memory.Store, reasoningContent string, pendingImages []ContentPart) ([]Message, []toolCallOutcome, error) {
	msgs = append(msgs, Message{Role: "assistant", ToolCalls: toolCalls, ReasoningContent: reasoningContent})

	// Pre-print tool hints and collect permission decisions synchronously (before
	// concurrent dispatch) so the TUI displays them in order and permission prompts
	// are not interleaved.
	denied := make([]string, len(toolCalls)) // non-empty = denied result for that index
	for i, tc := range toolCalls {
		if strings.HasPrefix(tc.Function.Name, "agent_") {
			continue // agent dispatcher handled below
		}
		activityNotify(ctx)() // tool start is real activity for the host's idle watchdog (issue #305)
		// The inline file diff is computed once: either the view callback
		// carries it (the host renders hint + diff itself) or it streams
		// below exactly as before.
		d := toolDiff(tc.Function.Name, tc.Function.Arguments)
		viewHandled := false
		if a.onToolCallView != nil {
			var argMap map[string]any
			json.Unmarshal([]byte(tc.Function.Arguments), &argMap) //nolint:errcheck
			viewHandled = a.onToolCallView(out, tc.ID, tc.Function.Name,
				toolArgSummary(argMap), tc.Function.Arguments, d,
				toolHintText(tc, a.termWidth))
		}
		if !viewHandled {
			printToolLine(out, tc, a.termWidth)
		}
		if a.onToolUse != nil {
			var argMap map[string]any
			json.Unmarshal([]byte(tc.Function.Arguments), &argMap) //nolint:errcheck
			a.onToolUse(tc.ID, tc.Function.Name, toolArgSummary(argMap), argMap)
		}
		args := tc.Function.Arguments
		if len(args) > 120 {
			args = args[:120] + "…"
		}
		a.logDebug("tool call", append([]any{"name", tc.Function.Name, "args", args, "agent", a.logRole(), "call_id", tc.ID}, sessionAttrs(sess)...)...)
		if !viewHandled && d != "" {
			fmt.Fprint(out, d)
		}
		if toolNeedsPermission(tc.Function.Name) {
			var argMap map[string]any
			json.Unmarshal([]byte(tc.Function.Arguments), &argMap) //nolint:errcheck
			summary := toolArgSummary(argMap)
			commandArg, _ := argMap["command"].(string)
			if ok, d := a.checkPermission(tc.Function.Name, summary, commandArg); !ok {
				denied[i] = d
			}
		}
	}

	// Dispatch the batch under the barrier model (ADR-0062): consecutive
	// pure-read calls run concurrently, every other call is a barrier executed
	// in order, and a failed mutating barrier (write/bash) cancels the rest of
	// the batch. Results are stored in order via a pre-sized slice so messages
	// are appended in the original call order.
	outcomes := a.dispatchBatch(ctx, toolCalls, denied, userPrompt, out, sess, mem, pendingImages)
	activityNotify(ctx)() // tool end (batch done) — same liveness signal (issue #305)

	if a.onToolResult != nil || a.onToolCallDone != nil {
		for i, tc := range toolCalls {
			if strings.HasPrefix(tc.Function.Name, "agent_") {
				continue
			}
			isErr := toolCallFailed(tc.Function.Name, outcomes[i].msg.Content)
			if a.onToolResult != nil {
				a.onToolResult(tc.ID, tc.Function.Name, outcomes[i].msg.Content, isErr)
			}
			if a.onToolCallDone != nil {
				a.onToolCallDone(out, tc.ID, outcomes[i].msg.Content, isErr)
			}
		}
	}

	// Try-best loop detection: record each tool call and its result.
	if a.tryBest != nil {
		for i, tc := range toolCalls {
			if strings.HasPrefix(tc.Function.Name, "agent_") {
				continue
			}
			exitOK := !toolCallFailed(tc.Function.Name, outcomes[i].msg.Content)
			if v := a.tryBest.RecordToolCall(tc.Function.Name, tc.Function.Arguments, outcomes[i].msg.Content, exitOK); v != nil {
				// Inject a recovery nudge as a system message.
				nudge := fmt.Sprintf(`<system-reminder>
Try-best loop detected: %s. You MUST stop repeating this action and try a completely different approach.
</system-reminder>`, v.Message)
				msgs = append(msgs, Message{Role: "user", Content: nudge})
			}
		}
		if v := a.tryBest.CheckActionStreak(); v != nil {
			nudge := fmt.Sprintf(`<system-reminder>
Action streak detected: %s. You are stuck in a non-progressing loop. Stop and try a different strategy, or explain the blocker to the user.
</system-reminder>`, v.Message)
			msgs = append(msgs, Message{Role: "user", Content: nudge})
		}
	}

	// Collect results in order; stop on first escalation signal.
	for i, outcome := range outcomes {
		msgs = append(msgs, outcome.msg)
		if len(outcome.images) > 0 {
			if a.supportsVision {
				parts := make([]ContentPart, 0, len(outcome.images)+1)
				parts = append(parts, ContentPart{Type: "text", Text: fmt.Sprintf("[image result from tool %q]", toolCalls[i].Function.Name)})
				for _, img := range outcome.images {
					// Tool images (MCP screenshots) bypass attach-time
					// preparation; shrink them here so one full-page capture
					// cannot dominate the request for the rest of the turn.
					if shrunk, note := imageprep.ShrinkDataURI(img); note != "" {
						a.logDebugCtx(ctx, "tool image shrunk", "tool", toolCalls[i].Function.Name, "detail", note)
						img = shrunk
					}
					parts = append(parts, ContentPart{Type: "image_url", ImageURL: &ImageURLPart{URL: img}})
				}
				msgs = append(msgs, Message{Role: "user", ContentParts: parts})
			} else {
				msgs = append(msgs, Message{Role: "user", Content: fmt.Sprintf(
					"<system-reminder>Tool %q returned an image, but this agent (%s) is not configured for vision input — the image was dropped. Set \"vision\": true on its entry in %s if the model actually supports image input, or switch to a vision-capable agent to view it.</system-reminder>",
					toolCalls[i].Function.Name, a.model, config.ConfigPathLabel())})
			}
		}
		if outcome.escalate {
			return msgs, outcomes, &EscalationSignal{Reason: outcome.reason}
		}
		if outcome.workflowStart != nil {
			return msgs, outcomes, outcome.workflowStart
		}
	}
	return msgs, outcomes, nil
}

// isReadOnlyTool reports whether a tool call cannot change any state the
// loop detectors care about — the single read/write classification the
// duplicate-tool-call detector and the ADR-0062 barrier model share (issue
// #256: the detector's old four-name exemption list flagged legitimate
// re-checks of get_session_context/find_files/bash_output as loops). A tool
// absent from this list is state-capable and may be loop evidence.
func isReadOnlyTool(name string) bool {
	switch name {
	case "read_file", "list_dir", "grep", "find_files", "bash_output",
		"project_map", "web_fetch", "open_file", "get_memory", "list_memory",
		"get_session_context", "get_context_stats", "get_metrics",
		"search_signals", "list_tasks", "status_background_agent",
		"wait_background_agent", "milk_config_help", "current_need",
		"tool_search":
		return true
	}
	return false
}

// isParallelSafeTool reports whether a tool call is pure-read and therefore
// safe to run concurrently with other reads in the same batch (ADR-0062):
// the read-only set minus network, GUI and blocking reads. Anything else —
// writes, shell, orchestration, memory writes, MCP tools — is a barrier
// executed alone, in order.
func isParallelSafeTool(name string) bool {
	switch name {
	case "web_fetch", "open_file", "current_need",
		"status_background_agent", "wait_background_agent":
		return false
	}
	return isReadOnlyTool(name)
}

// isCancellingTool reports whether a failed call aborts the rest of the batch
// (ADR-0062): after a failed write or shell command, later calls would build
// on state that never materialised, so they are skipped with an explanatory
// result instead of running against the wrong world.
func isCancellingTool(name string) bool {
	switch name {
	case "bash", "write_file", "edit_file", "multiedit", "delete_file", "move_file":
		return true
	}
	return false
}

// toolCallFailed reports whether a tool call failed. For bash the exit code
// is the single signal (issue #271, ADR-0062's update): stderr on an exit-0
// run is informational (grep's "binary file matches", compiler and git
// notices) and is not a failure, so the result's Error field must not decide
// it there — runBash reports launch failures, timeouts and kills as exit
// code -1 instead. Every other tool fails on isToolError: their Error field
// is a genuine failure. Whether a failure *cancels* the rest of the batch is
// a separate question answered by isCancellingTool at the call site. grep's
// "no matches" exit code 1 is deliberately not covered — grep is a read and
// never a cancelling barrier.
func toolCallFailed(name, result string) bool {
	if name == "bash" {
		var r toolResult
		if json.Unmarshal([]byte(result), &r) != nil {
			return false
		}
		return r.ExitCode != 0
	}
	return isToolError(result)
}

// dispatchBatch executes a batch of tool calls under the barrier model
// (ADR-0062). Consecutive parallel-safe reads run concurrently; every other
// call is a barrier executed alone and in order; a failed mutating barrier
// cancels the remaining calls. Outcomes land at their original index so the
// caller's message order is preserved.
func (a *Agent) dispatchBatch(ctx context.Context, toolCalls []toolCall, denied []string, userPrompt string, out io.Writer, sess *session.Session, mem *memory.Store, pendingImages []ContentPart) []toolCallOutcome {
	outcomes := make([]toolCallOutcome, len(toolCalls))
	i := 0
	for i < len(toolCalls) {
		// Collect a run of consecutive pure-read calls and run them together.
		j := i
		for j < len(toolCalls) && isParallelSafeTool(toolCalls[j].Function.Name) {
			j++
		}
		if j > i {
			var wg sync.WaitGroup
			for k := i; k < j; k++ {
				a.noteToolUsed(toolCalls[k].Function.Name) // feeds the prune layer (issue #236)
				wg.Add(1)
				go func(k int) {
					defer wg.Done()
					outcomes[k] = a.dispatchOneTool(ctx, toolCalls[k], k, denied[k], userPrompt, out, sess, mem, pendingImages)
				}(k)
			}
			wg.Wait()
			i = j
			if i >= len(toolCalls) {
				break
			}
		}
		// Barrier call: executed alone, in order.
		tc := toolCalls[i]
		a.noteToolUsed(tc.Function.Name)
		outcomes[i] = a.dispatchOneTool(ctx, tc, i, denied[i], userPrompt, out, sess, mem, pendingImages)
		// Soft corrective guidance (tool_search refusals/echoes) never
		// mutates the world and must not cancel siblings — only real
		// failures of mutating barriers do (ADR-0062).
		if isCancellingTool(tc.Function.Name) && !outcomes[i].soft && toolCallFailed(tc.Function.Name, outcomes[i].msg.Content) {
			skip := toolResult{Error: fmt.Sprintf("skipped: %s failed earlier in this batch, so this call was cancelled", tc.Function.Name)}.String()
			for k := i + 1; k < len(toolCalls); k++ {
				outcomes[k] = toolCallOutcome{msg: Message{Role: "tool", Content: skip, ToolCallID: toolCalls[k].ID}}
			}
			break
		}
		i++
	}
	return outcomes
}

// runAskUser implements the ask_user tool (issue #249): the agent's one way
// to ask the human a clarifying question mid-turn. The question goes through
// the host's question race (ADR-0052's ask layer with a question instead of a
// permission) — direct input, remote oversight, and, in unattended contexts,
// the timed "no answer" at the deadline. Unwired (non-interactive embedders)
// the tool fails with a clear error, exactly like open_file. An unanswered
// question is returned as guidance, never as an error — the model must be
// able to continue on its own judgment rather than retry the call.
func (a *Agent) runAskUser(ctx context.Context, tc toolCall) toolCallOutcome {
	fail := func(err string) toolCallOutcome {
		return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: err}.String(), ToolCallID: tc.ID}}
	}
	var args struct {
		Question string   `json:"question"`
		Options  []string `json:"options"`
	}
	if err := json.Unmarshal([]byte(tc.Function.Arguments), &args); err != nil {
		return fail("invalid arguments: " + err.Error())
	}
	if strings.TrimSpace(args.Question) == "" {
		return fail("question must not be empty")
	}

	var answer string
	var answered bool
	if a.jobID != "" || a.workflowRole {
		// Unattended (background job, workflow step): the bounded ask —
		// every surface plus the timed answer, never the open-ended
		// foreground prompt (mirrors AsWorkflowExecutor's permAsk remap).
		if a.bgUserAsk == nil {
			return fail("ask_user is not available in this context (no ask surface for unattended work)")
		}
		answer, answered = a.bgUserAsk(ctx, a.jobID, args.Question, args.Options)
	} else {
		if a.userAsk == nil {
			return fail("ask_user is only available in interactive sessions (no ask surface is wired here)")
		}
		answer, answered = a.userAsk(ctx, args.Question, args.Options)
	}

	switch {
	case ctx.Err() != nil:
		return fail("ask_user cancelled: " + ctx.Err().Error())
	case answered:
		return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Output: answer}.String(), ToolCallID: tc.ID}}
	default:
		out := "Nobody answered the question (the ask surfaces were silent or the timed answer applied)."
		if len(args.Options) > 0 {
			out += fmt.Sprintf(" The options were: %s.", strings.Join(args.Options, " / "))
		}
		out += " Proceed on your own best judgment; do not ask again in this turn."
		return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Output: out}.String(), ToolCallID: tc.ID}}
	}
}

// dispatchOneTool executes a single tool call and returns its outcome.
// deniedResult is non-empty when checkPermission already rejected the tool.
// pendingImages, when non-empty, are forwarded to an agent_<name> tool-agent
// call — see the "not vision-configured but has tool-agents" branch in Run.
func (a *Agent) dispatchOneTool(ctx context.Context, tc toolCall, _ int, deniedResult string, userPrompt string, out io.Writer, sess *session.Session, mem *memory.Store, pendingImages []ContentPart) toolCallOutcome {
	// Zero-LLM replay (--replay): every call in a replayed turn is answered
	// from the recorded trail — the real tool never runs, so re-recording a
	// clip has no side effects. Soft: the result is simulated, so it must
	// not cancel batch siblings or feed the duplicate/doom trackers (which
	// would suppress repeats the recording contains and desync the iterator).
	if it := a.replayIt; it != nil {
		res, ok := it.Next(tc.Function.Name)
		if !ok {
			res = "[replay: no recorded result for " + tc.Function.Name + "]"
		}
		return toolCallOutcome{msg: Message{Role: "tool", Content: res, ToolCallID: tc.ID}, soft: true}
	}
	// Deferred-tool interception (issue #480): tool_search itself, un-loaded
	// deferred tools, and guess-safe validation failures are answered here.
	// Scoped by the turn's toolSearchRuntime (withToolSearch in Run) —
	// background jobs, tool-agent runners and stateless dispatch never carry
	// one, so their dispatch is untouched.
	if rt := toolSearchFromContext(ctx); rt != nil {
		if outcome, handled := a.interceptToolSearch(ctx, rt, tc); handled {
			return outcome
		}
	}
	// Per-tool context: inherits turn cancellation and adds optional per-tool timeout.
	toolCtx := ctx
	if a.toolTimeout > 0 {
		var cancel context.CancelFunc
		toolCtx, cancel = context.WithTimeout(ctx, a.toolTimeout)
		defer cancel()
	}

	// Agent tool dispatchers run through the parent ctx (they handle their own timeouts).
	if strings.HasPrefix(tc.Function.Name, "agent_") && a.toolAgentDispatcher != nil {
		var reqArgs struct {
			Request string `json:"request"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &reqArgs) //nolint:errcheck
		agentName, ok := ResolveAgentToolName(a.toolAgentEntries, tc.Function.Name)
		if !ok {
			// Defensive fallback: sanitiseAgentToolName wasn't matched against any
			// known entry (e.g. stale tool list). Strip the prefix as a best guess
			// rather than failing outright — the dispatcher will report "not found"
			// if this guess is wrong too.
			agentName = tc.Function.Name[len("agent_"):]
		}
		fmt.Fprintf(out, "\n%s\n", ansi.Dim(fmt.Sprintf("» calling agent %s…", agentName)))
		result, err := a.toolAgentDispatcher(ctx, agentName, reqArgs.Request, pendingImages, out)
		if err != nil {
			obs.Inc(ctx, inferenceScope, "milk.tools.tool_agent_errors",
				attribute.String("agent", agentName),
			)
			result = toolResult{Error: err.Error()}.String()
		} else {
			result = toolResult{Output: result}.String()
		}
		obs.Inc(ctx, inferenceScope, "milk.tools.tool_agent_calls",
			attribute.String("agent", agentName),
		)
		return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}}
	}

	// spawn_background_agent (ADR-0043): Spawn returns immediately — the job
	// runs under the Manager's own long-lived context, not this call's ctx,
	// so it survives past this turn ending. See Manager's doc comment.
	if tc.Function.Name == "spawn_background_agent" && a.backgroundManager != nil {
		var args struct {
			Task        string `json:"task"`
			Label       string `json:"label"`
			FullContext bool   `json:"full_context"`
			Agent       string `json:"agent"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &args) //nolint:errcheck
		runner := a
		runnerModel := a.model
		onWhom := ""
		if peer := strings.TrimSpace(args.Agent); peer != "" && !strings.EqualFold(peer, a.selfName) {
			name := ""
			for _, n := range a.backgroundPeerNames() {
				if strings.EqualFold(n, peer) {
					name = n
					break
				}
			}
			if name == "" {
				msg := fmt.Sprintf("agent %q is not available for background jobs (available: %s)", peer, strings.Join(a.backgroundPeerNames(), ", "))
				return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: msg}.String(), ToolCallID: tc.ID}}
			}
			pa, err := a.bgAgentResolver(ctx, name)
			if err != nil || pa == nil {
				if err == nil {
					err = fmt.Errorf("not inference-server-backed")
				}
				msg := fmt.Sprintf("cannot start a background job on agent %q: %v", name, err)
				return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: msg}.String(), ToolCallID: tc.ID}}
			}
			runner, runnerModel, onWhom = pa, pa.model, " on "+name
		}
		cwd := ""
		var contextSummary string
		if sess != nil {
			cwd = sess.CWD
			if args.FullContext {
				contextSummary = sess.LastLocalSummary
			}
		}
		role := agentRoleForMetrics(a.escalationName)
		job := a.backgroundManager.Spawn(args.Label, args.Task, role, runnerModel,
			func(jobCtx context.Context, jobID string, jobOut io.Writer) (string, session.TokenUsage, error) {
				return runner.runBackgroundTaskWithRetry(jobCtx, jobID, a.backgroundManager.Inbox(jobID), cwd, args.Task, contextSummary, jobOut, mem)
			})
		result := toolResult{Output: fmt.Sprintf("Spawned background agent %s%s (%q). You will be notified when it completes.", job.ID, onWhom, args.Label)}.String()
		return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}}
	}

	// status/wait/send_background_agent (issue #250): the rest of the
	// spawn_background_agent lifecycle toolkit — checking on a job, blocking
	// on its result, delivering follow-up input. Gated identically to
	// spawn/cancel (schema only when a.backgroundManager is set, never in a
	// background job's own tool list).
	if tc.Function.Name == "status_background_agent" && a.backgroundManager != nil {
		var args struct {
			JobID string `json:"job_id"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &args) //nolint:errcheck
		out, err := a.describeBackgroundJobs(args.JobID)
		if err != nil {
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: err.Error()}.String(), ToolCallID: tc.ID}}
		}
		return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Output: out}.String(), ToolCallID: tc.ID}}
	}

	if tc.Function.Name == "wait_background_agent" && a.backgroundManager != nil {
		var args struct {
			JobID       string  `json:"job_id"`
			TimeoutSecs float64 `json:"timeout_secs"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &args) //nolint:errcheck
		d := time.Duration(args.TimeoutSecs * float64(time.Second))
		if args.TimeoutSecs <= 0 {
			d = defaultWaitBackgroundAgentTimeout
		}
		if d > maxWaitBackgroundAgentTimeout {
			d = maxWaitBackgroundAgentTimeout
		}
		wctx, cancelWait := context.WithTimeout(toolCtx, d)
		job, err := a.backgroundManager.Wait(wctx, args.JobID)
		cancelWait()
		switch {
		case err != nil:
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: err.Error()}.String(), ToolCallID: tc.ID}}
		case job.Status == JobRunning:
			out := fmt.Sprintf("Background agent %s (%q) is still running after %s. Do not call wait_background_agent again immediately — you will be notified when it completes; carry on with other work meanwhile.", job.ID, job.Label, d)
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Output: out}.String(), ToolCallID: tc.ID}}
		case job.Err != nil:
			msg := fmt.Sprintf("background agent %s (%q) failed: %v", job.ID, job.Label, job.Err)
			if job.Result != "" {
				msg += "\npartial result before the failure:\n" + job.Result
			}
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: msg}.String(), ToolCallID: tc.ID}}
		default:
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Output: job.Result}.String(), ToolCallID: tc.ID}}
		}
	}

	if tc.Function.Name == "send_background_agent" && a.backgroundManager != nil {
		var args struct {
			JobID   string `json:"job_id"`
			Message string `json:"message"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &args) //nolint:errcheck
		if strings.TrimSpace(args.Message) == "" {
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: "message must not be empty"}.String(), ToolCallID: tc.ID}}
		}
		switch err := a.backgroundManager.Send(args.JobID, args.Message); {
		case err == nil:
			out := fmt.Sprintf("Delivered your input to background agent %s. It reaches the job at its next step; you do not need to repeat it.", args.JobID)
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Output: out}.String(), ToolCallID: tc.ID}}
		case errors.Is(err, ErrJobFinished):
			msg := fmt.Sprintf("background agent %s has already finished — input cannot be delivered. If it needs the correction, spawn a new job with spawn_background_agent.", args.JobID)
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: msg}.String(), ToolCallID: tc.ID}}
		default:
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: err.Error()}.String(), ToolCallID: tc.ID}}
		}
	}

	// cancel_background_agent: the model-facing counterpart to the human-only
	// /bg stop command (see cancelBackgroundAgentSchema's doc comment).
	if tc.Function.Name == "cancel_background_agent" && a.backgroundManager != nil {
		var args struct {
			JobID string `json:"job_id"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &args) //nolint:errcheck
		var result string
		if a.backgroundManager.Cancel(args.JobID) {
			result = toolResult{Output: fmt.Sprintf("Cancelled background agent %s.", args.JobID)}.String()
		} else {
			result = toolResult{Error: fmt.Sprintf("no running background agent with ID %q (already finished, or never existed)", args.JobID)}.String()
		}
		return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}}
	}

	// start_workflow: can't act itself (no access to the bubbletea model that
	// actually launches a workflow — see WorkflowStartSignal's doc comment),
	// so it validates what it can locally (name resolves in the registry,
	// task non-empty) and returns a signal for cmd/milk's dispatch layer to
	// act on, rather than a plain tool result. A bad name/empty task is
	// still reported as an ordinary tool-result error, not a signal — the
	// model can see that immediately and retry in the same turn.
	if tc.Function.Name == "start_workflow" {
		var args struct {
			Name  string            `json:"name"`
			Task  string            `json:"task"`
			Roles map[string]string `json:"roles"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &args) //nolint:errcheck
		reg, regErrs := workflow.LoadRegistry()
		for _, e := range regErrs {
			obs.Warn("start_workflow: registry load error", "err", e.Error())
		}
		def, ok := reg.Lookup(args.Name)
		if !ok {
			result := toolResult{Error: fmt.Sprintf("unknown workflow %q — available: %s", args.Name, strings.Join(reg.Names(), ", "))}.String()
			return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}}
		}
		if strings.TrimSpace(args.Task) == "" {
			result := toolResult{Error: "task must not be empty"}.String()
			return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}}
		}
		roles := make(map[string]string, len(def.Roles))
		for _, role := range def.Roles {
			if v, ok := args.Roles[role]; ok && strings.TrimSpace(v) != "" {
				roles[role] = v
			} else {
				roles[role] = workflow.AliasEscalation
			}
		}
		result := toolResult{Output: fmt.Sprintf("Starting workflow %q.", def.Name)}.String()
		return toolCallOutcome{
			msg:           Message{Role: "tool", Content: result, ToolCallID: tc.ID},
			workflowStart: &WorkflowStartSignal{Name: def.Name, Task: args.Task, Roles: roles},
		}
	}

	// Pre-checked: permission was already denied before dispatch.
	if deniedResult != "" {
		return toolCallOutcome{msg: Message{Role: "tool", Content: deniedResult, ToolCallID: tc.ID}}
	}

	if tc.Function.Name == "ask_user" {
		return a.runAskUser(toolCtx, tc)
	}

	if tc.Function.Name == "open_file" {
		var openArgs struct {
			Path string `json:"path"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &openArgs) //nolint:errcheck
		if sess != nil {
			openArgs.Path = resolvePath(openArgs.Path, sess.CWD)
		}
		if a.onOpenFile == nil {
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: "open_file is only available in interactive (TUI) mode"}.String(), ToolCallID: tc.ID}}
		}
		if err := a.onOpenFile(openArgs.Path); err != nil {
			return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Error: err.Error()}.String(), ToolCallID: tc.ID}}
		}
		return toolCallOutcome{msg: Message{Role: "tool", Content: toolResult{Output: "file opened"}.String(), ToolCallID: tc.ID}}
	}

	// MCP tools dispatched before built-ins.
	if a.mcpToolSet != nil {
		if mcpResult, images, ok := a.mcpToolSet.Dispatch(toolCtx, tc.Function.Name, tc.Function.Arguments); ok {
			agentRole := agentRoleForMetrics(a.escalationName)
			obs.Inc(toolCtx, inferenceScope, "milk.tools.calls",
				attribute.String("name", tc.Function.Name),
				attribute.String("agent", agentRole),
			)
			obs.Inc(toolCtx, inferenceScope, "milk.tools.outcomes",
				attribute.String("name", tc.Function.Name),
				attribute.String("outcome", "mcp"),
			)
			return toolCallOutcome{msg: Message{Role: "tool", Content: mcpResult, ToolCallID: tc.ID}, images: images}
		}
	}

	toolStart := time.Now()
	toolArgs := tc.Function.Arguments
	if tc.Function.Name == "record_memory" && memory.UserAskedToRemember(userPrompt) {
		// The user explicitly asked to keep something: what the agent records
		// this turn is user-stated whatever producer it passed, so it graduates
		// to global memory and is visible to the next session.
		toolArgs = memory.ForceUserProducer(toolArgs)
	}
	result, escalate := dispatchTool(toolCtx, tc.Function.Name, toolArgs, sess, mem, a.memoryCaller(), a.otelDir, a.taskStore)

	// Surface per-tool timeout as a clear error message.
	if toolCtx.Err() != nil && result == "" {
		result = toolResult{Error: fmt.Sprintf("tool %q timed out after %s", tc.Function.Name, a.toolTimeout)}.String()
	}

	// Post-edit check (toolset-review G2): run the configured command after a
	// successful edit_file/write_file and append its output to the result.
	postEditCWD := ""
	if sess != nil {
		postEditCWD = sess.CWD
	}
	result = a.postEditCheck(tc.Function.Name, result, postEditCWD)

	toolElapsed := time.Since(toolStart)
	a.logDebug("tool result", append([]any{
		"name", tc.Function.Name, "call_id", tc.ID, "agent", a.logRole(),
		"elapsed_ms", toolElapsed.Milliseconds(), "result_bytes", len(result),
		"result_head", logSnippet(result, toolResultLogHead),
	}, sessionAttrs(sess)...)...)
	agentRole := agentRoleForMetrics(a.escalationName)
	obs.Inc(ctx, inferenceScope, "milk.tools.calls",
		attribute.String("name", tc.Function.Name),
		attribute.String("agent", agentRole),
	)
	obs.Inc(ctx, inferenceScope, "milk.tools.outcomes",
		attribute.String("name", tc.Function.Name),
		attribute.String("outcome", "executed"),
	)
	obs.RecordDuration(ctx, inferenceScope, "milk.tools.latency_ms", toolElapsed,
		attribute.String("name", tc.Function.Name),
	)

	if escalate {
		var escalateArgs struct {
			Reason string `json:"reason"`
		}
		json.Unmarshal([]byte(tc.Function.Arguments), &escalateArgs) //nolint:errcheck
		obs.Inc(ctx, inferenceScope, "milk.router.escalation_signals",
			attribute.String("reason", "explicit_tool_call"),
		)
		if sess != nil {
			obs.Inc(ctx, inferenceScope, "milk.session.transitions",
				attribute.String("from", string(sess.State)),
				attribute.String("to", string(session.StateEscalationWaiting)),
			)
		}
		return toolCallOutcome{
			msg:      Message{Role: "tool", Content: result, ToolCallID: tc.ID},
			escalate: true,
			reason:   escalateArgs.Reason,
		}
	}

	switch {
	case isMemoryReadTool(tc.Function.Name):
		if a.memCfg.RelevanceGateEnabled && tc.Function.Name == "list_memory" && mem != nil {
			result = memory.DispatchListMemoryFiltered(ctx, mem, tc.Function.Arguments, userPrompt, a.memoryCaller())
		}
		result = capToolResult(result, a.memCfg.ResultMaxBytes)
	case isSessionContextTool(tc.Function.Name):
		result = capToolResult(result, sessionContextResultMaxBytes)
	default:
		// Every other tool (bash, read_file, …) has no cap of its own — a
		// single verbose shell/build/test output can otherwise dominate a
		// turn's payload well before the payload-size trim loop ever runs.
		hint := toolResultCutHint(tc.Function.Name)
		if path := spillToolOutput(a.memCfg.ToolOutputDir, tc.Function.Name, tc.ID, result, a.memCfg.ToolResultMaxBytes); path != "" {
			hint = spillCutHint(path)
		}
		result = capToolResultHint(result, a.memCfg.ToolResultMaxBytes, hint)
	}
	return toolCallOutcome{msg: Message{Role: "tool", Content: result, ToolCallID: tc.ID}}
}

// toolHintText renders the one-line dim tool-usage hint exactly as
// printToolLine would stream it (the framed bytes: leading newline, the dim
// "» name: summary" line, trailing newline). Hosts that take over a call's
// rendering (onToolCallView) receive this so a non-main buffer — a workflow
// step's live view — can forward the identical line the stream would have
// carried.
func toolHintText(tc toolCall, termWidth int) string {
	var sb strings.Builder
	var args map[string]any
	json.Unmarshal([]byte(tc.Function.Arguments), &args) //nolint:errcheck
	summary := toolArgSummary(args)
	if summary != "" {
		prefix := "» " + tc.Function.Name + ": "
		if termWidth > 0 {
			maxSummary := termWidth - len(prefix) - 4 // 4 = margin
			if maxSummary < 10 {
				maxSummary = 10
			}
			runes := []rune(summary)
			if len(runes) > maxSummary {
				summary = string(runes[:maxSummary-1]) + "…"
			}
		}
		fmt.Fprintf(&sb, "\n%s\n", ansi.Dim("» "+tc.Function.Name+": "+summary))
	} else {
		fmt.Fprintf(&sb, "\n%s\n", ansi.Dim("» "+tc.Function.Name))
	}
	return sb.String()
}

// printToolLine writes a one-line dim tool-usage hint to out before a tool is
// dispatched, mirroring what Claude shows for permission requests.
// Format:  » <name>: <short summary of key argument>
// termWidth is the current terminal width (0 = no truncation).
func printToolLine(out io.Writer, tc toolCall, termWidth int) {
	fmt.Fprint(out, toolHintText(tc, termWidth))
}

// toolDiff returns a colored inline diff string for edit_file and write_file
// tool calls. Returns "" for all other tools or when no diff is available.
func toolDiff(name, argsJSON string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil {
		return ""
	}
	switch name {
	case "edit_file":
		path, _ := args["path"].(string)
		oldStr, _ := args["old_string"].(string)
		newStr, _ := args["new_string"].(string)
		if path == "" || oldStr == "" {
			return ""
		}
		return diff.ForEdit(path, oldStr, newStr, 3)
	case "write_file":
		path, _ := args["path"].(string)
		content, _ := args["content"].(string)
		if path == "" {
			return ""
		}
		return diff.ForWrite(path, content, 3)
	}
	return ""
}

// summarizeToolTrail builds a fallback assistant message for a turn that
// ended without a real final response: a compact digest of the tool calls
// and their results accumulated in msgs across the whole turn (all
// iterations of Run's tool loop), followed by resp (any reasoning text
// already folded in by streamCompletion) if non-empty. Returns resp
// unchanged when the turn made no tool calls at all — a genuinely empty,
// non-erroring response with nothing to summarize.
func summarizeToolTrail(msgs []Message, resp string) string {
	return summarizeToolTrailWithHeader(msgs, resp, noFinalSummaryTrailHeader)
}

const (
	noFinalSummaryTrailHeader    = "[turn ended without a final summary — tool activity this turn:]"
	unparsedToolCallTrailHeader  = "[turn ended on a tool call the server failed to deliver — tool activity before it:]"
	unparsedToolCallNoActionNote = "[the model's tool call was not delivered by the server and nothing was executed this turn]"
	maxToolTrailChars            = 6000
)

// summarizeToolTrailWithHeader is summarizeToolTrail with a caller-chosen
// header. The trail is capped at maxToolTrailChars, keeping the most recent
// entries: a very long turn would otherwise persist tens of KB into history.
func summarizeToolTrailWithHeader(msgs []Message, resp, header string) string {
	var entries []string
	for _, m := range msgs {
		switch {
		case m.Role == "assistant" && len(m.ToolCalls) > 0:
			for _, tc := range m.ToolCalls {
				args := tc.Function.Arguments
				if len(args) > 200 {
					args = args[:200] + "…"
				}
				entries = append(entries, fmt.Sprintf("- %s(%s)\n", tc.Function.Name, args))
			}
		case m.Role == "tool" && m.Content != "":
			content := m.Content
			if len(content) > 300 {
				content = content[:300] + "…"
			}
			entries = append(entries, fmt.Sprintf("  → %s\n", content))
		}
	}
	if len(entries) == 0 {
		return resp
	}
	keep, size := len(entries), 0
	for keep > 0 && size+len(entries[keep-1]) <= maxToolTrailChars {
		keep--
		size += len(entries[keep])
	}
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("\n")
	if keep > 0 {
		fmt.Fprintf(&b, "(%d earlier entries omitted)\n", keep)
	}
	for _, e := range entries[keep:] {
		b.WriteString(e)
	}
	if resp != "" {
		b.WriteString("\n[reasoning at cutoff:]\n")
		b.WriteString(resp)
	}
	return b.String()
}

// resetExecutedKeysAfterStateChange forgets every earlier call once a batch
// may have changed the world, keeping only that batch's own tracked keys. A
// repeat is evidence of a stuck loop only while nothing changed in between:
// a verification command (go build, go test, git diff, cat) re-run after an
// edit is the normal edit-verify cycle, and flagging it used to trigger loop
// recovery mid-turn.
//
// State changes through bash count the same as file edits (issue #256): the
// command's effects are opaque, so any bash call may have changed the world
// (git checkout, gh pr merge, git pull, …) and a legitimate re-check batch
// repeated across it must not read as a loop. The safe direction: an
// unclassifiable bash resets the memory, so a genuine bash-only loop is
// caught by the doom-loop gate (3 identical consecutive batches) and the
// try-best tracker instead. The batch's own keys stay so that re-issuing the
// same call immediately is still caught.
func resetExecutedKeysAfterStateChange(executedKeys map[string]bool, readOnlyCounts map[string]int, toolCalls []toolCall, outcomes []toolCallOutcome) {
	mutated := false
	for i, tc := range toolCalls {
		if i < len(outcomes) && outcomes[i].soft {
			continue // held/corrective: the tool never ran, nothing changed
		}
		switch tc.Function.Name {
		case "edit_file", "multiedit", "write_file", "delete_file", "move_file", "bash":
			mutated = true
		}
	}
	if !mutated {
		return
	}
	clear(executedKeys)
	clear(readOnlyCounts)
	for i, tc := range toolCalls {
		if i < len(outcomes) && outcomes[i].soft {
			continue // a held call is not "already executed with these args"
		}
		if isReadOnlyTool(tc.Function.Name) {
			continue
		}
		executedKeys[tc.Function.Name+"\x00"+tc.Function.Arguments] = true
	}
}

// Returns the full string — truncation and dim-wrapping are done at the call site.

func toolArgSummary(args map[string]any) string {
	for _, key := range []string{"command", "path", "file_path", "url", "query", "pattern", "reason", "content"} {
		if v, ok := args[key].(string); ok && v != "" {
			// Shape, not length: summaries feed one-row surfaces only —
			// the `» hint line, oversight notifications, and (via the
			// view callback) the TUI's fold header. A multi-line command
			// (heredoc) must not produce a multi-line summary; the TUI
			// contract is documented on cmd/milk's flattenSummary.
			return flattenSummary(v)
		}
	}
	return ""
}

// flattenSummary collapses embedded newlines into spaces (one-row summaries;
// the cmd/milk twin carries the full contract comment).
func flattenSummary(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.ReplaceAll(s, "\n", " ")
}

// dropOldestDroppableUnit removes the oldest droppable content from msgs for
// the payload-size trim below and reports whether anything was removed.
//
// Two phases, chosen by how many "user"-role messages remain:
//   - More than one: a prior turn exists before the current one (session
//     history is always clean [user, assistant] pairs — tool-call internals
//     are never persisted across turns). Drop the oldest one whole, from its
//     user message up to (not including) the next one.
//   - Exactly one (only the current turn's own starting user message is
//     left): drop the oldest assistant message after it together with
//     every "tool"-role message immediately following that assistant
//     message (its tool results), as one atomic group.
//
// Either way, the system prompt (index 0) and the current turn's own user
// message — protectedIdx, always runToolLoop's userMsgIdx — are never
// touched. This matters for two independent reasons:
//
//  1. A turn's own tool-loop can easily be the only content left once prior
//     history is exhausted (a background job's turn — ADR-0043 — starts
//     with nothing else), and it has only one user message total. An
//     earlier version of this trim assumed it could always find a
//     "user"-role message to stop at while walking forward from the front;
//     once that assumption broke, it kept dropping until only the system
//     prompt and whatever the last message happened to be were left —
//     which, mid-tool-loop, is a "tool"-role result with no preceding
//     assistant message carrying its tool_call_id anymore, an invalid
//     conversation shape most chat-completions APIs reject outright.
//
//  2. Loop-recovery nudges (loop_streak.go's loopRecoveryAction, the
//     try-best detector, the max-iteration forced-summary reminder, and the
//     "image dropped" notice) are all injected as Role: "user" messages —
//     a prompting convenience, not a genuine new user turn. A version of
//     this function that treated *any* "user"-role message as a turn
//     boundary would, the moment such a nudge fired, drop everything from
//     the turn's real question up to that nudge as "the oldest disposable
//     unit" — silently deleting the actual question (and every tool call
//     made answering it) while leaving the nudge and whatever came after
//     it. Anchoring on protectedIdx instead of on "the next user-role
//     message, whatever it is" closes that hole without needing to tag
//     which later messages are synthetic: only messages strictly *before*
//     protectedIdx are ever considered "older, unrelated turns" safe to
//     drop wholesale; anything at or after it is only ever trimmed one
//     assistant+tool round at a time, and protectedIdx itself is never in
//     either dropped range.
func dropOldestDroppableUnit(msgs []Message, protectedIdx int) ([]Message, bool) {
	start, end, ok := oldestDroppableSpan(msgs, protectedIdx)
	if !ok {
		return msgs, false
	}
	return append(append([]Message{}, msgs[:start]...), msgs[end:]...), true
}

// priorUserIndices returns the indices of every "user"-role message strictly
// before protectedIdx — i.e. every earlier turn's starting point. Shared by
// oldestDroppableSpan (one-unit-at-a-time drop) and compactForPayloadSize
// (collapse-everything-at-once compaction), which use the same prior-turn
// detection but different end boundaries.
func priorUserIndices(msgs []Message, protectedIdx int) []int {
	var idxs []int
	for i := 0; i < protectedIdx; i++ {
		if msgs[i].Role == "user" {
			idxs = append(idxs, i)
		}
	}
	return idxs
}

// oldestDroppableSpan computes the [start, end) span dropOldestDroppableUnit
// would remove, without actually removing it — the span-only half of that
// function's logic, factored out so compactForPayloadSize can summarize the
// span's content instead of discarding it. See dropOldestDroppableUnit's own
// doc comment above for the precedence rules (whole prior turns first, then
// one assistant+tool round of the current turn at a time) this mirrors.
func oldestDroppableSpan(msgs []Message, protectedIdx int) (start, end int, ok bool) {
	if protectedIdx < 0 || protectedIdx >= len(msgs) || msgs[protectedIdx].Role != "user" {
		return 0, 0, false
	}
	priorUserIdxs := priorUserIndices(msgs, protectedIdx)
	if len(priorUserIdxs) > 0 {
		start = priorUserIdxs[0]
		end = protectedIdx
		if len(priorUserIdxs) > 1 {
			end = priorUserIdxs[1]
		}
		return start, end, true
	}
	p := protectedIdx + 1
	if p >= len(msgs) {
		return 0, 0, false
	}
	end = p + 1
	for end < len(msgs) && msgs[end].Role == "tool" {
		end++
	}
	return p, end, true
}

// payloadCompactionMinSpan is the minimum number of messages a span must
// contain before compactForPayloadSize bothers summarizing it — a tiny span
// isn't worth an extra inference round-trip, and the existing per-request
// hard-drop trim already handles it adequately on its own. The count is only
// a proxy for "worth it": a span below it can still qualify on raw size
// (payloadCompactionMinBytes) — one tool result can be 100KB of binary output
// in a single message, exactly the shape that overflowed a context window
// while the count-based rule refused to touch it.
const payloadCompactionMinSpan = 6

// payloadCompactionMinBytes is the content size at which a span below
// payloadCompactionMinSpan is still worth summarizing (see that const).
const payloadCompactionMinBytes = 32 * 1024

// messagesContentBytes approximates a message slice's wire size by summing
// Content lengths only (ignoring ToolCalls/ContentParts/role overhead) — the
// same simplification cmd/milk/main.go's turn-boundary compaction already
// uses for its char-count budget. It's a cheap proactive heuristic for
// deciding *whether to bother compacting*, not the authoritative size check;
// the exact marshaled-byte check in streamCompletionOnce remains the final
// enforcement, run on every request regardless of this heuristic's result.
func messagesContentBytes(msgs []Message) int {
	n := 0
	for _, m := range msgs {
		n += len(m.Content)
		// ContentParts carry the payload bytes too (base64 data URIs for
		// images) — counting them as zero made the proactive compaction gate
		// blind to image bloat in a turn's tool results.
		for _, p := range m.ContentParts {
			n += len(p.Text)
			if p.ImageURL != nil {
				n += len(p.ImageURL.URL)
			}
		}
	}
	return n
}

// compactForPayloadSize summarizes the oldest droppable span of msgs (via
// Summarize) into a single system message, in one shot, instead of letting
// the per-request hard-drop trim in streamCompletionOnce keep discarding
// oldest content piecemeal on every subsequent request for the rest of the
// turn. Called from runToolLoop after payload-size trims have fired
// a.payloadCompactionThreshold times in a row within the current
// turn — see docs/internal/plans/escalation-and-context-enhancements-plan.md Track B Phase 2
// for why a request-local trim alone can't fix the thrashing it was
// originally meant to describe: that trim builds a smaller copy for one
// outgoing request only and never shrinks runToolLoop's own, ever-growing
// msgs, so the same oversized condition recurs every single iteration. This
// method is the one place that persists an actual reduction back into the
// turn's own history.
//
// Mirrors oldestDroppableSpan's precedence (whole prior turns first; once
// none remain, the current turn's own tool-call tail) but, in the
// no-prior-turns case, compacts the OLDER HALF of that tail in one shot
// rather than a single assistant+tool round — one call to Summarize
// that meaningfully shrinks the turn, instead of many tiny ones. The more
// recent half is always left untouched: that's the context the model
// actually needs moment-to-moment.
//
// Returns ok=false (msgs unchanged) when there's nothing worth summarizing,
// when the only droppable span is below payloadCompactionMinSpan, or when
// Summarize itself fails — a failed compaction attempt must never block the
// turn; the per-request hard-drop trim remains the fallback safety net
// either way.
func (a *Agent) compactForPayloadSize(ctx context.Context, sess *session.Session, msgs []Message, userMsgIdx int) ([]Message, int, bool) {
	if userMsgIdx < 0 || userMsgIdx >= len(msgs) || msgs[userMsgIdx].Role != "user" {
		return msgs, userMsgIdx, false
	}
	var start, end int
	if priorUserIdxs := priorUserIndices(msgs, userMsgIdx); len(priorUserIdxs) > 0 {
		// Collapse every prior turn in one shot — unlike
		// oldestDroppableSpan's one-unit-at-a-time precedence (meant for a
		// loop that calls it repeatedly), a single compaction pass should
		// make a meaningful dent, not fire once per prior turn.
		start, end = priorUserIdxs[0], userMsgIdx
	} else {
		// No prior turns left — the bloat is this turn's own tool-call
		// tail. Compact its OLDER HALF, protecting the most recent
		// iterations: that's the context the model actually needs
		// moment-to-moment.
		start = userMsgIdx + 1
		if start >= len(msgs) {
			return msgs, userMsgIdx, false
		}
		end = start + (len(msgs)-start)/2
		for end < len(msgs) && msgs[end].Role == "tool" {
			end++
		}
	}
	if end-start < payloadCompactionMinSpan && messagesEstimateBytes(msgs[start:end]) < payloadCompactionMinBytes {
		return msgs, userMsgIdx, false
	}

	input := RenderForSummary(msgs[start:end])
	if input == "" {
		return msgs, userMsgIdx, false
	}

	summary, usage, err := a.Summarize(ctx, input)
	if err != nil || summary == "" {
		return msgs, userMsgIdx, false
	}
	sess.AddTokens(a.model, a.logRole()+":compaction", usage.Prompt, usage.Completion)
	role := agentRoleForMetrics(a.escalationName)
	a.logWarn("payload compaction: summarized span instead of hard-dropping",
		append([]any{"model", a.model, "agent", role, "messages_summarized", end - start}, sessionLogAttrs(sess.ID)...)...)
	obs.Inc(ctx, inferenceScope, "milk.inference.payload_compacted",
		attribute.String("model", a.model),
		attribute.String("agent", role),
	)

	content := "[Summary of earlier conversation this turn, compacted to save context]\n" + summary
	if touched := FilesTouched(msgs[start:end], 8); touched != "" {
		content += "\n\n" + touched
	}
	compacted := append(append([]Message{}, msgs[:start]...), Message{Role: "system", Content: content})
	compacted = append(compacted, msgs[end:]...)
	// A span that sat before the turn's user message shrinks the indices
	// after it; callers hold userMsgIdx across later iterations.
	if end <= userMsgIdx {
		userMsgIdx -= (end - start) - 1
	}
	return compacted, userMsgIdx, true
}

// compactForOverflow is the context-overflow recovery's history shrink (see
// context_overflow.go): up to maxOverflowCompactionPasses
// compactForPayloadSize passes, until the provider-anchored fit check
// (overflowFitTarget — the rejection's own window, scaled) passes or no
// further span can be summarized. Each pass collapses a different span:
// compactForPayloadSize's precedence takes prior turns first, then the older
// half of the current turn's tool tail, so consecutive passes walk from the
// oldest history toward the bloat. With no rejection numbers and no trigger
// configured it simply takes the passes it can. Reports whether the history
// actually shrank — the caller re-sends only then, and falls back to
// dropOldestToFit otherwise (#608).
func (a *Agent) compactForOverflow(ctx context.Context, sess *session.Session, msgs []Message, userMsgIdx int, tools []map[string]any, overflow *contextOverflowError) ([]Message, int, bool) {
	target, scale := overflowFitTarget(overflow, a.estimatePromptTokens(msgs, tools), a.compactTriggerTokens)
	shrunk := false
	for pass := 0; pass < maxOverflowCompactionPasses; pass++ {
		if target > 0 && int64(float64(a.estimatePromptTokens(msgs, tools))*scale) < target {
			break
		}
		compacted, idx, ok := a.compactForPayloadSize(ctx, sess, msgs, userMsgIdx)
		if !ok {
			break
		}
		msgs, userMsgIdx, shrunk = compacted, idx, true
	}
	return msgs, userMsgIdx, shrunk
}

// dropOldestToFit is the overflow recovery's degrade path (#608): when the
// summarize-based compaction declines, keep dropping the oldest droppable
// units (dropOldestDroppableUnit's precedence — whole prior turns first,
// then one assistant+tool round of the current turn at a time) until the
// provider-anchored estimate fits the rejection's window. A turn degrades
// to less history instead of dying on the same oversize payload. Reports
// whether anything was dropped; userMsgIdx tracks the protected user
// message across the drops.
func (a *Agent) dropOldestToFit(msgs []Message, userMsgIdx int, tools []map[string]any, overflow *contextOverflowError) ([]Message, int, bool) {
	target, scale := overflowFitTarget(overflow, a.estimatePromptTokens(msgs, tools), a.compactTriggerTokens)
	dropped := false
	for range maxOverflowDropUnits {
		if target > 0 && int64(float64(a.estimatePromptTokens(msgs, tools))*scale) < target {
			break
		}
		start, end, ok := oldestDroppableSpan(msgs, userMsgIdx)
		if !ok {
			break
		}
		msgs, _ = dropOldestDroppableUnit(msgs, userMsgIdx)
		if end <= userMsgIdx {
			userMsgIdx -= end - start
		}
		dropped = true
	}
	return msgs, userMsgIdx, dropped
}

// imageRetryAttempts caps how many times streamCompletion retries a request
// containing an image when the response carries positive evidence that the
// backend didn't process it: usage.prompt_tokens_details present (the backend
// does report image accounting) but image_tokens missing/0. A response with
// no prompt_tokens_details at all is *not* evidence of a drop — most
// OpenAI-compatible servers never report image accounting — and is accepted
// as-is; replaying every image request up to three times against such servers
// was pure cost and latency for nothing. Observed live against xiaomimimo's
// mimo-v2.5: a byte-identical replay of a request that silently dropped the
// image succeeded immediately — this is backend flakiness, not a
// deterministic per-request failure, so a small retry count clears it in
// practice without masking a persistent problem.
const imageRetryAttempts = 3

// imageUsageDropped reports whether an attempt's usage carries the positive
// drop evidence described on imageRetryAttempts. imageTokens is -1 when the
// backend reported no prompt_tokens_details at all (unknown — never a drop),
// and >= 0 when it did (0 being the drop signal).
func imageUsageDropped(imageTokens int64) bool { return imageTokens == 0 }

// imageDropNotice is surfaced (live output + response text) when an
// image-bearing request's returned response still carries drop evidence after
// the retry budget — the model almost certainly never processed the
// attachment and its "I don't see an image" non-answer should not stand
// unexplained.
const imageDropNotice = "[milk] the backend reported no image processing for the attached image(s) — the model most likely never saw them. Its answer above may not address the attachment."

// imageRejectedNotice is surfaced (live output + response text) when the
// backend rejects image input outright and the turn is retried without the
// attachment(s) — the answer comes back, but the image does not.
const imageRejectedNotice = "[milk] the backend rejected image input — the turn was retried without the attached image(s), so the model did not see them. Set \"vision\": true only on agents whose endpoint actually accepts images."

// imageInputRejectionMarkers are the error fingerprints OpenAI-compatible
// backends use when an image_url content part is unacceptable to them — an
// endpoint without multimodal support, a text-only model behind a mis-set
// "vision": true, a proxy with image input disabled. Matched
// case-insensitively against the error text; a false positive costs exactly
// one stripped retry (which then fails with the same error and is returned).
var imageInputRejectionMarkers = []string{
	"image input",
	"image_url",
	"image content",
	"does not support image",
	"doesn't support image",
	"do not support image",
	"not support images",
	"images are not supported",
	"no endpoints found that support image",
	"invalid content part",
	"input type image",
}

// isImageInputRejection reports whether err is the backend refusing image
// input (see imageInputRejectionMarkers).
func isImageInputRejection(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	for _, marker := range imageInputRejectionMarkers {
		if strings.Contains(msg, marker) {
			return true
		}
	}
	return false
}

// stripImageParts removes image_url content parts from every message in
// place — msgs shares its backing array with runToolLoop, so the turn's later
// iterations go image-free too and never re-hit the rejection. Text parts are
// folded back into Content (the multipart form exists only to carry the
// images); a message left with nothing carries a one-line placeholder so the
// conversation shape survives.
func stripImageParts(msgs []Message) {
	for i := range msgs {
		m := &msgs[i]
		if len(m.ContentParts) == 0 {
			continue
		}
		var kept []ContentPart
		var folded string
		images := 0
		for _, p := range m.ContentParts {
			if p.Type == "image_url" {
				images++
				continue
			}
			if p.Type == "text" {
				folded += p.Text
				continue
			}
			kept = append(kept, p)
		}
		if images == 0 {
			continue
		}
		if folded != "" {
			if m.Content != "" {
				m.Content += "\n"
			}
			m.Content += folded
		} else if len(kept) == 0 && m.Content == "" {
			m.Content = "[image attachment removed: the backend does not accept image input]"
		}
		m.ContentParts = kept
	}
}

// messagesContainImage reports whether any message carries an image_url
// content part — used to decide whether streamCompletion's image-drop retry
// applies at all (retrying a text-only request on missing image_tokens would
// be nonsensical: there's no image for the field to describe).
func messagesContainImage(msgs []Message) bool {
	for _, m := range msgs {
		for _, p := range m.ContentParts {
			if p.Type == "image_url" && p.ImageURL != nil {
				return true
			}
		}
	}
	return false
}

// imageDataBytes is the total size of the image_url payloads (typically
// base64 data URLs) carried by msgs.
func imageDataBytes(msgs []Message) int {
	n := 0
	for _, m := range msgs {
		for _, p := range m.ContentParts {
			if p.Type == "image_url" && p.ImageURL != nil {
				n += len(p.ImageURL.URL)
			}
		}
	}
	return n
}

// imageNewInRequest reports whether the turn's image is being sent for the
// first time in this request: the user message at userMsgIdx carries an image
// and nothing from the assistant follows it yet. On a later tool-loop
// iteration the same image rides along from the backend's prompt cache, which
// reports prompt_tokens_details with cached_tokens only (no image_tokens) —
// indistinguishable from a silent drop by usage alone, so it is not evidence.
func imageNewInRequest(msgs []Message, userMsgIdx int) bool {
	if userMsgIdx < 0 || userMsgIdx >= len(msgs) {
		return false
	}
	if !messagesContainImage(msgs[userMsgIdx : userMsgIdx+1]) {
		return false
	}
	for _, m := range msgs[userMsgIdx+1:] {
		if m.Role == "assistant" {
			return false
		}
	}
	return true
}

// streamCompletion sends a chat completion request and streams the response.
// Routes to the Bedrock Converse streaming API when useBedrockNative is set;
// otherwise uses the OpenAI-compatible /v1/chat/completions endpoint.
//
// When msgs contains an image, the backend has been observed (live, against
// xiaomimimo's mimo-v2.5) to sometimes accept a well-formed image_url part
// and respond as if no image were given at all — no error, just a silent
// drop, detectable when the response's usage.prompt_tokens_details is present
// but reports zero image tokens. A byte-identical replay of the same failing
// request succeeded, confirming this is backend flakiness rather than
// something wrong with the request itself. For image-bearing requests only,
// each non-final attempt is buffered rather than streamed live to out: if the
// backend dropped the image, the user must never see the resulting
// non-answer, only the eventually-accepted response. Exactly one attempt —
// the one whose response is returned — is charged to token accounting.
// userMsgIdx is the index of the message that started the current turn (see
// runToolLoop) — passed through so a pre-flight payload-size trim never
// discards it; see dropOldestDroppableUnit's doc comment for why that
// matters.
func (a *Agent) streamCompletion(ctx context.Context, msgs []Message, tools []map[string]any, out io.Writer, userMsgIdx int) (string, string, []toolCall, bool, string, error) {
	if a.useBedrockNative {
		return a.bedrockStreamCompletion(ctx, msgs, tools, out)
	}
	if a.useResponsesAPI {
		return a.responsesStreamCompletion(ctx, msgs, tools, out)
	}
	text, fallbackRaw, tcs, emptyFallback, reasoningText, err := a.streamCompletionLoop(ctx, msgs, tools, out, userMsgIdx)
	if err == nil || !messagesContainImage(msgs) || !isImageInputRejection(err) {
		return text, fallbackRaw, tcs, emptyFallback, reasoningText, err
	}
	// Graceful degradation: the endpoint rejected image input outright — a
	// mis-set "vision": true or a server without multimodal support. Rather
	// than fail the turn, drop the image parts and ask again; the user keeps
	// an answer and a notice explains the attachment was lost. This is the
	// one retry whose trigger is an explicit error, not usage accounting.
	a.logWarnCtx(ctx, "backend rejected image input; retrying without images",
		"model", a.model, "error", err)
	stripImageParts(msgs)
	fmt.Fprintln(out, "\n"+imageRejectedNotice)
	text, fallbackRaw, tcs, emptyFallback, reasoningText, err = a.streamCompletionLoop(ctx, msgs, tools, out, userMsgIdx)
	if err != nil {
		return "", "", nil, false, "", err
	}
	return text + "\n\n" + imageRejectedNotice, fallbackRaw, tcs, emptyFallback, reasoningText, nil
}

// streamCompletionLoop is streamCompletion's chat-completions attempt loop
// (the image-drop retry budget); streamCompletion wraps it with the
// image-rejection degradation.
func (a *Agent) streamCompletionLoop(ctx context.Context, msgs []Message, tools []map[string]any, out io.Writer, userMsgIdx int) (string, string, []toolCall, bool, string, error) {
	maxAttempts := 1
	checkImageDrop := imageNewInRequest(msgs, userMsgIdx)
	if checkImageDrop {
		maxAttempts = imageRetryAttempts
	}
	imageDropped := func(imageTokens int64) bool {
		return checkImageDrop && imageUsageDropped(imageTokens)
	}
	type attemptResult struct {
		text, fallbackRaw, reasoningText string
		tcs                              []toolCall
		emptyFallback                    bool
		buf                              *bytes.Buffer // the response as streamed to the buffered attempt's writer
		usage                            usageReport
		imageTokens                      int64
	}
	// One seed for the whole retry budget: a replay is then byte-identical
	// to the request the backend dropped (seedDenied providers get no seed
	// at all — there the replay is determinism-free but the turn works).
	seed := time.Now().UnixNano()
	var last *attemptResult
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		// A retry is activity even though its output is buffered (issue #305):
		// without this a whole replayed generation streams to a buffer and the
		// host's idle watchdog warns about a turn that is working normally.
		activityNotify(ctx)()
		final := attempt == maxAttempts
		attemptOut := out
		var buf *bytes.Buffer
		if !final {
			buf = &bytes.Buffer{}
			attemptOut = buf
		}
		var usage usageReport
		t, fr, tc, ef, rt, imageTokens, err := a.streamCompletionOnce(ctx, msgs, tools, attemptOut, userMsgIdx, seed, &usage)
		if err != nil {
			// A later attempt's transport error must not throw away an
			// earlier attempt's buffered response — it is at worst the same
			// non-answer a persistent drop would have produced.
			if last == nil {
				return "", "", nil, false, "", err
			}
			a.logWarnCtx(ctx, "image retry attempt errored; falling back to the previous attempt's buffered response",
				"model", a.model, "attempt", attempt, "error", err)
			if last.buf != nil {
				io.Copy(out, last.buf) //nolint:errcheck
			}
			a.recordUsage(ctx, last.usage)
			text := last.text
			if imageDropped(last.imageTokens) {
				fmt.Fprintln(out, "\n"+imageDropNotice)
				text += "\n\n" + imageDropNotice
			}
			return text, last.fallbackRaw, last.tcs, last.emptyFallback, last.reasoningText, nil
		}
		last = &attemptResult{text: t, fallbackRaw: fr, tcs: tc, emptyFallback: ef, reasoningText: rt, buf: buf, usage: usage, imageTokens: imageTokens}
		if final || !imageDropped(imageTokens) {
			if buf != nil {
				io.Copy(out, buf) //nolint:errcheck
			}
			a.recordUsage(ctx, usage)
			text := t
			if imageDropped(imageTokens) {
				// Returned response still carries drop evidence after the
				// retry budget — surface the notice instead of letting the
				// non-answer stand unexplained.
				fmt.Fprintln(out, "\n"+imageDropNotice)
				text += "\n\n" + imageDropNotice
			}
			return text, fr, tc, ef, rt, nil
		}
		a.logWarnCtx(ctx, "image request returned no image_tokens usage — backend likely dropped the image, retrying",
			"model", a.model, "attempt", attempt, "max_attempts", maxAttempts)
	}
	// Unreachable: the final attempt always returns above.
	return last.text, last.fallbackRaw, last.tcs, last.emptyFallback, last.reasoningText, nil
}

// usageReport is one completion attempt's provider-reported token usage,
// carried out of streamCompletionOnce so streamCompletion can charge exactly
// one attempt — the one whose response is returned. A discarded image-drop
// retry attempt cost real tokens upstream but must never inflate milk's own
// accounting.
type usageReport struct {
	promptTokens     int64
	completionTokens int64
	cacheRead        int64
	timing           StreamTiming
}

// recordUsage charges one accepted completion response to obs and the
// caller's token callback — the accounting block streamCompletionOnce used to
// inline. It runs exactly once per returned response (see streamCompletion).
func (a *Agent) recordUsage(ctx context.Context, u usageReport) {
	role := a.usageRole(ctx)
	// OpenAI-compatible automatic caching (mirrored by providers such as MiMo)
	// reports prompt_tokens as the TOTAL input including cached tokens — cacheRead
	// is a subset of promptTokens, not additive to it. Every downstream consumer
	// (session, obs, status bar, memory panel) assumes the Anthropic-style
	// additive convention instead: prompt(fresh) + cacheRead + cacheCreation ==
	// total input. Subtract here, once, so that invariant holds regardless of
	// which provider produced the numbers.
	freshPrompt := max(u.promptTokens-u.cacheRead, 0)
	// Background-job clones record their token totals once, complete, at
	// drain time under "<role>:subagent" (see cmd/milk's drainBackgroundJobs).
	// Also recording per-request here would double-count them in
	// metrics.jsonl — and did, before this guard, mis-tag them as the
	// parent role's turns.
	if a.jobID == "" {
		obs.RecordTokens(ctx, a.model, role, freshPrompt, u.completionTokens)
		obs.RecordTiming(ctx, a.model, role, u.timing.TTFT, u.timing.Decode)
		// Cache tokens occupy context-window space and were never accumulated
		// into obs for local providers (only cliRunner's turn-end dispatch did),
		// leaving the cache side of every consumer (ctx:x/y, cache:NN%) at 0.
		obs.AccumulateCacheTokens(a.model, role, u.cacheRead, 0)
		// Single-request input size for the ctx:x/y indicator — this request's
		// total input (fresh + cached), not the turn's summed consumption.
		// Keyed by logRole(), so tool-agent/workflow/job clones land in their
		// own buckets and never inflate the parent conversation's size.
		obs.RecordRequestInput(role, freshPrompt+u.cacheRead)
	}
	if a.onTokens != nil {
		// cacheCreation is always 0 here: OpenAI-compatible automatic caching
		// (mirrored by other providers such as MiMo) reports cache-read hits via
		// prompt_tokens_details.cached_tokens but never a write/creation size.
		a.onTokens(a.model, role, freshPrompt, u.completionTokens, u.cacheRead, 0, u.timing)
	}
}

// promptCacheKeyFor returns the cache-affinity key for an outgoing request:
// the session ID when this agent opts into session-keyed prompt caching
// (cache_affinity "session", issue #509) and one is bound to the turn — the
// same rule as the memory metrics: never invent a label. "" means "send no
// key" (the field is omitempty, so requests stay byte-identical).
func (a *Agent) promptCacheKeyFor(ctx context.Context) string {
	if !strings.EqualFold(strings.TrimSpace(a.cacheAffinity), "session") {
		return ""
	}
	return obs.SessionIDFromContext(ctx)
}

// streamCompletionOnce is the actual single-attempt request/stream/parse
// implementation streamCompletion loops over. imageTokens is
// usage.prompt_tokens_details.image_tokens from the final usage chunk (-1
// when the backend reports no prompt_tokens_details at all) — see
// streamCompletion's doc comment for why callers care. usage is filled but
// never charged here: streamCompletion calls recordUsage exactly once, for the
// attempt whose response it returns.
func (a *Agent) streamCompletionOnce(ctx context.Context, msgs []Message, tools []map[string]any, out io.Writer, userMsgIdx int, seed int64, usage *usageReport) (string, string, []toolCall, bool, string, int64, error) {
	req := chatRequest{
		Model:    a.model,
		Messages: a.acceptedMessages(msgs),
		Tools:    tools,
		Stream:   true,
		StreamOptions: &struct {
			IncludeUsage bool `json:"include_usage"`
		}{IncludeUsage: true},
		Temperature:    1.0,
		PromptCacheKey: a.promptCacheKeyFor(ctx),
	}
	if !a.seedDenied() {
		req.Seed = seed
	}

	body, err := json.Marshal(req)
	if err != nil {
		return "", "", nil, false, "", 0, err
	}

	// Pre-flight payload size check: when the marshaled body exceeds the
	// configured max (default 900KB), progressively trim the oldest content
	// and re-marshal to avoid 413 errors from reverse proxies.
	if a.maxPayloadBytes > 0 && len(body) > a.maxPayloadBytes {
		a.logWarnCtx(ctx, "payload exceeds limit, trimming history",
			"size_bytes", len(body), "limit_bytes", a.maxPayloadBytes,
			"messages_before", len(msgs))
		for len(body) > a.maxPayloadBytes {
			next, ok := dropOldestDroppableUnit(msgs, userMsgIdx)
			if !ok {
				break
			}
			msgs = next
			req.Messages = a.acceptedMessages(msgs)
			body, err = json.Marshal(req)
			if err != nil {
				return "", "", nil, false, "", 0, err
			}
		}
		a.logWarnCtx(ctx, "payload after trimming",
			"size_bytes", len(body), "messages_after", len(msgs))
		obs.Inc(ctx, inferenceScope, "milk.inference.payload_trimmed",
			attribute.String("model", a.model),
			attribute.String("agent", agentRoleForMetrics(a.escalationName)),
		)
	}
	if a.onRequestSize != nil {
		// Inlined image data is base64 the backend decodes into a few
		// thousand image tokens; counting it as text (÷4) made a 7 MB
		// screenshot read as a ~2.5M-token context.
		a.onRequestSize(int64(len(body) - imageDataBytes(req.Messages)))
	}

	// Idle cache re-prime snapshot (issue #471): the post-trim body is what
	// actually went on the wire, so the replay must see exactly this prefix.
	a.observeWarmable(req, len(body))

	if a.logContext {
		obs.LogPayload(a.inferenceURL(), body, a.jobAttrs()...)
	}

	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	noData := a.noDataTimeout()
	stall := newStallWatchdog(noData, cancelReq)
	defer stall.stop()

	httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost,
		a.inferenceURL(), bytes.NewReader(body))
	if err != nil {
		return "", "", nil, false, "", 0, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	inferenceStart := time.Now()
	httpResp, err := a.client.Do(httpReq)
	if err != nil {
		err = stall.err(ctx, err, noData)
		obs.Inc(ctx, inferenceScope, "milk.inference.errors",
			attribute.String("model", a.model),
			attribute.String("agent", a.logRole()),
			attribute.String("kind", "http"),
		)
		a.logWarnCtx(ctx, "inference request failed",
			"model", a.model, "agent", a.logRole(),
			"err", err.Error(), "elapsed", time.Since(inferenceStart).String(),
			"retryable", workflow.IsRetryableTurnError(err))
		return "", "", nil, false, "", 0, fmt.Errorf("inference server unreachable: %w", err)
	}
	httpResp.Body = &dataSignalBody{ReadCloser: httpResp.Body, onData: stall.stop}
	defer httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(httpResp.Body)
		obs.Inc(ctx, inferenceScope, "milk.inference.errors",
			attribute.String("model", a.model),
			attribute.String("agent", a.logRole()),
			attribute.String("kind", "http"),
		)
		a.logWarnCtx(ctx, "inference request returned non-200",
			"model", a.model, "agent", a.logRole(),
			"status", httpResp.StatusCode, "body", string(b),
			"elapsed", time.Since(inferenceStart).String())
		if overflow := parseContextOverflow(httpResp.StatusCode, b); overflow != nil {
			// The rejection reports the request's true token size — learn
			// from it even though the request failed, so the compaction
			// trigger and the reduction ladder see reality on the next
			// attempt (lastPromptTokens is otherwise only updated on a 200,
			// which left an overflowed turn blind to its own size). It also
			// calibrates the estimator against exactly the bytes we just
			// sent — the fastest correction the ratio ever gets (#608).
			a.lastPromptTokens = overflow.promptTokens
			a.noteTokenDensity(len(body)-imageDataBytes(req.Messages), overflow.promptTokens)
			return "", "", nil, false, "", 0, overflow
		}
		return "", "", nil, false, "", 0, serverError(httpResp.StatusCode, b)
	}

	det := NewStreamDetector(a.detectedFormat)
	partialTools := map[int]*toolCall{}
	var textBuf strings.Builder
	var timing StreamTiming

	scanner := bufio.NewScanner(httpResp.Body)
	scanner.Buffer(make([]byte, 1024*1024), 1024*1024)

	toolCalls, promptTokens, completionTokens, cacheRead, imageTokens, reasoningText, finishReason, err := a.scanSSE(scanner, det, partialTools, &textBuf, out, inferenceStart, &timing, obs.SessionIDFromContext(ctx))
	if err != nil {
		return "", "", nil, false, "", 0, stall.err(ctx, err, noData)
	}
	if promptTokens > 0 {
		a.lastPromptTokens = promptTokens
		// Calibration sample for estimatePromptTokens: what this request's
		// text bytes actually cost in provider-reported tokens. Images are
		// excluded on both sides (their cost is modeled by the
		// imageEstimateBytes convention).
		a.noteTokenDensity(len(body)-imageDataBytes(req.Messages), promptTokens-max(imageTokens, 0))
	}
	// det.RawBlock() == "" already implies there is no usable block content
	// regardless of whether the detector is still formally InBlock() — a
	// block that opened (e.g. saw "<tool_call>") and never received any body
	// before the stream ended is exactly as empty as never opening one: this
	// is the last chunk of a finished HTTP response, so nothing more is
	// coming to complete it. Excluding InBlock() here used to let such a
	// truncated open-delimiter-only response skip both the WARN below and
	// Run()'s summarizeToolTrail fallback, silently committing an empty
	// assistant turn to session history with no trace of what happened.
	// Leaked calls (see toolrecover.go) are recovered before anything else
	// looks at toolCalls, so a recovered turn is indistinguishable from a
	// healthy one downstream.
	if finishReason == "tool_calls" && len(tools) > 0 {
		leaked := textBuf.String() + det.ActiveOpen() + det.RawBlock()
		if recovered := recoverLeakedToolCalls(tools, toolCalls, leaked, orphanArgText(partialTools)); len(recovered) > 0 {
			for _, rc := range recovered {
				a.logWarnCtx(ctx, "recovered tool call leaked into content",
					"model", a.model, "agent", a.logRole(),
					"tool", rc.Function.Name, "args_bytes", len(rc.Function.Arguments))
			}
			toolCalls = append(recovered, toolCalls...)
			cleaned, _ := stripUnparsedToolMarkup(textBuf.String())
			textBuf.Reset()
			textBuf.WriteString(cleaned)
		}
	}
	danglingToolFragment := len(toolCalls) == 0 && len(partialTools) > 0
	emptyFallback := textBuf.Len() == 0 && len(toolCalls) == 0 && det.RawBlock() == ""
	// The server claimed tool calls but delivered none we can run (its own
	// parser failed and leaked the markup as text). Ending the turn here would
	// surface raw markup as the answer and silently abandon the task, so hide
	// this response and let Run() ask for a re-issue.
	classifyOut := out
	undelivered := (finishReason == "tool_calls" || danglingToolFragment) &&
		!streamHasRunnableToolCall(det, toolCalls, textBuf.String())
	// The server ends the stream (finish_reason=stop, no content) the moment
	// the model writes literal tool-call markup inside its reasoning, which
	// discards the whole thought. Treating that as a finished turn loses the
	// work; re-ask instead, handing the lost reasoning back.
	cutMidMarkup := emptyFallback && !danglingToolFragment && finishReason == "stop" &&
		reasoningEndsMidMarkup(reasoningText)
	retryMalformed := (undelivered || cutMidMarkup) &&
		a.malformedToolCallRetries < maxMalformedToolCallRetries
	a.malformedToolCallTriggered = retryMalformed
	a.malformedToolCallNudge = ""
	if retryMalformed && cutMidMarkup && !undelivered {
		a.malformedToolCallNudge = truncatedReasoningNudge(reasoningText)
	}
	if retryMalformed {
		classifyOut = io.Discard
		a.logWarnCtx(ctx, "tool call not delivered, retrying",
			"model", a.model, "agent", a.logRole(),
			"finish_reason", finishReason, "retry", a.malformedToolCallRetries+1,
			"dangling_fragment", danglingToolFragment, "content_bytes", textBuf.Len())
	}
	if emptyFallback && !retryMalformed && (reasoningText != "" || finishReason == "length" || det.InBlock() || danglingToolFragment) {
		a.logWarnCtx(ctx, "empty completion", "model", a.model, "agent", a.logRole(),
			"reasoning_seen", reasoningText != "", "finish_reason", finishReason,
			"unclosed_block", det.InBlock(), "dangling_tool_fragment", danglingToolFragment)
		// The model streamed reasoning (or was cut off by a length limit, or
		// left a tool-call block/fragment unfinished) but produced no content
		// and no usable tool call — a degenerate, non-erroring completion.
		// Falling back to the reasoning text keeps it out of the void:
		// emptyFallback (below) additionally tells Run() to attach a summary
		// of this turn's tool activity, so a later turn (e.g. "resume") has
		// the whole picture, not just this trailing thought.
		if reasoningText != "" {
			// Route through the same content path used for real content
			// deltas (writes to out, so it actually renders as the turn's
			// answer instead of only ending up in the returned text) and
			// tell the caller to drop the reasoning it already accumulated
			// live for this turn — it's now the answer, not commentary on it.
			processContentToken(reasoningText, det, &textBuf, out)
			if a.onReasoningPromoted != nil {
				a.onReasoningPromoted()
			}
		}
	}
	role := a.usageRole(ctx)
	obs.RecordDuration(ctx, inferenceScope, "milk.inference.latency_ms", time.Since(inferenceStart),
		attribute.String("model", a.model),
		attribute.String("agent", role),
		attribute.String("provider", "local"),
	)
	*usage = usageReport{promptTokens: promptTokens, completionTokens: completionTokens, cacheRead: cacheRead, timing: timing}

	if det.Format != ToolFormatUnknown {
		a.detectedFormat = det.Format
	}
	text, fallbackRaw, tcs, err := a.classifyStreamResult(det, toolCalls, textBuf.String(), classifyOut)
	return text, fallbackRaw, tcs, emptyFallback, reasoningText, imageTokens, err
}

// tokenCompactBackoff is how many iterations to wait after a token-triggered
// compaction found nothing worth summarizing (or its Summarize call failed)
// before trying again.
const tokenCompactBackoff = 2

// maxMalformedToolCallRetries bounds how often one turn re-asks after a tool
// call the server failed to deliver; past it the turn ends as before (the
// leaked markup is swapped for the tool trail — see stripUnparsedToolMarkup).
const maxMalformedToolCallRetries = 2

// reasoningEndsMidMarkup reports whether reasoning stops inside an unclosed
// inline code span (an odd number of backticks on its last line, which is not
// a ``` fence), on a dangling '<', or on a closing tool-call tag — the
// signature of the server cutting the stream as the model wrote (or finished
// writing) a tool call as text inside its reasoning. The closing-tag case is a
// whole call that was never executed; observed with a long edit_file call.
func reasoningEndsMidMarkup(reasoning string) bool {
	r := strings.TrimRight(reasoning, " \t\r\n")
	if r == "" {
		return false
	}
	for _, closer := range []string{"</tool_call>", "</function>", "</parameter>"} {
		if strings.HasSuffix(r, closer) {
			return true
		}
	}
	if strings.HasSuffix(r, "<") {
		return true
	}
	line := r[strings.LastIndex(r, "\n")+1:]
	if strings.HasPrefix(strings.TrimSpace(line), "```") {
		return false
	}
	return strings.Count(line, "`")%2 == 1
}

const truncatedReasoningTailChars = 3000

func truncatedReasoningNudge(reasoning string) string {
	tail := reasoning
	if len(tail) > truncatedReasoningTailChars {
		tail = "…" + tail[len(tail)-truncatedReasoningTailChars:]
	}
	return "Your previous response was cut off by the server mid-thought and discarded: it ends where you began writing literal tool-call markup (angle-bracket tags such as <tool_call>, <function=…>, <parameter=…>). " +
		"Here is the end of the reasoning that was lost:\n\n" + tail + "\n\n" +
		"Continue from there. Describe tool-call syntax in words instead of writing the literal tags, and issue real tool calls only as proper tool calls."
}

const malformedToolCallNudge = "Your previous tool call was not delivered and was NOT executed: the server could not parse it. " +
	"Re-issue it now as a proper tool call with valid JSON arguments. Do not write tool-call markup as text."

// streamHasRunnableToolCall reports whether a finished stream carries at least
// one call classifyStreamResult would return: native deltas, a detector block
// that parses, or a post-hoc parse of the accumulated text.
func streamHasRunnableToolCall(det *StreamDetector, nativeCalls []toolCall, rawText string) bool {
	if len(nativeCalls) > 0 {
		return true
	}
	if (det.InBlock() || det.RawBlock() != "") && len(det.Extract()) > 0 {
		return true
	}
	return rawText != "" && len(extractToolCalls(rawText)) > 0
}

// classifyStreamResult interprets what the stream produced and returns the
// canonical (text, fallbackRaw, toolCalls, error) tuple.
func (a *Agent) classifyStreamResult(det *StreamDetector, nativeCalls []toolCall, rawText string, out io.Writer) (string, string, []toolCall, error) {
	// Native tool calls (delta field) take priority.
	if len(nativeCalls) > 0 {
		if rawText != "" {
			fmt.Fprintln(out)
		}
		return rawText, "", nativeCalls, nil
	}

	// Detector-extracted tool calls (in-stream block).
	if det.InBlock() || det.RawBlock() != "" {
		if calls := det.Extract(); len(calls) > 0 {
			a.detectedFormat = det.Format
			return "", det.RawBlock(), calls, nil
		}
		// Block was captured but contains no tool call (e.g. a code example in a
		// text response). Flush its content so it appears in the output.
		if raw := det.RawBlock(); raw != "" {
			block := det.ActiveOpen() + raw
			fmt.Fprint(out, block)
			fmt.Fprintln(out)
			return rawText + block, "", nil, nil
		}
	}

	// Fallback: post-hoc scan of accumulated text (handles partial/unclosed fences).
	if rawText != "" {
		if parsed := extractToolCalls(rawText); len(parsed) > 0 {
			return "", rawText, parsed, nil
		}
	}

	// Plain text response.
	if rawText != "" {
		fmt.Fprintln(out)
	}
	return rawText, "", nil, nil
}

// scanSSE reads SSE lines from the scanner, feeding content tokens through the
// detector and accumulating native tool-call deltas in partialTools.
// Returns the collected tool calls and any token usage reported by the server,
// including cache-read tokens from the optional
// usage.prompt_tokens_details.cached_tokens field (OpenAI's automatic prompt
// caching, mirrored by other OpenAI-compatible providers). cacheRead is 0 when
// the field is absent, matching every provider that doesn't report it.
// imageTokens is usage.prompt_tokens_details.image_tokens: -1 when the
// response carries no prompt_tokens_details at all (the backend reports no
// image accounting — unknown, never treated as a drop), and >= 0 when it does
// (0 being the positive evidence of a silently dropped image that
// streamCompletion's retry budget acts on — see imageRetryAttempts and
// imageUsageDropped).
func (a *Agent) scanSSE(
	scanner *bufio.Scanner,
	det *StreamDetector,
	partialTools map[int]*toolCall,
	textBuf *strings.Builder,
	out io.Writer,
	reqStart time.Time,
	timing *StreamTiming,
	sessionID string, // turn's session for milk.log attribution (issue #455); "" adds nothing
) ([]toolCall, int64, int64, int64, int64, string, string, error) {
	dbg := a.debugLog
	var promptTokens, completionTokens, cacheRead int64
	imageTokens := int64(-1)
	var reasoningBuf strings.Builder
	var finishReason string
	// firstOut/lastOut bracket the generation window (StreamTiming.Decode);
	// firstOut - reqStart is the time to first output token. Output means any
	// streamed output delta — content, reasoning, or native tool-call args.
	var firstOut, lastOut time.Time
	markOutput := func() {
		now := time.Now()
		if firstOut.IsZero() {
			firstOut = now
		}
		lastOut = now
	}
	// Tracked purely for observability: a mid-stream read failure (RST_STREAM,
	// GOAWAY, connection drop) previously returned bare from scanner.Err()
	// with zero trace in milk.log — the only place it ever became visible was
	// whatever user-facing text a much later caller happened to print. lines
	// and lastLineAt let the WARN below say exactly how far the stream got and
	// how long it had gone quiet before failing, instead of just "it broke".
	streamStartedAt := time.Now()
	var lines atomic.Int64
	var lastLineAtNano atomic.Int64
	lastLineAtNano.Store(streamStartedAt.UnixNano())

	// Heartbeat: scanner.Scan() blocks silently while the connection is open
	// but idle (the exact case a hung stream looks like — no error, no data,
	// nothing in the log to distinguish it from a normal long completion).
	// Log periodically once idle time crosses the interval so a live tail of
	// milk.log shows the hang happening, instead of going dead silent for the
	// whole duration and only saying anything once it finally resolves.
	heartbeatDone := make(chan struct{})
	go func() {
		ticker := time.NewTicker(streamIdleLogInterval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatDone:
				return
			case <-ticker.C:
				idle := time.Since(time.Unix(0, lastLineAtNano.Load()))
				if idle >= streamIdleLogInterval {
					a.logWarnSess(sessionID, "stream idle",
						"model", a.model, "agent", a.logRole(),
						"lines_scanned", lines.Load(),
						"elapsed_since_start", time.Since(streamStartedAt).String(),
						"elapsed_since_last_chunk", idle.String())
				}
			}
		}
	}()
	defer close(heartbeatDone)

	for scanner.Scan() {
		lines.Add(1)
		lastLineAtNano.Store(time.Now().UnixNano())
		line := scanner.Text()
		if dbg != nil {
			fmt.Fprintln(dbg, line) //nolint:errcheck
		}
		if !strings.HasPrefix(line, "data: ") {
			if dbg != nil {
				fmt.Fprintf(dbg, "[skip:no-data-prefix] %s\n", line) //nolint:errcheck
			}
			continue
		}
		data := strings.TrimPrefix(line, "data: ")
		if data == "[DONE]" {
			break
		}
		var chunk streamChunk
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			if dbg != nil {
				fmt.Fprintf(dbg, "[skip:json-error] %v | raw: %s\n", err, data) //nolint:errcheck
			}
			continue
		}
		if chunk.Usage != nil {
			promptTokens = chunk.Usage.PromptTokens
			completionTokens = chunk.Usage.CompletionTokens
			if chunk.Usage.PromptTokensDetails != nil {
				cacheRead = chunk.Usage.PromptTokensDetails.CachedTokens
				imageTokens = chunk.Usage.PromptTokensDetails.ImageTokens
			}
		}
		for _, choice := range chunk.Choices {
			choice.Delta.ReasoningContent += choice.Delta.Content.Thinking
			if choice.Delta.ReasoningContent != "" {
				markOutput()
				reasoningBuf.WriteString(choice.Delta.ReasoningContent)
				if a.onThinking != nil {
					a.onThinking(choice.Delta.ReasoningContent)
				}
				// workflowRole is excluded: reasoning naturally repeats when the
				// model works on the same problem across workflow passes, and
				// the Run loop below never consumes a.reasoningNgramTriggered
				// for workflowRole agents — feeding it here anyway would cut
				// every subsequent stream in the turn with no recovery, since
				// the monitor's window is never reset.
				if !a.workflowRole && a.reasoningNgram != nil && a.reasoningNgram.Feed(choice.Delta.ReasoningContent) {
					a.reasoningNgramTriggered = true
					// Cut the stream immediately — don't wait for the
					// server to finish sending.  The remaining tokens
					// are wasted work from a model stuck in a loop.
					// httpResp.Body.Close() (deferred in streamCompletion)
					// will reset the connection.
					fmt.Fprintln(out, "\n[⚠ reasoning repetition detected — stream cut]")
					break
				}
			}
			if choice.Delta.Content.Text != "" {
				markOutput()
			}
			processContentToken(choice.Delta.Content.Text, det, textBuf, out)
			if len(choice.Delta.ToolCalls) > 0 {
				markOutput()
			}
			accumulateNativeToolCalls(choice.Delta.ToolCalls, partialTools)
			if choice.FinishReason != "" {
				finishReason = choice.FinishReason
			}
		}
		if a.reasoningNgramTriggered {
			break
		}
	}
	if err := scanner.Err(); err != nil {
		a.logWarnSess(sessionID, "stream read failed",
			"model", a.model, "agent", a.logRole(),
			"err", err.Error(),
			"lines_scanned", lines.Load(),
			"elapsed_since_start", time.Since(streamStartedAt).String(),
			"elapsed_since_last_chunk", time.Since(time.Unix(0, lastLineAtNano.Load())).String(),
			"content_bytes", textBuf.Len(),
			"reasoning_bytes", reasoningBuf.Len(),
			"tool_call_fragments", len(partialTools),
			"retryable", workflow.IsRetryableTurnError(err))
		return nil, 0, 0, 0, 0, "", "", err
	}
	a.logDebugSess(sessionID, "stream read completed",
		"model", a.model, "agent", a.logRole(),
		"lines_scanned", lines.Load(),
		"elapsed", time.Since(streamStartedAt).String(),
		"content_bytes", textBuf.Len(),
		"reasoning_bytes", reasoningBuf.Len(),
		"finish_reason", finishReason)
	if timing != nil && !firstOut.IsZero() {
		if !reqStart.IsZero() {
			timing.TTFT = firstOut.Sub(reqStart)
		}
		timing.Decode = lastOut.Sub(firstOut)
	}
	return collectNativeToolCalls(partialTools), promptTokens, completionTokens, cacheRead, imageTokens, reasoningBuf.String(), finishReason, nil
}

func processContentToken(token string, det *StreamDetector, textBuf *strings.Builder, out io.Writer) {
	if token == "" {
		return
	}
	flush, _ := det.Feed(token)
	if len(flush) > 0 {
		textBuf.Write(flush)
		fmt.Fprint(out, string(flush))
	}
}

// accumulateNativeToolCalls folds streamed tool_calls deltas into partialTools,
// keyed by stream index. A delta carrying a fresh id opens a new call: MiMo's
// streaming parser has been observed reusing one index for several calls
// (and sending a failed call's arguments before any id/name), and plain
// concatenation then fused them into one unparseable call — destroying the
// valid ones alongside the broken one.
func accumulateNativeToolCalls(tcs []toolCall, partialTools map[int]*toolCall) {
	for _, tc := range tcs {
		pt, ok := partialTools[tc.Index]
		if !ok {
			pt = &toolCall{Type: "function"}
			partialTools[tc.Index] = pt
		}
		if tc.ID != "" && tc.ID != pt.ID {
			switch {
			case pt.ID != "":
				// The server moved on to a new call on this index; the previous
				// one is done. It is the server — not a cut stream — that
				// dropped its closing brace in the observed cases, so repair it.
				if pt.Function.Name != "" {
					prev := toolCall{ID: pt.ID, Type: pt.Type, Function: pt.Function, Index: pt.Index}
					prev.Function.Arguments = normalizeToolArgs(prev.Function.Arguments, true)
					pt.displaced = append(pt.displaced, prev)
				}
				pt.ID, pt.Function = "", toolCallFunction{}
			case pt.Function.Name == "":
				// Arguments with no id/name ahead of this header belong to a call
				// the server failed to announce (its text was leaked into content).
				if pt.Function.Arguments != "" {
					pt.orphans = append(pt.orphans, pt.Function.Arguments)
				}
				pt.Function = toolCallFunction{}
			}
		}
		if tc.ID != "" {
			pt.ID = tc.ID
		}
		pt.Function.Name += tc.Function.Name
		pt.Function.Arguments += tc.Function.Arguments
	}
}

// normalizeToolArgs returns args unchanged when valid JSON. Otherwise it
// keeps the first complete JSON value when several were concatenated, and —
// only when repairBrace is set — retries with a closing "}" appended.
func normalizeToolArgs(args string, repairBrace bool) string {
	if args == "" || json.Valid([]byte(args)) {
		return args
	}
	dec := json.NewDecoder(strings.NewReader(args))
	var first json.RawMessage
	if err := dec.Decode(&first); err == nil {
		return string(first)
	}
	if repairBrace && json.Valid([]byte(args+"}")) {
		return args + "}"
	}
	return args
}

func collectNativeToolCalls(partialTools map[int]*toolCall) []toolCall {
	// Sort indices so tool calls are returned in stream order regardless of
	// whether the server uses 0-based or 1-based (e.g. Copilot API) indexing.
	indices := make([]int, 0, len(partialTools))
	for i := range partialTools {
		indices = append(indices, i)
	}
	sort.Ints(indices)
	var out []toolCall
	for _, i := range indices {
		tc := partialTools[i]
		if tc == nil {
			continue
		}
		out = append(out, tc.displaced...)
		if tc.Function.Name != "" {
			c := *tc
			c.displaced = nil
			c.Function.Arguments = normalizeToolArgs(c.Function.Arguments, false)
			out = append(out, c)
		}
	}
	return out
}

// Classify asks the model to classify whether a prompt should be handled locally
// or escalated. Routes to Bedrock Converse when useBedrockNative is set.
func (a *Agent) Classify(ctx context.Context, prompt string) (bool, error) {
	if a.useBedrockNative {
		return a.bedrockClassify(ctx, prompt)
	}
	if a.useResponsesAPI {
		return a.responsesClassify(ctx, prompt)
	}
	classifyPromptText := classifyPrompt(prompt)

	req := chatRequest{
		Model: a.model,
		Messages: []Message{
			{Role: "user", Content: classifyPromptText},
		},
		Stream:      false,
		Temperature: 0,
	}

	body, err := json.Marshal(req)
	if err != nil {
		return false, err
	}
	if a.logContext {
		obs.LogPayload(a.inferenceURL()+" [classify]", body, a.jobAttrs()...)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost,
		a.inferenceURL(), bytes.NewReader(body))
	if err != nil {
		return false, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := a.client.Do(httpReq)
	if err != nil {
		return false, fmt.Errorf("inference server unreachable: %w", err)
	}
	defer httpResp.Body.Close()

	var result struct {
		Choices []struct {
			Message struct {
				Content contentText `json:"content"`
			} `json:"Message"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage,omitempty"`
	}
	if err := json.NewDecoder(httpResp.Body).Decode(&result); err != nil {
		return false, err
	}
	if result.Usage != nil {
		obs.RecordTokens(ctx, a.model, "router", result.Usage.PromptTokens, result.Usage.CompletionTokens)
	}

	if len(result.Choices) == 0 {
		return false, nil
	}
	answer := strings.TrimSpace(strings.ToLower(result.Choices[0].Message.Content.Text))
	return strings.HasPrefix(answer, "escalate"), nil
}

// ErrCompactionUnsupported is returned by Summarize for providers that don't
// go through the plain OpenAI-compatible chat_completions path (Bedrock, the
// Responses API). Callers should fall back to a plain hard-drop of history
// rather than blocking a turn on an unimplemented request shape.
var ErrCompactionUnsupported = errors.New("compaction summarization not supported for this provider")

// Summarize asks the model for a concise summary of text — used to compact
// conversation history that would otherwise be hard-dropped once it exceeds
// the message budget (see cmd/milk/main.go's trimLocalMessagesWithCompaction
// and docs/internal/analysis/prompt-context-management-review.md §8 rec #4). It is a plain,
// single-shot, non-streaming, tool-free completion call — deliberately not
// routed through Run/runToolLoop, which carry tool-calling, memory, and
// percept side effects that have no place in a one-off summarization call.
func (a *Agent) Summarize(ctx context.Context, text string) (string, session.TokenUsage, error) {
	if a.useBedrockNative || a.useResponsesAPI {
		return "", session.TokenUsage{}, ErrCompactionUnsupported
	}
	prompt := "Summarize the following conversation history concisely, in prose, preserving " +
		"any facts, decisions, file paths, or constraints a continuing conversation would need. " +
		"Do not add commentary about the summarization itself — respond with only the summary.\n\n" + text

	req := chatRequest{
		Model:       a.model,
		Messages:    []Message{{Role: "user", Content: prompt}},
		Stream:      false,
		Temperature: 0,
	}
	body, err := json.Marshal(req)
	if err != nil {
		return "", session.TokenUsage{}, err
	}
	if a.logContext {
		obs.LogPayload(a.inferenceURL()+" [compaction]", body, a.jobAttrs()...)
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, a.inferenceURL(), bytes.NewReader(body))
	if err != nil {
		return "", session.TokenUsage{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")

	httpResp, err := a.client.Do(httpReq)
	if err != nil {
		return "", session.TokenUsage{}, fmt.Errorf("inference server unreachable: %w", err)
	}
	defer httpResp.Body.Close()
	if httpResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(httpResp.Body)
		return "", session.TokenUsage{}, serverError(httpResp.StatusCode, b)
	}

	var result struct {
		Choices []struct {
			Message struct {
				Content contentText `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage *struct {
			PromptTokens     int64 `json:"prompt_tokens"`
			CompletionTokens int64 `json:"completion_tokens"`
		} `json:"usage,omitempty"`
	}
	if err := json.NewDecoder(httpResp.Body).Decode(&result); err != nil {
		return "", session.TokenUsage{}, err
	}
	var usage session.TokenUsage
	if result.Usage != nil {
		usage = session.TokenUsage{Prompt: result.Usage.PromptTokens, Completion: result.Usage.CompletionTokens}
		obs.RecordTokens(ctx, a.model, a.logRole()+":compaction", usage.Prompt, usage.Completion)
	}
	if len(result.Choices) == 0 {
		return "", usage, errors.New("compaction: no choices in response")
	}
	return strings.TrimSpace(result.Choices[0].Message.Content.Text), usage, nil
}

// Ping checks whether the inference server is reachable and pre-seeds the
// tool-format detector from the loaded model name when possible.
// For remote providers without a /health endpoint (e.g. Bedrock), the health
// check is skipped and the agent is assumed reachable.
func (a *Agent) Ping(ctx context.Context) error {
	if !a.skipHealthCheck {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/health", nil)
		if err != nil {
			return err
		}
		resp, err := a.client.Do(req)
		if err != nil {
			return fmt.Errorf("inference server unreachable at %s: %w", a.baseURL, err)
		}
		resp.Body.Close()
	}

	// Best-effort: query /v1/models to pre-seed the format detector.
	// Skip for Bedrock native path — it doesn't expose /v1/models and the
	// Converse API doesn't use the stream format detector at all.
	if !a.useBedrockNative {
		a.seedFormatFromModels(ctx)
	}
	return nil
}

// seedFormatFromModels calls GET /v1/models and, if successful, uses the first
// model's ID to pre-seed detectedFormat via GuessFormatFromModel.
func (a *Agent) seedFormatFromModels(ctx context.Context) {
	if a.detectedFormat != ToolFormatUnknown {
		return // already confirmed, no need to guess
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.baseURL+"/v1/models", nil)
	if err != nil {
		return
	}
	resp, err := a.client.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()

	var body struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil || len(body.Data) == 0 {
		return
	}
	if f := GuessFormatFromModel(body.Data[0].ID); f != ToolFormatUnknown {
		a.detectedFormat = f
	}
}

// regionFromBedrockURL extracts the AWS region from a Bedrock runtime URL.
// "https://bedrock-runtime.eu-central-1.amazonaws.com" → "eu-central-1"
func regionFromBedrockURL(rawURL string) string {
	host := rawURL
	if i := strings.Index(host, "://"); i >= 0 {
		host = host[i+3:]
	}
	if i := strings.Index(host, "/"); i >= 0 {
		host = host[:i]
	}
	// host is e.g. "bedrock-runtime.eu-central-1.amazonaws.com"
	parts := strings.SplitN(host, ".", 3)
	if len(parts) >= 2 {
		return parts[1]
	}
	return ""
}
