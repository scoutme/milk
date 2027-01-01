package main

// The wizard understands service names, reuses exported keys wherever the
// service was chosen, offers the agents already configured, and refuses an
// address that is not one.

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func TestInitWizard_MistralByNameUsesExportedKey(t *testing.T) {
	for name, answers := range map[string][]string{
		"provider step": {"mistral"},
		"URL step":      {"2", "Mistral"},
		"typed URL":     {"2", "https://api.mistral.ai/v1"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
			t.Setenv("MISTRAL_API_KEY", "test-key-not-real-123")
			stubWizardModels(t, nil, errors.New("no server"))
			st, _ := initWizardStart("")
			for _, a := range answers {
				initWizardApply(st, a, localWizardOpts(0))
			}
			if st.step != initStepModel || st.primary.URL != "https://api.mistral.ai" || st.primary.APIKeyEnv != "MISTRAL_API_KEY" {
				t.Fatalf("step %v, primary %+v: want the model question with the exported key wired", st.step, st.primary)
			}
			initWizardApply(st, "mistral-small-latest", localWizardOpts(0))
			if st.step != initStepEscalation {
				t.Errorf("step = %v, want the key question skipped", st.step)
			}
		})
	}
}

func TestInitWizard_NamedServiceWithoutKeyAsksForIt(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	t.Setenv("MISTRAL_API_KEY", "")
	stubWizardModels(t, nil, errors.New("no server"))
	st, _ := initWizardStart("")
	initWizardApply(st, "mistral", localWizardOpts(0))
	res := initWizardApply(st, "", localWizardOpts(0)) // suggested model
	if st.step != initStepAuth || !strings.Contains(res.Prompt, "console.mistral.ai") {
		t.Errorf("step = %v, prompt = %q, want the key question with where to get one", st.step, res.Prompt)
	}
}

func TestInitWizard_LocalServerAndAiderByName(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	stubWizardModels(t, []string{"qwen3"}, nil)
	st, _ := initWizardStart("")
	res := initWizardApply(st, "lm studio", localWizardOpts(0))
	if st.primary.Provider != "local" || st.primary.URL != "http://localhost:1234" || !strings.Contains(res.Prompt, "qwen3") {
		t.Errorf("primary %+v, prompt %q: want LM Studio with its models listed", st.primary, res.Prompt)
	}
	st, _ = initWizardStart("")
	initWizardApply(st, "aider", localWizardOpts(0)) // the word the menu tells the user to type
	if st.primary.Provider != "aider-cli" {
		t.Errorf("provider = %q, want aider-cli", st.primary.Provider)
	}
}

func TestInitWizard_RejectsNonAddress(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	stubWizardModels(t, nil, errors.New("no server"))
	for _, bad := range []string{"notaservice", "localhost:8080", "ftp://x", "https://", "9"} {
		st, _ := initWizardStart("")
		initWizardApply(st, "2", localWizardOpts(0))
		res := initWizardApply(st, bad, localWizardOpts(0))
		if st.step != initStepURL || !strings.Contains(res.Output, "http") {
			t.Errorf("%q: step = %v, output = %q, want a re-prompt explaining the address", bad, st.step, res.Output)
		}
	}
}

func TestInitWizardDiscover_FindsMistralAndMiMo(t *testing.T) {
	stubWizardModels(t, nil, errors.New("no server"))
	for _, k := range initWizardKeySources {
		t.Setenv(k.Env, "test-key-not-real-123") // every key at once: none may be dropped
	}
	got := map[string]bool{}
	for _, f := range initWizardDiscover() {
		got[f.KeyEnv] = true
	}
	for _, k := range initWizardKeySources {
		if !got[k.Env] {
			t.Errorf("%s not offered", k.Env)
		}
	}
	if !got["MISTRAL_API_KEY"] || !got["MIMO_API_KEY"] {
		t.Errorf("found %v, want Mistral and MiMo", got)
	}
}

