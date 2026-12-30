package main

// Coverage for the headless helpers in main.go (top-up wave, target the
// Codecov ≥80% line metric). Everything here is pure config plumbing, file
// helpers or prompt-free logic — no bubbletea, no network, no sleeps.

import (
	"bufio"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/agent/claude"
	"github.com/scoutme/milk/internal/claudesettings"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/router"
	"github.com/scoutme/milk/internal/session"
)

func topupBedrockAgent(name string, keyID string) config.AgentConfig {
	return config.AgentConfig{Name: name, Provider: "bedrock", AWSKeyID: keyID}
}

func TestTopupActiveLocalAgentConfig(t *testing.T) {
	// aws_auth_refresh on + bedrock active → refresh command wired in.
	// The command itself comes from ~/.claude/settings.json (HOME-isolated).
	writeUserSettings(t, `{"awsAuthRefresh":"refresh-cmd"}`)
	cfg := config.Config{AWSAuthRefresh: true, Agent: "br", Agents: []config.AgentConfig{topupBedrockAgent("br", "")}}
	if got := activeLocalAgentConfig(cfg); got.AWSRefreshCmd != "refresh-cmd" {
		t.Fatalf("AWSRefreshCmd = %q, want refresh-cmd", got.AWSRefreshCmd)
	}
	// non-bedrock provider → untouched.
	cfg2 := config.Config{AWSAuthRefresh: true, Agent: "o", Agents: []config.AgentConfig{{Name: "o", Provider: "openai"}}}
	if got := activeLocalAgentConfig(cfg2); got.AWSRefreshCmd != "" {
		t.Fatalf("expected no AWSRefreshCmd for openai provider, got %q", got.AWSRefreshCmd)
	}
	// refresh disabled → untouched even for bedrock.
	cfg3 := config.Config{Agent: "br", Agents: []config.AgentConfig{topupBedrockAgent("br", "")}}
	if got := activeLocalAgentConfig(cfg3); got.AWSRefreshCmd != "" {
		t.Fatalf("expected no AWSRefreshCmd when aws_auth_refresh is off, got %q", got.AWSRefreshCmd)
	}
}

