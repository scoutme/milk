package main

// Coverage for the runner-construction paths in main.go (top-up wave):
// buildPrimaryRunner / buildEscalationRunner across every provider family
// (claude-cli, subprocess/aider, plain local HTTP) plus their config
// helpers. Construction only — nothing here dials out: no RunCmd, no
// replay, MCP lists empty.

import (
	"context"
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
