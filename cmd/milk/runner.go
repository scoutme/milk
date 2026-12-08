package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/scoutme/milk/internal/agent/aider"
	"github.com/scoutme/milk/internal/agent/claude"
	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/agent/smolagent"
	"github.com/scoutme/milk/internal/agent/subprocess"
	"github.com/scoutme/milk/internal/agentprompt"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/escalation"
	"github.com/scoutme/milk/internal/instructions"
	"github.com/scoutme/milk/internal/mcp"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/session"
)

// permissionManagementInstruction is appended to the claude-cli static context
// when ExperimentalPermissionManagement is enabled. It instructs Claude to
// terminate gracefully on "Stream closed" pre-flight denials so milk can grant
// the permission and respawn the turn, rather than attempting workarounds.
const permissionManagementInstruction = `

## Permission management (milk-managed)
If a tool call returns an error with content that includes "Stream closed", it
means milk has not yet granted the required permission for that tool or directory.
Do NOT retry the tool, attempt workarounds, or continue the task.
Instead, output exactly one short message such as:
  "Pausing — milk needs to grant permission for [tool name] before I can continue."
then end your turn immediately with no further output or tool calls.
Milk will automatically prompt the user for the permission and resume your task.`

// AgentRole distinguishes primary from escalation so runners can apply
// role-specific behaviour (e.g. history scoping, context builder choice).
type AgentRole int

const (
	RolePrimary    AgentRole = iota
	RoleEscalation AgentRole = iota
	// RoleWorkflow is used for agents acting as workflow step executors (designer,
	// generator, evaluator). They receive a clean system prompt — no escalation
	// framing, no session orientation, no repeated-prompt guard.
	RoleWorkflow AgentRole = iota
)

// workflowJournalPollInterval is how often we stat the workflow journal file
// while waiting for a background workflow to complete. Pure local I/O — no API cost.
const workflowJournalPollInterval = 5 * time.Second

// workflowResumeTimeout is the deadline applied to the single --resume API call
// issued after the workflow journal signals completion. Independent of the turn
// deadline, which may have already expired while waiting for the workflow.
const workflowResumeTimeout = 10 * time.Minute

// TurnResult is the normalised output of a single agent inference turn.
type TurnResult struct {
	Text             string
	NewSessionID     string // non-empty when runner opened a new session; caller must persist
	EscalationReason string // non-empty when subprocess primary requested hand-off
	EndsWithQ        bool
	InputTokens      int64
	OutputTokens     int64
	CacheRead        int64
	CacheCreate      int64
	CostUSD          float64
	// Throughput timing for this turn's measured completion requests (local
	// and claude-cli runners). Zero for runners with no timing source (generic
	// subprocess) and for local runners, whose timing flows live through the
	// agent's onTokens callback instead of through the result — mirroring how
	// the token fields above are zero for local runners for the same reason.
	TTFT     time.Duration
	Decode   time.Duration
	Requests int64
	// Subagent token usage — populated when the escalation agent's result
	// includes subagent_usage (subagents spawned via the Agent tool).
	SubagentInputTokens  int64
	SubagentOutputTokens int64
	SubagentCacheRead    int64
	SubagentCacheCreate  int64
	HasSubagentTokens    bool
	// Workflow token usage — populated when the escalation agent's result
	// includes workflow_usage (background workflows).
	WorkflowInputTokens  int64
	WorkflowOutputTokens int64
	WorkflowCacheRead    int64
	WorkflowCacheCreate  int64
	HasWorkflowTokens    bool
	// WorkflowStart is non-nil when a local-provider agent called the
	// start_workflow tool — see local.WorkflowStartSignal's doc comment for
	// why the signal has to surface here instead of being acted on directly
	// inside internal/agent/local. The dispatcher (dispatch.go) is
	// responsible for actually launching it.
	WorkflowStart *local.WorkflowStartSignal
	// Trail is the turn's tool activity (local-provider agents), persisted
	// with the assistant turn so the agent's next turns can replay it.
	Trail []session.TrailStep
	// Sent and FinalReasoning (local-provider agents) are the user message as
	// sent and the final reply's reasoning, persisted as Turn.Sent and
	// Turn.SentReasoning for verbatim replay (ADR-0112).
	Sent           string
	FinalReasoning string
}

// TurnCallbacks carries the tag-intercept callbacks wired per-turn by the dispatcher.
type TurnCallbacks struct {
	OnNeed     func(body string)
	OnPercept  func(body, consumerHint string)
	OnEscalate func(reason string) // nil for escalation runners (they never self-escalate)
	OnResponse func(text string)   // called with the agent's final text after a successful turn
	// OnResponseSegment, when set, is called with each contiguous chunk of
	// assistant text as it completes — before each tool call and once more for
	// the trailing text. Concatenating every call in order reproduces the full
	// response. Only cliRunner and localRunner support this; other runners
	// simply never call it, and the caller falls back to OnResponse.
	OnResponseSegment func(text string)
	// WorkflowHost reports that the caller can launch a workflow the agent
	// starts with start_workflow (the TUI); without one the tool is not
	// offered (ADR-0113).
	WorkflowHost bool
}

// TurnRunner abstracts provider-specific inference for one agent turn.
// It is responsible only for invoking the underlying agent and returning a
// TurnResult. All session bookkeeping (state transitions, turn recording,
// token accounting) is done by the dispatch layer (runPrimary / runEscalation).
type TurnRunner interface {
	// Name returns the display name used in logs and status lines.
	Name() string
	// IsCLI reports whether this runner invokes the claude CLI subprocess.
	// Image delivery needs no host-side decision anymore: every runner
	// resolves its own images from the turn's ctx parts (cliRunner stages
	// @temp-file references via stageCLIImageRefs, localRunner sends
	// multipart parts) — see ADR-0074's amendments.
	IsCLI() bool
	// Ping checks whether the underlying agent binary or endpoint is reachable.
	Ping() error
	// Execute runs one inference turn. sessionID is the existing session to
	// resume (empty → first turn). ctxMode, nonce, percepts, and injectInstructions
	// are pre-computed by the dispatcher. cbs carries tag callbacks wired for this turn.
	Execute(
		ctx context.Context,
		cfg config.Config,
		sess *session.Session,
		mem *memory.Store,
		role AgentRole,
		ctxMode escalation.ContextMode,
		sessionID, nonce string,
		percepts []string,
		injectInstructions bool,
		prompt string,
		cbs TurnCallbacks,
		out io.Writer,
	) (TurnResult, error)
	// RunToolCall executes a single lightweight inference call with no session
	// bookkeeping. images are forwarded from a calling agent that couldn't
	// attach them itself (see local.ToolAgentDispatcher). localRunner sends
	// them via per-call ctx (local.WithImageParts, issue #297), cliRunner
	// stages them as @temp-file references (stageCLIImageRefs);
	// subprocessRunner accepts but cannot use them (it appends a
	// could-not-forward note).
	// Returns the agent's text response or an error.
	RunToolCall(ctx context.Context, cfg config.Config, prompt string, images []local.ContentPart, out io.Writer) (string, error)
}

