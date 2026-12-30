package main

// Issue #596's ACP half: buildRunners constructs the role-parity
// alternates alongside the role runners, counts their existence as
// availability (the ACP model has no per-turn ping), and drops them again
// when the fields clear — the hot-reload contract, on the ACP host.

import (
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

	// Cleared field drops the alternate on the next rebuild.
	cfg.PrimaryAlternative = ""
	if err := as.buildRunners(cfg); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	if as.da.primaryAlt != nil || as.da.primaryAltAvail {
		t.Error("a cleared primary_alternative must drop the alternate")
	}
}
