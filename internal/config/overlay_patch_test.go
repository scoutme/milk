package config

import (
	"os"
	"path/filepath"
	"testing"
)

// Overlay semantics (issue: release-1.0 config contract).
//
// A project-local overlay is a PATCH over the global config: keys the overlay
// does not set inherit from global, keys it sets override. Two footguns
// violated that promise before ApplyLocalOverlay:
//
//  1. Scalars/sub-objects: the overlay file was unmarshaled onto defaults(),
//     so every unset field carried its DEFAULT value and DeepMerge treated
//     those defaults as intentional overrides of the user's global values.
//  2. Agents: a same-name entry in the overlay replaced the global entry
//     wholesale — every field the overlay didn't mention was reset to zero
//     (resolved later as a code default), not inherited. This is the
//     class of bug behind issue #475 and the tool_search smoke2 surprise.

func writeOverlayFixture(t *testing.T) (globalPath, projDir string) {
	t.Helper()
	root := t.TempDir()
	globalPath = filepath.Join(root, "config.json")
	global := `{
	  "agent": "mimo-local",
	  "colorization": "mono",
	  "context_budget_chars": 5000,
	  "otel": {"enabled": true, "warn_mb": 99},
	  "agents": [
	    {"name": "mimo-local", "url": "https://api.example.com", "model": "flash-model",
	     "provider": "bearer", "api_key": "sk-global", "vision": true,
	     "tool_description_tier": "lean", "tool_search": "off"},
	    {"name": "other-agent", "url": "https://other.example.com", "model": "m"}
	  ],
	  "mcp_servers": [
	    {"name": "srv", "url": "https://mcp.example.com", "enabled": true}
	  ]
	}`
	if err := os.WriteFile(globalPath, []byte(global), 0o600); err != nil {
		t.Fatalf("write global: %v", err)
	}
	t.Setenv("MILK_CONFIG", globalPath)

	projDir = filepath.Join(root, "proj")
	if err := os.MkdirAll(filepath.Join(projDir, ".milk"), 0o700); err != nil {
		t.Fatalf("mkdir overlay: %v", err)
	}
	return globalPath, projDir
}

func writeOverlay(t *testing.T, projDir, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(projDir, ".milk", "config.json"), []byte(body), 0o600); err != nil {
		t.Fatalf("write overlay: %v", err)
	}
}

// An empty overlay must be a true no-op: everything inherits from global.
func TestOverlay_EmptyIsNoOp(t *testing.T) {
	_, proj := writeOverlayFixture(t)
	writeOverlay(t, proj, `{}`)

	merged, err := LoadMergedIn(proj)
	if err != nil {
		t.Fatalf("LoadMergedIn: %v", err)
	}
	if merged.Colorization != "mono" {
		t.Errorf("colorization = %q, want global %q — unset overlay fields must inherit (defaults contamination)", merged.Colorization, "mono")
	}
	if merged.Otel.WarnMB != 99 {
		t.Errorf("otel.warn_mb = %d, want global 99 — unset overlay fields must inherit", merged.Otel.WarnMB)
	}
	if merged.ContextBudgetChars != 5000 {
		t.Errorf("context_budget_chars = %d, want global 5000", merged.ContextBudgetChars)
	}
}

// A partial same-name agent entry must inherit every global field it doesn't
// mention (the #475 / smoke2 footgun).
func TestOverlay_PartialAgentEntryInheritsGlobalFields(t *testing.T) {
	_, proj := writeOverlayFixture(t)
	writeOverlay(t, proj, `{"agents":[{"name":"mimo-local","model":"pro-model"}]}`)

	merged, err := LoadMergedIn(proj)
	if err != nil {
		t.Fatalf("LoadMergedIn: %v", err)
	}
	if len(merged.Agents) != 2 {
		t.Fatalf("agents = %d, want 2 (both global names survive)", len(merged.Agents))
	}
	a := merged.Agents[0]
	if a.Name != "mimo-local" {
		t.Fatalf("agents[0] = %q, want mimo-local", a.Name)
	}
	if a.Model != "pro-model" {
		t.Errorf("model = %q, want the overlay value pro-model", a.Model)
	}
	if a.ToolDescriptionTier != "lean" {
		t.Errorf("tool_description_tier = %q, want inherited global %q", a.ToolDescriptionTier, "lean")
	}
	if a.ToolSearch != "off" {
		t.Errorf("tool_search = %q, want inherited global %q", a.ToolSearch, "off")
	}
	if !a.Vision {
		t.Error("vision = false, want inherited global true")
	}
	if a.APIKey != "sk-global" {
		t.Errorf("api_key = %q, want inherited global sk-global", a.APIKey)
	}
	if a.URL != "https://api.example.com" {
		t.Errorf("url = %q, want inherited global url", a.URL)
	}
}