func TestInitWizard_ConfiguredAgentKeepsItsSettings(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	t.Setenv("MISTRAL_API_KEY", "test-key-not-real-123")
	if err := config.Save(config.Config{
		Agent: "mistral", EscalationAgent: "mimo",
		Agents: []config.AgentConfig{
			{Name: "mimo", Provider: "bearer", URL: "https://api.xiaomimimo.com", Model: "mimo-v2.6-flash"},
			{Name: "mistral", Provider: "bearer", URL: "https://api.mistral.ai", Model: "mistral-small-latest", TokenCmd: "print-token"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	stubWizardModels(t, nil, errors.New("no server"))
	stubWizardDiscovery(t, []initWizardFinding{{Name: "mistral", Label: "Mistral", Provider: "bearer",
		URL: "https://api.mistral.ai", KeyEnv: "MISTRAL_API_KEY"}}, claudeAuthState{})
	initWizardConfiguredFn = initWizardConfigured // the real scan; the stub's cleanup restores it

	st, _ := initWizardStart("")
	if len(st.found) != 2 || st.found[0].Name != "mistral" || st.found[0].Agent == nil {
		t.Fatalf("found = %+v, want the current primary first and its key not repeated", st.found)
	}
	st.scope = "global"
	opts := localWizardOpts(2)
	initWizardApply(st, "", opts)        // the current primary
	initWizardApply(st, "", opts)        // its model
	res := initWizardApply(st, "", opts) // no key, no escalation question → tuning → commit
	if res.Committed == nil {
		t.Fatalf("step = %v, result = %+v, want the config committed", st.step, res)
	}
	a := res.Committed.ActiveAgent()
	if a.TokenCmd != "print-token" || a.Model != "mistral-small-latest" || res.Committed.EscalationAgent != "mimo" {
		t.Errorf("agent = %+v, escalation = %q, want both kept", a, res.Committed.EscalationAgent)
	}
}

func TestInitWizard_ListsTheServicesOwnModels(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	t.Setenv("MISTRAL_API_KEY", "test-key-not-real-123")
	stubWizardModels(t, nil, errors.New("no server"))
	initWizardAgentModelsFn = func(_ context.Context, ac config.AgentConfig, prefer string) ([]string, error) {
		if ac.APIKeyEnv != "MISTRAL_API_KEY" || prefer != "mistral-small-latest" {
			t.Errorf("asked with %+v, prefer %q", ac, prefer)
		}
		return []string{"mistral-small-latest", "mistral-large-4", "mistral-large-2512", "codestral-2508"}, nil
	}
	for typed, want := range map[string]string{"": "mistral-small-latest", "2": "mistral-large-4", "codes": "codestral-2508", "my-finetune": "my-finetune"} {
		st, _ := initWizardStart("")
		res := initWizardApply(st, "mistral", localWizardOpts(0))
		if !strings.Contains(res.Prompt, "4) codestral-2508") || strings.Contains(res.Prompt, "qwen") {
			t.Fatalf("prompt = %q, want Mistral's own models", res.Prompt)
		}
		initWizardApply(st, typed, localWizardOpts(0))
		if st.primary.Model != want {
			t.Errorf("%q → %q, want %q", typed, st.primary.Model, want)
		}
	}
	st, _ := initWizardStart("")
	initWizardApply(st, "mistral", localWizardOpts(0))
	res := initWizardApply(st, "LARGE", localWizardOpts(0))
	if st.step != initStepModel || !strings.Contains(res.Prompt, "2) mistral-large-2512") || strings.Contains(res.Prompt, "codestral") {
		t.Errorf("prompt = %q, want only the two matches", res.Prompt)
	}
	initWizardApply(st, "2", localWizardOpts(0))
	if st.primary.Model != "mistral-large-2512" {
		t.Errorf("model = %q after the search", st.primary.Model)
	}
}

func TestInitWizard_SaysWhenTheKeyIsRejected(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	t.Setenv("MISTRAL_API_KEY", "test-key-not-real-123")
	stubWizardModels(t, nil, errors.New("no server"))
	initWizardAgentModelsFn = func(context.Context, config.AgentConfig, string) ([]string, error) {
		return nil, errors.New("models list: HTTP 401")
	}
	st, _ := initWizardStart("")
	res := initWizardApply(st, "mistral", localWizardOpts(0))
	if !strings.Contains(res.Output, "rejected your key") || strings.Contains(res.Prompt, "qwen") {
		t.Errorf("output %q prompt %q", res.Output, res.Prompt)
	}
}

// A pick number is read against the list being shown — the narrowed one
// after a search. Out of range it must re-ask: it used to fall through as a
// model name, and then as a substring search key ("7" would match any model
// containing "7").
func TestInitWizard_ModelPickOutOfRange(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	t.Setenv("MISTRAL_API_KEY", "test-key-not-real-123")
	stubWizardModels(t, nil, errors.New("no server"))
	initWizardAgentModelsFn = func(_ context.Context, ac config.AgentConfig, prefer string) ([]string, error) {
		return []string{"mistral-small-latest", "mistral-large-4", "mistral-large-2512", "codestral-2508"}, nil
	}
	st, _ := initWizardStart("")
	initWizardApply(st, "mistral", localWizardOpts(0))
	res := initWizardApply(st, "7", localWizardOpts(0))
	if st.primary.Model != "" || !strings.Contains(res.Output, "no such choice") || res.Prompt == "" {
		t.Fatalf("model = %q, output = %q, want a re-ask", st.primary.Model, res.Output)
	}
	// Narrow first ("large" → 2 hits), then the numbering is the narrowed
	// list's: 2 = mistral-large-2512 (the full list's 2 is mistral-large-4).
	initWizardApply(st, "large", localWizardOpts(0))
	res = initWizardApply(st, "2", localWizardOpts(0))
	if st.primary.Model != "mistral-large-2512" {
		t.Errorf("model = %q after narrowing, want mistral-large-2512 (prompt was %q)", st.primary.Model, res.Prompt)
	}
}