// ── localRunner ──────────────────────────────────────────────────────────────

type localRunner struct {
	agent *local.Agent
	name  string
	// mem is the memory store handle made available to this runner's
	// stateless tool-agent calls (RunToolCall), so the four memory tools
	// (record_memory, get_memory, list_memory, forget_memory) are registered
	// and functional there too — issue #172: a tool-agent's system prompt
	// mandates those tools, so it must actually have them. nil disables them
	// (same as every other mem=nil call site).
	mem *memory.Store
	// turnAgent is the per-turn agent Execute derived from agent (limits,
	// context profile, unavailable tools — ADR-0113). The cache-warm reshape
	// renders the next request's system prompt through it, so the re-primed
	// prefix is the one the next turn really sends.
	turnAgent *local.Agent
}

func newLocalRunner(agent *local.Agent, name string) *localRunner {
	return &localRunner{agent: agent, name: name}
}

func (r *localRunner) Name() string { return r.name }
func (r *localRunner) IsCLI() bool  { return false }
func (r *localRunner) Ping() error  { return r.agent.Ping(context.Background()) }

// FirstPayload exposes the wrapped agent's first-request payload
// composition (issue #462's meter) so one-shot stream-json output can carry
// it on the result line. Nil-agent runners report none.
func (r *localRunner) FirstPayload() (local.PayloadInfo, bool) {
	if r == nil || r.agent == nil {
		return local.PayloadInfo{}, false
	}
	return r.agent.FirstPayload()
}

func (r *localRunner) Execute(
	ctx context.Context,
	cfg config.Config,
	sess *session.Session,
	mem *memory.Store,
	role AgentRole,
	ctxMode escalation.ContextMode,
	sessionID, nonce string,
	percepts []string,
	injectInstructions bool,
	prompt string,
	cbs TurnCallbacks,
	out io.Writer,
) (TurnResult, error) {
	ac := agentConfigForRole(cfg, role)

	// The config resolver signals "unlimited" (limits.max_tool_iterations:
	// -1) as 0, but local.MemConfig reads 0 as "use the built-in default" —
	// pass the loop's negative sentinel instead, or an unlimited budget
	// would silently behave like the default cap.
	maxIter := cfg.AgentMaxToolIterations(ac)
	if maxIter == 0 {
		maxIter = -1
	}

	agent := r.agent.WithMemConfig(local.MemConfig{
		ResultMaxBytes:       cfg.AgentMemoryResultMaxByteCount(ac),
		ToolResultMaxBytes:   cfg.AgentToolResultMaxByteCount(ac),
		ReinjectionTurns:     cfg.AgentMemoryReinjectionTurnThreshold(ac, role == RolePrimary),
		ReinjectionBytes:     cfg.AgentMemoryReinjectionByteThreshold(ac, role == RolePrimary),
		RelevanceGateEnabled: cfg.AgentPerceptRelevanceGateEnabled(ac),
		MaxToolIterations:    maxIter,
		ToolOutputDir:        toolOutputDir(),
	}).WithToolTimeout(cfg.AgentToolTimeout(ac)).
		WithMaxPayloadBytes(cfg.AgentMaxPayloadBytes(ac)).
		WithCompactionTrigger(cfg.AgentCompactionTriggerTokens(ac)).
		WithPayloadCompactionThreshold(cfg.AgentPayloadTrimCompactionThreshold(ac)).
		WithEscalateAfterRecoveries(cfg.AgentEscalateAfterRecoveries(ac)).
		WithProjectMapBudget(cfg.AgentContextWindowTokens(ac)).
		WithContextReduction(cfg.AgentContextReduction(&ac), cfg.AgentContextPressureDenominator(&ac)).
		WithContextProfile(cfg.AgentSmallContext(ac), cfg.AgentToolSearchMinSavings(ac)).
		WithUnavailableTools(unavailableTools(ctx, cfg, role, cbs)...)
	r.turnAgent = agent

	// Apply custom prompt (prompt / prompt_file in agent config) when set.
	if ac.Prompt != "" || ac.PromptFile != "" {
		vars := buildPromptVars(sess, percepts, cfg)
		if rendered, err := agentprompt.Render(ac, vars); err != nil {
			fmt.Fprintf(os.Stderr, "%s warning: custom prompt render failed for agent %q: %v\n", milkTag(), ac.Name, err)
		} else if rendered != "" {
			agent = agent.WithCustomPrompt(rendered)
		}
	}

	if role == RoleWorkflow {
		agent = agent.AsWorkflowExecutor()
	}

	if cbs.OnResponseSegment != nil {
		agent = agent.WithOnResponseSegment(cbs.OnResponseSegment)
	}

	primaryName := cfg.ActiveAgent().Name
	escalationName := cfg.EscalationAgentConfig().Name

	agent = agent.WithTagCallbacks(nonce, primaryName, escalationName,
		cbs.OnNeed,
		func(body, hint string) {
			if cbs.OnPercept != nil {
				cbs.OnPercept(body, hint)
			}
		},
	)

	history, turnCtx := buildTurnHistory(ctx, agent, cfg, sess, role, ctxMode, percepts, !ac.DisableCompaction)
	if turnCtx != "" {
		// Stable layout: percepts/goal/orientation ride the user message, not the history.
		ctx = local.WithTurnContext(ctx, turnCtx)
	}

	updatedHistory, err := agent.Run(ctx, history, prompt, out, sess, mem)
	if err != nil {
		if esc, ok := err.(*local.EscalationSignal); ok {
			return TurnResult{EscalationReason: esc.Reason}, nil
		}
		if ws, ok := err.(*local.WorkflowStartSignal); ok {
			return TurnResult{WorkflowStart: ws, Trail: agent.TurnTrail()}, nil
		}
		// On connection failure, auto-start the server if run_cmd is configured
		// and retry once. This handles the case where the server was stopped
		// (manually or between sessions) but milk is already running.
		if ac.RunCmd != "" && isConnectionRefused(err) {
			if startErr := ensureServerRunning(ctx, ac.URL, ac.RunCmd, ac.Name); startErr == nil {
				updatedHistory, err = agent.Run(ctx, history, prompt, out, sess, mem)
			}
		}
		if err != nil {
			if esc, ok := err.(*local.EscalationSignal); ok {
				return TurnResult{EscalationReason: esc.Reason}, nil
			}
			if ws, ok := err.(*local.WorkflowStartSignal); ok {
				return TurnResult{WorkflowStart: ws, Trail: agent.TurnTrail()}, nil
			}
			return TurnResult{Trail: agent.TurnTrail(), Sent: agent.TurnSent()}, err
		}
	}

	text := ""
	if len(updatedHistory) > 0 {
		last := updatedHistory[len(updatedHistory)-1]
		if last.Role == "assistant" {
			text = last.Content
		}
	}
	return TurnResult{Text: text, EndsWithQ: endsWithQuestion(text), Trail: agent.TurnTrail(),
		Sent: agent.TurnSent(), FinalReasoning: agent.TurnFinalReasoning()}, nil
}

