package main

import (
	"context"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/router"
	"github.com/scoutme/milk/internal/session"
)

func routingState(t *testing.T) *interactiveState {
	t.Helper()
	return &interactiveState{sess: &session.Session{CWD: t.TempDir()}, cwd: t.TempDir(), cfg: config.Config{}}
}

func TestRouteTurn_ConsumesSingleTurnFlagsButKeepsPins(t *testing.T) {
	st := routingState(t)
	rtr := router.New(st.cfg, nil)

	st.forceEscalate = true
	rt, err := routeTurn(context.Background(), st, rtr, "x", true, true, false, false)
	if err != nil || rt.Target != router.TargetEscalation {
		t.Fatalf("forceEscalate: target=%v err=%v", rt.Target, err)
	}
	if st.forceEscalate {
		t.Error("single-turn forceEscalate was not consumed")
	}

	st.stickyEscalate = true
	for i := 0; i < 2; i++ {
		if rt, _ = routeTurn(context.Background(), st, rtr, "x", true, true, false, false); rt.Target != router.TargetEscalation {
			t.Fatalf("pinned turn %d routed to %v", i, rt.Target)
		}
	}
	if !st.stickyEscalate {
		t.Error("pin was cleared by routing")
	}
}

func TestRouteTurn_FallsBackWhenTargetUnavailable(t *testing.T) {
	st := routingState(t)
	rtr := router.New(st.cfg, nil)

	st.forceEscalate = true
	rt, _ := routeTurn(context.Background(), st, rtr, "x", true, false, false, false)
	if rt.Target != router.TargetLocal || rt.Fallback != "primary" {
		t.Errorf("escalation unavailable: target=%v fallback=%q", rt.Target, rt.Fallback)
	}

	st.forcePrimary = true
	rt, _ = routeTurn(context.Background(), st, rtr, "x", false, true, false, false)
	if rt.Target != router.TargetEscalation || rt.Fallback != "escalation" {
		t.Errorf("primary unavailable: target=%v fallback=%q", rt.Target, rt.Fallback)
	}

	st.forceEscalate = true
	if rt, _ = routeTurn(context.Background(), st, rtr, "x", true, true, false, false); rt.Fallback != "" {
		t.Errorf("no fallback expected, got %q", rt.Fallback)
	}
}

func TestAutoSticky_KeepsLaterTurnsOnEscalationUntilPrimaryOverride(t *testing.T) {
	st := routingState(t)
	rtr := router.New(st.cfg, nil)

	// The router sends a turn to escalation and it succeeds: later turns stay there.
	noteTurnSucceeded(st, routedTurn{Target: router.TargetEscalation})
	if !st.autoStickyEscalate {
		t.Fatal("auto-sticky not set after a successful escalation turn")
	}
	if rt, _ := routeTurn(context.Background(), st, rtr, "next", true, true, false, false); rt.Target != router.TargetEscalation {
		t.Errorf("sticky session routed to %v, want escalation", rt.Target)
	}

	// A single-turn /primary override breaks it.
	st.forcePrimary = true
	routeTurn(context.Background(), st, rtr, "back", true, true, false, false) //nolint:errcheck
	if st.autoStickyEscalate {
		t.Error("a forcePrimary turn should clear auto-sticky")
	}
}

func TestNoteTurnSucceeded_Conditions(t *testing.T) {
	cases := []struct {
		name   string
		target router.Target
		mutate func(*interactiveState)
		want   bool
	}{
		{"router escalation", router.TargetEscalation, func(*interactiveState) {}, true},
		{"local turn", router.TargetLocal, func(*interactiveState) {}, false},
		{"explicitly pinned already", router.TargetEscalation, func(st *interactiveState) { st.stickyEscalate = true }, false},
		{"disabled in config", router.TargetEscalation, func(st *interactiveState) {
			off := false
			st.cfg.StickyEscalation = &off
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := routingState(t)
			c.mutate(st)
			noteTurnSucceeded(st, routedTurn{Target: c.target})
			if st.autoStickyEscalate != c.want {
				t.Errorf("autoStickyEscalate = %v, want %v", st.autoStickyEscalate, c.want)
			}
		})
	}
}

