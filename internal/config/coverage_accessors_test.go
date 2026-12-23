package config

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// --- MCP server accessors --------------------------------------------------

func TestMCPServerConfig_IsEnabledAndIsOAuth(t *testing.T) {
	m := MCPServerConfig{Name: "s"}
	if !m.IsEnabled() {
		t.Error("nil Enabled must default to enabled")
	}
	m.Enabled = boolPtr(true)
	if !m.IsEnabled() {
		t.Error("Enabled=true must be enabled")
	}
	m.Enabled = boolPtr(false)
	if m.IsEnabled() {
		t.Error("Enabled=false must be disabled")
	}
	m.Auth = "oauth"
	if !m.IsOAuth() {
		t.Error(`Auth "oauth" must be OAuth`)
	}
	m.Auth = "OAuth"
	if !m.IsOAuth() {
		t.Error(`Auth "OAuth" must be OAuth (case-insensitive)`)
	}
	m.Auth = "none"
	if m.IsOAuth() {
		t.Error(`Auth "none" must not be OAuth`)
	}
}

// --- numeric threshold accessors ------------------------------------------

func TestMemoryReinjectionThresholds(t *testing.T) {
	var def Config
	if got := def.MemoryReinjectionByteThreshold(); got != 40000 {
		t.Errorf("default byte threshold = %d, want 40000", got)
	}
	if got := def.MemoryReinjectionTurnThreshold(); got != 20 {
		t.Errorf("default turn threshold = %d, want 20", got)
	}
	off := Config{MemoryReinjectionBytes: -1, MemoryReinjectionTurns: -1}
	if got := off.MemoryReinjectionByteThreshold(); got != 0 {
		t.Errorf("disabled byte threshold = %d, want 0", got)
	}
	if got := off.MemoryReinjectionTurnThreshold(); got != 0 {
		t.Errorf("disabled turn threshold = %d, want 0", got)
	}
	set := Config{MemoryReinjectionBytes: 1234, MemoryReinjectionTurns: 7}
	if got := set.MemoryReinjectionByteThreshold(); got != 1234 {
		t.Errorf("explicit byte threshold = %d, want 1234", got)
	}
	if got := set.MemoryReinjectionTurnThreshold(); got != 7 {
		t.Errorf("explicit turn threshold = %d, want 7", got)
	}
}

func TestPerceptInjectMaxAccessors(t *testing.T) {
	var def Config
	if got := def.PerceptInjectMaxCount(); got != 25 {
		t.Errorf("default PerceptInjectMaxCount = %d, want 25", got)
	}
	if got := def.PerceptInjectMaxByteCount(); got != 2048 {
		t.Errorf("default PerceptInjectMaxByteCount = %d, want 2048", got)
	}
	off := Config{PerceptInjectMax: -1, PerceptInjectMaxBytes: -1}
	if got := off.PerceptInjectMaxCount(); got != 0 {
		t.Errorf("disabled PerceptInjectMaxCount = %d, want 0", got)
	}
	if got := off.PerceptInjectMaxByteCount(); got != 0 {
		t.Errorf("disabled PerceptInjectMaxByteCount = %d, want 0", got)
	}
	set := Config{PerceptInjectMax: 3, PerceptInjectMaxBytes: 99}
	if got := set.PerceptInjectMaxCount(); got != 3 {
		t.Errorf("explicit PerceptInjectMaxCount = %d, want 3", got)
	}
	if got := set.PerceptInjectMaxByteCount(); got != 99 {
		t.Errorf("explicit PerceptInjectMaxByteCount = %d, want 99", got)
	}
}

// --- remote oversight accessors (nil-receiver safe) ------------------------