// Keys the overlay explicitly sets still win over global.
func TestOverlay_ExplicitValuesOverride(t *testing.T) {
	_, proj := writeOverlayFixture(t)
	writeOverlay(t, proj, `{
	  "colorization": "solarized",
	  "otel": {"warn_mb": 7},
	  "agents":[{"name":"mimo-local","tool_search":"auto"}]
	}`)

	merged, err := LoadMergedIn(proj)
	if err != nil {
		t.Fatalf("LoadMergedIn: %v", err)
	}
	if merged.Colorization != "solarized" {
		t.Errorf("colorization = %q, want solarized", merged.Colorization)
	}
	if merged.Otel.WarnMB != 7 {
		t.Errorf("otel.warn_mb = %d, want overlay 7 (and sibling keys like enabled still inherited)", merged.Otel.WarnMB)
	}
	if !merged.Otel.Enabled {
		t.Error("otel.enabled = false, want inherited global true — partial sub-object must merge, not replace")
	}
	if merged.Agents[0].ToolSearch != "auto" {
		t.Errorf("tool_search = %q, want overlay auto", merged.Agents[0].ToolSearch)
	}
}

// An explicit null clears a field (RFC 7386 merge-patch semantics).
func TestOverlay_NullClears(t *testing.T) {
	_, proj := writeOverlayFixture(t)
	writeOverlay(t, proj, `{"agents":[{"name":"mimo-local","model":null}]}`)

	merged, err := LoadMergedIn(proj)
	if err != nil {
		t.Fatalf("LoadMergedIn: %v", err)
	}
	if merged.Agents[0].Model != "" {
		t.Errorf("model = %q, want cleared (empty)", merged.Agents[0].Model)
	}
	if merged.Agents[0].APIKey != "sk-global" {
		t.Errorf("api_key = %q, want inherited — only the nulled key clears", merged.Agents[0].APIKey)
	}
}

// Overlay-only names append; global-only names survive; same-name mcp
// entries merge field-wise.
func TestOverlay_AppendAndNamedMerge(t *testing.T) {
	_, proj := writeOverlayFixture(t)
	writeOverlay(t, proj, `{
	  "agents":[{"name":"proj-agent","url":"http://p"}],
	  "mcp_servers":[{"name":"srv","env":{"TOKEN":"x"}}]
	}`)

	merged, err := LoadMergedIn(proj)
	if err != nil {
		t.Fatalf("LoadMergedIn: %v", err)
	}
	if len(merged.Agents) != 3 {
		t.Fatalf("agents = %d, want 3 (2 global + 1 overlay-only)", len(merged.Agents))
	}
	if merged.Agents[2].Name != "proj-agent" {
		t.Errorf("last agent = %q, want proj-agent appended", merged.Agents[2].Name)
	}
	if len(merged.MCPServers) != 1 {
		t.Fatalf("mcp_servers = %d, want 1", len(merged.MCPServers))
	}
	s := merged.MCPServers[0]
	if s.URL != "https://mcp.example.com" {
		t.Errorf("srv url = %q, want inherited global url", s.URL)
	}
	if s.Env["TOKEN"] != "x" {
		t.Errorf("srv env = %v, want overlay TOKEN=x", s.Env)
	}
}

// No overlay at all: merged == global (unchanged behavior).
func TestOverlay_NoFileUnchanged(t *testing.T) {
	_, proj := writeOverlayFixture(t)
	merged, err := LoadMergedIn(proj)
	if err != nil {
		t.Fatalf("LoadMergedIn: %v", err)
	}
	if merged.Colorization != "mono" || merged.Agents[0].ToolSearch != "off" {
		t.Errorf("no-overlay merge changed global: colorization=%q tool_search=%q",
			merged.Colorization, merged.Agents[0].ToolSearch)
	}
}
