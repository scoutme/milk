package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/agent/claude"
	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/claudesettings"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/escalation"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/textbudget"
	"github.com/scoutme/milk/internal/workflow"
)

// backgroundJobResultMaxChars bounds how much of a completed background
// job's result is spliced into the next turn's prompt. Without this, a job
// whose whole point is protecting the caller's context budget could blow
// that budget right back open on delivery — see
// docs/internal/analysis/prompt-context-management-review.md §8 rec #3. Matches the workflow
// engine's own sectionCharBudget (internal/workflow/interp/template.go).
const backgroundJobResultMaxChars = 12000

// drainBackgroundJobs collects results from any spawn_background_agent jobs
// (ADR-0043) that completed since the last turn, records their token usage
// under the "<role>:subagent" convention (mirroring the escalation:subagent/
// escalation:workflow recording below), and returns a synthetic context
// block to prepend to the next dispatch prompt — or "" when nothing
// completed or mgr is nil (e.g. single-prompt CLI mode has no manager).
func drainBackgroundJobs(ctx context.Context, mgr *local.Manager, sess *session.Session) string {
	if mgr == nil {
		return ""
	}
	jobs := mgr.Drain()
	if len(jobs) == 0 {
		return ""
	}
	var b strings.Builder
	for _, j := range jobs {
		role := j.Role + ":subagent"
		obs.RecordTokens(ctx, j.Model, role, j.Tokens.Prompt, j.Tokens.Completion)
		obs.AccumulateCacheTokens(j.Model, role, j.Tokens.CacheRead, j.Tokens.CacheCreation)
		sess.AddTokensFull(j.Model, role, j.Tokens.Prompt, j.Tokens.Completion, j.Tokens.CacheRead, j.Tokens.CacheCreation)
		// Throughput timing aggregated by RunBackgroundTask's onTokens — the
		// job's requests never recorded timing live (see the jobID guard in
		// streamCompletionOnce), so this drain-time recording is the only one.
		bgTTFT := time.Duration(j.Tokens.TTFTSeconds * float64(time.Second))
		bgDecode := time.Duration(j.Tokens.DecodeSeconds * float64(time.Second))
		obs.RecordTiming(ctx, j.Model, role, bgTTFT, bgDecode)
		sess.AddTiming(j.Model, role, bgTTFT, bgDecode)
		if j.Err != nil {
			// Failed jobs may still carry partial work (RunBackgroundTask
			// preserves the best-effort answer from the tool trajectory up
			// to the failure). Say so explicitly — the value is in Job.Result
			// and the persisted job record — instead of silently dropping it.
			if j.Result != "" {
				fmt.Fprintf(&b, "[background agent %q failed: %v — partial result preserved (%d chars) in job state]\n", j.Label, j.Err, len(j.Result))
			} else {
				fmt.Fprintf(&b, "[background agent %q failed: %v]\n", j.Label, j.Err)
			}
			continue
		}
		// The job's answer may end with an optional structured tag (see
		// local.backgroundSystemPrompt) — surface status/files_touched
		// alongside the text instead of leaving the caller to parse prose
		// for them. Absent for a job that didn't use the convention; text
		// is then just j.Result unchanged.
		text, status, filesTouched := local.ParseBackgroundResult(j.Result)
		var meta strings.Builder
		if status != "" {
			fmt.Fprintf(&meta, " status=%s", status)
		}
		if filesTouched != "" {
			fmt.Fprintf(&meta, " files_touched=%s", filesTouched)
		}
		fmt.Fprintf(&b, "[background agent %q completed%s: %s]\n", j.Label, meta.String(), balanceFences(textbudget.SummarizeLong(text, backgroundJobResultMaxChars)))
	}
	if b.Len() > 0 {
		b.WriteString("\n")
	}
	return b.String()
}

// drainPendingBangOutput returns and clears sess.PendingBangOutput — output
// from `!`-prefixed direct-bash commands run while a turn was already in
// progress (issue #128) — as a synthetic context block to prepend to the
// next dispatch prompt, mirroring drainBackgroundJobs above.
func drainPendingBangOutput(sess *session.Session) string {
	if len(sess.PendingBangOutput) == 0 {
		return ""
	}
	var b strings.Builder
	for _, out := range sess.PendingBangOutput {
		b.WriteString(out)
	}
	sess.PendingBangOutput = nil
	b.WriteString("\n")
	return b.String()
}

