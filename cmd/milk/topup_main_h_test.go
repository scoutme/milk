package main

// Coverage for the one-shot `run()` entrypoint (top-up wave). Every case
// drives run() directly with scripted flags: list/drop short-circuits, the
// output-format validator, config load outcomes, and the full startup
// path up to the availability gate — with both agents pointed at a closed
// port so the bounded pings fail fast and the turn never executes.

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
)

// runFlagsIsolate snapshots every flag run() reads and restores it.
func runFlagsIsolate(t *testing.T) {
	t.Helper()
	wizardIsolate(t) // root/cwd/HOME + empty/rebuild
	oldEscalate, oldPrimary, oldNew := flagEscalate, flagPrimary, flagNew
	oldSession, oldContinue := flagSession, flagContinue
	oldList, oldListAll, oldDrop := flagList, flagListAll, flagDrop
	oldAgent, oldEscalation := flagAgent, flagEscalation
	oldFormat, oldTimeout := flagOutputFormat, flagTurnTimeout
	oldReplay := flagReplay
	t.Cleanup(func() {
		flagEscalate, flagPrimary, flagNew = oldEscalate, oldPrimary, oldNew
		flagSession, flagContinue = oldSession, oldContinue
		flagList, flagListAll, flagDrop = oldList, oldListAll, oldDrop
		flagAgent, flagEscalation = oldAgent, oldEscalation
		flagOutputFormat, flagTurnTimeout = oldFormat, oldTimeout
		flagReplay = oldReplay
	})
	flagEscalate, flagPrimary, flagNew = false, false, false
	flagSession, flagContinue = "", false
	flagList, flagListAll, flagDrop = false, false, false
	flagAgent, flagEscalation = "", ""
	flagOutputFormat, flagTurnTimeout = "text", 0
	flagReplay = ""
}

