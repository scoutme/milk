package main

// Coverage for the runner-construction paths in main.go (top-up wave):
// buildPrimaryRunner / buildEscalationRunner across every provider family
// (claude-cli, subprocess/aider, plain local HTTP) plus their config
// helpers. Construction only — nothing here dials out: no RunCmd, no
// replay, MCP lists empty.

import (
	"context"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/session"
)

func topupBuildIsolate(t *testing.T) {
	t.Helper()
	cwd := topupIsolate(t)
	_ = cwd
	t.Setenv("HOME", t.TempDir()) // scripts/settings land in a throwaway home
}

func TestTopupBuildPrimaryRunnerCLI(t *testing.T) {
	topupBuildIsolate(t)
	cfg := config.Config{
		Agent:  "cc",
		Agents: []config.AgentConfig{{Name: "cc", Provider: "claude-cli"}},
	}
	r, la, err := buildPrimaryRunner(context.Background(), cfg, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("cli primary: %v", err)
	}
	if _, ok := r.(*cliRunner); !ok {
		t.Fatalf("want *cliRunner, got %T", r)
	}
	if la != nil {
		t.Fatal("claude-cli primary must not yield a local agent")
	}
}

func TestTopupBuildPrimaryRunnerSubprocess(t *testing.T) {
	topupBuildIsolate(t)

	// generic subprocess provider (smolagent): bin auto-deployed.
	cfg := config.Config{
		Agent:  "sp1",
		Agents: []config.AgentConfig{{Name: "sp1", Provider: "subprocess", Bin: "/bin/true"}},
	}
	r, la, err := buildPrimaryRunner(context.Background(), cfg, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("subprocess primary: %v", err)
	}
	if _, ok := r.(*subprocessRunner); !ok {
		t.Fatalf("want *subprocessRunner, got %T", r)
	}
	if la != nil {
		t.Fatal("subprocess primary must not yield a local agent")
	}

	// no Bin configured → the smolagent script deploy branch runs (into the
	// isolated HOME/config root) before the runner is built.
	cfgDeploy := config.Config{
		Agent:  "sp2",
		Agents: []config.AgentConfig{{Name: "sp2", Provider: "subprocess"}},
	}
	r, _, err = buildPrimaryRunner(context.Background(), cfgDeploy, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("subprocess primary (auto-deploy): %v", err)
	}
	if _, ok := r.(*subprocessRunner); !ok {
		t.Fatalf("want *subprocessRunner after deploy, got %T", r)
	}

	// aider-cli provider.
	cfgA := config.Config{
		Agent:  "ai1",
		Agents: []config.AgentConfig{{Name: "ai1", Provider: "aider-cli", Bin: "/bin/true"}},
	}
	r, _, err = buildPrimaryRunner(context.Background(), cfgA, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("aider primary: %v", err)
	}
	if _, ok := r.(*subprocessRunner); !ok {
		t.Fatalf("want *subprocessRunner for aider, got %T", r)
	}
}

