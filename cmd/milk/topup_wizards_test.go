package main

// Coverage for the pure helpers of the agent/MCP wizard layer (wizards.go)
// — top-up wave. No model state, no TUI: parsers, step machines, prompt
// tables and value round-trips.

import (
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func TestTopupParseAgentInlineArgs(t *testing.T) {
	ac := parseAgentInlineArgs("name=a1 provider=openai url=http://x/v1 model=m api_key=sk aws_region=us-east-1 bin=/bin/x run_cmd='llama-server -m x' context_window_tokens=131072")
	if ac.Name != "a1" || ac.Provider != "openai" || ac.URL != "http://x/v1" || ac.Model != "m" ||
		ac.APIKey != "sk" || ac.AWSRegion != "us-east-1" || ac.Bin != "/bin/x" || ac.RunCmd == "" ||
		ac.ContextWindowTokens != 131072 {
		t.Fatalf("parsed: %+v", ac)
	}

	// tokens without '=' and invalid/non-positive numbers are skipped.
	ac = parseAgentInlineArgs("garbage name=a2 context_window_tokens=abc context_window_tokens=-5")
	if ac.Name != "a2" || ac.ContextWindowTokens != 0 {
		t.Fatalf("skip rules: %+v", ac)
	}

	if got := parseAgentInlineArgs(""); got.Name != "" || got.Provider != "" {
		t.Fatalf("empty input: %+v", got)
	}
}

func TestTopupFirstMissingStep(t *testing.T) {
	cases := []struct {
		name string
		ac   config.AgentConfig
		want addAgentStep
	}{
		{"no name", config.AgentConfig{}, addStepName},
		{"no provider", config.AgentConfig{Name: "a"}, addStepProvider},
		{"no url", config.AgentConfig{Name: "a", Provider: "openai"}, addStepURL},
		{"no model", config.AgentConfig{Name: "a", Provider: "openai", URL: "u"}, addStepModel},
		{"bearer no key", config.AgentConfig{Name: "a", Provider: "bearer", URL: "u", Model: "m"}, addStepAPIKey},
		{"bearer with key env", config.AgentConfig{Name: "a", Provider: "bearer", URL: "u", Model: "m", APIKeyEnv: "K"}, addStepDone},
		{"local skips key", config.AgentConfig{Name: "a", Provider: "local", URL: "u", Model: "m"}, addStepDone},
		{"bedrock region", config.AgentConfig{Name: "a", Provider: "bedrock", URL: "u", Model: "m"}, addStepAWSRegion},
		{"bedrock done", config.AgentConfig{Name: "a", Provider: "bedrock", URL: "u", Model: "m", AWSRegion: "us-east-1"}, addStepDone},
		{"claude-cli done", config.AgentConfig{Name: "a", Provider: "claude-cli"}, addStepDone},
		{"bearer done", config.AgentConfig{Name: "a", Provider: "bearer", URL: "u", Model: "m", APIKey: "k"}, addStepDone},
	}
	for _, tc := range cases {
		if got := firstMissingStep(tc.ac); got != tc.want {
			t.Errorf("%s: firstMissingStep = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTopupAddAgentPrompt(t *testing.T) {
	for _, step := range []addAgentStep{addStepName, addStepURL, addStepModel, addStepProvider, addStepRunCmd, addStepAPIKey, addStepAWSRegion, addStepLimits, addStepPrompt} {
		p := addAgentPrompt(step, config.AgentConfig{Model: "no-such-model-9f3a"})
		if p == "" {
			t.Errorf("step %v: empty prompt", step)
		}
	}
	// unknown step → empty.
	if got := addAgentPrompt(addAgentStep(9999), config.AgentConfig{}); got != "" {
		t.Fatalf("unknown step: %q", got)
	}
}

func TestTopupFindMCPServer(t *testing.T) {
	servers := []config.MCPServerConfig{{Name: "Alpha"}, {Name: "beta"}}
	if s, ok := findMCPServer(servers, "alpha"); !ok || s.Name != "Alpha" {
		t.Fatalf("case-insensitive hit: %+v %v", s, ok)
	}
	if _, ok := findMCPServer(servers, "gamma"); ok {
		t.Fatal("miss must report false")
	}
	if _, ok := findMCPServer(nil, "alpha"); ok {
		t.Fatal("empty list must miss")
	}
}

func TestTopupMCPMergeExisting(t *testing.T) {
	existing := config.MCPServerConfig{
		Name: "keep", URL: "http://old", Transport: "http", Auth: "bearer",
		APIKey: "old-key", Timeout: "5s", Command: "old-cmd", Args: []string{"a"},
	}
	overrides := config.MCPServerConfig{
		URL: "http://new", Transport: "stdio", Auth: "token_cmd", TokenCmd: "tok",
		ConnectTimeout: "2s", Command: "new-cmd", Args: []string{"x", "y"},
	}
	got := mcpMergeExisting(existing, overrides)
	if got.Name != "keep" {
		t.Fatalf("name must be preserved: %q", got.Name)
	}
	if got.URL != "http://new" || got.Transport != "stdio" || got.Auth != "token_cmd" ||
		got.TokenCmd != "tok" || got.ConnectTimeout != "2s" || got.Command != "new-cmd" ||
		len(got.Args) != 2 {
		t.Fatalf("overrides not applied: %+v", got)
	}
	if got.APIKey != "old-key" || got.Timeout != "5s" {
		t.Fatalf("unset override fields must keep existing: %+v", got)
	}

	// empty overrides → identity (except the name re-assert).
	if got := mcpMergeExisting(existing, config.MCPServerConfig{}); got.URL != existing.URL || got.Command != existing.Command {
		t.Fatalf("identity merge: %+v", got)
	}
}

func TestTopupMCPNextEditStep(t *testing.T) {
	http := config.MCPServerConfig{Transport: "http"}
	stdio := config.MCPServerConfig{Transport: "stdio"}

	if got := mcpNextEditStep(mcpStepName, http); got != mcpStepTransport {
		t.Errorf("name -> %v", got)
	}
	if got := mcpNextEditStep(mcpStepTransport, http); got != mcpStepURL {
		t.Errorf("http transport -> %v", got)
	}
	if got := mcpNextEditStep(mcpStepTransport, stdio); got != mcpStepCommand {
		t.Errorf("stdio transport -> %v", got)
	}
	if got := mcpNextEditStep(mcpStepURL, http); got != mcpStepAuth {
		t.Errorf("url -> %v", got)
	}
	if got := mcpNextEditStep(mcpStepCommand, stdio); got != mcpStepAuth {
		t.Errorf("command -> %v", got)
	}
	bearer := config.MCPServerConfig{Auth: "bearer"}
	if got := mcpNextEditStep(mcpStepAuth, bearer); got != mcpStepAPIKey {
		t.Errorf("bearer -> %v", got)
	}
	tokenCmd := config.MCPServerConfig{Auth: "token_cmd"}
	if got := mcpNextEditStep(mcpStepAuth, tokenCmd); got != mcpStepTokenCmd {
		t.Errorf("token_cmd -> %v", got)
	}
	if got := mcpNextEditStep(mcpStepAuth, http); got != mcpStepDone {
		t.Errorf("no auth -> %v", got)
	}
	if got := mcpNextEditStep(mcpStepDone, http); got != mcpStepDone {
		t.Errorf("done stays: %v", got)
	}
	if got := mcpNextEditStep(mcpStepAPIKey, http); got != mcpStepDone {
		t.Errorf("api key -> %v", got)
	}
}

func TestTopupMCPStepValue(t *testing.T) {
	sc := config.MCPServerConfig{
		Name: "s", Transport: "", URL: "u", Command: "c", Auth: "",
		APIKey: "k", TokenCmd: "t",
	}
	// empty transport/auth substitute the prompt defaults so commit round-trips.
	if got := mcpStepValue(mcpStepTransport, sc); got != "http" {
		t.Errorf("transport default: %q", got)
	}
	if got := mcpStepValue(mcpStepAuth, sc); got != "none" {
		t.Errorf("auth default: %q", got)
	}
	sc.Transport, sc.Auth = "stdio", "bearer"
	if got := mcpStepValue(mcpStepTransport, sc); got != "stdio" {
		t.Errorf("transport: %q", got)
	}
	if got := mcpStepValue(mcpStepAuth, sc); got != "bearer" {
		t.Errorf("auth: %q", got)
	}
	if got := mcpStepValue(mcpStepName, sc); got != "s" {
		t.Errorf("name: %q", got)
	}
	if got := mcpStepValue(mcpStepURL, sc); got != "u" {
		t.Errorf("url: %q", got)
	}
	if got := mcpStepValue(mcpStepCommand, sc); got != "c" {
		t.Errorf("command: %q", got)
	}
	if got := mcpStepValue(mcpStepAPIKey, sc); got != "k" {
		t.Errorf("api key: %q", got)
	}
	if got := mcpStepValue(mcpStepTokenCmd, sc); got != "t" {
		t.Errorf("token cmd: %q", got)
	}
	if got := mcpStepValue(mcpStepDone, sc); got != "" {
		t.Errorf("unknown step: %q", got)
	}
}

func TestTopupInitWizardPredicates(t *testing.T) {
	urlNeeds := map[string]bool{"local": true, "bedrock": true, "bearer": true, "claude-cli": false, "aider-cli": false, "subprocess": false}
	for provider, want := range urlNeeds {
		if got := initWizardNeedsURL(provider); got != want {
			t.Errorf("needsURL(%q) = %v, want %v", provider, got, want)
		}
	}
	if !initWizardNeedsModel("local") || initWizardNeedsModel("claude-cli") {
		t.Error("needsModel")
	}
	if !initWizardNeedsAuth("bearer") || initWizardNeedsAuth("local") || initWizardNeedsAuth("claude-cli") {
		t.Error("needsAuth")
	}
	if !initWizardNeedsAWSRegion("bedrock") || initWizardNeedsAWSRegion("local") {
		t.Error("needsAWSRegion")
	}
	if !initWizardNeedsChatPath("bearer") || initWizardNeedsChatPath("local") {
		t.Error("needsChatPath")
	}
}

func TestTopupParseSwitchInlineArgs(t *testing.T) {
	if name, role := parseSwitchInlineArgs("alice escalation"); name != "alice" || role != "escalation" {
		t.Fatalf("two words: %q %q", name, role)
	}
	if name, role := parseSwitchInlineArgs("bob"); name != "bob" || role != "" {
		t.Fatalf("one word: %q %q", name, role)
	}
	if name, role := parseSwitchInlineArgs("  carl   primary  "); name != "carl" || role != "primary" {
		t.Fatalf("whitespace: %q %q", name, role)
	}
	if name, _ := parseSwitchInlineArgs(""); name != "" {
		t.Fatalf("empty: %q", name)
	}
}

func TestTopupSwitchAgentPrompt(t *testing.T) {
	p := switchAgentPrompt(switchStepName, []string{"a", "b"})
	if p == "" {
		t.Fatal("empty prompt")
	}
	if names := switchAgentPrompt(switchStepRole, []string{"a"}); names == "" {
		t.Fatal("role prompt empty")
	}
}
