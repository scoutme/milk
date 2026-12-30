package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/events"
	"github.com/scoutme/milk/internal/loop"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/oversight"
	"github.com/scoutme/milk/internal/router"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/tasks"
	"github.com/scoutme/milk/internal/transport/acp"
)

// acpNoReplyNotice is sent when a turn completes without any message text.
const acpNoReplyNotice = "(milk finished this turn without a text reply — see the tool calls above, if any.)"

// acpSession holds one ACP session's state: a fresh buildPrimaryRunner/
// buildEscalationRunner pair, a fresh *session.Session/*memory.Store, and
// the agent/tool-call event wiring onto conn — never shared with any other
// session (see docs/internal/design/machine-readable-output-design.md's ACP status note on
// why local.Manager+dispatchAgents are NOT shared across sessions here,
// unlike the design doc's own literal wording).
type acpSession struct {
	cfg config.Config
	// cfgStamp is the config-file fingerprint (mtimes/sizes of the global and
	// project-local config.json) the runners were built from — see
	// maybeReloadConfig.
	cfgStamp string
	sess     *session.Session
	mem      *memory.Store
	conn     acp.Conn
	id       acp.SessionID

	// firstBindingID is the store session ID the view was created with;
	// replayKey is "" while the view is bound to it (plain hist-* replay
	// IDs, what already-replayed panes hold) and the binding's short ID
	// after any rebind (session-qualified replay IDs — see
	// acp_history.go's replayMsgID and ADR-0051).
	firstBindingID string
	replayKey      string

	primaryRunner    TurnRunner
	escalationRunner TurnRunner

	msgCounter atomic.Int64
	// runID is a random per-acpSession suffix that makes live message IDs
	// collision-free across restarts — see liveID.
	runID string

	// st carries the slash-command/routing state (sticky and forced routing,
	// cwd, cfg copy) shared with the TUI's handlers; showThinking gates
	// agent_thought_chunk forwarding (/think).
	st           *interactiveState
	showThinking atomic.Bool
	// config is the session/set_config_option surface (acp_config_options.go).
	config *acp.ConfigState

	// skipPerms is /skip-permissions (seeded from dangerously_skip_permissions,
	// like the TUI); openCalls maps a tool name to its in-flight tool-call
	// IDs so a permission prompt can point at the call it is about.
	skipPerms atomic.Bool
	callsMu   sync.Mutex
	openCalls map[string][]acp.ToolCallID
	host      *acpHost

	loop       *loop.Detector // TUI-level loop/consumption signals; see acp_signals.go
	loopMu     sync.Mutex     // guards loop, lastTarget, lastAlternative and reads of st routing pins
	lastTarget router.Target  // target of the previous model turn
	// lastAlternative is the TUI's st.lastRouteAlternative twin (issue #596):
	// the role whose alternate served the previous turn, so a takeover is
	// announced once — never per turn, never for staying put.
	lastAlternative string

	// turnMu serializes turns: client prompts and automatic background
	// follow-ups (see acp_followup.go).
	turnMu sync.Mutex
	// turnWatch is the idle watchdog of the currently dispatched turn (issue
	// #305, TUI parity): every session/update notification ticks it — any
	// client-visible event is turn activity — and it is cleared when the
	// turn ends.
	turnWatch atomic.Pointer[turnIdleWatch]
	// pendingWaveFollowup / pendingUserFollowup remember a follow-up that was
	// requested while a turn was running, to be retried when it ends.
	pendingWaveFollowup bool
	pendingUserFollowup bool
	// pendingShellFollowup is the shell wake (ADR-0100): a noticed
	// background shell exited mid-turn; requestShellFollowup retries when
	// the turn ends.
	pendingShellFollowup bool

	taskStore       *tasks.Store
	workflowRunning atomic.Bool
	cliPC           permContext    // for CLI-agent roles inside workflows
	mgr             *local.Manager // background jobs; nil without an inference-server agent
	// removeShellListener unregisters the background-shell lifecycle
	// hooks (ADR-0064) set up in setupShells; called from close().
	removeShellListener func()
	da                  *dispatchAgents

	// localAgent / escLocalAgent are the wired local-provider agents behind
	// the runners (nil when that role isn't local), kept for /bg start.
	localAgent    *local.Agent
	escLocalAgent *local.Agent

	// pendingInit is the /config init (/init) setup wizard: while set, the
	// next client prompt is consumed as the wizard's next answer instead of
	// being routed to a model (see runTurn and initwizard_core.go). Only
	// touched under turnMu, like the rest of prompt handling.
	pendingInit *initWizardState
	// pendingTelegram is the /setup telegram wizard (acp_setup.go): while
	// set, each prompt is consumed as its next answer. Mutually exclusive
	// with pendingInit — starting either wizard clears the other.
	pendingTelegram *telegramSetupState

	// pendingAsk is an armed ask_user question waiting for a typed answer
	// (acp_askchat.go — the floor for clients without form dialogs). Unlike
	// the wizards it is armed mid-turn, so its answer is taken either before
	// turnMu (as.prompt — the prompt would otherwise deadlock against the
	// turn that asked) or after the wizard blocks in runTurn. Guarded by mu.
	pendingAsk *askSlot

	// closed: session/close (or session/delete) tore this session down —
	// the turn was cancelled, the state persisted, and no further automatic
	// work (background follow-ups) may start. Set once via close(); the flag
	// survives the removal from acpServer.sessions so late job-done signals
	// still see it. See acp_followup.go.
	closed atomic.Bool

	// formElicit: the client advertised form-mode elicitation
	// (clientCapabilities.elicitation.form at initialize), so the setup
	// wizard can ask its steps as elicitation form dialogs (titled choices,
	// pre-populated defaults) instead of typed answers — see
	// acp_initwizard.go. Set once at session creation; read-only after.
	formElicit bool

	// permOverrides: session-level overrides for the timed answer behind
	// background asks (ADR-0052, /permissions default|timeout). Guarded by
	// mu like the other live session knobs.
	permOverrides permOverrides

	// noChoice: this client's session/request_permission responses carry no
	// recognizable outcome (or fail), so the setup wizard skips its clickable
	// choice prompts and asks steps as typed input directly. Set on the
	// first such response; read-only after.
	noChoice bool

	// pendingRemoteInputs queues remote-oversight (Telegram) messages that
	// arrived while a turn was running — drained at turn end by
	// flushRemoteInputs (acp_oversight.go). Guarded by mu.
	pendingRemoteInputs []string

	// steerMu guards steerQueue — the mid-turn steering queue (issue #441,
	// ACP parity for ADR-0108): prompts captured while a turn runs, pulled
	// by that turn's steerDrain at a model-request boundary and echoed to
	// the client there; the waiter stays blocked on turnMu and on waking
	// either returns the delivery's messageId or runs its own turn. The
	// drain runs on the turn goroutine, the waiter holds neither lock —
	// deliberately separate from mu. Lock order: turnMu → steerMu → as.mu.
	steerMu    sync.Mutex
	steerQueue []*acpQueuedPrompt

	// lastActive is when this session last started a prompt: routes
	// remote-oversight input to the session the user is actually using
	// (acp_oversight.go's handleRemoteInput).
	lastActive atomic.Int64

	// updateAnnounced: the "update available" notice has been sent to this
	// session (once per session; see acpServer.announceUpdate). Guarded by
	// srv.mu, not by any session lock.
	updateAnnounced bool

	// srv is the owning server: the shared update state (/update …) and the
	// startup check live one level above sessions. Set once at session
	// creation under srv.mu; read-only after.
	srv *acpServer

	// v1Client: the client speaks ACP v1, which lacks v2's plan_update and
	// tool_call_content_chunk (see notifyPlan, streamLive).
	v1Client  bool
	planMu    sync.Mutex
	plans     map[acp.PlanID][]acp.PlanEntry
	planOrder []acp.PlanID

	mu sync.Mutex
	// pendingRouting is a routing option change that arrived while a turn was
	// running; releaseTurn applies it once the turn ends (the pins belong to
	// the running turn until then).
	pendingRouting string
	cancel         context.CancelFunc // set only while a turn is running
	turnCtx        context.Context    // the running turn's context (cancelled with cancel)
}