// buildTurnHistory is the request-history pipeline at the top of
// localRunner.Execute, factored out so the cache-warm reshape seam
// (reshapeCacheWarm) can rebuild the same shape the next turn's request will
// carry once the current turn is persisted: same builder
// (sessionToUnifiedMessagesWithBoundary for the primary,
// escalationLocalHistory*WithBoundary for the escalation), same
// percepts/orientation system-message prepends, same goal-boundary trim.
//
// useCompaction selects the summarizing trim
// (trimLocalMessagesWithCompactionHint) over the hard-drop trim
// (trimLocalMessagesHint). The reshape path passes false: a compaction summary
// is generated fresh for every call and span set, so a reshape-time summary
// could never match the next turn's request past that point anyway — and an
// extra inference call for a prefix match that cannot happen is waste. The
// hard-drop trim is deterministic and matches the next turn exactly whenever
// no compaction fires there (the trims only act once the history outgrows the
// message budget).
//
// agent supplies the system-prompt overhead estimate the message-budget trim
// subtracts (and the summarizer when useCompaction); it may be nil, in which
// case the budget math skips the overhead estimate and compaction falls back
// to the hard-drop trim.
func buildTurnHistory(ctx context.Context, agent *local.Agent, cfg config.Config, sess *session.Session, role AgentRole, ctxMode escalation.ContextMode, percepts []string, useCompaction bool) ([]local.Message, string) {
	ac := agentConfigForRole(cfg, role)
	stable := ac.StablePromptLayout()
	// turnCtx is the stable layout's per-turn dynamic context (see
	// local.WithTurnContext): returned to the caller instead of being prepended
	// to history, so the history — the cached prefix — stays append-only.
	var turnCtx string
	// Build history depending on role and context mode.
	var history []local.Message
	switch role {
	case RoleWorkflow:
		// Workflow executors get a fresh empty history — their context comes
		// entirely from the workflow prompt, not from the REPL session.
		history = nil

	case RoleEscalation:
		// Inject orientation as a system message, build appropriately-scoped history.
		orientationText := escalation.BuildDynamicContext(sess, ctxMode, percepts)
		perceptsText := escalation.FormatPercepts(percepts)
		skipOther := cfg.ExperimentalLazyHistoryManagement

		isFirst := !session.EscalationEverActive(sess) || ctxMode == escalation.ContextModeFirst
		var needAt int
		if isFirst && session.EscalationEverActive(sess) {
			history, needAt = escalationLocalHistoryFreshWithBoundaryR(sess, ac.Name, skipOther, trailRetention(cfg, ac))
		} else {
			history, needAt = escalationLocalHistoryWithBoundaryR(sess, ac.Name, skipOther, trailRetention(cfg, ac))
		}
		hint := trimHint{boundary: needAt}
		if stable {
			turnCtx = strings.TrimSpace(strings.TrimSpace(orientationText) + "\n\n" + strings.TrimSpace(perceptsText))
		} else {
			if perceptsText != "" {
				history = append([]local.Message{{Role: "system", Content: perceptsText}}, history...)
				hint.lead++
			}
			if orientationText != "" {
				history = append([]local.Message{{Role: "system", Content: orientationText}}, history...)
				hint.lead++
			}
		}
		hint.shiftBoundary()

		msgBudget := cfg.AgentMessageBudget(ac)
		if msgBudget > 0 {
			// Budget parity with the primary path: orientation (brief, need,
			// summary brick) is overhead the transcript must not pay for —
			// escalation should not receive a smaller working context than the
			// primary had. The brick is a TL;DR index (context_budget_chars,
			// default 3000) into the transcript now carrying the tool
			// evidence, so total request size stays roughly flat.
			overhead := 0
			if agent != nil {
				overhead = agent.SystemOverheadChars(sess)
			}
			msgBudget = max(1, msgBudget-overhead-len(turnCtx))
		}
		if !useCompaction {
			if trimmed, ok := trimLocalMessagesHint(history, msgBudget, hint); ok {
				history = trimmed
			}
		} else if trimmed, ok := trimLocalMessagesWithCompactionHint(ctx, agent, sess, history, msgBudget, hint); ok {
			history = trimmed
		}

	default: // RolePrimary
		var needAt int
		history, needAt = sessionToUnifiedMessagesWithBoundaryR(sess, ac.Name, cfg.ExperimentalLazyHistoryManagement, trailRetention(cfg, ac))
		hint := trimHint{boundary: needAt}

		// Orientation: percepts and current need, mirroring the context the
		// escalation agent always receives. Classic layout prepends them as
		// system messages; the stable layout collects them into turnCtx.
		var needText string
		if perceptsText := escalation.FormatPercepts(percepts); perceptsText != "" && !stable {
			history = append([]local.Message{{Role: "system", Content: perceptsText}}, history...)
			hint.lead++
		}
		if sess.CurrentNeed != "" {
			label := "[Current user goal]\n"
			if sess.CurrentNeedSetAt > 0 {
				turnsAgo := (len(sess.History) + 1) - (sess.CurrentNeedSetAt - 1)
				if turnsAgo >= 4 {
					label = "[Last known user goal — may already be fulfilled; verify from conversation history before acting]\n"
				}
			}
			content := label + sess.CurrentNeed
			// Goal-switch supersession (same marker as escalation.BuildDynamicContext,
			// PR #361): on a switched goal the head+tail trim keeps the stale
			// original ask at the top — mark it superseded right below the goal.
			if sess.NeedChangedSinceLastEscalation() || sess.NeedSupersedesEarlier() {
				content += "\n\n[Goal changed — earlier requests in this transcript are superseded by the goal above]"
			}
			if stable {
				needText = content
			} else {
				history = append([]local.Message{{Role: "system", Content: content}}, history...)
				hint.lead++
			}
		}
		if stable {
			turnCtx = strings.TrimSpace(needText + "\n\n" + strings.TrimSpace(escalation.FormatPercepts(percepts)))
		}
		hint.shiftBoundary()

		msgBudget := cfg.AgentMessageBudget(ac)
		if msgBudget > 0 {
			overhead := 0
			if agent != nil {
				overhead = agent.SystemOverheadChars(sess)
			}
			msgBudget = max(1, msgBudget-overhead-len(turnCtx))
		}
		if !useCompaction {
			if trimmed, ok := trimLocalMessagesHint(history, msgBudget, hint); ok {
				history = trimmed
			}
		} else if trimmed, ok := trimLocalMessagesWithCompactionHint(ctx, agent, sess, history, msgBudget, hint); ok {
			history = trimmed
		}
	}
	return history, turnCtx
}