// retryPolicyFor resolves the turn-retry policy for a named agent from its
// limits (issue #391): limits.turn_retries and
// limits.turn_retry_backoff_max_secs, with the built-in defaults when the
// agent is unknown (version-matrix labels, CLI display names — the same
// lookup-miss convention as EffectiveToolAgents) or the fields are unset.
// Every cmd/milk retry loop builds its policy through here, so one config
// knob governs standalone turns, tool-agent calls and workflow turns alike
// (the local agent's own loops resolve the same fields via
// Agent.retryPolicy).
func retryPolicyFor(cfg config.Config, agentName string) workflow.RetryPolicy {
	var l *config.AgentLimits
	if ac, ok := cfg.AgentByName(agentName); ok {
		l = ac.Limits
	}
	return workflow.RetryPolicy{
		Max:        config.TurnRetries(l),
		MaxBackoff: config.TurnRetryBackoffMax(l),
	}
}

// executeWithRetry wraps runner.Execute with the same transient network/stream
// error retry (HTTP/2 stream reset or GOAWAY) that workflow turns already get
// via workflow.Turn — without it, a single upstream hiccup ends a standalone
// turn that a workflow turn would have silently retried through.
func executeWithRetry(
	ctx context.Context,
	runner TurnRunner,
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
	policy := retryPolicyFor(cfg, runner.Name()) // issue #391
	for attempt := 0; ; attempt++ {
		res, err := runner.Execute(ctx, cfg, sess, mem, role, ctxMode, sessionID, nonce, percepts, injectInstructions, prompt, cbs, out)
		// A turn that already ran tools must not be re-run from its prompt: its
		// results exist only in the failed run, and its edits are already on
		// disk, so the retry would redo or contradict them without knowing.
		// The failed turn's trail is recorded instead (recordInterruptedTurn).
		if err == nil || attempt >= policy.Max || !workflow.IsRetryableTurnError(err) || turnRanTools(res) {
			return res, err
		}
		fmt.Fprintf(out, "\n[transient error, retrying %d/%d: %v]\n", attempt+1, policy.Max, err)
		select {
		case <-time.After(policy.Backoff(attempt)):
		case <-ctx.Done():
			return TurnResult{}, ctx.Err()
		}
	}
}

