package main

// runTurn dispatches to the role-parity alternate while the role agent
// reads down (issue #596's TUI half): the route note announces the takeover
// once per role change, the relabel names the alternate, and the turn
// executes on it. A clean return IS the execution assertion — the role
// runners are dead-port locals, so a turn that fell back to them would fail
// instead of returning nil. Primary first, then the forced-escalation twin
// (both dispatch lines: runPrimaryWithSession and runEscalationWithSession).

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/oversight"
	"github.com/scoutme/milk/internal/router"
	"github.com/scoutme/milk/internal/session"
)

func TestRunTurn_AlternateServes(t *testing.T) {
	topupBuildIsolate(t)
	// Route through the REAL rules/thresholds: a bare config.Config literal
	// has zero token thresholds, which the router reads as "any prompt
	// exceeds" and force-escalates (probed: Reason "prompt exceeds token
	// threshold"). LoadMerged on the empty sandbox yields the defaults;
	// only the agent fields are overridden.
	cfg, err := config.LoadMerged()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Agent = "p"
	cfg.PrimaryAlternative = "alt"
	cfg.EscalationAlternative = "ealt"
	cfg.Agents = []config.AgentConfig{
		{Name: "p", Provider: "local", URL: "://invalid", Model: "m"},
		{Name: "alt", Provider: "local", URL: "://invalid", Model: "m"},
		{Name: "ealt", Provider: "local", URL: "://invalid", Model: "m"},
	}
	st := &interactiveState{
		cfg:      cfg,
		cwd:      t.TempDir(),
		sess:     &session.Session{CWD: t.TempDir()},
		notifier: oversight.Noop{},
	}
	dead := func(name string) TurnRunner {
		// "://invalid" fails the availability ping instantly — the same
		// trick TestRebuildRunners_Alternates uses (a real closed port makes
		// each ping pay its retry backoff, ~10s per turn).
		return newLocalRunner(local.NewFromConfig(config.AgentConfig{
			Name: name, Provider: "local", URL: "://invalid", Model: "m",
		}), name)
	}
	agents := &dispatchAgents{
		primary:         dead("p"),
		primaryAlt:      &stubTurnRunner{name: "alt"},
		escalation:      dead("dead2"),
		escalationAlt:   &stubTurnRunner{name: "ealt"},
		localAvail:      false, // the configured primary's host is gone
		primaryAltAvail: true,  // its alternate stands ready
		escalationAvail: true,
		// pingTurnTarget only ping-pings local/cli/subprocess runners — a
		// stub is unpingable (returns false), so the escalation alternate's
		// availability is declared up-front, like the primary's; the lazy
		// ping path itself is pinned by TestRefreshTurnAvailability_
		// AlternateLazyProbed.
		escalationAltAvail: true,
	}
	rtr := router.New(cfg, nil)

	// Primary turn: the primary alternate serves and announces the takeover.
	var out bytes.Buffer
	if err := runTurn(context.Background(), st, rtr, agents, "hello", &out); err != nil {
		t.Fatalf("primary alternate turn: %v", err)
	}
	if st.lastRouteAlternative != "primary" {
		t.Errorf("lastRouteAlternative = %q, want primary", st.lastRouteAlternative)
	}
	if !strings.Contains(out.String(), "primary unavailable — running on alt") {
		t.Errorf("takeover note missing; transcript: %q", out.String())
	}

	// Forced escalation with escalation down: its alternate serves — the
	// switch's escalation case, the escalation relabel, and the
	// runEscalationWithSession dispatch line.
	st.stickyEscalate = true
	agents.escalationAvail = false
	out.Reset()
	if err := runTurn(context.Background(), st, rtr, agents, "escalate please", &out); err != nil {
		t.Fatalf("escalation alternate turn: %v", err)
	}
	if st.lastRouteAlternative != "escalation" {
		t.Errorf("lastRouteAlternative = %q, want escalation (target=%v reason=%q sticky=%v)", st.lastRouteAlternative, st.lastRouteTarget, st.lastRouteReason, st.stickyEscalate)
	}
	if !strings.Contains(out.String(), "escalation unavailable — running on ealt") {
		t.Errorf("escalation takeover note missing; transcript: %q", out.String())
	}
}