// cacheWarmReshaper is the optional seam to the local agent's idle cache-warm
// replay (issue #471's shape fix). Only localRunner implements it: it wraps
// the one agent whose next-turn request is rebuilt from sess.History, so there
// is a settled shape to re-prime the replay with. cliRunner and
// subprocessRunner keep their conversation state outside sess.History — their
// next request is not rebuilt from the session — and simply do not satisfy the
// interface.
type cacheWarmReshaper interface {
	ReshapeCacheWarm(ctx context.Context, sess *session.Session, history []local.Message)
}

var _ cacheWarmReshaper = (*localRunner)(nil)

// ReshapeCacheWarm re-primes the wrapped agent's pending idle cache-warm
// replay with the settled next-turn history shape (see
// local.Agent.ReshapeCacheWarm).
func (r *localRunner) ReshapeCacheWarm(ctx context.Context, sess *session.Session, history []local.Message) {
	if r == nil || r.agent == nil {
		return
	}
	r.reshapeAgent().ReshapeCacheWarm(ctx, sess, history)
}

// reshapeAgent is the agent whose settings the next request will carry: the
// last per-turn agent when a turn has run, else the base agent.
func (r *localRunner) reshapeAgent() *local.Agent {
	if r.turnAgent != nil {
		return r.turnAgent
	}
	return r.agent
}

// reshapeCacheWarm rebuilds the just-settled turn's next-request history —
// with buildTurnHistory, the same builder Execute uses at its top, run against
// the now-persisted sess.History — and hands it to the runner's cache-warm
// reshape seam. The dispatch layer calls it right after a turn is recorded
// (synchronously, well before the replay's idle timer can fire). A no-op for
// runners without the seam (cliRunner, subprocessRunner).
func reshapeCacheWarm(ctx context.Context, runner TurnRunner, cfg config.Config, sess *session.Session, role AgentRole, ctxMode escalation.ContextMode, percepts []string) {
	cr, ok := runner.(cacheWarmReshaper)
	if !ok {
		return
	}
	// Prefer the wrapped agent where there is one (the production seam): its
	// system-prompt overhead is part of the message-budget math the next
	// turn's trim will apply.
	var agent *local.Agent
	if lr, ok := runner.(*localRunner); ok {
		agent = lr.reshapeAgent()
	}
	// Never compact at reshape time — see buildTurnHistory.
	settled, _ := buildTurnHistory(ctx, agent, cfg, sess, role, ctxMode, percepts, false)
	cr.ReshapeCacheWarm(ctx, sess, settled)
}

// endsWithQuestion reports whether the last non-empty line of text ends with
// '?'. Mirrors internal/agent/claude/stream.go's endsWithQuestion and
// internal/agent/subprocess/parse.go's endsWithQ for local-agent turns, which
// have no equivalent of their own.
func endsWithQuestion(text string) bool {
	last := strings.TrimRight(text, " \t\n\r")
	if last == "" {
		return false
	}
	if idx := strings.LastIndexByte(last, '\n'); idx >= 0 {
		last = last[idx+1:]
	}
	last = strings.TrimSpace(last)
	return len(last) > 0 && last[len(last)-1] == '?'
}

func (r *localRunner) RunToolCall(ctx context.Context, _ config.Config, prompt string, images []local.ContentPart, out io.Writer) (string, error) {
	// history must be the prior turns only, per Run's contract — a stateless
	// tool-agent call has none. Passing prompt as history too (as this used to)
	// made isRepeatedPrompt see the current prompt as an exact repeat of itself
	// (score 1.0 >= the 0.9 threshold) and force-escalate on every single call.
	//
	// sess must be non-nil: Run unconditionally dereferences sess.CWD once past
	// the repeated-prompt check (every other caller passes a real session; this
	// was the only nil one, and used to never reach that line because the
	// history bug above always escalated first). Mirrors RunBackgroundTask's
	// bgSess := &session.Session{CWD: cwd} — a bare session for a stateless call.
	cwd, _ := os.Getwd()
	toolSess := &session.Session{CWD: cwd}
	if len(images) > 0 {
		// Reuses Run's own vision gate: this agent attaches them if
		// "vision": true, otherwise drops with a note. Per-call ctx, not the
		// shared instance field (issue #297) — this agent is shared with
		// background workflows running concurrently.
		ctx = local.WithImageParts(ctx, images)
	}
	updatedMsgs, err := r.agent.Run(ctx, nil, prompt, out, toolSess, r.mem)
	if err != nil {
		// Defense in depth: WithToolAgentRole already excludes the "escalate" tool,
		// but if one somehow still fires (e.g. a stale schema list), degrade to a
		// clear text result instead of hard-failing the whole tool-agent call —
		// there is no session or escalation runner behind a stateless RunToolCall
		// for it to escalate into.
		if esc, ok := errors.AsType[*local.EscalationSignal](err); ok {
			return fmt.Sprintf("(this agent requested escalation instead of answering directly: %s)", esc.Reason), nil
		}
		if ws, ok := errors.AsType[*local.WorkflowStartSignal](err); ok {
			return fmt.Sprintf("(this agent requested workflow %q instead of answering directly — not supported for a stateless tool-agent call)", ws.Name), nil
		}
		return "", err
	}
	for i := len(updatedMsgs) - 1; i >= 0; i-- {
		if updatedMsgs[i].Role == "assistant" {
			return updatedMsgs[i].Content, nil
		}
	}
	return "", nil
}

// switchWriter is an io.Writer whose target can be swapped atomically mid-stream.
// It is used to redirect Claude's output into a side buffer when AskUserQuestion
// is announced, so the question text can be suppressed if milk handles it itself.
type switchWriter struct {
	mu     sync.Mutex
	target io.Writer
}

func (w *switchWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	t := w.target
	w.mu.Unlock()
	return t.Write(p)
}

func (w *switchWriter) redirectTo(t io.Writer) {
	w.mu.Lock()
	w.target = t
	w.mu.Unlock()
}

// ── cliRunner ─────────────────────────────────────────────────────────────────

type cliRunner struct {
	agent      *claude.Agent
	name       string
	pc         permContext
	newInput   func() inputReader // produces an inputReader for permission prompts
	mcpServers []config.MCPServerConfig
}

func newCLIRunner(agent *claude.Agent, name string, pc permContext, newInput func() inputReader) *cliRunner {
	return &cliRunner{agent: agent, name: name, pc: pc, newInput: newInput}
}

// withMCPServers returns a copy of the cliRunner that passes the given MCP servers
// to the Claude CLI subprocess via --mcp-config.
func (r *cliRunner) withMCPServers(servers []config.MCPServerConfig) *cliRunner {
	c := *r
	c.mcpServers = servers
	return &c
}

func (r *cliRunner) Name() string { return r.name }
func (r *cliRunner) IsCLI() bool  { return true }
func (r *cliRunner) Ping() error  { return r.agent.Ping() }

