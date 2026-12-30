package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/scoutme/milk/internal/agent/local"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/router"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/testutil"
)

// TestHandleInitWizardKey_CommitRebuildsRunners pins the /config init wiring
// that a live end-to-end run caught missing once: when the wizard commit
// carries a config, the TUI must rebuild the runners from it — the configured
// agent has to be usable on the next turn without a restart.
func TestHandleInitWizardKey_CommitRebuildsRunners(t *testing.T) {
	// The commit really writes config.json — keep it off the developer's ~/.milk.
	testutil.SandboxHome(t)
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()

	cfg := config.Config{}
	st := &interactiveState{cfg: cfg, cwd: t.TempDir()}
	m := newModel(context.Background(), st, router.New(cfg, nil), dispatchAgents{}, nil)
	stubWizardModels(t, nil, errors.New("no server"))
	m.pendingInit, _ = initWizardStart("")

	answer := func(s string) {
		t.Helper()
		m.ta.SetValue(s)
		res, _ := m.handleInitWizardKey(tea.KeyPressMsg{Code: tea.KeyEnter})
		m = res.(model)
	}

	answer("1")          // provider: local
	answer(srv.URL)      // server URL
	answer("mock-model") // model
	answer("n")          // escalation: no
	answer("n")          // optional tuning: no
	answer("n")          // save scope: global — this answer commits the config

	if !m.hasInferenceAgent {
		t.Error("the wizard commit must mark an inference agent as configured")
	}
	if _, ok := m.agents.primary.(*localRunner); !ok {
		t.Fatalf("after the commit the primary runner is %T, want *localRunner", m.agents.primary)
	}
	if !m.agents.localAvail {
		t.Error("a healthy primary must read available right after the commit")
	}
	if got := m.transcript.String(); !strings.Contains(got, "agents rebuilt from config") {
		t.Errorf("the commit must announce the live rebuild; transcript:\n%s", got)
	}

	// The editor question follows the commit; answering it finishes the wizard.
	answer("n")
	if m.pendingInit != nil {
		t.Error("the wizard must be finished after the editor question")
	}
}

// newRebuildTestModel builds the minimum model rebuildRunners needs — with
// the transcript accumulators newModel sets up (appendTranscript writes to
// them on the warning paths).
func newRebuildTestModel(t *testing.T, cfg config.Config) model {
	t.Helper()
	return model{
		ctx:        context.Background(),
		st:         &interactiveState{cfg: cfg, cwd: t.TempDir()},
		transcript: &strings.Builder{},
	}
}

// TestAgentConfigChanged pins what triggers a live runner rebuild on config
// hot-reload: only changes that affect what rebuildRunners constructs.
func TestAgentConfigChanged(t *testing.T) {
	base := config.Config{
		Agents: []config.AgentConfig{{Name: "a", Provider: "local", URL: "http://x", Model: "m"}},
	}
	if agentConfigChanged(base, base) {
		t.Error("identical configs must not report an agent change")
	}

	edited := base
	edited.Agents = []config.AgentConfig{{Name: "a", Provider: "local", URL: "http://y", Model: "m"}}
	if !agentConfigChanged(base, edited) {
		t.Error("agent URL edit must report an agent change")
	}

	sel := base
	sel.EscalationAgent = "claude"
	if !agentConfigChanged(base, sel) {
		t.Error("escalation_agent edit must report an agent change")
	}

	alt := base
	alt.PrimaryAlternative = "backup"
	if !agentConfigChanged(base, alt) {
		t.Error("primary_alternative edit must report an agent change")
	}
	escAlt := base
	escAlt.EscalationAlternative = "big"
	if !agentConfigChanged(base, escAlt) {
		t.Error("escalation_alternative edit must report an agent change")
	}

	tools := base
	tools.AgentTools = []config.AgentToolEntry{{Agent: "a"}}
	if !agentConfigChanged(base, tools) {
		t.Error("agent-as-tool edit must report an agent change")
	}

	meta := base
	meta.UpdateLastCheck = "2026-01-01T00:00:00Z"
	meta.DirectBash = true
	if agentConfigChanged(base, meta) {
		t.Error("non-agent fields must not report an agent change")
	}
}