// newACPSession builds one session's runners and wires tool-call/thinking
// events + local-provider permission handling onto conn — the ACP-flavored
// analogue of buildTUIAgents (repl.go), swapping every tea.Msg send for a
// conn.Notify/Mapper call.
func newACPSession(cfg config.Config, sess *session.Session, conn acp.Conn, id acp.SessionID) (*acpSession, error) {
	cwd := sess.CWD

	memDir, err := memoryDir()
	if err != nil {
		return nil, fmt.Errorf("resolving memory dir: %w", err)
	}
	mem, err := memory.NewStoreParams(memDir, sess.ID, memParams(cfg))
	if err != nil {
		mem = nil // best-effort, same as main.go's one-shot path
	}

	as := &acpSession{cfg: cfg, sess: sess, mem: mem, conn: conn, id: id, runID: newRunID()}
	as.firstBindingID = sess.ID
	as.lastActive.Store(time.Now().UnixNano())
	as.st = &interactiveState{sess: sess, cwd: cwd, cfg: cfg, mem: mem, toolFutures: map[string]chan string{}}
	// The runners this session starts with were built from the config as it
	// is now — seed the hot-reload stamp so maybeReloadConfig only fires on a
	// later change.
	as.cfgStamp = configStampFor(cwd)
	// Thoughts have always been forwarded over ACP; keep that unless the
	// config explicitly opts out.
	as.showThinking.Store(cfg.ShowReasoning == nil || *cfg.ShowReasoning)
	host := newACPHost(conn, id)
	as.host = host
	host.callID = as.pendingCallID
	host.failed = as.permissionFailed
	as.skipPerms.Store(cliAgentConfig(cfg).DangerouslySkipPermissions)
	as.config = as.newACPConfigState()

	as.loop = loop.New(cfg.LoopDetectionCfg())
	as.cliPC = permContext{cwd: cwd, toolFutures: map[string]chan string{}}
	as.setupTasks()
	as.setupShells()
	if err := as.buildRunners(cfg); err != nil {

		as.cfgStamp = configStampFor(as.st.cwd)
		return nil, err
	}
	return as, nil
}

// configStampFor fingerprints the config files a session's runners were
// built from (see maybeReloadConfig).
func configStampFor(cwd string) string {
	cfgDir, err := config.Dir()
	if err != nil {
		return ""
	}
	localPath, _ := config.LocalConfigPathIn(cwd)
	return configFileStamp(filepath.Join(cfgDir, "config.json"), localPath)
}

// configFileStamp fingerprints the global and project-local config files
// (mtime+size each) so a change can be detected without re-reading them.
func configFileStamp(paths ...string) string {
	var b strings.Builder
	for _, p := range paths {
		if fi, err := os.Stat(p); err == nil {
			fmt.Fprintf(&b, "%s|%d|%d;", p, fi.ModTime().UnixNano(), fi.Size())
		}
	}
	return b.String()
}

// maybeReloadConfig is the ACP half of config hot-reload: an ACP session used
// to freeze its config at session creation, so a change made while the client
// was open (e.g. enabling "vision": true on the active agent) never reached
// it — the next prompt kept using the old runners. Checked at prompt entry
// against both config files; on a change the config is re-read and the
// runners rebuilt through the same seam the /config init commit uses
// (buildRunners — cfg/st.cfg only swap on success). Returns a client notice
// when it fired, "" otherwise.
func (as *acpSession) maybeReloadConfig() string {
	cfgDir, err := config.Dir()
	if err != nil {
		return ""
	}
	cfgPath := filepath.Join(cfgDir, "config.json")
	localPath, _ := config.LocalConfigPathIn(as.st.cwd)
	stamp := configFileStamp(cfgPath, localPath)
	if stamp == as.cfgStamp {
		return ""
	}
	as.cfgStamp = stamp
	cfg, err := config.LoadMergedIn(as.st.cwd)
	if err != nil {
		return ansi.Strip(milkTag() + " config reload failed (" + err.Error() + ") — keeping the previous config\n")
	}
	if err := as.buildRunners(cfg); err != nil {
		return ansi.Strip(milkTag() + " config reloaded, but rebuilding the runners failed (" + err.Error() + ") — keeping the previous agents\n")
	}
	return ansi.Strip(milkTag() + " config reloaded — agents rebuilt from config\n")
}