func (r *cliRunner) Execute(
	ctx context.Context,
	cfg config.Config,
	sess *session.Session,
	mem *memory.Store,
	role AgentRole,
	ctxMode escalation.ContextMode,
	sessionID, nonce string,
	percepts []string,
	injectInstructions bool,
	prompt string,
	cbs TurnCallbacks,
	out io.Writer,
) (TurnResult, error) {
	primaryName := cfg.ActiveAgent().Name
	escalationName := cfg.EscalationAgentConfig().Name

	// Multimodal turns (ADR-0074): a CLI runner takes images as @path
	// references, never multipart parts — stage the turn's ctx-carried images
	// here, after routing. The runner that handles the turn does the staging,
	// so a local model never sees @path noise, a CLI *primary* gets its images
	// too, and the temp files are alive for the whole turn (self-escalation
	// and permission retries included). Hosts only wire the parts
	// (local.WithImageParts) — they never manage CLI temp files.
	if parts, _ := local.ImagePartsFromContext(ctx); len(parts) > 0 {
		if block, cleanup := stageCLIImageRefs(parts); block != "" {
			defer cleanup()
			prompt = block + prompt
		}
	}

	agent := applyPersistedGrants(r.agent, r.pc)
	if r.pc.cs != nil && r.pc.toolFutures == nil {
		agent = agent.WithPermissionHandler(makePermissionHandler(r.newInput(), out, r.pc.cs))
	}
	if mem != nil && cbs.OnPercept != nil {
		agent = agent.WithOnPercept(cbs.OnPercept, nonce, primaryName, escalationName)
	}
	if cbs.OnNeed != nil {
		agent = agent.WithOnNeed(cbs.OnNeed, nonce)
	}
	if cbs.OnResponseSegment != nil {
		agent = agent.WithOnResponseSegment(cbs.OnResponseSegment)
	}
	if len(r.mcpServers) > 0 {
		agent = agent.WithMCPServers(r.mcpServers)
	}

	// Custom prompt from this role's own agent config, prepended to every static block.
	var customPrompt string
	roleAC := agentConfigForRole(cfg, role)
	if roleAC.Prompt != "" || roleAC.PromptFile != "" {
		vars := buildPromptVars(sess, percepts, cfg)
		if rendered, err := agentprompt.Render(roleAC, vars); err != nil {
			fmt.Fprintf(os.Stderr, "%s warning: custom prompt render failed for agent %q: %v\n", milkTag(), roleAC.Name, err)
		} else {
			customPrompt = rendered
		}
	}
	buildStatic := func(mode escalation.ContextMode, inject bool) string {
		var s string
		switch role {
		case RoleWorkflow:
			// Workflow executors receive no session orientation — their context comes
			// entirely from the workflow prompt injected by the caller. Mirrors
			// localRunner.Execute's identical switch.
		case RolePrimary:
			s = escalation.BuildPrimaryStaticContext(nonce, percepts, mode, inject, primaryName, escalationName)
		default: // RoleEscalation
			s = escalation.BuildStaticContext(nonce, percepts, mode, inject, primaryName, escalationName)
		}
		if role != RoleWorkflow && !roleAC.DisableProjectInstructions {
			// AGENTS.md only, no CLAUDE.md fallback: the Claude CLI already loads
			// the repo's own CLAUDE.md natively, so injecting it again here would
			// only duplicate tokens milk doesn't need to send.
			s += instructions.Block(sess.CWD, false)
		}
		if cfg.ExperimentalPermissionManagement {
			s += permissionManagementInstruction
		}
		if customPrompt != "" {
			s = customPrompt + "\n\n" + s
		}
		return s
	}
	buildDynamic := func(mode escalation.ContextMode) string {
		switch role {
		case RoleWorkflow:
			return ""
		case RolePrimary:
			return escalation.BuildPrimaryDynamicContext(sess, mode)
		default: // RoleEscalation
			return escalation.BuildDynamicContext(sess, mode, percepts)
		}
	}

	// BuildDynamicContext marks the primary summary as injected; remember the prior
	// marker so the invalid-session fallback below can re-deliver it to the new session.
	prevSummaryInjected := sess.LastLocalSummaryInjected
	staticCtx := buildStatic(ctxMode, injectInstructions)
	dynamicCtx := buildDynamic(ctxMode)

	// On resume Claude replays the session's recorded system prompt
	// (--system-prompt-snapshot), so per-turn context must travel in the user
	// message instead (see claude.Agent.RunResume). systemCtx is the full stable
	// block, re-recorded only if this turn compacts; turnCtx is what is new for
	// this turn. Static content is part of turnCtx only when instructions are
	// being (re-)injected — otherwise it is identity-only and already recorded.
	resumeLike := ctxMode == escalation.ContextModeResume || ctxMode == escalation.ContextModeContinuation || (ctxMode == escalation.ContextModeReturning && sessionID != "")
	var systemCtx, turnCtx string
	if resumeLike {
		systemCtx = buildStatic(escalation.ContextModeFirst, true)
		turnCtx = dynamicCtx
		if injectInstructions {
			turnCtx = strings.TrimSpace(staticCtx + "\n" + dynamicCtx)
		}
		// Don't append the same context block to the conversation twice in a row.
		if r.pc.contextHash != nil && turnCtx != "" {
			h := fmt.Sprintf("%x", sha256.Sum256([]byte(turnCtx)))[:16]
			if h == *r.pc.contextHash {
				turnCtx = ""
			} else {
				*r.pc.contextHash = h
			}
		}
	} else if r.pc.contextHash != nil {
		// New session: always gets its full context; nothing delivered into it yet.
		*r.pc.contextHash = ""
	}

	// Stream live to the TUI; redirect into askBuf only if AskUserQuestion is
	// announced mid-stream — that text must be suppressed so milk's own selection
	// prompt is the only UI shown to the user.
	var askBuf bytes.Buffer
	sw := &switchWriter{target: out}
	prevOnToolUse := agent.OnToolUseCallback()
	agent = agent.WithOnToolUse(func(id, name string) {
		if name == "AskUserQuestion" {
			sw.redirectTo(&askBuf)
		}
		if prevOnToolUse != nil {
			prevOnToolUse(id, name)
		}
	})

	var (
		res    claude.ParseResult
		runErr error
	)
	if resumeLike {
		res, runErr = agent.RunResume(ctx, sessionID, systemCtx, turnCtx, prompt, sw)
		if runErr != nil && claude.IsInvalidSession(runErr) {
			// Stale session ID — Claude's store no longer has this session (evicted,
			// CLI upgrade, machine restart, etc.). Restore live output, notify the
			// user inline, and fall back to a fresh RunFirst with full context.
			askBuf.Reset()
			sw.redirectTo(out)
			fmt.Fprintf(out, "\n%s\n\n", dim("[Claude session refreshed — previous session no longer available]"))
			sess.LastLocalSummaryInjected = prevSummaryInjected
			staticCtx = buildStatic(escalation.ContextModeFirst, true)
			dynamicCtx = buildDynamic(escalation.ContextModeFirst)
			if r.pc.contextHash != nil {
				*r.pc.contextHash = ""
			}
			var newID string
			newID, res, runErr = agent.RunFirst(ctx, staticCtx, dynamicCtx, prompt, sw)
			if runErr == nil {
				sessionID = newID
			}
		}
	} else {
		var newID string
		newID, res, runErr = agent.RunFirst(ctx, staticCtx, dynamicCtx, prompt, sw)
		if runErr == nil {
			sessionID = newID
		}
	}
	if runErr != nil {
		return TurnResult{}, runErr
	}

	hasAskDenial := false
	for _, d := range res.PermissionDenials {
		if d.ToolName == "AskUserQuestion" {
			hasAskDenial = true
			break
		}
	}
	// If AskUserQuestion was not actually denied, flush whatever landed in askBuf
	// (normally empty; non-empty only if the tool was announced but not denied).
	if !hasAskDenial && askBuf.Len() > 0 {
		io.Copy(out, &askBuf) //nolint:errcheck
	}

	// Permission-denial retry (Claude CLI only). handlePermissionDenials reads
	// sess.EscalationSessionID to call RunResume; set it to the live session ID
	// so it works whether this is a first turn (new ID) or a resume.
	if sessionID != "" {
		orig := sess.EscalationSessionID
		sess.EscalationSessionID = sessionID
		res = handlePermissionDenials(ctx, sess, agent, res, r.newInput(), out, r.pc, nonce, primaryName, escalationName)
		// Handle pre-flight "Stream closed" denials (directory-trust check fires before
		// the permission-prompt-tool stdio handler). These are separate from structured
		// PermissionDenials and need their own grant + retry flow.
		if len(res.StreamClosedDenials) > 0 {
			res = handleStreamClosedDenials(ctx, sess, agent, res, r.newInput(), out, r.pc, nonce, primaryName, escalationName)
		}
		sess.EscalationSessionID = orig
	}

	// Background-workflow auto-resume: the Workflow tool always runs in background
	// and --print exits as soon as Claude responds. Wait for the workflow journal
	// to record a result (local file poll — no API cost), then issue exactly one
	// --resume so Claude receives the task-notification and reports completion.
	// If a newly resumed turn launches another workflow, the loop repeats.
	//
	// ctx may already be deadline-expired by the time the workflow finishes, so
	// the poll and the resume both use a fresh context derived from the session
	// root (no deadline) that only cancels on explicit user interruption (Ctrl+C).
	for res.HasPendingWorkflow && sessionID != "" {
		fmt.Fprintf(out, "\n%s\n", dim("[workflow running]"))
		pollCtx, pollCancel := withoutDeadline(ctx)
		err := waitForWorkflowResult(pollCtx, res.PendingWorkflowDir)
		pollCancel()
		if err != nil {
			return TurnResult{}, err
		}
		baseCtx, baseCancel := withoutDeadline(ctx)
		resumeCtx, resumeCancel := context.WithTimeout(baseCtx, workflowResumeTimeout)
		var resumeRes claude.ParseResult
		var resumeErr error
		// A non-empty prompt is required — empty prompt triggers a "no deferred
		// tool marker" error. This sentinel causes Claude to process the pending
		// task-notification and report workflow completion. The full stable block
		// still goes to the system file in case this resume is the one that compacts
		// (the recorded system prompt is re-taken from it).
		resumeRes, resumeErr = agent.RunResume(resumeCtx, sessionID, buildStatic(escalation.ContextModeFirst, true), "", "workflow status?", out)
		resumeCancel()
		baseCancel()
		if resumeErr != nil {
			return TurnResult{}, resumeErr
		}
		res.InputTokens += resumeRes.InputTokens
		res.OutputTokens += resumeRes.OutputTokens
		res.CacheReadInputTokens += resumeRes.CacheReadInputTokens
		res.CacheCreationInputTokens += resumeRes.CacheCreationInputTokens
		res.TotalCostUSD += resumeRes.TotalCostUSD
		// Throughput timing: API time accumulates across resumes; the turn's
		// TTFT is the first request's (the earliest reported wins).
		res.Decode += resumeRes.Decode
		res.Requests += resumeRes.Requests
		if resumeRes.TTFT > 0 && (res.TTFT == 0 || resumeRes.TTFT < res.TTFT) {
			res.TTFT = resumeRes.TTFT
		}
		if resumeRes.Text != "" {
			res.Text = resumeRes.Text
			res.EndsWithQ = resumeRes.EndsWithQ
		}
		res.HasPendingWorkflow = resumeRes.HasPendingWorkflow
		res.PendingWorkflowDir = resumeRes.PendingWorkflowDir
	}

	return TurnResult{
		Text:         res.Text,
		NewSessionID: sessionID,
		EndsWithQ:    res.EndsWithQ,
		InputTokens:  res.InputTokens,
		OutputTokens: res.OutputTokens,
		CacheRead:    res.CacheReadInputTokens,
		CacheCreate:  res.CacheCreationInputTokens,
		CostUSD:      res.TotalCostUSD,
		// Throughput timing
		TTFT:     res.TTFT,
		Decode:   res.Decode,
		Requests: res.Requests,
		// Subagent tokens
		SubagentInputTokens:  res.SubagentInputTokens,
		SubagentOutputTokens: res.SubagentOutputTokens,
		SubagentCacheRead:    res.SubagentCacheReadInputTokens,
		SubagentCacheCreate:  res.SubagentCacheCreationInputTokens,
		HasSubagentTokens:    res.HasSubagentTokens,
		// Workflow tokens
		WorkflowInputTokens:  res.WorkflowInputTokens,
		WorkflowOutputTokens: res.WorkflowOutputTokens,
		WorkflowCacheRead:    res.WorkflowCacheReadInputTokens,
		WorkflowCacheCreate:  res.WorkflowCacheCreationInputTokens,
		HasWorkflowTokens:    res.HasWorkflowTokens,
	}, nil
}