// retryToolCall wraps a tool-agent RunToolCall with the same transient
// network/stream error retry executeWithRetry gives ordinary turns.
// RunToolCall had none at all — a single upstream hiccup (e.g. an HTTP/2
// stream reset, or since issue #391 a TLS handshake timeout) failed the
// whole tool-agent call outright. policy is the resolved policy of the
// agent being called (its own limits — not the caller's).
func retryToolCall(ctx context.Context, policy workflow.RetryPolicy, fn func() (string, error)) (string, error) {
	for attempt := 0; ; attempt++ {
		text, err := fn()
		if err == nil || attempt >= policy.Max || !workflow.IsRetryableTurnError(err) {
			return text, err
		}
		select {
		case <-time.After(policy.Backoff(attempt)):
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

// consolidateAfterTurn runs the NREM consolidation pass and the global
// size-cap prune after a turn that ran against a memory store (issue #375,
// verdict proposal 3). Every turn path must call it — TUI, CLI, ACP (either
// routing target), workflow role turns and background-agent runs. It used to
// be inlined only in the TUI/CLI *primary* cases, so escalation turns, ACP
// sessions, workflows and background jobs never consolidated at all (an
// ACP-only session never ran a pass).
//
// The pass is idempotent and the store serializes concurrent calls, so hooks
// may overlap (a background job finishing while a turn ends). No-op when mem
// is nil.
func consolidateAfterTurn(mem *memory.Store, cfg config.Config) {
	if mem == nil {
		return
	}
	_ = mem.Consolidate()
	_ = mem.PruneGlobal(cfg.PerceptStoreSizeLimit())
}

// runPrimary executes one primary-agent turn using runner.
// It handles all session bookkeeping: context-mode resolution, nonce management,
// state transitions, turn recording, token accounting, summary rebuild, and
// self-escalation dispatch when runner signals an EscalationReason.
// da is optional (may be nil); when non-nil, tool-agent dispatching is wired
// into local runners so they can call peer agents as tools.
// servingAgentConfig resolves the config of the agent a turn actually runs
// on. The role config describes the *slot* (percept attribution, role
// labels); a role-parity alternate (issue #596) serving the turn brings its
// own model and context window, so token labels, response logs and context
// budgets must resolve to it. Name-based — the runner's name is the agent
// name by construction; a lookup miss (the default unnamed primary, a
// renamed agent mid-session) keeps the role config.
func servingAgentConfig(cfg config.Config, role config.AgentConfig, runnerName string) config.AgentConfig {
	if runnerName != "" && !strings.EqualFold(runnerName, role.Name) {
		if rac, ok := cfg.AgentByName(runnerName); ok {
			return rac
		}
	}
	return role
}

func runPrimary(
	ctx context.Context,
	cfg config.Config,
	sess *session.Session,
	runner TurnRunner,
	escalationRunner TurnRunner, // used only when self-escalation fires; may be nil
	mem *memory.Store,
	prompt string,
	out io.Writer,
	da *dispatchAgents,
	onResponse func(string),
	onSegment func(string),
	onWorkflowStart func(*local.WorkflowStartSignal),
	prefixOut ...io.Writer,
) error {
	return runPrimaryWithSession(ctx, cfg, sess, runner, escalationRunner, mem, prompt, prompt, out, da, onResponse, onSegment, onWorkflowStart, prefixOut...)
}

// runPrimaryWithSession is like runPrimary but accepts a separate sessionContent
// that is recorded in session history instead of the raw prompt. When
// attachments are present, sessionContent carries compact placeholders while
// prompt carries the full file content for inference.
func runPrimaryWithSession(
	ctx context.Context,
	cfg config.Config,
	sess *session.Session,
	runner TurnRunner,
	escalationRunner TurnRunner,
	mem *memory.Store,
	prompt string,
	sessionContent string,
	out io.Writer,
	da *dispatchAgents,
	onResponse func(string),
	onSegment func(string),
	// onWorkflowStart is called when the agent's start_workflow tool call
	// signals a launch request (TurnResult.WorkflowStart) — see
	// local.WorkflowStartSignal's doc comment for why dispatch.go can't act
	// on it directly. nil in single-prompt CLI mode (main.go), where there is
	// no bubbletea model to launch a workflow against.
	onWorkflowStart func(*local.WorkflowStartSignal),
	prefixOut ...io.Writer,
) error {
	var mgr *local.Manager
	if da != nil {
		mgr = da.backgroundMgr
	}
	// dispatchPrompt, not prompt, carries any completed background-job
	// results (ADR-0043) — prompt itself stays the user's actual text for
	// RecordNeed/percept-matching/session bookkeeping below.
	events := drainBackgroundJobs(ctx, mgr, sess)
	// Shell completion notices (ADR-0100): awaited exits and failures drained
	// into this turn's prompt prefix alongside job results.
	events += renderShellNotices(local.DrainShellEvents())
	noticesBlock, nNotices := pendingEventsBlock(sess)
	events += noticesBlock
	dispatchPrompt := events + drainPendingBangOutput(sess) + prompt

	ac := cfg.ActiveAgent()
	agentName := runner.Name()
	// Token labels and the context budget describe the agent that actually
	// ran: a role-parity alternate (issue #596) brings its own model and
	// window — never the unreachable configured agent it stands in for.
	serveAC := servingAgentConfig(cfg, ac, agentName)

	pw := out
	if len(prefixOut) > 0 && prefixOut[0] != nil {
		pw = prefixOut[0]
	}
	fmt.Fprint(pw, agentTag(agentName, "primary"))
	aw := newActivityWriter(out)

	var ctxMode escalation.ContextMode
	if sess.PrimarySessionID != "" {
		ctxMode = escalation.ContextModeReturning
	} else {
		ctxMode = escalation.ContextModeFirst
	}

	logStateTransition(sess, session.StateLocal, "run "+agentName+" primary")
	sess.ForceState(session.StateLocal)

	if sess.PrimaryNonce == "" {
		sess.PrimaryNonce = claude.GenerateNonce()
	}
	nonce := sess.PrimaryNonce

	primaryName := ac.Name
	escalationName := cfg.EscalationAgentConfig().Name

	cbs := TurnCallbacks{
		OnNeed:            func(body string) { sess.RecordNeed(body) },
		OnPercept:         buildPerceptCallback(ctx, mem, primaryName, escalationName, false),
		OnEscalate:        func(reason string) {}, // captured via TurnResult.EscalationReason
		WorkflowHost:      onWorkflowStart != nil,
		OnResponse:        onResponse,
		OnResponseSegment: onSegment,
	}

	// Wire tool-agent dispatcher into local runners when dispatchAgents is available.
	if da != nil {
		if lr, ok := runner.(*localRunner); ok {
			entries := cfg.EffectiveToolAgents(runner.Name())
			lr.agent = lr.agent.WithToolAgentEntries(entries)
			capturedDA := da
			lr.agent.SetToolAgentDispatcher(func(dctx context.Context, agentName, request string, images []local.ContentPart, dout io.Writer) (string, error) {
				tr, err := getOrBuildToolRunner(dctx, agentName, cfg, capturedDA, mem, memory.ConsumerLocal)
				if err != nil {
					return "", err
				}
				return retryToolCall(dctx, retryPolicyFor(cfg, agentName), func() (string, error) {
					return tr.RunToolCall(dctx, cfg, request, images, dout)
				})
			})
			lr.agent.SetBackgroundAgentResolver(func(rctx context.Context, name string) (*local.Agent, error) {
				return buildLocalPeerAgent(rctx, name, cfg, capturedDA, mem, memory.ConsumerLocal)
			})
		}
	}

	percepts := perceptsForAgent(ctx, cfg, mem, prompt, false)
	res, err := executeWithRetry(ctx, runner, cfg, sess, mem, RolePrimary, ctxMode,
		sess.PrimarySessionID, nonce,
		percepts, true,
		dispatchPrompt, cbs, aw)
	aw.Done()
	if err != nil {
		recordInterruptedTurn(sess, session.AgentLocal, agentName, historyUserContent(events, sessionContent), nNotices, res, err)
		return err
	}

	recordUserTurn(sess, session.AgentLocal, agentName, historyUserContent(events, sessionContent), res.Sent, nNotices)

	if res.NewSessionID != "" {
		sess.PrimarySessionID = res.NewSessionID
	}

	model := serveAC.Model
	if model == "" {
		model = serveAC.Name
	}
	obs.RecordTokens(ctx, model, "primary", res.InputTokens, res.OutputTokens)
	obs.AccumulateCacheTokens(model, "primary", res.CacheRead, res.CacheCreate)
	// AddTokensFull's signature is (prompt, completion, cacheRead, cacheCreation);
	// this call previously passed CacheCreate/CacheRead swapped, predating the
	// prompt-caching feature — fixed here since this sprint already touches this
	// exact call site to verify cache-token flow end-to-end.
	sess.AddTokensFull(model, "primary", res.InputTokens, res.OutputTokens, res.CacheRead, res.CacheCreate)
	obs.RecordTiming(ctx, model, "primary", res.TTFT, res.Decode)
	sess.AddTiming(model, "primary", res.TTFT, res.Decode)
	obs.LogResponse(obs.ResponseLog{
		Agent: agentName, Model: model, Role: "primary",
		Input: res.InputTokens, Output: res.OutputTokens,
		CacheRead: res.CacheRead, CacheWr: res.CacheCreate,
		TTFT: res.TTFT, Decode: res.Decode, CostUSD: res.CostUSD,
	})

	// For local HTTP runners, text is only set when a real response came back.
	// Only add the assistant turn when there is content: skip both self-escalation
	// (res.EscalationReason != "") and truly empty responses (res.Text == "").
	// The previous condition `res.Text != "" || res.EscalationReason == ""` was
	// incorrect — it evaluated to true when both were empty (false || true), causing
	// a blank assistant turn to be written to session history.
	if res.Text != "" {
		sess.AddTurn(session.Turn{Role: session.RoleAssistant, Agent: session.AgentLocal, AgentName: agentName, Content: res.Text, Trail: res.Trail, SentReasoning: res.FinalReasoning})
		sess.RebuildSummaryBricks(cfg.AgentContextBudget(serveAC))
	}
	if res.Text != "" && cbs.OnResponse != nil {
		cbs.OnResponse(res.Text)
	}
	if recordSilentTurn(sess, session.AgentLocal, agentName, res, onWorkflowStart != nil) {
		sess.RebuildSummaryBricks(cfg.AgentContextBudget(serveAC))
	}

	// Cache-warm shape fix (issue #471): the turn is now persisted in
	// sess.History, so the next turn's request can be rebuilt from it — hand
	// that shape to the idle cache-warm replay, replacing the in-loop snapshot
	// whose tool results the session rebuild shrinks. Synchronous, so it lands
	// well before the replay's idle timer fires.
	reshapeCacheWarm(ctx, runner, cfg, sess, RolePrimary, ctxMode, percepts)

	if res.EscalationReason != "" {
		fmt.Fprintf(out, "\n%s %s requested escalation: %s\n", milkTag(), agentName, res.EscalationReason)
		if sess.CurrentNeed == "" {
			// sessionContent, not prompt: the prompt can carry full
			// attachment payloads (base64 data URIs), which have no business
			// in a persisted need record.
			sess.RecordNeed(sessionContent)
		}
		sess.RebuildSummaryBricks(cfg.AgentContextBudget(cfg.EscalationAgentConfig()))
		logStateTransition(sess, session.StateRouting, agentName+" self-escalation")
		sess.ForceState(session.StateRouting)
		session.Save(sess) //nolint:errcheck

		if !confirmSelfEscalation(ctx, res.EscalationReason) {
			// Declined: nothing ran on the escalation agent. Record it so the
			// next turn sees the request as dealt with, not unanswered.
			note := "Asked to escalate (" + res.EscalationReason + "); the user did not approve Claude Code, so the request was not escalated."
			fmt.Fprintf(out, "%s %s\n", milkTag(), note)
			sess.AddTurn(session.Turn{Role: session.RoleAssistant, Agent: session.AgentLocal, AgentName: agentName, Content: note})
			return session.Save(sess)
		}
		// sessionContent (not prompt) keeps full attachment payloads out of
		// the escalation turn's persisted history — same rule as the normal
		// dispatch paths above.
		if escalationRunner != nil {
			return runEscalationWithSession(ctx, cfg, sess, escalationRunner, res.EscalationReason, mem, prompt, sessionContent, out, da, onResponse, onSegment, onWorkflowStart)
		}
		// Fallback: build CLI escalation runner on-demand.
		cliEsc := buildFallbackCLIRunner(cfg)
		return runEscalationWithSession(ctx, cfg, sess, cliEsc, res.EscalationReason, mem, prompt, sessionContent, out, da, onResponse, onSegment, onWorkflowStart)
	}

	if res.WorkflowStart != nil {
		if onWorkflowStart != nil {
			fmt.Fprintf(out, "\n%s %s requested workflow %q\n", milkTag(), agentName, res.WorkflowStart.Name)
			onWorkflowStart(res.WorkflowStart)
		} else {
			fmt.Fprintf(out, "\n%s %s requested workflow %q, but start_workflow is only supported in the TUI\n", milkTag(), agentName, res.WorkflowStart.Name)
		}
		logStateTransition(sess, session.StateRouting, agentName+" requested workflow")
		sess.ForceState(session.StateRouting)
		return session.Save(sess)
	}

	logStateTransition(sess, session.StateRouting, agentName+" primary done")
	sess.ForceState(session.StateRouting)
	return session.Save(sess)
}

// runEscalation executes one escalation-agent turn.
// Wrapper around runEscalationWithSession where sessionContent == prompt.
func runEscalation(
	ctx context.Context,
	cfg config.Config,
	sess *session.Session,
	runner TurnRunner,
	brief string,
	mem *memory.Store,
	prompt string,
	out io.Writer,
	da *dispatchAgents,
	onResponse func(string),
	onSegment func(string),
	onWorkflowStart func(*local.WorkflowStartSignal),
	prefixOut ...io.Writer,
) error {
	return runEscalationWithSession(ctx, cfg, sess, runner, brief, mem, prompt, prompt, out, da, onResponse, onSegment, onWorkflowStart, prefixOut...)
}

// runEscalationWithSession executes one escalation-agent turn using runner.
// sessionContent is the compact version stored in session history (may include
// attachment placeholders instead of raw file data). prompt is the full content
// sent to the agent. da provides the session's spawn_background_agent job
// manager (ADR-0043) and tool-agent runner cache; nil where neither exists
// (e.g. single-prompt CLI mode).
func runEscalationWithSession(
	ctx context.Context,
	cfg config.Config,
	sess *session.Session,
	runner TurnRunner,
	brief string,
	mem *memory.Store,
	prompt string,
	sessionContent string,
	out io.Writer,
	da *dispatchAgents,
	onResponse func(string),
	onSegment func(string),
	// onWorkflowStart: see runPrimaryWithSession's identical parameter.
	onWorkflowStart func(*local.WorkflowStartSignal),
	prefixOut ...io.Writer,
) error {
	var mgr *local.Manager
	if da != nil {
		mgr = da.backgroundMgr
	}
	// dispatchPrompt, not prompt, carries any completed background-job
	// results (ADR-0043) — prompt itself stays the user's actual text for
	// percept-matching/session bookkeeping below.
	events := drainBackgroundJobs(ctx, mgr, sess)
	// Shell completion notices (ADR-0100): awaited exits and failures drained
	// into this turn's prompt prefix alongside job results.
	events += renderShellNotices(local.DrainShellEvents())
	noticesBlock, nNotices := pendingEventsBlock(sess)
	events += noticesBlock
	dispatchPrompt := events + drainPendingBangOutput(sess) + prompt
	escAC := cfg.EscalationAgentConfig()
	agentName := runner.Name()
	// Same alternate-aware resolution as runPrimaryWithSession (issue #596).
	serveAC := servingAgentConfig(cfg, escAC, agentName)

	pw := out
	if len(prefixOut) > 0 && prefixOut[0] != nil {
		pw = prefixOut[0]
	}
	fmt.Fprint(pw, agentTag(agentName, "escalation"))
	aw := newActivityWriter(out)

	forceFresh := sess.ForceFreshEscalation
	if forceFresh {
		sess.ForceFreshEscalation = false
		sess.EscalationSessionID = ""
		sess.EscalationNonce = ""
		sess.MemoryInstructionInjectedAt = 0
		sess.CurrentNeed = ""
		sess.CurrentNeedSetAt = 0
		obs.Debug(agentName + " force-fresh-escalation: context reset")
	}

	var ctxMode escalation.ContextMode
	switch {
	case forceFresh:
		// /escalate fresh: always start a new session regardless of history.
		ctxMode = escalation.ContextModeFirst
	case sess.State == session.StateEscalationWaiting && sess.EscalationSessionID != "":
		ctxMode = escalation.ContextModeResume
	case sess.EscalationSessionID != "" && sess.LocalTurnsSinceLastEscalation() == 0:
		// Sticky follow-up: escalation agent is already active and the user typed
		// the next message directly — no local turns have run since last escalation.
		ctxMode = escalation.ContextModeContinuation
	case sess.EscalationSessionID != "" || session.EscalationEverActive(sess):
		// EscalationSessionID is set for CLI/subprocess agents; for local-HTTP agents
		// there is no session ID, so fall back to history scan to detect returning turns.
		ctxMode = escalation.ContextModeReturning
	default:
		ctxMode = escalation.ContextModeFirst
	}

	if ctxMode == escalation.ContextModeReturning {
		freshThreshold := cfg.AgentReturningFreshStartLocalTurns(escAC)
		needStale := sess.NeedChangedSinceLastEscalation()
		turnGap := freshThreshold > 0 && sess.LocalTurnsSinceLastEscalation() >= freshThreshold
		// The stale-return downgrade is an ADR-0032 optimization for runners with
		// external session memory (claude-cli --resume): re-orienting from scratch
		// costs nothing because the session still holds the raw conversation.
		// Local/subprocess runners have no such session — milk's history IS their
		// context — so for them a stale return keeps ContextModeReturning (full
		// history, message-budget bounded) instead of demoting their own prior
		// turns to a summary brick. Reorientation still happens: Returning carries
		// the escalation summary brick and the current goal. ADR-0032 update,
		// 2026-10-29; explicit /escalate fresh still scopes.
		stale := needStale || turnGap
		switch {
		case stale && runner.IsCLI():
			ctxMode = escalation.ContextModeFirst
			obs.Debug(agentName+" returning-fresh-start", "reason_need_stale", needStale, "reason_turn_gap", turnGap)
		case stale:
			obs.Debug(agentName+" returning-fresh-kept", "reason_need_stale", needStale, "reason_turn_gap", turnGap)
		}
	}

	resuming := ctxMode == escalation.ContextModeResume || ctxMode == escalation.ContextModeContinuation
	if ctxMode == escalation.ContextModeFirst {
		sess.EscalationBrief = brief
	}

	logStateTransition(sess, session.StateEscalation, "run "+agentName+" escalation")
	sess.ForceState(session.StateEscalation)

	if sess.EscalationNonce == "" {
		sess.EscalationNonce = claude.GenerateNonce()
	}
	nonce := sess.EscalationNonce

	primaryName := cfg.ActiveAgent().Name
	escalationName := escAC.Name

	injectInstructions := shouldInjectMemoryInstructions(cfg, sess, resuming)
	if injectInstructions {
		sess.MemoryInstructionInjectedAt = sess.EscalationTurnCount()
	}

	cbs := TurnCallbacks{
		OnNeed:            func(body string) { sess.RecordNeed(body) },
		OnPercept:         buildPerceptCallback(ctx, mem, primaryName, escalationName, true),
		OnResponse:        onResponse,
		OnResponseSegment: onSegment,
		WorkflowHost:      onWorkflowStart != nil,
	}

	// Wire tool-agent dispatcher into local runners when dispatchAgents is available.
	// Mirrors the primary-agent wiring in runPrimaryWithSession — the escalation
	// agent is just as entitled to call peer agents as tools (e.g. a vision-capable
	// local agent for describing a screenshot) as the primary agent is.
	if da != nil {
		if lr, ok := runner.(*localRunner); ok {
			entries := cfg.EffectiveToolAgents(runner.Name())
			lr.agent = lr.agent.WithToolAgentEntries(entries)
			capturedDA := da
			lr.agent.SetToolAgentDispatcher(func(dctx context.Context, agentName, request string, images []local.ContentPart, dout io.Writer) (string, error) {
				tr, err := getOrBuildToolRunner(dctx, agentName, cfg, capturedDA, mem, memory.ConsumerEscalation)
				if err != nil {
					return "", err
				}
				return retryToolCall(dctx, retryPolicyFor(cfg, agentName), func() (string, error) {
					return tr.RunToolCall(dctx, cfg, request, images, dout)
				})
			})
			lr.agent.SetBackgroundAgentResolver(func(rctx context.Context, name string) (*local.Agent, error) {
				return buildLocalPeerAgent(rctx, name, cfg, capturedDA, mem, memory.ConsumerEscalation)
			})
		}
	}

	percepts := perceptsForAgent(ctx, cfg, mem, prompt, true)
	res, err := executeWithRetry(ctx, runner, cfg, sess, mem, RoleEscalation, ctxMode,
		sess.EscalationSessionID, nonce,
		percepts, injectInstructions,
		dispatchPrompt, cbs, aw)
	aw.Done()
	if err != nil {
		recordInterruptedTurn(sess, session.AgentEscalation, agentName, historyUserContent(events, sessionContent), nNotices, res, err)
		return err
	}

	recordUserTurn(sess, session.AgentEscalation, agentName, historyUserContent(events, sessionContent), res.Sent, nNotices)

	if res.NewSessionID != "" {
		sess.EscalationSessionID = res.NewSessionID
	}

	model := serveAC.Model
	if model == "" {
		model = serveAC.Name
	}
	obs.RecordTokens(ctx, model, "escalation", res.InputTokens, res.OutputTokens)
	obs.AccumulateCacheTokens(model, "escalation", res.CacheRead, res.CacheCreate)
	sess.AddTokensFull(model, "escalation", res.InputTokens, res.OutputTokens, res.CacheRead, res.CacheCreate)
	obs.RecordTiming(ctx, model, "escalation", res.TTFT, res.Decode)
	sess.AddTiming(model, "escalation", res.TTFT, res.Decode)
	obs.LogResponse(obs.ResponseLog{
		Agent: agentName, Model: model, Role: "escalation",
		Input: res.InputTokens, Output: res.OutputTokens,
		CacheRead: res.CacheRead, CacheWr: res.CacheCreate,
		TTFT: res.TTFT, Decode: res.Decode, CostUSD: res.CostUSD,
	})

	// Record subagent tokens when present.
	if res.HasSubagentTokens {
		obs.RecordTokens(ctx, model, "escalation:subagent", res.SubagentInputTokens, res.SubagentOutputTokens)
		obs.AccumulateCacheTokens(model, "escalation:subagent", res.SubagentCacheRead, res.SubagentCacheCreate)
		sess.AddTokensFull(model, "escalation:subagent", res.SubagentInputTokens, res.SubagentOutputTokens, res.SubagentCacheRead, res.SubagentCacheCreate)
		obs.Debug("tokens ("+agentName+" subagent)", "input", res.SubagentInputTokens, "output", res.SubagentOutputTokens,
			"cache_read", res.SubagentCacheRead, "cache_write", res.SubagentCacheCreate)
	}
	// Record workflow tokens when present.
	if res.HasWorkflowTokens {
		obs.RecordTokens(ctx, model, "escalation:workflow", res.WorkflowInputTokens, res.WorkflowOutputTokens)
		obs.AccumulateCacheTokens(model, "escalation:workflow", res.WorkflowCacheRead, res.WorkflowCacheCreate)
		sess.AddTokensFull(model, "escalation:workflow", res.WorkflowInputTokens, res.WorkflowOutputTokens, res.WorkflowCacheRead, res.WorkflowCacheCreate)
		obs.Debug("tokens ("+agentName+" workflow)", "input", res.WorkflowInputTokens, "output", res.WorkflowOutputTokens,
			"cache_read", res.WorkflowCacheRead, "cache_write", res.WorkflowCacheCreate)
	}

	// Only persist the assistant turn when there is actual content.
	// A local-HTTP escalation agent with an empty SSE stream returns res.Text == ""
	// with no error; writing a blank turn to history corrupts the session context.
	// For CLI agents: if Claude finished with only tool calls and no closing text,
	// res.Text is also empty — skipping the AddTurn is safe because the escalation
	// agent manages its own conversation state via --resume; milk's local history
	// copy is only used for context handoff back to the primary, where a blank entry
	// is more harmful than a missing one.
	if res.Text != "" {
		sess.AddTurn(session.Turn{Role: session.RoleAssistant, Agent: session.AgentEscalation, AgentName: agentName, Content: res.Text, Trail: res.Trail, SentReasoning: res.FinalReasoning})
		sess.RebuildSummaryBricks(cfg.AgentContextBudget(serveAC))
		if cbs.OnResponse != nil {
			cbs.OnResponse(res.Text)
		}
	}
	if recordSilentTurn(sess, session.AgentEscalation, agentName, res, onWorkflowStart != nil) {
		sess.RebuildSummaryBricks(cfg.AgentContextBudget(serveAC))
	}

	// Cache-warm shape fix (issue #471): mirror of the primary path's reshape,
	// with the escalation builder — see reshapeCacheWarm.
	reshapeCacheWarm(ctx, runner, cfg, sess, RoleEscalation, ctxMode, percepts)

	if res.WorkflowStart != nil {
		if onWorkflowStart != nil {
			fmt.Fprintf(out, "\n%s %s requested workflow %q\n", milkTag(), agentName, res.WorkflowStart.Name)
			onWorkflowStart(res.WorkflowStart)
		} else {
			fmt.Fprintf(out, "\n%s %s requested workflow %q, but start_workflow is only supported in the TUI\n", milkTag(), agentName, res.WorkflowStart.Name)
		}
		sess.EscalationBrief = ""
		logStateTransition(sess, session.StateRouting, agentName+" requested workflow")
		sess.ForceState(session.StateRouting)
		return session.Save(sess)
	}

	if res.EndsWithQ {
		logStateTransition(sess, session.StateEscalationWaiting, agentName+" escalation ended with question")
		sess.ForceState(session.StateEscalationWaiting)
	} else {
		sess.EscalationBrief = ""
		logStateTransition(sess, session.StateRouting, agentName+" escalation done")
		sess.ForceState(session.StateRouting)
	}
	return session.Save(sess)
}

// buildPerceptCallback returns the OnPercept callback for a turn.
// isEscalation controls which memory producer/consumer assignments are used.
func buildPerceptCallback(
	ctx context.Context,
	mem *memory.Store,
	primaryName, escalationName string,
	isEscalation bool,
) func(body, consumerHint string) {
	if mem == nil {
		return nil
	}
	return func(body, consumerHint string) {
		var consumer memory.Consumer
		if isEscalation {
			switch consumerHint {
			case primaryName:
				consumer = memory.ConsumerLocal
			case escalationName:
				consumer = memory.ConsumerEscalation
			default:
				consumer = memory.ConsumerAll
			}
			_, _ = mem.Record(ctx, body, memory.ProducerEscalation, consumer, memory.Roles{}, false)
		} else {
			switch consumerHint {
			case escalationName:
				consumer = memory.ConsumerEscalation
			case primaryName:
				consumer = memory.ConsumerLocal
			default:
				consumer = memory.ConsumerAll
			}
			_, _ = mem.Record(ctx, body, memory.ProducerLocal, consumer, memory.Roles{}, false)
		}
	}
}

// buildFallbackCLIRunner constructs a cliRunner for the Claude CLI escalation
// agent, used when runPrimary needs to self-escalate but no escalation runner
// was provided (single-shot mode).
func buildFallbackCLIRunner(cfg config.Config) *cliRunner {
	ac := cliAgentConfig(cfg)
	agent := newCLIAgent(ac)
	agent = applyAWSCreds(cfg, agent)
	var cs *claudesettings.Store
	var cwd string
	if d, err := os.Getwd(); err == nil {
		cwd = d
		cs, _ = claudesettings.Open(cwd)
	}
	name := ac.Name
	if name == "" {
		name = "claude"
	}
	return newCLIRunner(agent, name, permContext{cs: cs, cwd: cwd}, func() inputReader { return newStdinInputReader() })
}