// deadPrimaryCfg points both roles at a closed loopback port: the bounded
// pings fail immediately, so run() stops at the availability gate.
func deadPrimaryCfg() config.Config {
	dead := config.AgentConfig{Name: "dead", Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk"}
	return config.Config{
		Agent:           "dead",
		EscalationAgent: "dead2",
		Agents: []config.AgentConfig{
			dead,
			{Name: "dead2", Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk"},
		},
	}
}

func TestTopupRunListAndDropShortCircuit(t *testing.T) {
	runFlagsIsolate(t)
	cwd := topupIsolate(t)
	// seed a session so --drop has something to drop.
	if res := opSessionNew(cwd, ""); res.err != nil {
		t.Fatalf("seed: %v", res.err)
	}

	flagList = true
	if err := run(nil, nil); err != nil {
		t.Fatalf("--list: %v", err)
	}
	flagList = false

	flagDrop = true
	if err := run(nil, nil); err != nil {
		t.Fatalf("--drop: %v", err)
	}
}

func TestTopupRunOutputFormatValidation(t *testing.T) {
	runFlagsIsolate(t)
	topupIsolate(t)

	// invalid --output-format fails before any session/agent setup.
	flagOutputFormat = "yaml"
	err := run(nil, []string{"hello"})
	if err == nil || !strings.Contains(err.Error(), "output-format") {
		t.Fatalf("expected output-format error, got %v", err)
	}
}

func TestTopupRunConfigLoadOutcomes(t *testing.T) {
	runFlagsIsolate(t)
	topupIsolate(t)
	root, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "config.json")

	// corrupt primary, no backup → hard startup error.
	if err := os.WriteFile(p, []byte(`{"agents": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(p + ".bak")
	err = run(nil, []string{"hello"})
	if err == nil || !strings.Contains(err.Error(), "loading config") {
		t.Fatalf("expected load error, got %v", err)
	}

	// corrupt primary + valid backup → recovered warning, then run() proceeds
	// down the startup path and stops at the availability gate (both agents
	// dead) — proving the recovered config is actually used.
	if err := os.WriteFile(p+".bak", deadPrimaryCfgJSON(), 0o600); err != nil {
		t.Fatal(err)
	}
	err = run(nil, []string{"hello"})
	if err == nil || !strings.Contains(err.Error(), "neither primary nor escalation") {
		t.Fatalf("expected availability error after recovery, got %v", err)
	}
}

func deadPrimaryCfgJSON() []byte {
	// minimal valid config with both agents on a closed port.
	return []byte(`{
  "agent": "dead",
  "escalation_agent": "dead2",
  "agents": [
    {"name": "dead", "provider": "openai", "url": "http://127.0.0.1:9/v1", "model": "m", "api_key": "sk"},
    {"name": "dead2", "provider": "openai", "url": "http://127.0.0.1:9/v1", "model": "m", "api_key": "sk"}
  ]
}`)
}

func TestTopupRunAvailabilityGate(t *testing.T) {
	runFlagsIsolate(t)
	topupIsolate(t)

	// both agents on a closed port → bounded pings fail → hard stop before
	// routing. Covers the startup wiring: plugins, overrides, session load,
	// obs, memory, runner construction and both pings.
	if err := saveConfigForScope(deadPrimaryCfg(), "global"); err != nil {
		t.Fatal(err)
	}
	flagAgent, flagEscalation = "dead", "dead2"
	flagTurnTimeout = 30 * time.Second
	err := run(nil, []string{"hello"})
	if err == nil || !strings.Contains(err.Error(), "neither primary nor escalation") {
		t.Fatalf("expected availability error, got %v", err)
	}

	// --agent override applies to a name that does not exist → the primary
	// falls back and the gate still fires with the same outcome.
	flagAgent = "no-such-agent"
	err = run(nil, []string{"hello again"})
	if err == nil || !strings.Contains(err.Error(), "neither primary nor escalation") {
		t.Fatalf("expected availability error after override, got %v", err)
	}
}

// Role-parity alternates on the one-shot path (issue #596): startup builds
// them, probes each only while its role reads down, and the turn dispatches
// to the alternate that answers — primary first (forced-escalation twin
// second), with unresolvable names degrading to warnings before the gate.
func TestTopupRunAlternateServes(t *testing.T) {
	runFlagsIsolate(t)
	topupIsolate(t)

	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"alt reply\"},\"finish_reason\":null}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer stub.Close()

	dead := func(name string) config.AgentConfig {
		return config.AgentConfig{Name: name, Provider: "openai", URL: "http://127.0.0.1:9/v1", Model: "m", APIKey: "sk"}
	}
	cfg := config.Config{
		Agent:              "dead",
		EscalationAgent:    "dead2",
		PrimaryAlternative: "alt",
		Agents: []config.AgentConfig{
			dead("dead"), dead("dead2"),
			{Name: "alt", Provider: "openai", URL: stub.URL, Model: "m", APIKey: "sk"},
		},
	}
	if err := saveConfigForScope(cfg, "global"); err != nil {
		t.Fatal(err)
	}
	flagTurnTimeout = 30 * time.Second

	// Primary reads down (closed port), its alternate answers → the turn
	// dispatches to it and run() completes normally.
	if err := run(nil, []string{"hello"}); err != nil {
		t.Fatalf("primary-alternate turn: %v", err)
	}

	// Forced escalation with escalation down, its alternate answers → the
	// escalation alternate serves (the switch's escalation case).
	cfg.EscalationAlternative = "alt"
	if err := saveConfigForScope(cfg, "global"); err != nil {
		t.Fatal(err)
	}
	flagEscalate = true
	if err := run(nil, []string{"escalate please"}); err != nil {
		t.Fatalf("escalation-alternate turn: %v", err)
	}
	flagEscalate = false

	// Unresolvable names degrade to warnings (both build-error branches)
	// and, with every runner gone, the availability gate fires.
	cfg.PrimaryAlternative, cfg.EscalationAlternative = "ghost", "ghost"
	if err := saveConfigForScope(cfg, "global"); err != nil {
		t.Fatal(err)
	}
	err := run(nil, []string{"hello again"})
	if err == nil || !strings.Contains(err.Error(), "neither primary nor escalation") {
		t.Fatalf("expected availability error with ghost alternates, got %v", err)
	}
}