// TestRebuildRunners_SubprocessProviders pins the live-rebuild coverage the
// old /agent switch and /agent add paths were missing: subprocess providers
// (smolagent/aider-cli) must rebuild without a restart, for both roles.
func TestRebuildRunners_SubprocessProviders(t *testing.T) {
	cfg := config.Config{
		Agent: "sm",
		Agents: []config.AgentConfig{
			{Name: "sm", Provider: "subprocess", Bin: "/bin/true", Model: "m"},
			{Name: "aid", Provider: "aider-cli", Bin: "/bin/true"},
		},
		EscalationAgent: "aid",
	}
	m := newRebuildTestModel(t, cfg)
	m, _ = m.rebuildRunners()

	if _, ok := m.agents.primary.(*subprocessRunner); !ok {
		t.Fatalf("primary runner = %T, want *subprocessRunner", m.agents.primary)
	}
	if m.agents.subprocessPrimary == nil {
		t.Error("subprocessPrimary must be set for a subprocess primary")
	}
	if m.agents.local != nil {
		t.Error("local agent must be cleared when the primary is a subprocess provider")
	}
	if _, ok := m.agents.escalation.(*subprocessRunner); !ok {
		t.Fatalf("escalation runner = %T, want *subprocessRunner", m.agents.escalation)
	}
	if m.agents.subprocessAgent == nil {
		t.Error("subprocessAgent must be set for a subprocess escalation")
	}
	if m.agents.escalationLocal != nil {
		t.Error("escalationLocal must be cleared when the escalation agent is a subprocess provider")
	}
}

// TestRebuildRunners_LocalPrimary pins the /config init first-agent case: a
// local (HTTP) primary must end up wired as the dispatch target with the
// router rebuilt against it — no restart required.
func TestRebuildRunners_LocalPrimary(t *testing.T) {
	cfg := config.Config{
		Agent: "qwen",
		Agents: []config.AgentConfig{
			{Name: "qwen", Provider: "local", URL: "://invalid", Model: "qwen2.5-coder"},
		},
	}
	m := newRebuildTestModel(t, cfg)
	m, _ = m.rebuildRunners()

	if m.agents.local == nil {
		t.Fatal("local agent must be built for a local primary")
	}
	if _, ok := m.agents.primary.(*localRunner); !ok {
		t.Fatalf("primary runner = %T, want *localRunner", m.agents.primary)
	}
	if m.agents.localAvail {
		t.Error("a primary pointing at an unreachable server must not report available")
	}
	if m.rtr == nil {
		t.Error("router must be rebuilt against the new primary")
	}
}

// TestRefreshMCPForRole_CLIPrimaryDoesNotClobberEscalation guards the role
// handling in the cliRunner case: refreshing the primary's MCP server list
// must swap m.agents.primary, never m.agents.escalation.
func TestRefreshMCPForRole_CLIPrimaryDoesNotClobberEscalation(t *testing.T) {
	ac := config.AgentConfig{Name: "claude", Provider: "claude-cli", MCPServers: []string{"srv"}}
	cfg := config.Config{
		Agent:           "claude",
		Agents:          []config.AgentConfig{ac},
		MCPServers:      []config.MCPServerConfig{{Name: "srv", URL: "http://127.0.0.1:1/mcp"}},
		EscalationAgent: "claude",
	}
	primary := newCLIRunner(newCLIAgent(ac), "claude", permContext{}, nil)
	esc := newCLIRunner(newCLIAgent(ac), "claude", permContext{}, nil)
	m := model{
		ctx: context.Background(),
		st:  &interactiveState{cfg: cfg, cwd: t.TempDir()},
		agents: dispatchAgents{
			primary:    primary,
			escalation: esc,
		},
	}

	m2, changed := m.refreshMCPForRole(RolePrimary, "claude")
	if !changed {
		t.Fatal("refresh must report a change when servers were never seen")
	}
	if m2.agents.escalation != TurnRunner(esc) {
		t.Error("primary refresh must not touch the escalation runner")
	}
	if m2.agents.primary == TurnRunner(primary) {
		t.Error("primary runner must be swapped for one carrying the server list")
	}
}

// TestRefreshTurnAvailability_SelfHeals pins the per-turn availability
// re-check: an agent that read unavailable when the runners were built (server
// still booting, config reloaded while it was down) must be picked up as soon
// as it answers, instead of freezing the escalation fallback until a restart.
func TestRefreshTurnAvailability_SelfHeals(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	cfg := config.Config{Agents: []config.AgentConfig{{Name: "a", Provider: "local", URL: srv.URL, Model: "m"}}}
	agent := local.NewFromConfig(cfg.Agents[0])
	agents := &dispatchAgents{
		primary: newLocalRunner(agent, "a"),
		local:   agent,
		// Built while the server was down — the frozen state being tested.
		localAvail: false,
	}
	rtr := router.New(cfg, nil)

	localAvail, _ := refreshTurnAvailability(context.Background(), rtr, agents)
	srv.Close()
	if !localAvail {
		t.Error("a healthy primary must self-heal to available")
	}
	if !agents.localAvail {
		t.Error("the recovered flag must stick on the agent set")
	}
}

