package main

import (
	"context"
	"fmt"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/router"
)

// The routing half of a turn, shared by the TUI (runTurn in repl.go) and the
// ACP server (acpSession.runTurn): apply the session's pin/force flags to the
// router, consume the single-turn overrides, resolve the target against which
// agents are actually available, and afterwards apply the auto-sticky rule and
// record the turn's metrics. Channel-specific parts — timeouts shown to the
// user, remote-oversight notifications, output plumbing — stay with the
// callers.

// routedTurn is the outcome of routeTurn.
type routedTurn struct {
	Decision router.Decision
	// Target is where the turn will run, after the availability fallback.
	Target router.Target
	// Fallback is "escalation" or "primary" when the router's choice was
	// unavailable and Target differs from it, else "".
	Fallback string
	// Alternative names the role whose configured agent was unreachable and
	// whose role-parity alternate is serving the turn instead ("primary" or
	// "escalation", issue #596). Target and role are unchanged — this is a
	// switch within the role, not a level-shift — so Fallback stays "" and
	// the pins/auto-sticky rules see an ordinary turn. "" when the
	// configured agent serves (or no alternate is configured).
	Alternative string
	// SingleTurnEscalate records that this turn went to escalation only
	// because of a one-shot /escalate <prompt> override (the flag routeTurn
	// just consumed). noteTurnSucceeded uses it to keep the one-shot form
	// from becoming auto-sticky — see there.
	SingleTurnEscalate bool
	// ForceSource names the forced-escalation flag that drove the decision
	// ("one-shot /escalate <prompt>", "sticky escalation (/escalate)",
	// "auto-sticky escalation") — the router reports all three as
	// "--escalate flag"; routeChangeNote needs the honest label. "" when no
	// force flag was active.
	ForceSource string
	// NeedsClaudeConsent is set when the turn is headed to the implicit
	// Claude CLI default — a target the user never configured, whether via
	// /escalate, the router, sticky escalation or a down primary — and they
	// have not yet approved it this session (gateClaude).
	NeedsClaudeConsent bool
	// NoAgent is set when the turn is headed to the implicit Claude default
	// and Claude Code is not installed — a local, deterministic check, unlike
	// a failed health ping, which a proxy or a slow link can fake.
	NoAgent bool
}

// availPingTimeout bounds the fast path of the per-turn availability
// re-check, and availPingGrace is the one extension a probe gets when it has
// neither answered nor failed by then. The extension exists because "slow"
// is not "down": DNS through a proxy/VPN routinely takes several seconds
// while the endpoint is perfectly healthy, and the old single 3s bound
// declared such an agent unavailable — turning a slow link into "neither
// primary nor escalation agent is available" at startup or turn start. A
// genuinely unreachable host still resolves within the two bounds together
// (issue #388's promise: never the dependency's own dial/HTTP timeout).
var (
	availPingTimeout = 3 * time.Second
	availPingGrace   = 7 * time.Second
)

// pingLocalAgent pings a local HTTP agent with a context deadline equal to
// the whole availability window (availPingTimeout+availPingGrace). The ping's
// context used to be capped at availPingTimeout alone, which cancelled every
// probe at the fast bound — so the grace window boundedPings grants a slow
// probe was dead code for HTTP agents, and a link where DNS alone takes more
// than 3s (a stale first nameserver in resolv.conf costs 5s per lookup) read
// as "agent not available" for a perfectly healthy endpoint. boundedPings
// still enforces the overall ceiling; this deadline only has to outlive it.
func pingLocalAgent(ctx context.Context, a *local.Agent) error {
	if ctx == nil {
		// A model built without a ctx (test literals) used to pass nil
		// straight into Ping, where the request silently fell back to
		// context.Background — keep that parity, bounded as ever.
		ctx = context.Background()
	}
	pingCtx, cancel := context.WithTimeout(ctx, availPingTimeout+availPingGrace)
	defer cancel()
	return a.Ping(pingCtx)
}