func TestTopupBuildPrimaryRunnerLocal(t *testing.T) {
	topupBuildIsolate(t)
	cfg := config.Config{
		Agent: "o1",
		Agents: []config.AgentConfig{
			{Name: "o1", Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk-test"},
		},
	}
	r, la, err := buildPrimaryRunner(context.Background(), cfg, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("local primary: %v", err)
	}
	if _, ok := r.(*localRunner); !ok {
		t.Fatalf("want *localRunner, got %T", r)
	}
	if la == nil {
		t.Fatal("local primary must yield the local agent")
	}

	// empty primary name falls back to "primary" without error.
	cfgEmpty := config.Config{}
	r, _, err = buildPrimaryRunner(context.Background(), cfgEmpty, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("default primary: %v", err)
	}
	if r == nil {
		t.Fatal("nil runner for default config")
	}
}

func TestTopupBuildEscalationRunner(t *testing.T) {
	topupBuildIsolate(t)

	// subprocess escalation.
	cfg := config.Config{
		EscalationAgent: "sp1",
		Agents: []config.AgentConfig{
			{Name: "sp1", Provider: "subprocess", Bin: "/bin/true"},
		},
	}
	r, err := buildEscalationRunner(context.Background(), cfg, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("subprocess escalation: %v", err)
	}
	if _, ok := r.(*subprocessRunner); !ok {
		t.Fatalf("want *subprocessRunner, got %T", r)
	}

	// local-provider escalation (non-CLI with a URL).
	cfgLocal := config.Config{
		EscalationAgent: "e1",
		Agents: []config.AgentConfig{
			{Name: "e1", Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk-test"},
		},
	}
	r, err = buildEscalationRunner(context.Background(), cfgLocal, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("local escalation: %v", err)
	}
	if _, ok := r.(*localRunner); !ok {
		t.Fatalf("want *localRunner, got %T", r)
	}

	// named escalation entry that is non-CLI but has no URL → warning +
	// claude-cli fallback.
	cfgGhost := config.Config{
		EscalationAgent: "e2",
		Agents: []config.AgentConfig{
			{Name: "e2", Provider: "openai"},
		},
	}
	r, err = buildEscalationRunner(context.Background(), cfgGhost, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("ghost escalation: %v", err)
	}
	if _, ok := r.(*cliRunner); !ok {
		t.Fatalf("want cli fallback, got %T", r)
	}

	// unset escalation → built-in claude-cli default.
	r, err = buildEscalationRunner(context.Background(), config.Config{}, "/work", &session.Session{})
	if err != nil {
		t.Fatalf("default escalation: %v", err)
	}
	if _, ok := r.(*cliRunner); !ok {
		t.Fatalf("want default cli runner, got %T", r)
	}
}

func TestTopupCLIAgentConfig(t *testing.T) {
	// escalation entry is claude-cli → returned as-is.
	esc := config.AgentConfig{Name: "esc", Provider: "claude-cli", Bin: "/bin/cc"}
	got := cliAgentConfig(config.Config{EscalationAgent: "esc", Agents: []config.AgentConfig{esc}})
	if got.Name != "esc" || got.Bin != "/bin/cc" {
		t.Fatalf("cli escalation passthrough: %+v", got)
	}

	// escalation is not CLI → first claude-cli entry wins.
	other := config.AgentConfig{Name: "o", Provider: "openai", URL: "u"}
	cli := config.AgentConfig{Name: "cc", Provider: "claude-cli", Bin: "/bin/cc"}
	got = cliAgentConfig(config.Config{EscalationAgent: "o", Agents: []config.AgentConfig{other, cli}})
	if got.Name != "cc" {
		t.Fatalf("first claude-cli entry: %+v", got)
	}

	// nothing CLI anywhere → built-in default.
	got = cliAgentConfig(config.Config{Agents: []config.AgentConfig{other}})
	if !got.IsCLI() {
		t.Fatalf("default must be claude-cli: %+v", got)
	}
}

func TestTopupSkipPermissionsFor(t *testing.T) {
	ac := config.AgentConfig{Name: "a", Provider: "openai", DangerouslySkipPermissions: true}
	if !skipPermissionsFor(config.Config{}, ac) {
		t.Fatal("agent-level skip must win")
	}
	esc := config.AgentConfig{Name: "claude", Provider: "claude-cli", DangerouslySkipPermissions: true}
	if !skipPermissionsFor(config.Config{EscalationAgent: "claude", Agents: []config.AgentConfig{esc}}, config.AgentConfig{}) {
		t.Fatal("cli-level skip must win")
	}
	if skipPermissionsFor(config.Config{}, config.AgentConfig{Name: "a", Provider: "openai"}) {
		t.Fatal("no skip configured")
	}
}

// TestTopupBuildAlternativeRunner pins the role-parity alternate builder
// (issue #596): an unset name is an optional no-op, an unknown name is a
// configuration error (never a silent default), and a resolving name builds
// the same runner the role path would — including the escalation-slot
// framing branch.
func TestTopupBuildAlternativeRunner(t *testing.T) {
	topupBuildIsolate(t)
	sess := &session.Session{}

	r, la, err := buildAlternativeRunner(context.Background(), config.Config{}, "/work", sess, "", false)
	if r != nil || la != nil || err != nil {
		t.Fatalf("unset name: runner=%v la=%v err=%v", r, la, err)
	}

	cfg := config.Config{Agents: []config.AgentConfig{
		{Name: "alt", Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk-test"},
	}}
	if _, _, err := buildAlternativeRunner(context.Background(), cfg, "/work", sess, "ghost", false); err == nil {
		t.Fatal("an unresolvable alternate name must error")
	}

	r, la, err = buildAlternativeRunner(context.Background(), cfg, "/work", sess, "alt", false)
	if err != nil {
		t.Fatalf("local alternate: %v", err)
	}
	if _, ok := r.(*localRunner); !ok {
		t.Fatalf("want *localRunner, got %T", r)
	}
	if r.Name() != "alt" {
		t.Errorf("runner name = %q, want alt", r.Name())
	}
	if la == nil {
		t.Fatal("local alternate must yield the local agent")
	}

	// Escalation-slot framing (asEscalation=true) must build as well.
	if r, _, err := buildAlternativeRunner(context.Background(), cfg, "/work", sess, "alt", true); err != nil {
		t.Fatalf("escalation-slot alternate: %v", err)
	} else if r == nil {
		t.Fatal("escalation-slot alternate built nil")
	}
}

// TestBuildStartupAlternates pins the TUI startup helper (issue #596):
// unset names yield nils without warnings, an unknown name degrades to a
// warning, and resolving local agents build with the "will serve" notice
// only while the role agent reads down.
func TestBuildStartupAlternates(t *testing.T) {
	topupBuildIsolate(t)
	sess := &session.Session{}
	var warnings []string
	warn := func(m string) { warnings = append(warnings, m) }
	sendSize := func(int64) {}

	p, e, pl, el := buildStartupAlternates(context.Background(), config.Config{}, "/work", sess, true, true, warn, sendSize)
	if p != nil || e != nil || pl != nil || el != nil || len(warnings) != 0 {
		t.Fatalf("unset names: p=%v e=%v pl=%v el=%v warnings=%v", p, e, pl, el, warnings)
	}

	agents := []config.AgentConfig{
		{Name: "alt", Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk-test"},
		{Name: "alt2", Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk-test"},
	}
	cfg := config.Config{PrimaryAlternative: "ghost", Agents: agents}
	p, _, _, _ = buildStartupAlternates(context.Background(), cfg, "/work", sess, true, true, warn, sendSize)
	if p != nil {
		t.Fatal("an unresolvable name must not build a runner")
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "primary_alternative") {
		t.Fatalf("the build error must warn once, got %v", warnings)
	}

	warnings = nil
	cfg = config.Config{PrimaryAlternative: "alt", EscalationAlternative: "alt2", Agents: agents}
	p, e, pl, el = buildStartupAlternates(context.Background(), cfg, "/work", sess, false, false, warn, sendSize)
	if p == nil || e == nil || pl == nil || el == nil {
		t.Fatalf("resolving names must build: p=%v e=%v pl=%v el=%v", p, e, pl, el)
	}
	// Both role agents read down → both "will serve" notices, primary first.
	if len(warnings) != 2 || !strings.Contains(warnings[0], "will serve primary") || !strings.Contains(warnings[1], "will serve escalation") {
		t.Fatalf("down roles must announce their alternates, got %v", warnings)
	}

	// The escalation build-error branch warns on its own line (repl.go's
	// escalation_alternative warn — the twin of the primary ghost case
	// above).
	warnings = nil
	cfg = config.Config{EscalationAlternative: "ghost", Agents: agents}
	if _, _, _, _ = buildStartupAlternates(context.Background(), cfg, "/work", sess, true, true, warn, sendSize); len(warnings) != 1 || !strings.Contains(warnings[0], "escalation_alternative") {
		t.Fatalf("the escalation build error must warn once, got %v", warnings)
	}
}

// The bedrock + AWSAuthRefresh startup path (issue #596's refactor folded
// activeLocalAgentConfig's AWS refresh into buildRoleRunner): the refresh
// command attaches for a bedrock agent, and an explicit AWSKeyID keeps
// applyFreshAWSCreds from running it — config takes precedence, so no
// subprocess is spawned here.
func TestTopupBuildRoleRunnerBedrockAWSRefresh(t *testing.T) {
	topupBuildIsolate(t)
	cfg := config.Config{
		AWSAuthRefresh: true,
		Agent:          "b",
		Agents: []config.AgentConfig{
			{Name: "b", Provider: "bedrock", Model: "m", AWSKeyID: "AKIATEST", AWSSecret: "secret"},
		},
	}
	r, la, err := buildRoleRunner(context.Background(), cfg, "/work", &session.Session{}, cfg.ActiveAgent(), false)
	if err != nil {
		t.Fatalf("bedrock build with AWSAuthRefresh: %v", err)
	}
	if r == nil || la == nil {
		t.Fatalf("bedrock must yield a runner and local agent: r=%v la=%v", r, la)
	}
}
