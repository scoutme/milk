package main

// Coverage for the interactive `milk config init` CLI wizard (runInitWizard)
// — top-up wave. stdin is a scripted pipe, config root and cwd are
// throwaway, and every provider branch gets its own scripted run.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

// feedStdin makes os.Stdin deliver the given lines to the next reader.
func feedStdin(t *testing.T, lines ...string) {
	t.Helper()
	f, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(strings.Join(lines, "\n") + "\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
}

// wizardIsolate resets every flag the wizard reads, plus root/cwd/HOME.
func wizardIsolate(t *testing.T) {
	t.Helper()
	topupIsolate(t)
	oldEmpty, oldRebuild := flagEmpty, flagRebuild
	flagEmpty, flagRebuild = false, false
	t.Cleanup(func() { flagEmpty, flagRebuild = oldEmpty, oldRebuild })
	t.Setenv("HOME", t.TempDir())
}

func TestTopupRunInitWizardLocalFlow(t *testing.T) {
	wizardIsolate(t)
	flagLocal = true
	feedStdin(t, "", "1", "http://127.0.0.1:8080", "llama3", "y")
	if err := runInitWizard(); err != nil {
		t.Fatalf("local flow: %v", err)
	}
	_, _, merged, hasLocal, err := config.LoadWithLocal()
	if err != nil {
		t.Fatal(err)
	}
	if !hasLocal {
		t.Fatal("wizard must have written the local config")
	}
	if merged.Agent == "" {
		t.Fatal("wizard must set the primary agent name")
	}
	found := false
	for _, a := range merged.Agents {
		if a.Name == "local" && a.Provider == "local" && a.URL == "http://127.0.0.1:8080" && a.Model == "llama3" {
			found = true
		}
	}
	if !found {
		t.Fatalf("primary agent not merged: %+v", merged.Agents)
	}
}

func TestTopupRunInitWizardBedrock(t *testing.T) {
	wizardIsolate(t)
	flagGlobal = true
	feedStdin(t, "", "2", "https://bedrock-runtime.us-east-1.amazonaws.com", "arn:aws:bedrock:us-east-1:1:model", "us-east-1", "n")
	if err := runInitWizard(); err != nil {
		t.Fatalf("bedrock flow: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var got *config.AgentConfig
	for i := range cfg.Agents {
		if cfg.Agents[i].Provider == "bedrock" {
			got = &cfg.Agents[i]
		}
	}
	if got == nil {
		t.Fatalf("bedrock agent missing: %+v", cfg.Agents)
	}
	if got.AWSRegion != "us-east-1" || got.URL == "" || got.Model == "" {
		t.Fatalf("bedrock fields: %+v", got)
	}
}

func TestTopupRunInitWizardBearerGeneric(t *testing.T) {
	wizardIsolate(t)
	flagGlobal = true
	feedStdin(t, "", "3", "https://openrouter.ai/api/v1", "", "openai/gpt-4o", "sk-test", "y")
	if err := runInitWizard(); err != nil {
		t.Fatalf("bearer flow: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var got *config.AgentConfig
	for i := range cfg.Agents {
		if cfg.Agents[i].Provider == "bearer" {
			got = &cfg.Agents[i]
		}
	}
	if got == nil {
		t.Fatalf("bearer agent missing: %+v", cfg.Agents)
	}
	if got.APIKey != "sk-test" || got.Model != "openai/gpt-4o" {
		t.Fatalf("bearer fields: %+v", got)
	}
}

func TestTopupRunInitWizardCopilot(t *testing.T) {
	wizardIsolate(t)
	flagGlobal = true
	// url, chat path (default), model, blank api key → token_cmd default.
	feedStdin(t, "", "3", "https://api.githubcopilot.com", "", "claude-sonnet-4.6", "", "", "y")
	if err := runInitWizard(); err != nil {
		t.Fatalf("copilot flow: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var got *config.AgentConfig
	for i := range cfg.Agents {
		if isCopilotURL(cfg.Agents[i].URL) {
			got = &cfg.Agents[i]
		}
	}
	if got == nil {
		t.Fatalf("copilot agent missing: %+v", cfg.Agents)
	}
	if got.TokenCmd == "" {
		t.Fatalf("blank api key must fall back to token_cmd: %+v", got)
	}
	if got.Headers["Copilot-Integration-Id"] == "" {
		t.Fatalf("copilot headers not preset: %+v", got.Headers)
	}
	if got.ChatPath == "" {
		t.Fatalf("copilot chat path must be set: %+v", got)
	}
}

func TestTopupRunInitWizardAzure(t *testing.T) {
	wizardIsolate(t)
	flagGlobal = true
	// url (with deployment), deployment default, chat path default, api key.
	feedStdin(t, "", "3", "https://myproj.openai.azure.com/openai/deployments/gpt-4.1", "", "", "az-key", "y")
	if err := runInitWizard(); err != nil {
		t.Fatalf("azure flow: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var got *config.AgentConfig
	for i := range cfg.Agents {
		if isAzureURL(cfg.Agents[i].URL) {
			got = &cfg.Agents[i]
		}
	}
	if got == nil {
		t.Fatalf("azure agent missing: %+v", cfg.Agents)
	}
	if got.Headers["api-key"] != "az-key" {
		t.Fatalf("azure api-key header: %+v", got.Headers)
	}
	if got.Model == "" {
		t.Fatalf("deployment default not applied: %+v", got)
	}
}

func TestTopupRunInitWizardSubprocessAndCLI(t *testing.T) {
	wizardIsolate(t)
	flagGlobal = true
	// aider-cli: url + model, escalation declined.
	feedStdin(t, "", "5", "http://127.0.0.1:9000", "aider-model", "n")
	if err := runInitWizard(); err != nil {
		t.Fatalf("aider flow: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	var got *config.AgentConfig
	for i := range cfg.Agents {
		if cfg.Agents[i].Provider == "aider-cli" {
			got = &cfg.Agents[i]
		}
	}
	if got == nil || got.Model != "aider-model" {
		t.Fatalf("aider agent: %+v", cfg.Agents)
	}

	// claude-cli: nothing required.
	feedStdin(t, "", "4", "y")
	if err := runInitWizard(); err != nil {
		t.Fatalf("claude-cli flow: %v", err)
	}

	// invalid choice → local fallback, then the local asks.
	feedStdin(t, "", "9", "http://127.0.0.1:8081", "fallback-model", "n")
	if err := runInitWizard(); err != nil {
		t.Fatalf("fallback flow: %v", err)
	}
	cfg, err = config.Load()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, a := range cfg.Agents {
		if a.Model == "fallback-model" && a.Provider == "local" {
			found = true
		}
	}
	if !found {
		t.Fatalf("fallback local agent missing: %+v", cfg.Agents)
	}
}

func TestTopupRunInitWizardScopePromptAndFlags(t *testing.T) {
	wizardIsolate(t)
	// neither --local nor --global → the interactive scope prompt at the end
	// of the wizard (stdin supplies "n" → global).
	feedStdin(t, "", "1", "http://127.0.0.1:8080", "m1", "n", "n")
	if err := runInitWizard(); err != nil {
		t.Fatalf("scope-prompt flow: %v", err)
	}
	if _, err := config.Load(); err != nil {
		t.Fatal(err)
	}

	// --empty short-circuits into the minimal-config writer.
	flagEmpty = true
	cwd := topupIsolate(t)
	flagEmpty = true
	if err := runInitWizard(); err != nil {
		t.Fatalf("--empty: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cwd, ".milk", "config.json")); err != nil {
		t.Fatalf("--empty must write the local config: %v", err)
	}
}

func TestTopupRunInitWizardRebuild(t *testing.T) {
	wizardIsolate(t)
	flagRebuild, flagGlobal = true, true
	feedStdin(t, "fresh", "1", "http://127.0.0.1:8080", "rebuilt", "y")
	if err := runInitWizard(); err != nil {
		t.Fatalf("rebuild: %v", err)
	}
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Agents) == 0 || cfg.Agents[0].Model != "rebuilt" {
		t.Fatalf("rebuild must write from the answers alone: %+v", cfg.Agents)
	}
}

func TestTopupRunInitWizardCorruptConfig(t *testing.T) {
	wizardIsolate(t)
	flagGlobal = true
	root, err := config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, "config.json")

	// corrupt primary + valid backup → recovered path (note printed, save
	// proceeds — the recovered load clears the persist guard).
	if err := os.WriteFile(p, []byte(`{"agents": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p+".bak", []byte(`{"agent":"kept"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	feedStdin(t, "", "1", "http://127.0.0.1:8080", "m1", "y")
	if err := runInitWizard(); err != nil {
		t.Fatalf("recovered flow: %v", err)
	}

	// corrupt primary, no backup → hard error telling the user about --rebuild.
	wizardIsolate(t)
	flagGlobal = true
	root, err = config.Dir()
	if err != nil {
		t.Fatal(err)
	}
	p = filepath.Join(root, "config.json")
	if err := os.WriteFile(p, []byte(`{"agents": [`), 0o600); err != nil {
		t.Fatal(err)
	}
	os.Remove(p + ".bak")
	feedStdin(t, "", "1", "http://127.0.0.1:8080", "m1", "y")
	err = runInitWizard()
	if err == nil || !strings.Contains(err.Error(), "loading the existing config") {
		t.Fatalf("expected load error, got %v", err)
	}
}