// boundedPings runs every probe concurrently and returns their results in
// order, each capped at availPingTimeout+availPingGrace: an unreachable
// dependency costs one bounded wait instead of its own dial/HTTP timeout.
// Startup probes use it (issue #388) so a blackholed agent host can't stall
// milk's launch — the healthy path is unchanged, probes answer in
// milliseconds. A probe that blows the fast bound but answers within the
// grace window counts as up: slow DNS is a property of the link, not of the
// agent (the 3s→10s worst case is why both windows are vars — tests shrink
// them). Probes are plain func() error so ctx-less CLI/subprocess pings get
// the same ceiling as the HTTP ones; the buffered result channel means an
// abandoned probe goroutine never blocks writing its outcome.
func boundedPings(probes ...func() error) []bool {
	res := make([]bool, len(probes))
	var wg sync.WaitGroup
	for i, probe := range probes {
		wg.Add(1)
		go func(i int, probe func() error) {
			defer wg.Done()
			done := make(chan error, 1)
			go func() { done <- probe() }()
			select {
			case err := <-done:
				res[i] = err == nil
			case <-time.After(availPingTimeout):
				// Neither answered nor failed yet: slow link or dead host —
				// one grace window decides which.
				select {
				case err := <-done:
					res[i] = err == nil
				case <-time.After(availPingGrace):
				}
			}
		}(i, probe)
	}
	wg.Wait()
	return res
}

// refreshTurnAvailability re-checks any agent that reads unavailable before
// routing a turn. Availability is captured when the runners are built
// (startup, /config init commit, config reload) — but the agent may simply
// not have been up *yet* (server still booting, run_cmd started after the
// check, config reloaded while it was down), and a frozen false would route
// every turn to the other agent until a restart. Returns the flags this turn
// should route with. Where the agent set is shared the recovered flag sticks;
// the TUI's per-turn copy re-checks on later turns — one bounded health ping
// while an agent reads down, nothing once it reads up.
func refreshTurnAvailability(ctx context.Context, rtr *router.Router, agents *dispatchAgents) (localAvail, escalationAvail bool) {
	localAvail = agents.localAvail
	if !localAvail && pingTurnTarget(ctx, agents.primary) {
		localAvail = true
		agents.localAvail = true
		// A router built while the primary was down has no classifier — put
		// the classification step back.
		if agents.local != nil {
			rtr.SetLocalAgent(agents.local)
		}
	}
	escalationAvail = agents.escalationAvail
	if !escalationAvail && pingTurnTarget(ctx, agents.escalation) {
		escalationAvail = true
		agents.escalationAvail = true
	}
	// Role-parity alternates (issue #596) get the same lazy re-check, but
	// only while the role they stand in for reads down — an alternate that
	// answers takes the turn; one that never answers costs one bounded ping
	// per turn while the outage lasts, exactly like the role agents.
	if !localAvail && agents.primaryAlt != nil && !agents.primaryAltAvail && pingTurnTarget(ctx, agents.primaryAlt) {
		agents.primaryAltAvail = true
	}
	if !escalationAvail && agents.escalationAlt != nil && !agents.escalationAltAvail && pingTurnTarget(ctx, agents.escalationAlt) {
		agents.escalationAltAvail = true
	}
	return localAvail, escalationAvail
}

// pingTurnTarget reports whether a dispatch target's agent answers right now.
// The local HTTP agent's ping is bounded so an unreachable host can't stall
// the turn; cli/subprocess pings are local process checks. False when the
// runner has no pingable agent.
func pingTurnTarget(ctx context.Context, r TurnRunner) bool {
	switch t := r.(type) {
	case *localRunner:
		return pingLocalAgent(ctx, t.agent) == nil
	case *cliRunner:
		return t.agent.Ping() == nil
	case *subprocessRunner:
		return t.agent.Ping() == nil
	}
	return false
}