// buildRunners (re)builds the session's primary/escalation runners from cfg
// and (re)wires everything that hangs off them — the ACP analogue of the TUI's
// buildTUIAgents/commitSwitchAgent live-rebuild path. newACPSession calls it
// once at session creation; acpConfig's /config init commit calls it again so
// an ACP-only setup (an editor driving milk with no TUI in the loop) switches
// to the configured agent without restarting the session. cfg/st.cfg are only
// swapped after the new runners build, so a failure leaves the session on its
// previous working config.
func (as *acpSession) buildRunners(cfg config.Config) error {
	cwd := as.st.cwd
	ctx := context.Background()

	primaryRunner, localAgent, err := buildPrimaryRunner(ctx, cfg, cwd, as.sess)
	if err != nil {
		return fmt.Errorf("building primary agent: %w", err)
	}
	escalationRunner, err := buildEscalationRunner(ctx, cfg, cwd, as.sess)
	if err != nil {
		return fmt.Errorf("building escalation agent: %w", err)
	}
	// Role-parity alternates (issue #596): built alongside, wired in the
	// host-wiring section below. A build error fails the rebuild — the
	// documented contract here is "keep the previous working config".
	primaryAltRunner, primaryAltLocal, err := buildAlternativeRunner(ctx, cfg, cwd, as.sess, cfg.PrimaryAlternative, false)
	if err != nil {
		return fmt.Errorf("building primary_alternative: %w", err)
	}
	escalationAltRunner, escalationAltLocal, err := buildAlternativeRunner(ctx, cfg, cwd, as.sess, cfg.EscalationAlternative, true)
	if err != nil {
		return fmt.Errorf("building escalation_alternative: %w", err)
	}

	// Publish the new config before the steps below (setupBackground reads it).
	as.cfg = cfg
	as.st.cfg = cfg

	// The background-job manager is created once per session (ADR-0043);
	// a rebuild only needs to create it if this is the first config with a
	// local agent that could run jobs at all.
	if as.mgr == nil {
		as.setupBackground(localAgent != nil || isLocalRunner(escalationRunner))
	}

	// The host wiring: the same localAgentWiring struct the TUI builds
	// (issue #188) — only the callbacks differ, wireLocalAgent applies them
	// in the one shared place.
	permStore, _ := local.OpenPermStore(cwd) //nolint:errcheck // nil disables persistent grants, same as every other best-effort call site
	wiring := localAgentWiring{
		permStore: permStore,
		permAsk:   as.askPermissionWithOversight,
		bgPermAsk: as.backgroundPermissionAsk,
		safetyAsk: as.safetyAsk,
		userAsk:   as.askUser,
		bgUserAsk: as.backgroundAskUser,
		skipPerms: as.skipPerms.Load,
		permMode: sessionPermModeGetter(func() permOverrides {
			as.mu.Lock()
			defer as.mu.Unlock()
			return as.permOverrides
		}),
		onOpenFile:   func(path string) error { return acpOpenFile(cwd, path) },
		onToolUse:    as.onLocalToolUse,
		onToolResult: as.onLocalToolResult,
		onThinking:   as.onThinking,
		taskStore:    as.taskStore,
		mgr:          as.mgr,
		// Mid-turn steering (issue #441, ADR-0108): the session's local
		// turn agents pull queued ACP prompts through this closure at their
		// model-request boundaries; popSteer echoes each delivery to the
		// client (conn writes are mutex-serialized). Nested tool agents
		// rebuild their own wiring without this field (toolagent.go) — they
		// never steal the queue.
		steerDrain: as.popSteer,
	}
	wireLocal := func(a *local.Agent) *local.Agent {
		return wireLocalAgent(a, wiring)
	}

	if localAgent != nil {
		as.localAgent = wireLocal(localAgent)
		primaryRunner = newLocalRunner(as.localAgent, primaryRunner.Name())
	} else {
		as.localAgent = nil
	}
	if primaryAltLocal != nil {
		primaryAltLocal = wireLocal(primaryAltLocal)
		primaryAltRunner = newLocalRunner(primaryAltLocal, primaryAltRunner.Name())
	}
	if escalationAltLocal != nil {
		escalationAltLocal = wireLocal(escalationAltLocal)
		escalationAltRunner = newLocalRunner(escalationAltLocal, escalationAltRunner.Name())
	}

	as.escLocalAgent = nil
	switch er := escalationRunner.(type) {
	case *cliRunner:
		// No WithPermissionHandler call, and a non-nil empty toolFutures so
		// cliRunner.Execute's guard (pc.cs != nil && pc.toolFutures == nil)
		// never fires makePermissionHandler's direct os.Stdin read — which
		// would race the JSON-RPC reader goroutine for stdin. claude-cli-as-
		// escalation defaults to denyAllHandler; see the design doc's ACP
		// status note on why that's not wired further this round.
		er.pc.toolFutures = map[string]chan string{}
		as.cliPC = er.pc
		er.agent = er.agent.
			WithOnToolUse(as.onClaudeToolUse).
			WithOnToolUseReady(as.onClaudeToolUseReady).
			WithOnToolResult(as.onClaudeToolResult).
			WithOnThinking(as.onThinking)
	case *localRunner:
		as.escLocalAgent = wireLocal(er.agent)
		escalationRunner = newLocalRunner(as.escLocalAgent, er.name)
	}
	// A CLI alternate needs the same stdin-race guard as a CLI escalation
	// (see the cliRunner case above): an empty toolFutures map keeps
	// makePermissionHandler's direct os.Stdin read from racing the
	// JSON-RPC reader, and the ACP tool hooks land on its agent.
	for _, ar := range []TurnRunner{primaryAltRunner, escalationAltRunner} {
		if cr, ok := ar.(*cliRunner); ok {
			cr.pc.toolFutures = map[string]chan string{}
			cr.agent = cr.agent.
				WithOnToolUse(as.onClaudeToolUse).
				WithOnToolUseReady(as.onClaudeToolUseReady).
				WithOnToolResult(as.onClaudeToolResult).
				WithOnThinking(as.onThinking)
		}
	}

	as.primaryRunner = primaryRunner
	as.escalationRunner = escalationRunner
	if as.da == nil {
		as.da = &dispatchAgents{}
	}
	// Update the dispatch set in place so lazily-built per-session maps on it
	// (toolRunners, MCP toolsets) survive a config reload.
	as.da.primary = primaryRunner
	as.da.escalation = escalationRunner
	// Availability mirrors runner existence — the ACP model has no
	// per-turn ping (issue #596 mirrors how the role runners count).
	as.da.primaryAlt = primaryAltRunner
	as.da.escalationAlt = escalationAltRunner
	as.da.primaryAltAvail = primaryAltRunner != nil
	as.da.escalationAltAvail = escalationAltRunner != nil
	as.da.local = as.localAgent
	as.da.escalationLocal = as.escLocalAgent
	as.da.localAvail = primaryRunner != nil
	as.da.escalationAvail = escalationRunner != nil
	as.da.backgroundMgr = as.mgr
	as.da.agentWiring = wiring
	return nil
}