// TestNoteTurnSucceeded_SingleTurnOverrideNotSticky pins the issue #188
// decision: a one-shot /escalate <prompt> turns exactly one turn into an
// escalation turn and must not become auto-sticky — only a router-decided
// escalation (or the /escalate pin) keeps later turns there.
func TestNoteTurnSucceeded_SingleTurnOverrideNotSticky(t *testing.T) {
	st := routingState(t)
	noteTurnSucceeded(st, routedTurn{Target: router.TargetEscalation, SingleTurnEscalate: true})
	if st.autoStickyEscalate {
		t.Error("a single-turn /escalate <prompt> must not become auto-sticky")
	}
	// …while the same turn without the one-shot flag still sticks.
	noteTurnSucceeded(st, routedTurn{Target: router.TargetEscalation})
	if !st.autoStickyEscalate {
		t.Error("a router-decided escalation turn must become auto-sticky")
	}
}

func TestTurnSource(t *testing.T) {
	st := routingState(t)
	if got := turnSource(st); got != "auto" {
		t.Errorf("default = %q", got)
	}
	st.autoStickyEscalate = true
	if got := turnSource(st); got != "auto_sticky" {
		t.Errorf("auto sticky = %q", got)
	}
	st.stickyPrimary = true
	if got := turnSource(st); got != "user" {
		t.Errorf("pinned = %q", got)
	}
}

// TestRouteTurn_AlternateRoleParity pins the precedence order (issue #596):
// a role whose alternate answers keeps its target — no level-shift, no
// Fallback label for the same-role case, Alternative naming the serving
// alternate — and only a dead alternate falls through to today's cross-role
// move.
func TestRouteTurn_AlternateRoleParity(t *testing.T) {
	st := routingState(t)
	rtr := router.New(st.cfg, nil)

	// Primary down, primary alternate up: the turn stays local.
	st.forcePrimary = true
	rt, _ := routeTurn(context.Background(), st, rtr, "x", false, true, true, false)
	if rt.Target != router.TargetLocal || rt.Alternative != "primary" || rt.Fallback != "" {
		t.Errorf("primary alternate must serve locally: target=%v alt=%q fallback=%q", rt.Target, rt.Alternative, rt.Fallback)
	}

	// Escalation down, escalation alternate up: the turn stays on
	// escalation — role parity, not a drop to primary.
	st.forceEscalate = true
	rt, _ = routeTurn(context.Background(), st, rtr, "x", true, false, false, true)
	if rt.Target != router.TargetEscalation || rt.Alternative != "escalation" || rt.Fallback != "" {
		t.Errorf("escalation alternate must serve escalation: target=%v alt=%q fallback=%q", rt.Target, rt.Alternative, rt.Fallback)
	}

	// Alternate also down: the pre-#596 cross-role move, unlabelled.
	st.forcePrimary = true
	rt, _ = routeTurn(context.Background(), st, rtr, "x", false, true, false, false)
	if rt.Target != router.TargetEscalation || rt.Alternative != "" || rt.Fallback != "escalation" {
		t.Errorf("a dead alternate must fall through to the level-shift: target=%v alt=%q fallback=%q", rt.Target, rt.Alternative, rt.Fallback)
	}

	// Both role agents down, primary alternate up: the forced-escalation
	// turn's level-shift lands on the role whose alternate can run.
	st.forceEscalate = true
	rt, _ = routeTurn(context.Background(), st, rtr, "x", false, false, true, false)
	if rt.Target != router.TargetLocal || rt.Alternative != "primary" {
		t.Errorf("the level-shift must land on the runnable role: target=%v alt=%q", rt.Target, rt.Alternative)
	}
}

// TestServingAgentConfig pins the alternate-aware config resolution
// (issue #596): a serving alternate resolves to its own config — its model
// labels the tokens and its window sizes the budget — while the role config
// stays for the normal case and for lookup misses.
func TestServingAgentConfig(t *testing.T) {
	cfg := config.Config{Agents: []config.AgentConfig{
		{Name: "main", Provider: "local", URL: "http://x", Model: "big-model"},
		{Name: "backup", Provider: "local", URL: "http://y", Model: "small-model"},
	}}
	role := config.AgentConfig{Name: "main", Model: "big-model"}

	if got := servingAgentConfig(cfg, role, "main"); got.Name != "main" || got.Model != "big-model" {
		t.Errorf("same-name runner must keep the role config, got %+v", got)
	}
	if got := servingAgentConfig(cfg, role, "backup"); got.Model != "small-model" {
		t.Errorf("a serving alternate must resolve to its own config, got %+v", got)
	}
	if got := servingAgentConfig(cfg, role, "ghost"); got.Name != "main" {
		t.Errorf("an unknown runner name must keep the role config, got %+v", got)
	}
	if got := servingAgentConfig(cfg, role, ""); got.Name != "main" {
		t.Errorf("an empty runner name must keep the role config, got %+v", got)
	}
}
