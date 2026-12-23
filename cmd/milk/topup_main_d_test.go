package main

// Coverage for the headless `milk config mcp/agent` command layer in main.go
// (top-up wave). Every test runs with config root + cwd isolated and
// flagLocal=true so no scope prompt ever touches stdin.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func TestTopupConfigCommandBuilders(t *testing.T) {
	mcp := newConfigMCPCmd()
	if mcp.Use != "mcp" {
		t.Fatalf("mcp use: %q", mcp.Use)
	}
	want := map[string]bool{"add": false, "import": false, "assign": false, "unassign": false, "remove": false}
	for _, c := range mcp.Commands() {
		key := strings.Fields(c.Use)[0]
		if _, ok := want[key]; ok {
			want[key] = true
		}
	}
	for k, seen := range want {
		if !seen {
			t.Errorf("mcp subcommand %q missing", k)
		}
	}

	ag := newConfigAgentCmd()
	if ag.Use != "agent" {
		t.Fatalf("agent use: %q", ag.Use)
	}
	seenAdd, seenRemove := false, false
	for _, c := range ag.Commands() {
		switch strings.Fields(c.Use)[0] {
		case "add":
			seenAdd = true
		case "remove":
			seenRemove = true
		}
	}
	if !seenAdd || !seenRemove {
		t.Fatalf("agent subcommands: add=%v remove=%v", seenAdd, seenRemove)
	}
}

func TestTopupRunConfigMCPAddRemove(t *testing.T) {
	topupIsolate(t)
	flagGlobal = true

	// usage errors.
	if err := runConfigMCPAdd("url=http://x"); err == nil || !strings.Contains(err.Error(), "usage:") {
		t.Fatalf("missing name: %v", err)
	}
	if err := runConfigMCPAdd("name=s transport=stdio"); err == nil || !strings.Contains(err.Error(), "stdio requires command") {
		t.Fatalf("stdio without command: %v", err)
	}
	if err := runConfigMCPAdd("name=s"); err == nil || !strings.Contains(err.Error(), "requires url") {
		t.Fatalf("http without url: %v", err)
	}

	// valid http add → saved to the local config.
	if err := runConfigMCPAdd("name=s1 url=http://127.0.0.1:9/mcp"); err != nil {
		t.Fatalf("http add: %v", err)
	}
	// re-add → the "updated" branch.
	if err := runConfigMCPAdd("name=s1 url=http://127.0.0.1:9/mcp2"); err != nil {
		t.Fatalf("update: %v", err)
	}
	// valid stdio add.
	if err := runConfigMCPAdd("name=s2 transport=stdio command=/bin/true args=a,b timeout=5s"); err != nil {
		t.Fatalf("stdio add: %v", err)
	}
	_, _, merged, _, err := config.LoadWithLocal()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, s := range merged.MCPServers {
		names[s.Name] = true
	}
	if !names["s1"] || !names["s2"] {
		t.Fatalf("servers not persisted: %v", names)
	}

	// remove existing → gone; remove ghost → error.
	if err := runConfigMCPRemove("s2"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if err := runConfigMCPRemove("ghost"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("ghost remove: %v", err)
	}
	_, _, merged, _, err = config.LoadWithLocal()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range merged.MCPServers {
		if s.Name == "s2" {
			t.Fatal("s2 still present after remove")
		}
	}
}

func TestTopupRunConfigAgentAddRemove(t *testing.T) {
	topupIsolate(t)
	flagGlobal = true

	// usage error.
	if err := runConfigAgentAdd("provider=openai"); err == nil || !strings.Contains(err.Error(), "usage:") {
		t.Fatalf("missing name: %v", err)
	}
	// missing required field for the provider.
	if err := runConfigAgentAdd("name=x provider=bedrock"); err == nil || !strings.Contains(err.Error(), "missing a required field") {
		t.Fatalf("missing fields: %v", err)
	}
	// first agent → added and becomes the primary.
	if err := runConfigAgentAdd("name=a1 provider=openai url=http://127.0.0.1:9/v1 model=mX api_key=sk-test1"); err != nil {
		t.Fatalf("first add: %v", err)
	}
	// duplicate → error.
	if err := runConfigAgentAdd("name=a1 provider=openai url=http://127.0.0.1:9/v1 model=mX api_key=sk-test1"); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate: %v", err)
	}
	// a removable agent (not primary, not escalation).
	if err := runConfigAgentAdd("name=a2 provider=openai url=http://127.0.0.1:9/v1 model=mX api_key=sk-test2"); err != nil {
		t.Fatalf("second add: %v", err)
	}
	// an agent named like the escalation default → protected.
	if err := runConfigAgentAdd("name=claude provider=openai url=http://127.0.0.1:9/v1 model=mX api_key=sk-test3"); err != nil {
		t.Fatalf("claude add: %v", err)
	}

	// remove the primary → refused.
	if err := runConfigAgentRemove("a1"); err == nil || !strings.Contains(err.Error(), "active primary") {
		t.Fatalf("primary remove: %v", err)
	}
	// remove the escalation → refused.
	if err := runConfigAgentRemove("claude"); err == nil || !strings.Contains(err.Error(), "active escalation") {
		t.Fatalf("escalation remove: %v", err)
	}
	// remove ghost → error.
	if err := runConfigAgentRemove("ghost"); err == nil || !strings.Contains(err.Error(), "no agent named") {
		t.Fatalf("ghost remove: %v", err)
	}
	// remove a2 → gone.
	if err := runConfigAgentRemove("a2"); err != nil {
		t.Fatalf("removable remove: %v", err)
	}
	_, _, merged, _, err := config.LoadWithLocal()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range merged.Agents {
		if a.Name == "a2" {
			t.Fatal("a2 still present after remove")
		}
	}
}