// close tears the session down per the schema's session/close contract:
// cancel any running turn (the same effect as session/cancel), suppress
// pending background follow-ups (the closed flag gates them — see
// acp_followup.go), and persist the session file. The file is kept — close
// frees resources, session/delete removes data. Idempotent.
func (as *acpSession) close() {
	as.closed.Store(true)
	as.mu.Lock()
	cancel := as.cancel
	as.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// Unregister the background-shell lifecycle hooks (ADR-0064) so a
	// closed session stops receiving shell events.
	if as.removeShellListener != nil {
		as.removeShellListener()
		as.removeShellListener = nil
	}
	// Persist under turnMu, the lock every turn-side write to the session
	// takes (ForceState, PrimaryNonce, AddTurn, ... in runPrimaryWithSession):
	// Save marshals the whole struct, so flushing outside the lock raced a
	// still-running turn — go test -race caught this save against
	// runPrimaryWithSession's writes when the teardown drain (or a client's
	// session/close) landed mid-turn. The cancel above makes the wait short:
	// the cancelled turn unwinds, and its own turn-end save (also under
	// turnMu) has flushed by the time this runs — so this final save lands
	// after the turn stopped writing instead of alongside it.
	as.turnMu.Lock()
	defer as.turnMu.Unlock()
	// Best-effort persist: the file is saved at every turn end already, so
	// this only flushes whatever changed since. Nothing useful to do with
	// the error on a teardown path (same convention as other save sites).
	_ = session.Save(as.sess) //nolint:errcheck // teardown-path best effort
}

// newRunID returns the 6-hex-char per-process suffix live message IDs carry.
func newRunID() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		return fmt.Sprintf("%04x", time.Now().UnixNano()&0xffff) //nolint:gosec // fallback uniqueness only
	}
	return hex.EncodeToString(b[:])
}

// liveID returns a fresh process-unique message ID — `<kind>-<run6>-<n>`. The
// runID suffix keeps live IDs from colliding across restarts: without it a
// post-resume live `msg-1` would patch over a pre-restart `msg-1` the client
// still holds. Replayed history messages use the deterministic `hist-*` IDs
// instead (acp_history.go).
func (as *acpSession) liveID(kind string) acp.MessageID {
	return acp.MessageID(fmt.Sprintf("%s-%s-%d", kind, as.runID, as.msgCounter.Add(1)))
}

// liveStreamID is liveID without consuming a counter slot: the successive
// chunks that make up one streamed message share it (same-ID chunks append).
func (as *acpSession) liveStreamID(kind string) acp.MessageID {
	return acp.MessageID(fmt.Sprintf("%s-%s-%d", kind, as.runID, as.msgCounter.Load()))
}

// notify sends a session/update notification for this session.
func (as *acpSession) notify(u acp.SessionUpdate) {
	if w := as.turnWatch.Load(); w != nil {
		w.Touch() // any client-visible update is turn activity (issue #305)
	}
	n := (&acp.Mapper{Session: as.id}).Update(u)
	as.conn.Notify(n.Method, n.Params) //nolint:errcheck // stdout write; nothing meaningful to do with the error
}

// emitToolCall sends a tool_call_update, shared by both providers' callback
// wiring below. status/rawInput/rawOutput are zero-valued (omitted on the
// wire) for whichever half of the use/result pair hasn't happened yet.
func (as *acpSession) emitToolCall(id, name string, status acp.ToolCallStatus, rawInput, rawOutput any) {
	as.notify(acp.ToolCallUpdate{
		SessionUpdate: "tool_call_update",
		ToolCallID:    acp.ToolCallID(id),
		Name:          name,
		Title:         name,
		Kind:          acp.ToolKindFor(name),
		Status:        status,
		RawInput:      rawInput,
		RawOutput:     rawOutput,
	})
}

func (as *acpSession) onLocalToolUse(id, name, summary string, rawInput map[string]any) {
	as.feedProgress() // tool call = observable progress for the reasoning flood
	as.callsMu.Lock()
	if as.openCalls == nil {
		as.openCalls = map[string][]acp.ToolCallID{}
	}
	as.openCalls[name] = append(as.openCalls[name], acp.ToolCallID(id))
	as.callsMu.Unlock()
	as.emitToolCall(id, name, acp.ToolCallInProgress, rawInput, nil)
	if as.notifyTools() {
		as.notifier().NotifyToolUse(context.Background(), name, summary)
	}
}

func (as *acpSession) onLocalToolResult(id, name, result string, isError bool) {
	as.callsMu.Lock()
	if as.openCalls == nil {
		as.openCalls = map[string][]acp.ToolCallID{}
	}
	calls := as.openCalls[name][:0:0]
	for _, c := range as.openCalls[name] {
		if string(c) != id {
			calls = append(calls, c)
		}
	}
	as.openCalls[name] = calls
	as.callsMu.Unlock()
	status := acp.ToolCallCompleted
	if isError {
		status = acp.ToolCallFailed
	}
	as.emitToolCall(id, name, status, nil, result)
	if as.notifyTools() {
		as.notifier().NotifyToolResult(context.Background(), name, result, isError)
	}
}

func (as *acpSession) onClaudeToolUse(id, name string) {
	as.emitToolCall(id, name, acp.ToolCallInProgress, nil, nil)
}

func (as *acpSession) onClaudeToolUseReady(id, name string, input map[string]any) {
	as.feedProgress() // tool call = observable progress for the reasoning flood
	as.emitToolCall(id, name, acp.ToolCallInProgress, input, nil)
	if as.notifyTools() {
		as.notifier().NotifyToolUse(context.Background(), name, cliToolArgSummary(input))
	}
}

func (as *acpSession) onClaudeToolResult(id, name, result string, isError bool) {
	status := acp.ToolCallCompleted
	if isError {
		status = acp.ToolCallFailed
	}
	as.emitToolCall(id, name, status, nil, result)
	if as.notifyTools() {
		as.notifier().NotifyToolResult(context.Background(), name, result, isError)
	}
}

func (as *acpSession) onThinking(text string) {
	as.feedThinking(text) // detection runs whether or not the client is shown the reasoning
	if !as.showThinking.Load() {
		return
	}
	msgID := as.liveStreamID("thought")
	as.notify(acp.AgentThoughtChunk(msgID, text))
}

// currentCtx returns the running turn's context (session/cancel aware) for
// work a slash-command handler drives inside that turn — e.g. the setup
// wizard's form dialogs. Returns a plain background context when no turn is
// running.
func (as *acpSession) currentCtx() context.Context {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.turnCtx != nil {
		return as.turnCtx
	}
	return context.Background()
}