func TestTopupNeedsAWSRefresh(t *testing.T) {
	cases := []struct {
		name string
		cfg  config.Config
		want bool
	}{
		{"disabled", config.Config{Agent: "br", Agents: []config.AgentConfig{topupBedrockAgent("br", "")}}, false},
		{"enabled bedrock no explicit key", config.Config{AWSAuthRefresh: true, Agent: "br", Agents: []config.AgentConfig{topupBedrockAgent("br", "")}}, true},
		{"enabled bedrock explicit key", config.Config{AWSAuthRefresh: true, Agent: "br", Agents: []config.AgentConfig{topupBedrockAgent("br", "AKIA")}}, false},
		{"enabled non-bedrock", config.Config{AWSAuthRefresh: true, Agent: "o", Agents: []config.AgentConfig{{Name: "o", Provider: "openai"}}}, false},
	}
	for _, tc := range cases {
		if got := needsAWSRefresh(tc.cfg); got != tc.want {
			t.Errorf("%s: needsAWSRefresh = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTopupNeedsTokenCmdRefresh(t *testing.T) {
	if needsTokenCmdRefresh(config.Config{}) {
		t.Error("empty config must not need token_cmd refresh")
	}
	cfg := config.Config{Agent: "o", Agents: []config.AgentConfig{{Name: "o", Provider: "openai", TokenCmd: "get-token"}}}
	if !needsTokenCmdRefresh(cfg) {
		t.Error("token_cmd + non-bedrock must need refresh")
	}
	cfgBedrock := config.Config{Agent: "br", Agents: []config.AgentConfig{{Name: "br", Provider: "bedrock", TokenCmd: "get-token"}}}
	if needsTokenCmdRefresh(cfgBedrock) {
		t.Error("bedrock never uses token_cmd refresh")
	}
}

// writeUserSettings drops a ~/.claude/settings.json under a fake HOME and
// returns the fake home dir.
func writeUserSettings(t *testing.T, body string) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func writeRefreshScript(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTopupApplyFreshAWSCreds(t *testing.T) {
	// refresh disabled → untouched.
	ac := topupBedrockAgent("br", "")
	if got := applyFreshAWSCreds(config.Config{}, ac); got.AWSKeyID != "" {
		t.Fatal("disabled refresh must not touch creds")
	}
	// non-bedrock → untouched.
	if got := applyFreshAWSCreds(config.Config{AWSAuthRefresh: true}, config.AgentConfig{Name: "o", Provider: "openai"}); got.AWSKeyID != "" {
		t.Fatal("non-bedrock must not touch creds")
	}
	// explicit key wins → untouched.
	if got := applyFreshAWSCreds(config.Config{AWSAuthRefresh: true}, topupBedrockAgent("br", "AKIAEXPLICIT")); got.AWSKeyID != "AKIAEXPLICIT" {
		t.Fatal("explicit AWSKeyID must take precedence")
	}

	// no ~/.claude/settings.json → command empty, untouched.
	t.Setenv("HOME", t.TempDir())
	if got := applyFreshAWSCreds(config.Config{AWSAuthRefresh: true}, topupBedrockAgent("br", "")); got.AWSKeyID != "" {
		t.Fatal("missing settings must leave creds untouched")
	}

	// failing credential command → warning path, untouched.
	writeUserSettings(t, `{"awsAuthRefresh":"false"}`)
	if got := applyFreshAWSCreds(config.Config{AWSAuthRefresh: true}, topupBedrockAgent("br", "")); got.AWSKeyID != "" {
		t.Fatal("failing command must leave creds untouched")
	}

	// invalid JSON output → untouched.
	home := writeUserSettings(t, `{}`)
	script := writeRefreshScript(t, home, "badjson.sh", `echo 'not-json'`)
	writeUserSettings(t, `{"awsAuthRefresh":"`+script+`"}`)
	if got := applyFreshAWSCreds(config.Config{AWSAuthRefresh: true}, topupBedrockAgent("br", "")); got.AWSKeyID != "" {
		t.Fatal("invalid JSON must leave creds untouched")
	}

	// JSON without AccessKeyId → untouched.
	script = writeRefreshScript(t, home, "noid.sh", `echo '{"SecretAccessKey":"s"}'`)
	writeUserSettings(t, `{"awsAuthRefresh":"`+script+`"}`)
	if got := applyFreshAWSCreds(config.Config{AWSAuthRefresh: true}, topupBedrockAgent("br", "")); got.AWSKeyID != "" {
		t.Fatal("missing AccessKeyId must leave creds untouched")
	}

	// valid output → creds applied.
	script = writeRefreshScript(t, home, "ok.sh", `echo '{"AccessKeyId":"AKIAFAKE","SecretAccessKey":"sec","SessionToken":"tok"}'`)
	writeUserSettings(t, `{"awsAuthRefresh":"`+script+`"}`)
	got := applyFreshAWSCreds(config.Config{AWSAuthRefresh: true}, topupBedrockAgent("br", ""))
	if got.AWSKeyID != "AKIAFAKE" || got.AWSSecret != "sec" || got.AWSToken != "tok" {
		t.Fatalf("creds not applied: %+v", got)
	}
}

func TestTopupApplyAWSCreds(t *testing.T) {
	a := claude.New("claude")

	// disabled → same pointer.
	if out := applyAWSCreds(config.Config{}, a); out != a {
		t.Fatal("disabled refresh must return the same agent")
	}
	// enabled, no settings → warning, same pointer.
	t.Setenv("HOME", t.TempDir())
	if out := applyAWSCreds(config.Config{AWSAuthRefresh: true}, a); out != a {
		t.Fatal("missing settings must return the same agent")
	}
	// enabled, failing command → same pointer.
	writeUserSettings(t, `{"awsAuthRefresh":"false"}`)
	if out := applyAWSCreds(config.Config{AWSAuthRefresh: true}, a); out != a {
		t.Fatal("failing command must return the same agent")
	}
	// enabled, good command → a new agent carrying the env.
	home := writeUserSettings(t, `{}`)
	script := writeRefreshScript(t, home, "ok.sh", `echo '{"AccessKeyId":"AKIAFAKE","SecretAccessKey":"sec","SessionToken":"tok"}'`)
	writeUserSettings(t, `{"awsAuthRefresh":"`+script+`"}`)
	out := applyAWSCreds(config.Config{AWSAuthRefresh: true}, a)
	if out == a {
		t.Fatal("expected a new agent with AWS env injected")
	}
}

func TestTopupDebugLogsDisabledAndEnabled(t *testing.T) {
	prev := config.SetRoot(t.TempDir())
	t.Cleanup(func() { config.SetRoot(prev) })

	// disabled → nil, nil for all three.
	off := config.Config{}
	for i, fn := range []func(config.Config) (*obs.RotatingWriter, error){openCLIDebugLog, openLocalDebugLog, openSubprocessDebugLog} {
		w, err := fn(off)
		if w != nil || err != nil {
			t.Fatalf("case %d: disabled log must be nil,nil (w=%v err=%v)", i, w, err)
		}
	}

	// enabled → real writer, default size limits (cfg.Otel zero), write + close.
	on := config.Config{DebugCLILog: true, DebugLocalLog: true, DebugSubprocessLog: true}
	for i, fn := range []func(config.Config) (*obs.RotatingWriter, error){openCLIDebugLog, openLocalDebugLog, openSubprocessDebugLog} {
		w, err := fn(on)
		if err != nil || w == nil {
			t.Fatalf("case %d: expected open writer (w=%v err=%v)", i, w, err)
		}
		if _, err := w.Write([]byte("line\n")); err != nil {
			t.Fatalf("case %d: write: %v", i, err)
		}
		if err := w.Close(); err != nil {
			t.Fatalf("case %d: close: %v", i, err)
		}
	}
	// explicit size limits take the configured branch.
	onMax := config.Config{DebugCLILog: true}
	onMax.Otel.DebugLogMaxBytes = 1024
	onMax.Otel.DebugLogMaxFiles = 2
	w, err := openCLIDebugLog(onMax)
	if err != nil || w == nil {
		t.Fatalf("configured limits: w=%v err=%v", w, err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestTopupMemoryDirAndParams(t *testing.T) {
	prev := config.SetRoot(t.TempDir())
	t.Cleanup(func() { config.SetRoot(prev) })

	dir, err := memoryDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(dir, "/memory") {
		t.Fatalf("memoryDir = %q, want suffix /memory", dir)
	}

	if p := memParams(config.Config{}); p != (memory.Params{}) {
		t.Fatalf("nil memory block must map to zero params: %+v", p)
	}
	cfg := config.Config{Memory: &config.MemoryConfig{SessionHalfLifeDays: 7, PromoteThreshold: 3}}
	p := memParams(cfg)
	if p.SessionHalfLifeDays != 7 || p.PromoteThreshold != 3 {
		t.Fatalf("memory params not mapped: %+v", p)
	}
}

func TestTopupResolveTargetAndLabels(t *testing.T) {
	cases := []struct {
		in         router.Target
		local, esc bool
		pAlt, eAlt bool
		want       router.Target
		wantAlt    string
	}{
		// Configured agents healthy: no change, no alternate (issue #596).
		{router.TargetLocal, true, true, false, false, router.TargetLocal, ""},
		{router.TargetEscalation, true, true, false, false, router.TargetEscalation, ""},
		// Role down, no alternate: cross-role level-shift (pre-#596 behavior).
		{router.TargetLocal, false, true, false, false, router.TargetEscalation, ""},
		{router.TargetEscalation, true, false, false, false, router.TargetLocal, ""},
		// Role down, alternate answers: role parity — same target, the
		// alternate serves (the whole point of #596).
		{router.TargetLocal, false, true, true, false, router.TargetLocal, "primary"},
		{router.TargetEscalation, true, false, false, true, router.TargetEscalation, "escalation"},
		// Both role agents down, one alternate up: the level-shift lands on
		// a role whose alternate can run.
		{router.TargetLocal, false, false, false, true, router.TargetEscalation, "escalation"},
		{router.TargetEscalation, false, false, true, false, router.TargetLocal, "primary"},
		// Everything down: resolveTarget still flips once — routeTurn's
		// both-reading-down rule restores the router's own choice after.
		{router.TargetLocal, false, false, false, false, router.TargetEscalation, ""},
	}
	for _, tc := range cases {
		got, alt := resolveTarget(tc.in, tc.local, tc.esc, tc.pAlt, tc.eAlt)
		if got != tc.want || alt != tc.wantAlt {
			t.Errorf("resolveTarget(%v,%v,%v,%v,%v) = (%v,%q), want (%v,%q)",
				tc.in, tc.local, tc.esc, tc.pAlt, tc.eAlt, got, alt, tc.want, tc.wantAlt)
		}
	}

	if got := turnSourceLabel(true, false); got != "user" {
		t.Errorf("explicit escalate = %q", got)
	}
	if got := turnSourceLabel(false, true); got != "user" {
		t.Errorf("explicit primary = %q", got)
	}
	if got := turnSourceLabel(false, false); got != "auto" {
		t.Errorf("auto = %q", got)
	}
}

func TestTopupLogStateTransitionNoPanic(t *testing.T) {
	sess := &session.Session{}
	logStateTransition(sess, session.StateLocal, "test")
}

func TestTopupCLILabelStyled(t *testing.T) {
	// colour only renders on a TTY; force it on for the assertion.
	oldTTY := isTTY
	isTTY = true
	t.Cleanup(func() { isTTY = oldTTY })
	skip := cliLabelStyled(claude.NewWithOpts("claude", true, nil, nil))
	normal := cliLabelStyled(claude.NewWithOpts("claude", false, nil, nil))
	if skip == "" || normal == "" || skip == normal {
		t.Fatalf("expected distinct styled labels, got skip=%q normal=%q", skip, normal)
	}
	if !strings.Contains(skip, cliLabel) || !strings.Contains(normal, cliLabel) {
		t.Fatalf("labels must contain %q: %q %q", cliLabel, skip, normal)
	}
}

func TestTopupStdinInputReader(t *testing.T) {
	r := &stdinInputReader{s: bufio.NewScanner(strings.NewReader("  hello world  \n"))}
	got, err := r.readLine("prompt> ")
	if err != nil || got != "hello world" {
		t.Fatalf("readLine = %q, %v", got, err)
	}
	// exhausted scanner → io.EOF.
	if _, err := r.readLine("prompt> "); err != io.EOF {
		t.Fatalf("expected io.EOF, got %v", err)
	}
	// constructor wires a scanner over os.Stdin without reading it.
	if newStdinInputReader() == nil {
		t.Fatal("newStdinInputReader returned nil")
	}
}

func TestTopupApplyPersistedGrants(t *testing.T) {
	base := claude.New("claude")

	// no cwd, no store → only the /tmp trust dir, still a usable agent.
	if out := applyPersistedGrants(base, permContext{}); out == nil {
		t.Fatal("nil agent out")
	}
	// with cwd → extra dir wired.
	if out := applyPersistedGrants(base, permContext{cwd: "/work"}); out == nil {
		t.Fatal("nil agent out with cwd")
	}

	// store present with grants → tools + directories applied.
	home := t.TempDir()
	t.Setenv("HOME", home)
	cs, err := claudesettings.Open("/work")
	if err != nil {
		t.Fatal(err)
	}
	if err := cs.AllowTool("Bash"); err != nil {
		t.Fatal(err)
	}
	if err := cs.AllowDirectory("/add"); err != nil {
		t.Fatal(err)
	}
	out := applyPersistedGrants(base, permContext{cwd: "/work", cs: cs})
	if out == nil {
		t.Fatal("nil agent out with store")
	}

	// unreadable store (settings.json is a directory) → error branches, still usable.
	badHome := t.TempDir()
	t.Setenv("HOME", badHome)
	badPath := filepath.Join(badHome, ".claude", "projects", "-work", "settings.json")
	if err := os.MkdirAll(badPath, 0o700); err != nil {
		t.Fatal(err)
	}
	badCS, err := claudesettings.Open("/work")
	if err != nil {
		t.Fatal(err)
	}
	if out := applyPersistedGrants(base, permContext{cwd: "/work", cs: badCS}); out == nil {
		t.Fatal("nil agent out with broken store")
	}
}

func TestTopupShouldInjectMemoryInstructions(t *testing.T) {
	// first escalation (not resuming) always injects.
	if !shouldInjectMemoryInstructions(config.Config{}, &session.Session{}, false) {
		t.Fatal("first escalation must inject")
	}

	esc := func(turns, bytes int) config.AgentConfig {
		lt, lb := turns, bytes
		return config.AgentConfig{
			Name:   "claude",
			Limits: &config.AgentLimits{MemoryReinjectionTurns: &lt, MemoryReinjectionBytes: &lb},
		}
	}
	// thresholds disabled (negative → 0) + resuming → never inject.
	cfgOff := config.Config{EscalationAgent: "claude", Agents: []config.AgentConfig{esc(-1, -1)}}
	if shouldInjectMemoryInstructions(cfgOff, &session.Session{}, true) {
		t.Fatal("disabled thresholds must not inject on resume")
	}

	// turn threshold crossed → inject.
	cfgOn := config.Config{EscalationAgent: "claude", Agents: []config.AgentConfig{esc(3, 100000)}}
	sessTurns := &session.Session{}
	for i := 0; i < 3; i++ {
		sessTurns.History = append(sessTurns.History, session.Turn{Role: session.RoleAssistant, Agent: session.AgentEscalation, Content: "x"})
	}
	if !shouldInjectMemoryInstructions(cfgOn, sessTurns, true) {
		t.Fatal("turn threshold crossed must inject")
	}

	// byte threshold crossed → inject (turns below threshold).
	cfgBytes := config.Config{EscalationAgent: "claude", Agents: []config.AgentConfig{esc(50, 100)}}
	sessBytes := &session.Session{History: []session.Turn{
		{Role: session.RoleAssistant, Agent: session.AgentEscalation, Content: strings.Repeat("y", 150)},
	}}
	if !shouldInjectMemoryInstructions(cfgBytes, sessBytes, true) {
		t.Fatal("byte threshold crossed must inject")
	}

	// both below threshold → no injection.
	cfgBelow := config.Config{EscalationAgent: "claude", Agents: []config.AgentConfig{esc(50, 100000)}}
	sessBelow := &session.Session{History: []session.Turn{
		{Role: session.RoleAssistant, Agent: session.AgentEscalation, Content: "short"},
	}}
	if shouldInjectMemoryInstructions(cfgBelow, sessBelow, true) {
		t.Fatal("below thresholds must not inject")
	}

	// default global thresholds (config zero → built-in defaults) + resuming.
	if shouldInjectMemoryInstructions(config.Config{}, &session.Session{}, true) {
		t.Fatal("empty session with default thresholds must not inject")
	}
}