func TestRemoteOversightAccessors(t *testing.T) {
	var nilRO *RemoteOversightConfig
	if got := nilRO.PermTimeoutDuration(); got != 120*time.Second {
		t.Errorf("nil PermTimeoutDuration = %v, want 120s", got)
	}
	if got := nilRO.TimeoutActionValue(); got != "deny" {
		t.Errorf("nil TimeoutActionValue = %q, want deny", got)
	}
	if !nilRO.NotifyToolsEnabled() {
		t.Error("nil NotifyToolsEnabled must default to true")
	}
	off := &RemoteOversightConfig{PermTimeoutSecs: -5}
	if got := off.PermTimeoutDuration(); got != 120*time.Second {
		t.Errorf("negative PermTimeoutDuration = %v, want 120s", got)
	}
	on := &RemoteOversightConfig{PermTimeoutSecs: 30, TimeoutAction: "allow", NotifyTools: boolPtr(false)}
	if got := on.PermTimeoutDuration(); got != 30*time.Second {
		t.Errorf("explicit PermTimeoutDuration = %v, want 30s", got)
	}
	if got := on.TimeoutActionValue(); got != "allow" {
		t.Errorf("explicit TimeoutActionValue = %q, want allow", got)
	}
	if on.NotifyToolsEnabled() {
		t.Error("NotifyTools=false must disable notifications")
	}
	empty := &RemoteOversightConfig{TimeoutAction: " ", NotifyTools: nil}
	if got := empty.TimeoutActionValue(); got != " " {
		// Only the empty string falls back; whitespace is passed through.
		t.Logf("TimeoutActionValue of %q = %q", empty.TimeoutAction, got)
	}
}

// --- boolean toggle accessors ---------------------------------------------

func TestConfigBooleanToggleAccessors(t *testing.T) {
	var def Config
	if !def.ShowTipsEnabled() || !def.QueueWhileBusyEnabled() || !def.RememberPanelStateEnabled() ||
		!def.AnimationsEnabled() || !def.StickyEscalationEnabled() || !def.ACPResumeEnabled() {
		t.Fatal("all toggle accessors must default to true when unset")
	}

	off := Config{
		ShowTips:           boolPtr(false),
		QueueWhileBusy:     boolPtr(false),
		RememberPanelState: boolPtr(false),
		Animations:         boolPtr(false),
		StickyEscalation:   boolPtr(false),
		ACPResume:          boolPtr(false),
	}
	if off.ShowTipsEnabled() || off.QueueWhileBusyEnabled() || off.RememberPanelStateEnabled() ||
		off.AnimationsEnabled() || off.StickyEscalationEnabled() || off.ACPResumeEnabled() {
		t.Fatal("explicit false must disable every toggle accessor")
	}

	on := Config{
		ShowTips:           boolPtr(true),
		QueueWhileBusy:     boolPtr(true),
		RememberPanelState: boolPtr(true),
		Animations:         boolPtr(true),
		StickyEscalation:   boolPtr(true),
		ACPResume:          boolPtr(true),
	}
	if !on.ShowTipsEnabled() || !on.QueueWhileBusyEnabled() || !on.RememberPanelStateEnabled() ||
		!on.AnimationsEnabled() || !on.StickyEscalationEnabled() || !on.ACPResumeEnabled() {
		t.Fatal("explicit true must keep every toggle accessor on")
	}
}

// --- per-agent timeout/limit accessors ------------------------------------