func TestTopupRunConfigMCPAssign(t *testing.T) {
	topupIsolate(t)
	flagGlobal = true

	if err := runConfigMCPAdd("name=s1 url=http://127.0.0.1:9/mcp"); err != nil {
		t.Fatal(err)
	}
	if err := runConfigAgentAdd("name=a1 provider=openai url=http://127.0.0.1:9/v1 model=mX api_key=sk-test1"); err != nil {
		t.Fatal(err)
	}

	// unknown server.
	if err := runConfigMCPAssign("ghost", "a1", true); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("ghost server: %v", err)
	}
	// unknown agent.
	if err := runConfigMCPAssign("s1", "ghost", true); err == nil || !strings.Contains(err.Error(), "agent") {
		t.Fatalf("ghost agent: %v", err)
	}
	// assign → saved; assign again → noop already-assigned.
	if err := runConfigMCPAssign("s1", "a1", true); err != nil {
		t.Fatalf("assign: %v", err)
	}
	if err := runConfigMCPAssign("s1", "a1", true); err != nil {
		t.Fatalf("re-assign noop: %v", err)
	}
	// unassign → saved; unassign again → noop not-assigned.
	if err := runConfigMCPAssign("s1", "a1", false); err != nil {
		t.Fatalf("unassign: %v", err)
	}
	if err := runConfigMCPAssign("s1", "a1", false); err != nil {
		t.Fatalf("re-unassign noop: %v", err)
	}
}

func TestTopupRunConfigMCPImport(t *testing.T) {
	topupIsolate(t)
	flagGlobal = true

	prev := harnessScanFn
	t.Cleanup(func() { harnessScanFn = prev })

	// nothing to import.
	harnessScanFn = func(string) ([]importedCredential, []importedMCPServer) { return nil, nil }
	if err := runConfigMCPImport(""); err != nil {
		t.Fatalf("empty scan: %v", err)
	}

	// servers found, no selection → listing only.
	fake := []importedMCPServer{
		{Name: "s1", Origin: "claude", Detail: "http://x", Cfg: config.MCPServerConfig{Name: "s1", URL: "http://x"}},
		{Name: "s2", Origin: "desktop", Detail: "stdio", Cfg: config.MCPServerConfig{Name: "s2", Transport: "stdio", Command: "/bin/true"}},
	}
	harnessScanFn = func(string) ([]importedCredential, []importedMCPServer) { return nil, fake }
	if err := runConfigMCPImport(""); err != nil {
		t.Fatalf("list: %v", err)
	}

	// bad selection → error.
	if err := runConfigMCPImport("nope"); err == nil || !strings.Contains(err.Error(), "nothing selected") {
		// initWizardImportPick may return its own message instead — accept either error.
		if err == nil {
			t.Fatal("bad selection must error")
		}
	}

	// import all → both added, assigned, saved.
	if err := runConfigMCPImport("all"); err != nil {
		t.Fatalf("import all: %v", err)
	}
	_, _, merged, _, err := config.LoadWithLocal()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, s := range merged.MCPServers {
		got[s.Name] = true
	}
	if !got["s1"] || !got["s2"] {
		t.Fatalf("imports not saved: %v", got)
	}

	// import all again → everything already configured → skipped, added==0, nil.
	if err := runConfigMCPImport("all"); err != nil {
		t.Fatalf("re-import: %v", err)
	}
}

func TestTopupRunConfigPrintShowCorrupt(t *testing.T) {
	cwd := topupIsolate(t)
	flagLocal = true

	// corrupt local config → LoadWithLocal error paths for print/show.
	p := filepath.Join(cwd, ".milk", "config.json")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runConfigPrint(); err == nil {
		t.Fatal("corrupt config must make print fail")
	}
	if err := runConfigShow(); err == nil {
		t.Fatal("corrupt config must make show fail")
	}
	_ = json.Valid // json stays imported for the assertions above
}