// prompt runs one turn for a session/prompt request. Blocks for the whole
// turn — per the upstream schema, session/update notifications stream
// throughout, a terminal state_update notification fires, and only then
// does this return (see acp.PromptResponse's doc comment in lifecycle.go).
func (as *acpSession) prompt(ctx context.Context, req acp.PromptRequest) (acp.PromptResponse, error) {
	// Multimodal input (ADR-0074): text blocks assemble the prompt, image
	// blocks (and any other non-text kind) ride alongside it as attachments
	// — text-only prompts come back with media == nil and dispatch exactly
	// as before.
	text, media := parseACPPrompt(req.Prompt)
	// One turn at a time per session. A prompt that arrives while an
	// automatic background follow-up is running waits for it rather than
	// cancelling it: the follow-up has already drained the finished jobs'
	// results, so cancelling would lose them.
	as.lastActive.Store(time.Now().UnixNano())

	// An armed ask_user question's typed answer (acp_askchat.go) is
	// intercepted before turnMu: the question was asked mid-turn, so the
	// prompt carrying its answer would deadlock against the very turn that
	// asked. With no turn in flight the prompt falls through to runTurn's
	// wizard-then-question consumption instead. Synthetic follow-ups are
	// never answers.
	prompt := strings.TrimSpace(text)
	if prompt != backgroundFollowupPrompt && as.turnBusy() {
		if consumed, answered := as.takeAskAnswer(prompt); consumed {
			msgID := as.liveID("msg")
			as.echoUserPrompt(msgID, prompt, media)
			as.surfaceMediaNotes(media, msgID)
			if answered {
				as.notify(acp.AgentMessageChunk(as.liveID("ask"), ansi.Strip(milkTag()+" ✓ answer recorded")))
			} else {
				as.notify(acp.AgentMessageChunk(as.liveID("ask"), ansi.Strip(milkTag()+" question skipped")))
			}
			return acp.PromptResponse{MessageID: msgID}, nil
		}
	}

	// /interrupt while a turn is running: cancel it now instead of queueing
	// behind turnMu — the command exists for surfaces where the client's
	// own session/cancel (or Ctrl+C) isn't available, so it must not wait
	// for the very turn it targets. Recognition is the shared rule — the
	// FIRST token must be exactly "/interrupt" (so "/interrupt now …" is
	// the command, while "… /interrupt" mid-input is plain prompt text,
	// like every other slash command). Echoed to the client like any
	// prompt; the cancelled turn's own completion carries the rest of the
	// feedback. With no turn running it falls through to
	// runSlashCommand's idle notice.
	if as.turnBusy() {
		if cmd, _, found := extractSlashCommand(prompt); found && cmd == cmdInterrupt {
			as.mu.Lock()
			cancel := as.cancel
			as.mu.Unlock()
			if cancel != nil {
				msgID := as.liveID("msg")
				as.echoUserPrompt(msgID, prompt, media)
				as.surfaceMediaNotes(media, msgID)
				cancel()
				as.notify(acp.AgentMessageChunk(as.liveID("ask"), ansi.Strip(milkTag()+" ⏹ interrupting the running turn…")))
				return acp.PromptResponse{MessageID: msgID}, nil
			}
		}
	}

	// The permission family acts at once, mid-turn, for the same reason.
	if as.turnBusy() {
		if resp, ok := as.runBusySafeCommand(prompt); ok {
			return resp, nil
		}
	}

	// Mid-turn steering over ACP (issue #441, ADR-0108): a prompt arriving
	// while a turn runs is queued so the running turn's steerDrain can pull
	// it at its next model-request boundary — the TUI/Telegram flow over
	// ACP. The waiter below still blocks on turnMu; on waking: delivered →
	// return the delivery's messageId (no second turn, exactly one echo);
	// not delivered → dequeue and run as the next turn, exactly as the
	// blocking path did. queue_while_busy:false and a full queue keep the
	// plain serialize-behind-turnMu behaviour. Every disposition logs under
	// "acp steer" (milk.log), so an after-the-fact message can be
	// attributed: no line at all means the prompt arrived idle.
	var queuedSteer *acpQueuedPrompt
	if prompt != backgroundFollowupPrompt && as.turnBusy() {
		if !as.cfg.QueueWhileBusyEnabled() {
			obs.Debug("acp steer serialize", "reason", "queue_while_busy=false", "preview", queuePreview(prompt))
		} else if e := as.enqueueSteer(prompt, media); e != nil {
			queuedSteer = e
			obs.Debug("acp steer enqueue", "preview", queuePreview(prompt))
			extra := ""
			if n := strings.Count(prompt, "\n") + 1; n > 1 {
				extra += fmt.Sprintf(" ⋯ %d lines", n)
			}
			if media != nil && len(media.images) > 0 {
				extra += fmt.Sprintf(" + %d images", len(media.images))
			}
			as.notify(acp.AgentMessageChunk(as.liveID("queue"), ansi.Strip(
				milkTag()+fmt.Sprintf(" ⋯ queued — the agent picks it up on its next step — %q%s\n", queuePreview(prompt), extra))))
		} else {
			obs.Debug("acp steer serialize", "reason", "queue full", "preview", queuePreview(prompt))
		}
	}

	as.turnMu.Lock()
	defer func() {
		as.releaseTurn()
		as.flushPendingFollowup()
		as.flushRemoteInputs()
	}()
	if queuedSteer != nil {
		if echoID, delivered := as.steerResult(queuedSteer); delivered {
			obs.Debug("acp steer resolved", "outcome", "delivered", "echo", string(echoID))
			return acp.PromptResponse{MessageID: echoID}, nil
		}
		obs.Debug("acp steer resolved", "outcome", "fallback", "reason", "turn ended before the boundary took it")
		as.dropSteer(queuedSteer)
	}
	return as.runTurn(ctx, strings.TrimSpace(text), media)
}