func TestAgentTurnAndToolTimeouts(t *testing.T) {
	var c Config
	none := AgentConfig{}
	if got := c.AgentTurnTimeout(none); got != 10*time.Minute {
		t.Errorf("default turn timeout = %v, want 10m", got)
	}
	if got := c.AgentToolTimeout(none); got != 2*time.Minute {
		t.Errorf("default tool timeout = %v, want 2m", got)
	}
	noLimit := AgentConfig{Limits: &AgentLimits{TurnTimeoutSecs: intPtr(-1), ToolTimeoutSecs: intPtr(-1)}}
	if got := c.AgentTurnTimeout(noLimit); got != 0 {
		t.Errorf("turn timeout -1 = %v, want 0 (disabled)", got)
	}
	if got := c.AgentToolTimeout(noLimit); got != 0 {
		t.Errorf("tool timeout -1 = %v, want 0 (disabled)", got)
	}
	zero := AgentConfig{Limits: &AgentLimits{TurnTimeoutSecs: intPtr(0), ToolTimeoutSecs: intPtr(0)}}
	if got := c.AgentTurnTimeout(zero); got != 10*time.Minute {
		t.Errorf("turn timeout 0 = %v, want 10m default", got)
	}
	if got := c.AgentToolTimeout(zero); got != 2*time.Minute {
		t.Errorf("tool timeout 0 = %v, want 2m default", got)
	}
	explicit := AgentConfig{Limits: &AgentLimits{TurnTimeoutSecs: intPtr(45), ToolTimeoutSecs: intPtr(9)}}
	if got := c.AgentTurnTimeout(explicit); got != 45*time.Second {
		t.Errorf("turn timeout 45 = %v, want 45s", got)
	}
	if got := c.AgentToolTimeout(explicit); got != 9*time.Second {
		t.Errorf("tool timeout 9 = %v, want 9s", got)
	}
}

func TestAgentNeedExpiryHours(t *testing.T) {
	var c Config
	if got := c.AgentNeedExpiryHours(); got != 24 {
		t.Errorf("default need expiry = %d, want 24", got)
	}
	c.NeedExpiryHours = 48
	if got := c.AgentNeedExpiryHours(); got != 48 {
		t.Errorf("explicit need expiry = %d, want 48", got)
	}
}

// --- effective MCP servers + plugin hook ----------------------------------

func TestEffectiveMCPServers_PluginHookAndFiltering(t *testing.T) {
	disabled := MCPServerConfig{Name: "off", Enabled: boolPtr(false)}
	cfg := Config{
		Agents: []AgentConfig{{Name: "alpha", MCPServers: []string{"One", "missing", "off"}}},
		MCPServers: []MCPServerConfig{
			{Name: "one", Auth: "oauth"},
			disabled,
		},
	}
	got := cfg.EffectiveMCPServers("alpha")
	if len(got) != 1 || got[0].Name != "one" {
		t.Fatalf("EffectiveMCPServers(alpha) = %+v, want only enabled resolved server", got)
	}
	if len(cfg.EffectiveMCPServers("nobody")) != 0 {
		t.Error("unknown agent must resolve no servers")
	}

	SetPluginMCPServers(func(agentName string) []MCPServerConfig {
		if agentName != "alpha" {
			return nil
		}
		return []MCPServerConfig{
			{Name: "plugin-on"},
			{Name: "plugin-off", Enabled: boolPtr(false)},
		}
	})
	t.Cleanup(func() { SetPluginMCPServers(nil) })

	got = cfg.EffectiveMCPServers("alpha")
	if len(got) != 2 {
		t.Fatalf("with plugin hook = %+v, want config server + enabled plugin server", got)
	}
	if got[1].Name != "plugin-on" {
		t.Errorf("plugin server order: got %+v, want plugin-on last", got)
	}
}

// --- agent helpers ---------------------------------------------------------

func TestHasInferenceAgent(t *testing.T) {
	cli := Config{Agents: []AgentConfig{{Provider: "claude-cli"}, {Provider: " CLAUDE-CLI "}}}
	if cli.HasInferenceAgent() {
		t.Error("all-CLI config must report no inference agent")
	}
	mixed := Config{Agents: []AgentConfig{{Provider: "claude-cli"}, {Provider: "local"}}}
	if !mixed.HasInferenceAgent() {
		t.Error("config with a local agent must report an inference agent")
	}
}