func (r *cliRunner) RunToolCall(ctx context.Context, _ config.Config, prompt string, images []local.ContentPart, out io.Writer) (string, error) {
	if !r.agent.SkipPermissions() {
		return "", errors.New("claude-cli tool-agent requires dangerously_skip_permissions: true")
	}
	// claude reads @path references natively (see stageCLIImageRefs); the
	// staged files are removed when the call ends.
	if block, cleanup := stageCLIImageRefs(images); block != "" {
		defer cleanup()
		prompt = block + prompt
	}
	// Run a fresh first-turn (no session resume) with empty context — tool calls
	// are stateless one-shot requests, not continuation of an escalation session.
	_, res, err := r.agent.RunFirst(ctx, "", "", prompt, out)
	if err != nil {
		return "", err
	}
	return res.Text, nil
}

// ── subprocessRunner ─────────────────────────────────────────────────────────

type subprocessRunner struct {
	agent      *subprocess.Agent
	name       string
	mcpServers []config.MCPServerConfig
	mcpToolSet *mcp.ToolSet
}

// buildSubprocessAgent constructs the subprocess agent for ac — smolagent
// (deploying the bundled milk-smolagent script when no explicit bin is set) or
// aider-cli — and applies the shared log-context/debug-log wiring. Used by the
// live-rebuild path; buildPrimaryRunner/buildEscalationRunner inline the same
// construction for the startup paths.
func buildSubprocessAgent(ac config.AgentConfig, cfg config.Config) (*subprocess.Agent, error) {
	var sp *subprocess.Agent
	switch {
	case ac.IsSubprocess():
		if ac.Bin == "" {
			scriptPath, err := ensureSmolagentScript()
			if err != nil {
				return nil, fmt.Errorf("deploy milk-smolagent: %w", err)
			}
			ac.Bin = scriptPath
		}
		sp = smolagent.New(ac)
	case ac.IsAiderCLI():
		sp = aider.New(ac)
	default:
		return nil, fmt.Errorf("unsupported subprocess provider: %s", ac.Provider)
	}
	sp = sp.WithLogContext(cfg.Otel.LogContext)
	if dbg, err := openSubprocessDebugLog(cfg); err != nil {
		fmt.Fprintf(os.Stderr, "%s warning: cannot open subprocess debug log: %v\n", milkTag(), err)
	} else if dbg != nil {
		sp = sp.WithDebugLog(dbg)
	}
	return sp, nil
}