// runTurn runs one turn for prompt text, with as.turnMu held by the caller.
// media carries the prompt's non-text content (ADR-0074; nil for synthetic
// prompts): its blocks are echoed back to the client as the user message and
// its image blocks ride the turn as attachments.
func (as *acpSession) runTurn(ctx context.Context, prompt string, media *acpPromptMedia) (acp.PromptResponse, error) {

	// Host notes left queued by a busy-safe command whose turn ended between
	// its queue and that turn's drain — flush before this turn appends
	// anything (hostnotes.go, issue #576).
	as.st.drainHostNotes()

	msgID := as.liveID("msg")
	// Accept-echo of the user's message under the exact ID this turn's
	// PromptResponse returns (the schema's messageId identity rule). milk's
	// synthetic follow-up prompt is never echoed — the client never sent it.
	// A multimodal prompt echoes its content blocks as the client sent them
	// (pasted images render back in its transcript); a text prompt echoes
	// plain text as before.
	if prompt != backgroundFollowupPrompt {
		as.echoUserPrompt(msgID, prompt, media)
	}

	as.notify(acp.RunningState())

	turnCtx, cancel := context.WithCancel(ctx)
	// Attribution (#455): spans started under this turn's context carry the
	// session id — one ACP process hosts many sessions writing to the same
	// signal files.
	turnCtx = obs.ContextWithSessionID(turnCtx, string(as.id))
	// Multimodal input: image blocks ride the turn as multipart vision
	// content parts on the per-call ctx (issue #297 — the agents are shared
	// with background work, never an instance field), so whichever local
	// agent the router picks sends a multipart payload, with the vision gate
	// (agent config `vision`) behaving exactly as in the TUI.
	if parts := media.imageParts(); len(parts) > 0 {
		turnCtx = local.WithImageParts(turnCtx, parts)
	}
	as.mu.Lock()
	as.cancel = cancel
	as.turnCtx = turnCtx
	as.mu.Unlock()
	defer func() {
		as.mu.Lock()
		as.cancel = nil
		as.turnCtx = nil
		as.mu.Unlock()
		cancel()
		// End-drain: this goroutine has finished appending to History, so
		// busy-safe notes queued mid-turn are safe to record now
		// (hostnotes.go, issue #576).
		as.st.drainHostNotes()
	}()

	// replied tracks whether the client got any message text this turn, so a
	// turn that ends on tool calls alone (or an empty completion) doesn't look
	// to the client like milk never answered.
	var replied atomic.Bool
	say := func(text string) {
		replied.Store(true)
		as.notify(acp.AgentMessageChunk(msgID, text))
	}
	onResponse := say
	turn := &acpTurn{ctx: turnCtx, as: as, say: say}

	// Client-visible notices for prompt content that cannot reach a model
	// (audio, non-image payloads, open-set block kinds) — up front, so they
	// surface however this prompt is consumed (wizard answer, slash command,
	// or a dispatched turn). The model-side placeholder lines are in the
	// prompt itself.
	if media != nil {
		for _, n := range media.notes {
			say(ansi.Strip(milkTag() + " " + n + "\n"))
		}
	}

	// A pending /config init wizard consumes this prompt as its next answer
	// (ACP's handleInitWizardKey analogue — one answer per session/prompt).
	// Escape hatches, since ACP has no esc key: any recognized slash command
	// cancels the wizard and runs instead, and a plain cancel word aborts it.
	// Background follow-ups are synthetic and never wizard input.
	wizardCancelNote := ""
	if as.pendingInit != nil && prompt != backgroundFollowupPrompt {
		if _, _, found := extractSlashCommand(prompt); found {
			as.pendingInit = nil
			if !wizardSwapPrompt(prompt) {
				wizardCancelNote = ansi.Strip(milkTag()) + " setup wizard cancelled — restart with /config init\n\n"
			}
		} else if initWizardCancelWord(prompt) {
			as.pendingInit = nil
			say(ansi.Strip(milkTag() + " setup wizard cancelled\n"))
			as.notify(acp.IdleState(acp.StopReasonEndTurn))
			return acp.PromptResponse{MessageID: msgID}, nil
		} else {
			// initWizardApply maps the 'default' word onto the blank answer
			// itself (the empty turn ACP chat can't send), on every input
			// surface.
			res := initWizardApply(as.pendingInit, prompt, as.initWizardOptions())
			out := res.Output + as.initLoginNote(turnCtx, res) + as.commitInitWizard(res)
			if res.Done {
				as.pendingInit = nil
			} else {
				// Keep going on the best surface the client has (form
				// dialogs / clickable choice prompts), or hand the next
				// question back to typed input — its text comes back with
				// it, so res.Prompt is never echoed twice.
				more, done := as.runInitDialogs(turnCtx, as.pendingInit)
				out += more
				if done {
					as.pendingInit = nil
				}
			}
			if out != "" {
				say(ansi.Strip(out))
			}
			as.notify(acp.IdleState(acp.StopReasonEndTurn))
			return acp.PromptResponse{MessageID: msgID}, nil
		}
	}

	// A pending /setup telegram wizard consumes the prompt the same way —
	// same escape hatches (any slash command cancels it and runs, a cancel
	// word aborts, synthetic follow-ups are never wizard input). The two
	// wizards are mutually exclusive, so this block only runs when the init
	// wizard above didn't.
	if as.pendingTelegram != nil && prompt != backgroundFollowupPrompt {
		if _, _, found := extractSlashCommand(prompt); found {
			as.pendingTelegram = nil
			if !wizardSwapPrompt(prompt) {
				wizardCancelNote = ansi.Strip(milkTag()) + " telegram setup cancelled — restart with /setup telegram\n\n"
			}
		} else if initWizardCancelWord(prompt) {
			as.pendingTelegram = nil
			say(ansi.Strip(milkTag() + " telegram setup cancelled\n"))
			as.notify(acp.IdleState(acp.StopReasonEndTurn))
			return acp.PromptResponse{MessageID: msgID}, nil
		} else {
			out, done := as.telegramWizardAnswer(turnCtx, prompt)
			if done {
				as.pendingTelegram = nil
			}
			if out != "" {
				say(ansi.Strip(out))
			}
			as.notify(acp.IdleState(acp.StopReasonEndTurn))
			return acp.PromptResponse{MessageID: msgID}, nil
		}
	}

	// An armed ask_user question (acp_askchat.go) consumes the prompt as its
	// typed answer — after the wizards (which get first claim under turnMu),
	// before slash dispatch (whose commands withdraw the question and run,
	// takeAskAnswer's escape hatch). Synthetic follow-ups are never answers.
	if prompt != backgroundFollowupPrompt {
		if consumed, answered := as.takeAskAnswer(prompt); consumed {
			if answered {
				say(ansi.Strip(milkTag() + " ✓ answer recorded"))
			} else {
				say(ansi.Strip(milkTag() + " question skipped"))
			}
			as.notify(acp.IdleState(acp.StopReasonEndTurn))
			return acp.PromptResponse{MessageID: msgID}, nil
		}
	}

	if handled, output, dispatch := as.runSlashCommand(turn, prompt); handled {
		as.pushConfigOptions()
		if wizardCancelNote != "" {
			output = wizardCancelNote + output
		}
		if output != "" {
			say(output)
			// Mirror the TUI's slash-output notification (handleSlashInput):
			// command results reach remote oversight too. Wizard state churn
			// (the cancel note above) is not a command result — not sent.
			if wizardCancelNote == "" {
				if cmd, _, ok := extractSlashCommand(prompt); ok {
					as.notifier().NotifyResponse(turnCtx, "milk", cmd+": "+output)
				}
			}
		}
		if dispatch == "" {
			as.notify(acp.IdleState(acp.StopReasonEndTurn))
			return acp.PromptResponse{MessageID: msgID}, nil
		}
		prompt = dispatch
	}

	// Config hot-reload (see maybeReloadConfig) — checked at dispatch time,
	// so the notice accompanies prompts that actually reach a model and never
	// milk's own slash commands (which rebuild what they need themselves).
	if note := as.maybeReloadConfig(); note != "" {
		as.notify(acp.AgentMessageChunk(as.liveID("cfg"), note))
	}

	as.loopMu.Lock()
	as.loop.ResetTurn()
	as.loopMu.Unlock()
	promptBefore, completionBefore := as.sumTokens()

	rt, err := routeTurn(turnCtx, as.st, router.New(as.cfg, nil), prompt, as.primaryRunner != nil, as.escalationRunner != nil, as.da.primaryAltAvail, as.da.escalationAltAvail)
	if err != nil {
		as.notify(acp.IdleState(acp.StopReasonError))
		return acp.PromptResponse{}, err
	}
	if gateErr := gateClaude(turnCtx, as.st, rt, as.host, as.notifier()); gateErr != nil {
		if errors.Is(gateErr, errFallbackDeclined) {
			say(ansi.Strip(gateErr.Error()) + "\n")
			as.notify(acp.IdleState(acp.StopReasonEndTurn))
			return acp.PromptResponse{MessageID: msgID}, nil
		}
		as.notify(acp.IdleState(acp.StopReasonError))
		return acp.PromptResponse{}, gateErr
	}
	turnCtx = withClaudeConsent(turnCtx, selfEscalationConsent(as.st, as.host, as.notifier()))
	decision, target := rt.Decision, rt.Target
	source, turnStart := turnSource(as.st), time.Now()
	var runner TurnRunner
	if r := map[router.Target]TurnRunner{router.TargetLocal: as.primaryRunner, router.TargetEscalation: as.escalationRunner}[target]; r != nil {
		runner = r
	}
	// Role-parity alternate (issue #596): the turn runs on the alternate
	// while the configured agent is unreachable; nil-guarded to the role
	// runner so a stale avail flag can never dispatch nowhere.
	switch rt.Alternative {
	case "primary":
		if as.da.primaryAlt != nil {
			runner = as.da.primaryAlt
		}
	case "escalation":
		if as.da.escalationAlt != nil {
			runner = as.da.escalationAlt
		}
	}
	var routeMeta map[string]any
	if runner != nil {
		routeMeta = as.announceRoute(decision, target, runner.Name())
	}
	// Role-parity alternate (issue #596): the TUI's routeChangeNote twin —
	// one line when a role's agent is unreachable and its alternate takes
	// over, on change only; recovery back to the configured agent is silent.
	if rt.Alternative != as.lastAlternative {
		as.lastAlternative = rt.Alternative
		if rt.Alternative != "" && runner != nil {
			as.notify(acp.AgentMessageChunk(as.liveID("route"), ansi.Strip(rt.Alternative+" unavailable — running on "+runner.Name())))
		}
	}

	// Remote-oversight turn hooks — the TUI's runTurn notifications mirrored
	// (repl.go): start before dispatch, response segments as they complete,
	// done + the final response at the end.
	notify := as.notifier()
	targetName := "local"
	agentCfg := as.cfg.ActiveAgent()
	agentName := agentCfg.Name
	if target == router.TargetEscalation {
		targetName = "escalation"
		agentCfg = as.cfg.EscalationAgentConfig()
		agentName = agentCfg.Name
	}
	// A serving role-parity alternate (issue #596) reports its own name and
	// limits — the watchdog and notifications must describe the agent that
	// actually runs, not the unreachable one it stands in for.
	if rt.Alternative != "" {
		altName := as.cfg.PrimaryAlternative
		if rt.Alternative == "escalation" {
			altName = as.cfg.EscalationAlternative
		}
		if altCfg, ok := as.cfg.AgentByName(altName); ok {
			agentCfg, agentName = altCfg, altCfg.Name
		}
	}
	notify.NotifyTurnStart(turnCtx, agentName, targetName, prompt)

	// Idle watchdog (issue #305) — the TUI's turnIdleWatch, identical
	// semantics: an advisory "no activity" notice as a message chunk (a hung
	// VS Code turn used to show nothing at all), re-armed per idle stretch;
	// the opt-in limits.turn_deadline_secs wraps the turn up (forced closing
	// summary on milk's own loop) and hard-stops it only if it will not end.
	// Every session/update ticks it via notify, and the writers/callbacks
	// below plus local.WithActivityNotify cover what never reaches notify.
	wrapUp := make(chan struct{})
	turnCtx = local.WithTurnWrapUp(turnCtx, wrapUp)
	_, steerable := runner.(*localRunner) // milk's own tool loop can be told to wrap up
	timeout := as.cfg.AgentTurnTimeout(agentCfg)
	deadline := as.cfg.AgentTurnDeadline(agentCfg)
	notice := func(text string) {
		as.notify(acp.AgentMessageChunk(as.liveID("watch"), ansi.Strip(text+"\n")))
	}
	watch := newTurnIdleWatch(agentName, timeout, deadline, steerable,
		func() { notice(turnWatchWarnText(agentName, timeout)) },
		func() {
			close(wrapUp)
			notice(turnWatchWrapUpText(agentName, deadline))
		},
		func() {
			notice(turnWatchStopText(agentName))
			cancel()
		})
	as.turnWatch.Store(watch)
	watch.Touch()
	defer watch.Close()
	defer as.turnWatch.Store(nil)
	turnCtx = local.WithActivityNotify(turnCtx, watch.Touch)
	go watch.Start(turnCtx)

	// onResponse keeps feeding the client via say and captures the final
	// text; onSegment notifies remote oversight per completed segment (the
	// TUI's exact split — when no segment fires, the end-of-turn response
	// below covers runners that only report the final text).
	var lastResponseText string
	onResponse = func(text string) {
		lastResponseText = text
		say(text)
	}
	var segmentsFired bool
	onSegment := func(text string) {
		segmentsFired = true
		notify.NotifyResponse(turnCtx, agentName, text)
	}

	onWorkflowStart := func(ws *local.WorkflowStartSignal) { as.startWorkflowFromTool(turn, ws) }

	// Images ride turnCtx as multipart vision parts (above); a CLI (claude)
	// runner stages its own @temp-file references from those parts when it
	// handles the turn (stageCLIImageRefs in runner.go), so the prompt carries
	// no @path noise and the temp files live exactly as long as the turn.
	// Session history records the compact prompt (placeholders only — never
	// payloads or temp paths).

	// Both routing targets now consolidate (#375 proposal 3): the ACP turn
	// path had no memory hook at all — an ACP-only session never ran a pass.
	if as.mem != nil {
		defer consolidateAfterTurn(as.mem, as.cfg)
	}
	var turnErr error
	switch target {
	case router.TargetLocal:
		turnErr = runPrimaryWithSession(turnCtx, as.cfg, as.sess, runner, as.escalationRunner, as.mem, prompt, prompt, io.Discard, as.da, onResponse, onSegment, onWorkflowStart)
	case router.TargetEscalation:
		turnErr = runEscalationWithSession(turnCtx, as.cfg, as.sess, runner, "", as.mem, prompt, prompt, io.Discard, as.da, onResponse, onSegment, onWorkflowStart)
	default:
		turnErr = fmt.Errorf("unknown routing target: %s", target)
	}

	recordTurn(turnCtx, target, source, turnStart, turnErr)
	// Remote-oversight turn end — the TUI's ordering: done first (errors
	// included), then the final response when no segment already carried it.
	notify.NotifyTurnDone(turnCtx, agentName, turnErr)
	if turnErr == nil {
		if !segmentsFired && lastResponseText != "" {
			notify.NotifyResponse(turnCtx, agentName, lastResponseText)
		}
		noteTurnSucceeded(as.st, rt)
	}

	stopReason := acp.StopReasonEndTurn
	switch {
	case turnErr != nil && turnCtx.Err() != nil:
		stopReason = acp.StopReasonCancelled
	case turnErr != nil:
		stopReason = acp.StopReasonError
	}
	if stopReason == acp.StopReasonEndTurn && !replied.Load() {
		say(acpNoReplyNotice)
	}
	if stopReason == acp.StopReasonEndTurn {
		as.endTurnSignals(promptBefore, completionBefore)
	}
	idle := acp.IdleState(stopReason)
	idle.Meta = routeMeta
	as.notify(idle)

	if turnErr != nil && stopReason != acp.StopReasonCancelled {
		return acp.PromptResponse{MessageID: msgID}, turnErr
	}
	return acp.PromptResponse{MessageID: msgID}, nil
}