// routeTurn routes input for st's session. localAvail / escalationAvail say
// whether each agent can run; a decision for an unavailable one falls back to
// the other. It consumes the single-turn flags (forceEscalate, forcePrimary);
// pins (stickyEscalate, stickyPrimary, autoStickyEscalate) persist.
func routeTurn(ctx context.Context, st *interactiveState, rtr *router.Router, input string, localAvail, escalationAvail, primaryAltAvail, escalationAltAvail bool) (routedTurn, error) {
	forceEscalate := st.forceEscalate || st.stickyEscalate || st.autoStickyEscalate
	forcePrimary := st.forcePrimary || st.stickyPrimary
	// The one-shot /escalate <prompt> form, captured before the flag is
	// consumed below — noteTurnSucceeded needs to know a turn reached
	// escalation this way (issue #188).
	singleTurnEscalate := st.forceEscalate
	// The honest label for whichever force flag is active (the router
	// collapses all three into "--escalate flag").
	forceSource := ""
	switch {
	case st.forceEscalate:
		forceSource = "one-shot /escalate <prompt>"
	case st.stickyEscalate:
		forceSource = "sticky escalation (/escalate)"
	case st.autoStickyEscalate:
		forceSource = "auto-sticky escalation"
	}

	// Route first (fast); the per-agent idle watchdog is applied by the caller
	// once the target is known. This timeout bounds only the routing/classifier
	// step — its cause string is deliberately "routing timeout", never "turn
	// timeout": it does not run the agent's turn (issue #305).
	routeCtx, cancel := context.WithTimeoutCause(ctx, agentTimeout, fmt.Errorf("routing timeout"))
	decision, err := rtr.Route(routeCtx, st.sess, input, forceEscalate, forcePrimary)
	cancel()
	if err != nil {
		return routedTurn{}, fmt.Errorf("routing: %w", err)
	}

	st.forceEscalate = false
	// A forcePrimary turn (single-turn /primary <prompt>) breaks auto-sticky so
	// the next turn is re-evaluated by the router rather than staying on escalation.
	if st.forcePrimary {
		st.autoStickyEscalate = false
	}
	st.forcePrimary = false

	target, alternative := resolveTarget(decision.Target, localAvail, escalationAvail, primaryAltAvail, escalationAltAvail)
	rt := routedTurn{Decision: decision, Target: target, Alternative: alternative, SingleTurnEscalate: singleTurnEscalate}
	if decision.Target == router.TargetEscalation && forceSource != "" {
		rt.ForceSource = forceSource
	}
	switch {
	case rt.Target == decision.Target:
	case rt.Target == router.TargetEscalation:
		rt.Fallback = "escalation"
	default:
		rt.Fallback = "primary"
	}
	// Both roles reading unavailable is not proof that nothing can run: the
	// health ping is a short GET that a proxy hiccup fails for every agent on
	// the same host. Keep the router's own choice and let the real request
	// (with its retries and its real error) decide, rather than redirecting
	// to an escalation agent that read down too or refusing the turn.
	// Effective availability includes a role's alternate (issue #596): a
	// role whose alternate answers is a role that can run.
	if !(localAvail || primaryAltAvail) && !(escalationAvail || escalationAltAvail) {
		rt.Target, rt.Fallback = decision.Target, ""
	}
	// The implicit-Claude guards apply only when no alternate is serving:
	// an alternate is explicit config, so a turn running on it needs no
	// consent and has somewhere to run.
	rt.NoAgent = rt.Target == router.TargetEscalation && !escalationAvail && rt.Alternative == "" && st.cfg.EscalationAgentIsImplicit()
	rt.NeedsClaudeConsent = rt.Target == router.TargetEscalation && escalationAvail &&
		st.cfg.EscalationAgentIsImplicit() && !st.claudeApproved
	return rt, nil
}

// routeReason is the human-readable "why" behind a routed turn, in
// precedence order: the availability fallback (the router's reason is
// irrelevant — the target was chosen by liveness), the forced flag's honest
// label, the router's own reason (classifier, rules, confirmation, session
// state), and finally a neutral placeholder.
func routeReason(rt routedTurn) string {
	switch {
	case rt.Fallback == "escalation":
		return "primary unavailable"
	case rt.ForceSource != "":
		return rt.ForceSource
	case rt.Decision.Reason != "":
		return rt.Decision.Reason
	}
	return "routing decision"
}

