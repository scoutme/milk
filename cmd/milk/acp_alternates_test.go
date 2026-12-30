package main

// Issue #596's ACP half: buildRunners constructs the role-parity
// alternates alongside the role runners, counts their existence as
// availability (the ACP model has no per-turn ping), and drops them again
// when the fields clear — the hot-reload contract, on the ACP host.

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/session"
)

func TestACPSession_BuildRunnersAlternates(t *testing.T) {
	topupBuildIsolate(t)
	cfg := config.Config{
		Agent:              "p",
		PrimaryAlternative: "alt",
		Agents: []config.AgentConfig{
			{Name: "p", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
			{Name: "alt", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
		},
	}
	as := &acpSession{
		st:   &interactiveState{cfg: cfg, cwd: t.TempDir()},
		sess: &session.Session{CWD: t.TempDir()},
	}
	if err := as.buildRunners(cfg); err != nil {
		t.Fatalf("buildRunners: %v", err)
	}
	if as.da.primaryAlt == nil || as.da.primaryAlt.Name() != "alt" {
		t.Fatalf("primary alternate not built: %v", as.da.primaryAlt)
	}
	if !as.da.primaryAltAvail {
		t.Error("ACP availability mirrors runner existence (issue #596)")
	}
	if as.da.escalationAlt != nil || as.da.escalationAltAvail {
		t.Error("an unset escalation_alternative must stay nil")
	}

	// The escalation alternate wires through the local path exactly like
	// the primary one (the wireLocal/newLocalRunner block is the escalation
	// twin of the primary's).
	cfg.EscalationAlternative = "alt"
	if err := as.buildRunners(cfg); err != nil {
		t.Fatalf("rebuild with escalation_alternative: %v", err)
	}
	if as.da.escalationAlt == nil || as.da.escalationAlt.Name() != "alt" {
		t.Fatalf("escalation alternate not built: %v", as.da.escalationAlt)
	}
	if !as.da.escalationAltAvail {
		t.Error("escalation alternate availability must mirror runner existence")
	}

	// Cleared fields drop the alternates on the next rebuild.
	cfg.PrimaryAlternative, cfg.EscalationAlternative = "", ""
	if err := as.buildRunners(cfg); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if as.da.primaryAlt != nil || as.da.primaryAltAvail {
		t.Error("a cleared primary_alternative must drop the alternate")
	}
}

// A build error in either *_alternative fails the ACP rebuild — the
// documented contract is "keep the previous working config", and the
// error names which field broke. One test per field: the primary error
// returns first, so the escalation branch needs its own config.
func TestACPSession_BuildRunnersAlternateErrors(t *testing.T) {
	topupBuildIsolate(t)
	agents := []config.AgentConfig{
		{Name: "p", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
	}
	newSession := func() *acpSession {
		return &acpSession{
			st:   &interactiveState{cwd: t.TempDir()},
			sess: &session.Session{CWD: t.TempDir()},
		}
	}

	cfg := config.Config{Agent: "p", PrimaryAlternative: "ghost", Agents: agents}
	err := newSession().buildRunners(cfg)
	if err == nil || !strings.Contains(err.Error(), "primary_alternative") {
		t.Fatalf("primary_alternative build error must fail the rebuild, got %v", err)
	}

	cfg = config.Config{Agent: "p", EscalationAlternative: "ghost", Agents: agents}
	err = newSession().buildRunners(cfg)
	if err == nil || !strings.Contains(err.Error(), "escalation_alternative") {
		t.Fatalf("escalation_alternative build error must fail the rebuild, got %v", err)
	}
}

// A claude-cli alternate lands in buildRunners' stdin-race guard: the
// loop wraps every *cliRunner alternate with an empty toolFutures map and
// the ACP tool hooks, exactly like a CLI escalation gets.
func TestACPSession_BuildRunnersCLIAlternateGuard(t *testing.T) {
	topupBuildIsolate(t)
	cfg := config.Config{
		Agent:              "p",
		PrimaryAlternative: "cc",
		Agents: []config.AgentConfig{
			{Name: "p", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
			{Name: "cc", Provider: "claude-cli"},
		},
	}
	as := &acpSession{
		st:   &interactiveState{cwd: t.TempDir()},
		sess: &session.Session{CWD: t.TempDir()},
	}
	if err := as.buildRunners(cfg); err != nil {
		t.Fatalf("buildRunners with a cli alternate: %v", err)
	}
	cr, ok := as.da.primaryAlt.(*cliRunner)
	if !ok {
		t.Fatalf("want *cliRunner alternate, got %T", as.da.primaryAlt)
	}
	if cr.pc.toolFutures == nil {
		t.Error("the stdin-race guard must give a CLI alternate an empty toolFutures map")
	}
}

// The turn runs on the role-parity alternate while the configured agent is
// unreachable (issue #596's dispatch half): with both role runners gone the
// switch picks the alternate, the takeover announces exactly once per role
// change, and the reply comes from the alternate — primary first, then the
// escalation turn (sticky), which also exercises the escalation relabel and
// the runEscalationWithSession dispatch line.
func TestACPSession_AlternateServesTurn(t *testing.T) {
	const reply = "alt reply"
	server, conn := acpTestServerWithConfig(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":%q},\"finish_reason\":null}]}\n\n", reply)
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}, func(u string) string {
		return fmt.Sprintf(`{"agent":"dead","primary_alternative":"alt","escalation_alternative":"ealt","agents":[`+
			`{"name":"dead","url":"http://127.0.0.1:9/v1","model":"m","provider":"local"},`+
			`{"name":"alt","url":%q,"model":"test-model","provider":"local"},`+
			`{"name":"ealt","url":%q,"model":"test-model","provider":"local"}]}`, u, u)
	})
	id := acpNewSession(t, server)
	as := server.session(id)
	if as.da.primaryAlt == nil || as.da.escalationAlt == nil {
		t.Fatalf("alternates not built at session start: primary=%v escalation=%v", as.da.primaryAlt, as.da.escalationAlt)
	}
	// Both configured hosts are gone — the ACP model counts runner
	// existence as availability, so nil the role runners to simulate the
	// outage the alternates exist for.
	as.primaryRunner = nil
	as.escalationRunner = nil

	// Primary turn: the primary alternate serves and announces the takeover.
	acpPromptText(t, server, id, "hello")
	if as.lastAlternative != "primary" {
		t.Errorf("lastAlternative = %q, want primary", as.lastAlternative)
	}
	joined := strings.Join(acpChunks(conn), "\n")
	if !strings.Contains(joined, reply) {
		t.Errorf("reply must come from the alternate; chunks: %v", acpChunks(conn))
	}
	if !strings.Contains(joined, "primary unavailable — running on alt") {
		t.Errorf("primary takeover must announce once; chunks: %v", acpChunks(conn))
	}

	// Escalation turn (sticky escalation, forced decision): the escalation
	// alternate serves — the announce transitions primary→escalation, the
	// relabel names ealt, and the escalation dispatch runs it.
	as.st.stickyEscalate = true
	acpPromptText(t, server, id, "escalate this please")
	if as.lastAlternative != "escalation" {
		t.Errorf("lastAlternative = %q, want escalation", as.lastAlternative)
	}
	joined = strings.Join(acpChunks(conn), "\n")
	if !strings.Contains(joined, "escalation unavailable — running on ealt") {
		t.Errorf("escalation takeover must announce; chunks: %v", acpChunks(conn))
	}
}