func isLocalRunner(r TurnRunner) bool {
	_, ok := r.(*localRunner)
	return ok
}

// pendingCallID is the most recent in-flight tool call named tool: the local
// agent reports a call (onToolUse) before it checks permission for it.
func (as *acpSession) pendingCallID(tool string) acp.ToolCallID {
	as.callsMu.Lock()
	defer as.callsMu.Unlock()
	if calls := as.openCalls[tool]; len(calls) > 0 {
		return calls[len(calls)-1]
	}
	return ""
}

// permissionFailed tells the client why a tool is about to be denied when the
// permission request itself could not be answered. Without this the agent
// only reports "denied by user", which hides that nobody was ever asked.
func (as *acpSession) permissionFailed(tool string, err error) {
	as.notify(acp.AgentMessageChunk(as.liveID("perm"),
		fmt.Sprintf("Could not ask for permission to run %s (%v), so it was denied. "+
			"The client must answer session/request_permission; /skip-permissions on approves tools without asking.", tool, err)))
}

// backgroundPermissionAsk asks whether a background job may use a tool,
// attributed to the job's own tool-call row, raced against remote oversight
// when one is configured (first answer wins — the interactive race's shape,
// bounded here by the job timeout so an unanswered question denies the tool
// instead of holding the job's concurrency slot forever).
// backgroundPermissionAsk asks whether a background job may use a tool —
// the full background flow (ADR-0052): client dialog, remote oversight, and
// the timed answer at the deadline — attributed to the job's own tool-call
// row, and bounded by the job timeout so an unanswered question resolves to
// the timed default instead of holding the job's concurrency slot forever.
func (as *acpSession) backgroundPermissionAsk(jobID, tool, summary string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), as.cfg.EffectiveBackgroundAgentTimeout())
	defer cancel()
	as.mu.Lock()
	cfg, ov := as.cfg, as.permOverrides
	as.mu.Unlock()
	p := bgAskPolicy(cfg, ov)
	p.sticky = stickySetter(as.setSessionPermMode, func(note string) {
		as.host.Notify(events.Notification{Text: note})
	})
	sum := jobPermSummary(summary, jobID)
	allow, _ := askPermission(ctx, as.notifier(),
		oversight.PermRequest{ToolName: tool, Input: sum},
		func(c context.Context) bool {
			out, err := as.host.RequestPermission(c, events.PermissionRequest{
				Tool:        tool,
				Summary:     sum,
				ToolCallID:  string(acp.JobToolCallID(jobID)),
				AutoDefault: autoDefaultAnswer(p.def),
				AutoAt:      time.Now().Add(p.deadline),
			})
			return err == nil && out.Allow
		}, p)
	return allow
}