// routeChangeNote returns the "[milk] …" transcript line announcing that a
// turn is entering escalation on its own — the TUI twin of ACP's
// announceRoute message — or "" when nothing should be said. One line when
// the handling target enters escalation (or the reason changes while it
// stays there): a sticky stretch is announced once, never per turn. Never
// for the one-shot /escalate <prompt> (its transcript echo IS the
// announcement) and never while leaving escalation. The state is recorded
// either way — st holds what happened; the note is what was said.
func routeChangeNote(st *interactiveState, rt routedTurn, agent string) string {
	reason := routeReason(rt)
	prevTarget, prevReason := st.lastRouteTarget, st.lastRouteReason
	prevAlt := st.lastRouteAlternative
	st.lastRouteTarget, st.lastRouteReason, st.lastRouteAlternative = rt.Target, reason, rt.Alternative
	// Role-parity alternate (issue #596): one line when a role's configured
	// agent is unreachable and its alternate takes over — the escalation
	// note's transition discipline (on change only, never per turn, never
	// for staying put). Recovery back to the configured agent is silent.
	if rt.Alternative != "" {
		if prevAlt == rt.Alternative {
			return ""
		}
		name := rt.Alternative
		cfgName := st.cfg.PrimaryAlternative
		if rt.Alternative == "escalation" {
			cfgName = st.cfg.EscalationAlternative
		}
		if ac, ok := st.cfg.AgentByName(cfgName); ok {
			name = ac.Name
		}
		return "[milk] " + rt.Alternative + " unavailable — running on " + name
	}
	if rt.Target != router.TargetEscalation || rt.SingleTurnEscalate {
		return ""
	}
	if prevTarget == router.TargetEscalation && prevReason == reason {
		return ""
	}
	return "[milk] escalated to " + agent + ": " + reason
}

// clearRoutingPins drops every routing pin — explicit and automatic — so the
// router decides again (the TUI's Ctrl+C on empty input). An ACP client's
// "auto" routing option does the same.
func clearRoutingPins(st *interactiveState) {
	st.forceEscalate = false
	st.forcePrimary = false
	st.stickyEscalate = false
	st.stickyPrimary = false
	st.autoStickyEscalate = false
}

// noteTurnSucceeded applies the auto-sticky rule after a turn that finished
// without error: if the router (not an explicit /escalate pin) sent the turn
// to the escalation agent, keep later turns there so the escalation agent
// doesn't lose continuity between turns. Disabled by sticky_escalation: false.
//
// The one-shot form — /escalate <prompt> (rt.SingleTurnEscalate) — does NOT
// become auto-sticky (issue #188 decision): the user asked for exactly one
// turn on escalation. The sticky meanings of "stay on escalation" are the
// pin (/escalate with no prompt) and the router's own choice; a forcePrimary
// turn breaks an existing auto-sticky (see routeTurn).
func noteTurnSucceeded(st *interactiveState, rt routedTurn) {
	// A turn that only ran on the implicit Claude default because the primary
	// was down (and the user approved it) must not pin the session there: the
	// approval covers the outage, not every later turn.
	implicitFallback := rt.Fallback == "escalation" && st.cfg.EscalationAgentIsImplicit()
	if rt.Target == router.TargetEscalation && !rt.SingleTurnEscalate && !st.stickyEscalate && !implicitFallback && st.cfg.StickyEscalationEnabled() {
		st.autoStickyEscalate = true
	}
}

// turnSource is the "source" label for milk.turns.total: user (pinned),
// auto_sticky, or auto (router-decided).
func turnSource(st *interactiveState) string {
	if st.stickyEscalate || st.stickyPrimary {
		return "user"
	}
	if st.autoStickyEscalate {
		return "auto_sticky"
	}
	return "auto"
}

// recordTurn emits the per-turn metrics. source should be captured before the
// turn runs (turnSource), since the turn can change the pins.
func recordTurn(ctx context.Context, target router.Target, source string, start time.Time, turnErr error) {
	// Shared-file size cap (#457): the startup check can't keep up with N
	// sessions feeding the same files — stat-only, throttled, and shared by
	// the TUI and ACP because both record turns here.
	obs.MaybeEnforceSizeCap()
	label := string(target)
	obs.Inc(ctx, milkScope, "milk.turns.total",
		attribute.String("target", label),
		attribute.String("source", source),
	)
	obs.RecordDuration(ctx, milkScope, "milk.turns.latency_ms", time.Since(start),
		attribute.String("target", label),
	)
	if turnErr != nil {
		obs.Inc(ctx, milkScope, "milk.turns.errors",
			attribute.String("target", label),
			attribute.String("kind", "inference"),
		)
	}
}