func newSubprocessRunner(agent *subprocess.Agent, name string) *subprocessRunner {
	return &subprocessRunner{agent: agent, name: name}
}

// withMCPToolSet returns a copy of the subprocessRunner with an attached ToolSet.
// The tool schemas are injected as a context block so the subprocess model knows
// what MCP tools are available (option 3 — context injection).
func (r *subprocessRunner) withMCPToolSet(servers []config.MCPServerConfig, ts *mcp.ToolSet) *subprocessRunner {
	c := *r
	c.mcpServers = servers
	c.mcpToolSet = ts
	return &c
}

// withMCPServers returns a copy carrying only the resolved server list — used
// for subprocess agents whose binary connects to MCP servers itself
// (smolagents' native MCPClient, issue #122). No ToolSet is attached: milk
// must not open a competing connection (stdio servers like blender-mcp
// typically accept a single client), the schemas are not needed for a
// context-injection block the binary doesn't read, and the script connects
// fresh each turn anyway — the same shape as claude-cli's withMCPServers.
func (r *subprocessRunner) withMCPServers(servers []config.MCPServerConfig) *subprocessRunner {
	c := *r
	c.mcpServers = servers
	c.mcpToolSet = nil
	return &c
}

// withNativeMCP hands r.mcpServers to agent's native MCP client (issue #122)
// by writing the resolved params to a temp config file and passing its path
// through env, returning the agent to run, a cleanup func the caller must
// defer, and whether the native path applied. It is a no-op returning ok=false
// for binaries without a native MCP client (aider-cli) or with no servers —
// the caller then falls back to context injection via the ToolSet block.
func (r *subprocessRunner) withNativeMCP(ctx context.Context, agent *subprocess.Agent) (*subprocess.Agent, func(), bool) {
	if !agent.SupportsNativeMCP() || len(r.mcpServers) == 0 {
		return agent, func() {}, false
	}
	envKV, cleanup, _, err := agent.NativeMCPEnv(ctx, r.mcpServers)
	if err != nil {
		// Degrade to no MCP for this turn rather than failing it — same
		// best-effort stance as claude-cli's mcp-config write failure.
		obs.Warn("mcp.native_config_write_failed", "agent", r.name, "error", err.Error())
		return agent, func() {}, true
	}
	if envKV == "" {
		cleanup()
		return agent, func() {}, true
	}
	return agent.WithExtraEnv(envKV), cleanup, true
}

func (r *subprocessRunner) Name() string { return r.name }
func (r *subprocessRunner) IsCLI() bool  { return false }
func (r *subprocessRunner) Ping() error  { return r.agent.Ping() }

func (r *subprocessRunner) Execute(
	ctx context.Context,
	cfg config.Config,
	sess *session.Session,
	mem *memory.Store,
	role AgentRole,
	ctxMode escalation.ContextMode,
	sessionID, nonce string,
	percepts []string,
	injectInstructions bool,
	prompt string,
	cbs TurnCallbacks,
	out io.Writer,
) (TurnResult, error) {
	primaryName := cfg.ActiveAgent().Name
	escalationName := cfg.EscalationAgentConfig().Name

	// Multimodal turns (ADR-0074): a subprocess agent has no image channel
	// at all — say so in the prompt instead of dropping the attachments
	// without a trace.
	if parts, _ := local.ImagePartsFromContext(ctx); len(parts) > 0 {
		prompt += fmt.Sprintf("\n\n<system-reminder>%d image attachment(s) could not be forwarded to this agent (%s) — it runs as a subprocess without vision input.</system-reminder>\n", len(parts), r.name)
	}

	agent := r.agent
	if mem != nil && cbs.OnPercept != nil {
		agent = agent.WithOnPercept(cbs.OnPercept, nonce, primaryName, escalationName)
	}
	if cbs.OnNeed != nil {
		agent = agent.WithOnNeed(cbs.OnNeed, nonce)
	}

	var escalationReason string
	if cbs.OnEscalate != nil {
		agent = agent.WithOnEscalate(func(reason string) {
			escalationReason = reason
			cbs.OnEscalate(reason)
		}, nonce)
	}

	var staticCtx, dynamicCtx string
	switch role {
	case RoleWorkflow:
		// Workflow executors receive no session orientation — their context comes
		// entirely from the workflow prompt injected by the caller.
	case RolePrimary:
		staticCtx = escalation.BuildPrimaryStaticContext(nonce, percepts, ctxMode, injectInstructions, primaryName, escalationName)
		dynamicCtx = escalation.BuildPrimaryDynamicContext(sess, ctxMode)
	default: // RoleEscalation
		staticCtx = escalation.BuildStaticContext(nonce, percepts, ctxMode, injectInstructions, primaryName, escalationName)
		dynamicCtx = escalation.BuildDynamicContext(sess, ctxMode, percepts)
	}
	if role != RoleWorkflow && !agentConfigForRole(cfg, role).DisableProjectInstructions {
		// AGENTS.md only — see the identical comment in cliRunner.Execute's
		// buildStatic for why no CLAUDE.md fallback here.
		staticCtx += instructions.Block(sess.CWD, false)
	}
	// MCP wiring has two mutually exclusive paths (issue #122): a native-MCP
	// binary (smolagent) receives the resolved server params out-of-band via
	// env and connects itself each turn — it has no milk-side ToolSet, so
	// there is nothing to inject; aider-cli has no native client and keeps
	// the informational context block built from its ToolSet's schemas.
	agent, mcpCleanup, nativeMCP := r.withNativeMCP(ctx, agent)
	defer mcpCleanup()
	if !nativeMCP && r.mcpToolSet != nil {
		mcpBlock := escalation.BuildMCPContextBlock(r.mcpServers, r.mcpToolSet.Schemas(ctx))
		if staticCtx != "" {
			staticCtx += mcpBlock
		} else {
			dynamicCtx += mcpBlock
		}
	}

	var (
		res    subprocess.ParseResult
		runErr error
	)
	if ctxMode == escalation.ContextModeResume || ctxMode == escalation.ContextModeContinuation || (ctxMode == escalation.ContextModeReturning && sessionID != "") {
		res, runErr = agent.RunResume(ctx, sessionID, staticCtx, dynamicCtx, prompt, out)
	} else {
		var newID string
		newID, res, runErr = agent.RunFirst(ctx, staticCtx, dynamicCtx, prompt, out)
		if runErr == nil {
			sessionID = newID
		}
	}
	if runErr != nil {
		return TurnResult{}, runErr
	}

	return TurnResult{
		Text:             res.Text,
		NewSessionID:     sessionID,
		EscalationReason: escalationReason,
		EndsWithQ:        res.EndsWithQ,
		InputTokens:      res.InputTokens,
		OutputTokens:     res.OutputTokens,
		CacheRead:        res.CacheReadInputTokens,
		CacheCreate:      res.CacheCreationInputTokens,
		CostUSD:          res.TotalCostUSD,
	}, nil
}