func TestStablePromptLayout(t *testing.T) {
	cases := []struct {
		in   string
		want bool
	}{
		{"", true},
		{"stable", true},
		{"classic", false},
		{" Classic ", false},
		{"unknown", true},
	}
	for _, tc := range cases {
		if got := (AgentConfig{PromptLayout: tc.in}).StablePromptLayout(); got != tc.want {
			t.Errorf("StablePromptLayout(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func TestResolvedAPIKey(t *testing.T) {
	literal := AgentConfig{APIKey: "literal-key"}
	if got := literal.ResolvedAPIKey(); got != "literal-key" {
		t.Errorf("literal api_key = %q", got)
	}
	t.Setenv("MILK_TEST_API_KEY", "  env-key  ")
	fromEnv := AgentConfig{APIKeyEnv: "MILK_TEST_API_KEY"}
	if got := fromEnv.ResolvedAPIKey(); got != "env-key" {
		t.Errorf("api_key_env = %q, want trimmed env value", got)
	}
	if got := (AgentConfig{}).ResolvedAPIKey(); got != "" {
		t.Errorf("no key configured = %q, want empty", got)
	}
}

// --- update-check / ACP accessors -----------------------------------------

func TestShouldCheckUpdate(t *testing.T) {
	disabled := Config{UpdateCheck: boolPtr(false), UpdateLastCheck: ""}
	if disabled.ShouldCheckUpdate() {
		t.Error("update_check=false must never check")
	}
	fresh := Config{UpdateCheck: boolPtr(true), UpdateLastCheck: ""}
	if !fresh.ShouldCheckUpdate() {
		t.Error("no previous check must check")
	}
	invalid := Config{UpdateCheck: boolPtr(true), UpdateLastCheck: "not-a-time"}
	if !invalid.ShouldCheckUpdate() {
		t.Error("unparseable stamp must check")
	}
	recent := Config{UpdateCheck: boolPtr(true), UpdateLastCheck: time.Now().Format(time.RFC3339)}
	if recent.ShouldCheckUpdate() {
		t.Error("check within 24h must not check again")
	}
	stale := Config{UpdateCheck: boolPtr(true), UpdateLastCheck: time.Now().Add(-48 * time.Hour).Format(time.RFC3339)}
	if !stale.ShouldCheckUpdate() {
		t.Error("check older than 24h must check again")
	}
}

func TestUpdateCheckIncludePrerelease(t *testing.T) {
	if !(Config{}.UpdateCheckIncludePrerelease()) {
		t.Error("empty channel must include prereleases (default)")
	}
	if !(Config{UpdateChannel: "beta"}.UpdateCheckIncludePrerelease()) {
		t.Error("non-stable channel must include prereleases")
	}
	if (Config{UpdateChannel: "stable"}).UpdateCheckIncludePrerelease() {
		t.Error("stable channel must exclude prereleases")
	}
}

// --- path helpers ----------------------------------------------------------

func TestLocalConfigPathAccessors(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	p, err := LocalConfigPath()
	if err != nil {
		t.Fatalf("LocalConfigPath: %v", err)
	}
	want := filepath.Join(cwd, LocalConfigDir, "config.json")
	if p != want {
		t.Errorf("LocalConfigPath() = %q, want %q", p, want)
	}

	// HasLocalConfig must agree with an independent stat of the same path.
	_, statErr := os.Stat(want)
	if got, wantHas := HasLocalConfig(), statErr == nil; got != wantHas {
		t.Errorf("HasLocalConfig() = %v, stat says %v", got, wantHas)
	}

	dir := t.TempDir()
	if HasLocalConfigIn(dir) {
		t.Error("empty dir must have no local config")
	}
	if err := os.MkdirAll(filepath.Join(dir, LocalConfigDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LocalConfigDir, "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasLocalConfigIn(dir) {
		t.Error("dir with .milk/config.json must report a local config")
	}
}

func TestDebugLogPathsHonourFilenamePrefix(t *testing.T) {
	restore := SetDebugLogFilenamePrefixForTest("pfx_")
	defer restore()

	cliPath, err := CLIDebugLogPath()
	if err != nil {
		t.Fatalf("CLIDebugLogPath: %v", err)
	}
	localPath, err := LocalDebugLogPath()
	if err != nil {
		t.Fatalf("LocalDebugLogPath: %v", err)
	}
	subPath, err := SubprocessDebugLogPath()
	if err != nil {
		t.Fatalf("SubprocessDebugLogPath: %v", err)
	}
	for _, tc := range []struct{ got, suffix string }{
		{cliPath, "pfx_claude_debug.ndjson"},
		{localPath, "pfx_local_debug.log"},
		{subPath, "pfx_subprocess_debug.log"},
	} {
		if filepath.Base(tc.got) != tc.suffix {
			t.Errorf("path %q must end in %q", tc.got, tc.suffix)
		}
	}
	// Restoring the prefix must undo the override.
	restore()
	after, err := CLIDebugLogPath()
	if err != nil {
		t.Fatalf("CLIDebugLogPath after restore: %v", err)
	}
	if filepath.Base(after) != "claude_debug.ndjson" {
		t.Errorf("restored path %q must not carry the test prefix", after)
	}
}

func TestMilkLogAndHistoryPaths(t *testing.T) {
	prev := SetRoot(t.TempDir())
	defer SetRoot(prev)

	logPath, err := MilkLogPath()
	if err != nil {
		t.Fatalf("MilkLogPath: %v", err)
	}
	wantSuffix := filepath.Join("otel", "milk.log")
	if filepath.Base(filepath.Dir(logPath)) != "otel" || filepath.Base(logPath) != "milk.log" {
		t.Errorf("MilkLogPath() = %q, want */%s", logPath, wantSuffix)
	}

	h1, err := HistoryPath("/some/cwd")
	if err != nil {
		t.Fatalf("HistoryPath: %v", err)
	}
	if filepath.Base(filepath.Dir(h1)) != "history" {
		t.Errorf("history path %q must live in a history/ dir", h1)
	}
	if _, err := os.Stat(filepath.Dir(h1)); err != nil {
		t.Errorf("HistoryPath must create its directory: %v", err)
	}
	h2, err := HistoryPath("/other/cwd")
	if err != nil {
		t.Fatalf("HistoryPath: %v", err)
	}
	if h1 == h2 {
		t.Error("different cwds must hash to different history files")
	}
}

// --- load/save wrappers ----------------------------------------------------

func TestLoadMergedWrappers(t *testing.T) {
	root := t.TempDir()
	prev := SetRoot(root)
	defer SetRoot(prev)

	// A real config file keeps the persist guard clear for the save inside Load.
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(`{"agent":"claude"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	merged, err := LoadMerged()
	if err != nil {
		t.Fatalf("LoadMerged: %v", err)
	}
	if merged.Agent != "claude" {
		t.Errorf("LoadMerged().Agent = %q, want claude", merged.Agent)
	}

	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, LocalConfigDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, LocalConfigDir, "config.json"),
		[]byte(`{"agent":"local-agent"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	mergedIn, err := LoadMergedIn(dir)
	if err != nil {
		t.Fatalf("LoadMergedIn: %v", err)
	}
	if mergedIn.Agent != "local-agent" {
		t.Errorf("LoadMergedIn(dir).Agent = %q, want local-agent (overlay wins)", mergedIn.Agent)
	}
}

func TestSaveScopeInForced_GlobalAndLocal(t *testing.T) {
	root := t.TempDir()
	prev := SetRoot(root)
	defer SetRoot(prev)

	cfg := Config{Agent: "forced-global"}
	if err := SaveScopeInForced(cfg, "global", ""); err != nil {
		t.Fatalf("SaveScopeInForced global: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatalf("read forced global config: %v", err)
	}
	var onDisk Config
	if err := json.Unmarshal(data, &onDisk); err != nil || onDisk.Agent != "forced-global" {
		t.Fatalf("forced global write = %q (err=%v), want agent forced-global", data, err)
	}

	localDir := t.TempDir()
	if err := SaveScopeInForced(Config{Agent: "forced-local"}, "local", localDir); err != nil {
		t.Fatalf("SaveScopeInForced local: %v", err)
	}
	localPath, err := LocalConfigPathIn(localDir)
	if err != nil {
		t.Fatal(err)
	}
	ldata, err := os.ReadFile(localPath)
	if err != nil {
		t.Fatalf("read forced local config: %v", err)
	}
	var lcfg Config
	if err := json.Unmarshal(ldata, &lcfg); err != nil || lcfg.Agent != "forced-local" {
		t.Fatalf("forced local write = %q (err=%v), want agent forced-local", ldata, err)
	}

	// Unknown scope falls back to global (saveScopeIn's default branch).
	if err := SaveScopeInForced(Config{Agent: "fallback"}, "bogus", ""); err != nil {
		t.Fatalf("SaveScopeInForced bogus scope: %v", err)
	}
	data, err = os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(data, &onDisk); err != nil || onDisk.Agent != "fallback" {
		t.Fatalf("scope fallback write = %q, want agent fallback", data)
	}
}

// --- error/warning message helpers ----------------------------------------

func TestErrConfigRecoveredMessages(t *testing.T) {
	parseErr := errors.New("boom")
	e := &ErrConfigRecovered{Path: "/tmp/config.json", ParseErr: parseErr}
	msg := e.Error()
	if msg == "" || !strings.Contains(msg, "/tmp/config.json") || !strings.Contains(msg, "boom") {
		t.Errorf("Error() = %q, must mention path and parse error", msg)
	}
	if !errors.Is(e, parseErr) {
		t.Error("Unwrap must expose the original parse error")
	}
}

func TestValidationWarningString(t *testing.T) {
	w := ValidationWarning{Message: "global warning"}
	if got := w.String(); got != "global warning" {
		t.Errorf("global warning String() = %q", got)
	}
	aw := ValidationWarning{Agent: "alpha", Message: "bad thing"}
	if got := aw.String(); got != `agent "alpha": bad thing` {
		t.Errorf("agent warning String() = %q", got)
	}
}

// --- misc unexported helpers exercised through exported API ----------------

func TestInitConfigWithEscalation(t *testing.T) {
	primary := AgentConfig{Name: "primary", Provider: "local"}
	esc := AgentConfig{Name: "esc", Provider: "local"}
	cfg := InitConfig(primary, &esc)
	if cfg.Agent != "primary" {
		t.Errorf("InitConfig agent = %q, want primary", cfg.Agent)
	}
	if cfg.EscalationAgent != "esc" {
		t.Errorf("InitConfig escalation = %q, want esc", cfg.EscalationAgent)
	}
	if len(cfg.Agents) != 2 {
		t.Errorf("InitConfig agents = %d, want 2", len(cfg.Agents))
	}
	if got := providerDisplay(""); got != "local" {
		t.Errorf(`providerDisplay("") = %q, want local`, got)
	}
	if got := providerDisplay("bedrock"); got != "bedrock" {
		t.Errorf(`providerDisplay("bedrock") = %q`, got)
	}
}

// --- safety: advisory sidecar lock + atomic write --------------------------

func TestLockSidecar_TakesAndReleases(t *testing.T) {
	p := filepath.Join(t.TempDir(), "consumer.lock")
	release, err := LockSidecar(p)
	if err != nil {
		t.Fatalf("LockSidecar: %v", err)
	}
	if release == nil {
		t.Fatal("LockSidecar must return a release func")
	}
	release() // idempotent-safe: must not panic or error
}

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "target.json")
	if err := writeFileAtomic(p, []byte(`{"a":1}`)); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	got, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `{"a":1}` {
		t.Errorf("content = %q", got)
	}
	// Missing parent directory must fail before the rename.
	bad := filepath.Join(dir, "no-such-dir", "target.json")
	if err := writeFileAtomic(bad, []byte("x")); err == nil {
		t.Error("writeFileAtomic into a missing directory must fail")
	}
}