// TestRefreshTurnAvailability_DownAgentStaysDownBounded pins the other side:
// a genuinely unreachable agent keeps falling back — and the re-check is
// bounded so it can never stall the turn.
func TestRefreshTurnAvailability_DownAgentStaysDownBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // now refuses connections

	agent := local.NewFromConfig(config.AgentConfig{Name: "d", URL: url, Model: "m"})
	agents := &dispatchAgents{primary: newLocalRunner(agent, "d"), localAvail: false}

	start := time.Now()
	localAvail, _ := refreshTurnAvailability(context.Background(), router.New(config.Config{}, nil), agents)
	if localAvail {
		t.Error("an unreachable primary must stay unavailable")
	}
	if agents.localAvail {
		t.Error("the agent set must not record an unreachable agent as available")
	}
	if elapsed := time.Since(start); elapsed > availPingTimeout+2*time.Second {
		t.Errorf("re-check took %v — it must be bounded by availPingTimeout", elapsed)
	}
}

// TestRebuildRunners_StartsRunCmdServer pins the /config init regression: a
// local provider committed with a run_cmd must have its server started by the
// live rebuild (as startup does), so the configured primary is available
// immediately instead of falling back to escalation until a restart.
func TestRebuildRunners_StartsRunCmdServer(t *testing.T) {
	if _, err := exec.LookPath("python3"); err != nil {
		t.Skip("python3 not available to serve as a test inference server")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving a port: %v", err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()

	// Keep PID/log files out of the real home directory.
	testutil.SandboxHome(t)
	t.Cleanup(func() { _, _ = serverStop("qwen") })

	cfg := config.Config{
		Agent: "qwen",
		Agents: []config.AgentConfig{{
			Name:     "qwen",
			Provider: "local",
			URL:      fmt.Sprintf("http://127.0.0.1:%d", port),
			Model:    "m",
			// exec replaces the sh -c wrapper so serverStop's PID is the
			// server itself.
			RunCmd: fmt.Sprintf("exec python3 -m http.server %d --bind 127.0.0.1", port),
		}},
	}
	m := newRebuildTestModel(t, cfg)
	m, _ = m.rebuildRunners()

	if !m.agents.localAvail {
		t.Fatal("rebuild must start run_cmd and see the primary as available")
	}
	if _, ok := m.agents.primary.(*localRunner); !ok {
		t.Fatalf("primary runner = %T, want *localRunner", m.agents.primary)
	}
}

// TestRefreshTurnAvailability_AlternateLazyProbed pins the alternate
// re-check (issue #596): while the role agent reads up the alternate is
// never probed (a healthy primary pays nothing for configuring one); while
// the role agent reads down, an alternate that answers is picked up.
func TestRefreshTurnAvailability_AlternateLazyProbed(t *testing.T) {
	healthy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer healthy.Close()
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close() // now refuses connections

	agents := &dispatchAgents{
		primary:    newLocalRunner(local.NewFromConfig(config.AgentConfig{Name: "p", Provider: "local", URL: deadURL, Model: "m"}), "p"),
		primaryAlt: newLocalRunner(local.NewFromConfig(config.AgentConfig{Name: "alt", Provider: "local", URL: healthy.URL, Model: "m"}), "alt"),
		localAvail: true, // role reads up → the alternate must stay unprobed
	}
	rtr := router.New(config.Config{}, nil)

	refreshTurnAvailability(context.Background(), rtr, agents)
	if agents.primaryAltAvail {
		t.Fatal("the alternate must not be probed while the role agent is up")
	}

	agents.localAvail = false // role goes down: the re-check probes the alternate
	refreshTurnAvailability(context.Background(), rtr, agents)
	if !agents.primaryAltAvail {
		t.Fatal("an answering alternate must be picked up while the role agent reads down")
	}

	// Escalation mirrors primary exactly (issue #596): unprobed while
	// escalation reads up, picked up by the lazy re-check while it reads
	// down — the turn_routing.go:160 twin of the primary block above.
	agents.escalation = newLocalRunner(local.NewFromConfig(config.AgentConfig{Name: "e", Provider: "local", URL: deadURL, Model: "m"}), "e")
	agents.escalationAlt = newLocalRunner(local.NewFromConfig(config.AgentConfig{Name: "ealt", Provider: "local", URL: healthy.URL, Model: "m"}), "ealt")
	agents.escalationAvail = true
	refreshTurnAvailability(context.Background(), rtr, agents)
	if agents.escalationAltAvail {
		t.Fatal("the escalation alternate must not be probed while escalation is up")
	}
	agents.escalationAvail = false
	refreshTurnAvailability(context.Background(), rtr, agents)
	if !agents.escalationAltAvail {
		t.Fatal("an answering escalation alternate must be picked up while escalation reads down")
	}
}

// TestRebuildRunners_Alternates pins the hot-reload contract for the
// role-parity alternates (issue #596): a /config commit rebuilds them
// through the shared builder, clearing the fields drops them, and an
// unresolvable name degrades with a transcript warning instead of failing
// the rebuild.
func TestRebuildRunners_Alternates(t *testing.T) {
	cfg := config.Config{
		Agent:                 "p",
		PrimaryAlternative:    "alt",
		EscalationAlternative: "alt2",
		Agents: []config.AgentConfig{
			// "://invalid" fails the availability ping instantly — the same
			// trick TestRebuildRunners_LocalPrimary uses; a real unroutable
			// URL would make each rebuild pay the retry backoff (~30s each).
			{Name: "p", Provider: "local", URL: "://invalid", Model: "m"},
			{Name: "alt", Provider: "local", URL: "://invalid", Model: "m"},
			{Name: "alt2", Provider: "local", URL: "://invalid", Model: "m"},
		},
	}
	m := newRebuildTestModel(t, cfg)
	m, _ = m.rebuildRunners()

	if m.agents.primaryAlt == nil || m.agents.primaryAlt.Name() != "alt" {
		t.Fatalf("primary alternate not rebuilt: %v", m.agents.primaryAlt)
	}
	if m.agents.primaryAltLocal == nil {
		t.Fatal("primary alternate must keep its typed local agent for buildTUIAgents")
	}
	if m.agents.escalationAlt == nil || m.agents.escalationAlt.Name() != "alt2" {
		t.Fatalf("escalation alternate not rebuilt: %v", m.agents.escalationAlt)
	}
	if m.agents.primaryAltAvail || m.agents.escalationAltAvail {
		t.Error("rebuild must start alternates unprobed (lazy refresh picks them up)")
	}

	// Cleared fields drop the alternates on the next rebuild.
	cfg.PrimaryAlternative, cfg.EscalationAlternative = "", ""
	m.st.cfg = cfg
	m, _ = m.rebuildRunners()
	if m.agents.primaryAlt != nil || m.agents.escalationAlt != nil {
		t.Error("cleared *_alternative fields must drop the alternates")
	}

	// An unresolvable name degrades with a warning, not a failed rebuild.
	// Both fields: the primary warning and the escalation warning are
	// separate transcript lines (wizards.go's two branches).
	m.st.cfg = config.Config{Agent: "p", PrimaryAlternative: "ghost", EscalationAlternative: "ghost2", Agents: cfg.Agents}
	m, _ = m.rebuildRunners()
	if m.agents.primaryAlt != nil || m.agents.escalationAlt != nil {
		t.Error("unresolvable alternate names must not build runners")
	}
	if !strings.Contains(m.transcript.String(), "primary_alternative") {
		t.Errorf("the primary degradation must be announced, transcript: %q", m.transcript.String())
	}
	if !strings.Contains(m.transcript.String(), "escalation_alternative") {
		t.Errorf("the escalation degradation must be announced, transcript: %q", m.transcript.String())
	}
}

// buildTUIAgents re-wires the alternates' typed local agents into TUI
// runners, so their turns ask and stream through the TUI callbacks exactly
// like the role agents (issue #596): with both alternates built, the
// returned dispatchAgents carries re-wired alternates named after the
// originals; the plain dispatchAgents (startup shape) is what gets upgraded.
func TestBuildTUIAgents_RewiresAlternateLocals(t *testing.T) {
	topupBuildIsolate(t)
	cfg := config.Config{
		Agent:                 "p",
		PrimaryAlternative:    "alt",
		EscalationAlternative: "alt2",
		Agents: []config.AgentConfig{
			{Name: "p", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
			{Name: "alt", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
			{Name: "alt2", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"},
		},
	}
	m := newRebuildTestModel(t, cfg)
	m.agents.primaryAlt, m.agents.escalationAlt, m.agents.primaryAltLocal, m.agents.escalationAltLocal =
		buildStartupAlternates(context.Background(), cfg, m.st.cwd, &session.Session{}, false, false,
			func(string) {}, func(int64) {})
	if m.agents.primaryAltLocal == nil || m.agents.escalationAltLocal == nil {
		t.Fatal("alternates must build with typed local agents")
	}

	tui, _ := m.buildTUIAgents(func(tea.Msg) {}, nil)
	if tui.primaryAlt == nil || tui.primaryAlt.Name() != "alt" {
		t.Fatalf("primary alternate not re-wired for the TUI: %v", tui.primaryAlt)
	}
	if tui.escalationAlt == nil || tui.escalationAlt.Name() != "alt2" {
		t.Fatalf("escalation alternate not re-wired for the TUI: %v", tui.escalationAlt)
	}
}