func (r *subprocessRunner) RunToolCall(ctx context.Context, _ config.Config, prompt string, images []local.ContentPart, out io.Writer) (string, error) {
	if len(images) > 0 {
		// No image-forwarding mechanism exists for the subprocess NDJSON
		// protocol (aider-cli, smolagent) — say so explicitly rather than
		// silently dropping images the caller thinks it forwarded.
		prompt = fmt.Sprintf("(note: %d image attachment(s) could not be forwarded — this tool-agent type has no image support)\n\n%s", len(images), prompt)
	}
	// Subprocess agents are stateless per-call; RunFirst with empty context works directly.
	// Native-MCP agents (smolagent, issue #122) get their resolved server
	// params handed over here too when the caller attached them.
	agent, mcpCleanup, _ := r.withNativeMCP(ctx, r.agent)
	defer mcpCleanup()
	_, res, err := agent.RunFirst(ctx, "", "", prompt, out)
	if err != nil {
		return "", err
	}
	return res.Text, nil
}

// ── helpers ───────────────────────────────────────────────────────────────────

// waitForWorkflowResult blocks until the workflow's journal.jsonl contains a
// {"type":"result"} entry, or ctx is cancelled. ctx must be deadline-free
// (callers should use withoutDeadline before calling). Returns immediately
// when transcriptDir is empty.
func waitForWorkflowResult(ctx context.Context, transcriptDir string) error {
	if transcriptDir == "" {
		return nil
	}
	journalPath := transcriptDir + "/journal.jsonl"
	for {
		if workflowJournalHasResult(journalPath) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(workflowJournalPollInterval):
		}
	}
}

// workflowJournalHasResult returns true if journal.jsonl contains at least one
// {"type":"result"} entry, indicating the workflow has produced a final result.
func workflowJournalHasResult(journalPath string) bool {
	f, err := os.Open(journalPath)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var entry struct {
			Type string `json:"type"`
		}
		if json.Unmarshal(sc.Bytes(), &entry) == nil && entry.Type == "result" {
			return true
		}
	}
	return false
}

// withoutDeadline returns a cancel func and a context that has no deadline but
// cancels when ctx is cancelled for any reason other than a routing timeout
// (turn_routing.go's classifier bound — the historical cause string was the
// misleading "turn timeout"; it never ran a turn). Callers must call the
// returned cancel to release resources.
func withoutDeadline(ctx context.Context) (context.Context, context.CancelFunc) {
	child, cancel := context.WithCancel(context.WithoutCancel(ctx))
	go func() {
		select {
		case <-ctx.Done():
			if context.Cause(ctx) != nil && context.Cause(ctx).Error() != "routing timeout" {
				cancel()
			}
			// routing timeout: leave child alive so the caller can continue.
		case <-child.Done():
		}
	}()
	return child, cancel
}

func agentConfigForRole(cfg config.Config, role AgentRole) config.AgentConfig {
	if role == RolePrimary {
		return cfg.ActiveAgent()
	}
	return cfg.EscalationAgentConfig()
}

// localBuiltinTools is a human-readable list of milk's built-in local-agent tools,
// used to populate the {{milk:tools}} placeholder in custom prompts.
const localBuiltinTools = "bash, bash_output, kill_bash, find_files, grep, project_map, read_file, write_file, edit_file, open_file, delete_file, move_file, web_fetch, http_request, list_dir, get_session_context, escalate, current_need, record_memory, get_memory, export_session"

// buildPromptVars assembles the PlaceholderVars for agentprompt.Render from the
// current session state and percept list.
func buildPromptVars(sess *session.Session, percepts []string, _ config.Config) agentprompt.PlaceholderVars {
	var need string
	if sess != nil {
		need = sess.CurrentNeed
	}

	var escSummary string
	if sess != nil {
		escSummary = sess.LastEscalationSummary
	}

	var memText string
	if len(percepts) > 0 {
		memText = escalation.FormatPercepts(percepts)
	}

	return agentprompt.PlaceholderVars{
		Memory:     memText,
		Need:       need,
		Escalation: escSummary,
		Tools:      localBuiltinTools,
	}
}

// toolOutputDir is where over-cap tool output is saved for the model to read
// back ("" when the milk directory can't be resolved: no spill, plain cap).
func toolOutputDir() string {
	d, err := config.Dir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "tool-output")
}

// trailRetention is the agent's trail replay hysteresis, scaled to its window
// (config.AgentTrailReplayBytes, ADR-0113).
func trailRetention(cfg config.Config, ac config.AgentConfig) local.TrailRetention {
	high, low := cfg.AgentTrailReplayBytes(ac)
	return local.TrailRetention{High: high, Low: low}
}

// unavailableTools lists the tools nothing in this setup can serve
// (ADR-0113): "escalate" for a primary whose only escalation target is the
// implicit Claude CLI default when the turn can neither ask for consent nor
// find the CLI (withEscalationUnavailable), and "start_workflow" when the
// caller has no workflow host to launch one on.
func unavailableTools(ctx context.Context, cfg config.Config, role AgentRole, cbs TurnCallbacks) []string {
	var out []string
	if role == RolePrimary && cfg.EscalationAgentIsImplicit() && escalationUnavailable(ctx) {
		out = append(out, "escalate")
	}
	if !cbs.WorkflowHost {
		out = append(out, "start_workflow")
	}
	return out
}