// askUser answers an ask_user question on an ACP session (issue #249): the
// question race over the client's direct surface — the form dialog
// (form-capable clients) or the typed-chat floor (acp_askchat.go, issue
// #266) — remote oversight, and no timed answer: a foreground question waits
// for a human.
func (as *acpSession) askUser(ctx context.Context, question string, options []string) (string, bool) {
	answer, ok, _ := askUserQuestion(ctx, as.notifier(),
		oversight.InputRequest{Question: question, Options: options},
		as.questionSurface(question, options, ""), foregroundAskPolicy)
	return answer, ok
}

// backgroundAskUser is askUser for unattended contexts (background jobs,
// workflow steps): the same surfaces plus the timed "no answer" at the bg
// deadline (ADR-0052), bounded by the job timeout exactly like
// backgroundPermissionAsk so a silent question cannot hold a job slot.
func (as *acpSession) backgroundAskUser(ctx context.Context, jobID, question string, options []string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, as.cfg.EffectiveBackgroundAgentTimeout())
	defer cancel()
	as.mu.Lock()
	cfg, ov := as.cfg, as.permOverrides
	as.mu.Unlock()
	p := bgAskPolicy(cfg, ov)
	if jobID != "" {
		question = "job " + jobID + ": " + question
	}
	answer, ok, _ := askUserQuestion(ctx, as.notifier(),
		oversight.InputRequest{Question: question, Options: options},
		as.questionSurface(question, options, autoNoteQuestion(p.deadline)), p)
	return answer, ok
}

// elicitAnswer is the ACP direct surface for ask_user: a one-field form
// dialog on form-capable clients (acp.ACPHost.Elicit — the setup wizard's
// form seam), nil when the client cannot render forms. A dismissed or
// empty form is "no answer", never an answer.
func (as *acpSession) elicitAnswer(question string, options []string) func(context.Context) (string, bool) {
	if !as.formElicit {
		return nil
	}
	msg := strings.TrimSpace(question)
	if len(options) > 0 {
		msg += "\n" + strings.Join(options, " · ")
	}
	return func(c context.Context) (string, bool) {
		res, err := as.host.host.Elicit(c, acp.ElicitationRequest{
			Message: ansi.Strip(msg),
			Schema: acp.ElicitationSchema{
				Type:       "object",
				Title:      "Question",
				Properties: map[string]acp.ElicitationProperty{"answer": {Type: "string", Title: "Your answer"}},
				Required:   []string{"answer"},
			},
		})
		if err != nil || res.Action != acp.ElicitationAccept {
			return "", false
		}
		ans, _ := res.Content["answer"].(string)
		if strings.TrimSpace(ans) == "" {
			return "", false
		}
		return ans, true
	}
}
