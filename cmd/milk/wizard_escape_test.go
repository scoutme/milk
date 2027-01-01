package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/scoutme/milk/internal/config"
)

// A slash command typed at a wizard question runs, instead of being refused
// as an answer with no visible way out.
func TestSwitchAgentWizard_SlashCommandLeavesIt(t *testing.T) {
	m := newTestModelForTokenVelocity(t)
	m.st.cfg.Agents = []config.AgentConfig{{Name: "claude", Provider: "claude-cli"}}
	m, _ = m.startSwitchAgent("claude")
	if m.pendingSwitch == nil {
		t.Fatal("the role question should be open")
	}
	m.ta.SetValue("/workflow list")
	nm, _ := m.handleSwitchAgentKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	got := nm.(model)
	if got.pendingSwitch != nil {
		t.Fatal("the role question is still open")
	}
	if out := got.transcript.String(); !strings.Contains(out, "available workflows") || strings.Contains(out, "unknown role") {
		t.Fatalf("the command did not run:\n%s", out)
	}
}

func TestAgentLine_KeySource(t *testing.T) {
	t.Setenv("MILK_TEST_SET", "x")
	for want, ac := range map[string]config.AgentConfig{
		"key from token_cmd":            {Name: "a", Provider: "bearer", TokenCmd: "echo k"},
		"key from $MILK_TEST_SET":       {Name: "a", Provider: "bearer", APIKeyEnv: "MILK_TEST_SET"},
		"$MILK_TEST_MISSING is not set": {Name: "a", Provider: "bearer", APIKeyEnv: "MILK_TEST_MISSING"},
		"key NOT set":                   {Name: "a", Provider: "bearer"},
	} {
		if got := agentLine("primary", ac); !strings.Contains(got, want) {
			t.Errorf("want %q in:\n%s", want, got)
		}
	}
}

func TestInitWizardWithConfigured_LocalServerListedOnce(t *testing.T) {
	got := initWizardWithConfigured(
		[]initWizardFinding{{Name: "ollama", URL: "http://localhost:11434/", Detail: "already set up"}},
		[]initWizardFinding{{Name: "ollama", Provider: "local", URL: "http://localhost:11434", Detail: "running on :11434"}})
	if len(got) != 1 || got[0].Detail != "already set up · running on :11434" {
		t.Fatalf("got %+v", got)
	}
}

// Keys typed while the designer waits are its answer; a command is not.
func TestDesignerQuestions_CommandIsNotAnAnswer(t *testing.T) {
	m, _ := runningWorkflowModel(t)
	answers := make(chan string, 1)
	m.pendingWorkflowQuestions = "Q1?"
	m.workflowAnswersCh = answers
	m.ta = buildTextarea()
	m.ta.SetValue("/workflow cancel")
	newM, _ := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	nm := newM.(model)
	if len(answers) != 0 {
		t.Fatalf("the command was sent as the answer: %q", <-answers)
	}
	if nm.pendingWorkflowQuestions != "" || !nm.workflowCancelled {
		t.Errorf("cancel must stop the run and drop its question: pending=%q cancelled=%v", nm.pendingWorkflowQuestions, nm.workflowCancelled)
	}
}

// Choosing a new primary must not replace the escalation agent by default.
func TestInitWizardKeepsEscalation(t *testing.T) {
	st := &initWizardState{found: []initWizardFinding{{Name: "mimo", Agent: &config.AgentConfig{Name: "mimo"}, Escalation: "mimo"}}}
	st.primary.Name = "deepseek"
	if !initWizardKeepsEscalation(st) {
		t.Error("the configured escalation must be kept")
	}
	st.primary.Name = "mimo"
	if initWizardKeepsEscalation(st) {
		t.Error("an agent cannot be its own escalation: ask")
	}
	st.primary.Name, st.rebuild = "deepseek", true
	if initWizardKeepsEscalation(st) {
		t.Error("a rebuild starts from nothing: ask")
	}
}

// The init wizard's open-config step: the config is already saved there, so
// a slash command runs without "cancelled", and anything that is not a
// yes/no answer becomes the first chat message. Both forwards clear the
// wizard.
func TestInitWizard_OpenConfigForwardsNonAnswers(t *testing.T) {
	m := newTestModelForTokenVelocity(t)
	m.pendingInit = &initWizardState{step: initStepOpenConfig}
	m.ta.SetValue("/workflow list")
	nm, _ := m.handleInitWizardKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	got := nm.(model)
	if got.pendingInit != nil {
		t.Fatal("the wizard should be closed after a slash command")
	}
	if out := got.transcript.String(); strings.Contains(out, "cancelled") || !strings.Contains(out, "available workflows") {
		t.Fatalf("the command did not run:\n%s", out)
	}

	m = newTestModelForTokenVelocity(t)
	m.pendingInit = &initWizardState{step: initStepOpenConfig}
	m.ta.SetValue("yess")
	nm, _ = m.handleInitWizardKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	got = nm.(model)
	if got.pendingInit != nil {
		t.Fatal("the wizard should be closed after the final answer")
	}
	if out := got.transcript.String(); !strings.Contains(out, "yess") || strings.Contains(out, "cancelled") {
		t.Fatalf("the answer was not forwarded as the first message:\n%s", out)
	}
}

// token_cmd together with a SET api_key_env: the env var is what gets used,
// so it is what gets reported — token_cmd stays silent (documented
// precedence).
func TestAgentLine_CombinedKeySources(t *testing.T) {
	t.Setenv("MILK_TEST_SET", "x")
	got := agentLine("primary", config.AgentConfig{Name: "a", Provider: "bearer", APIKeyEnv: "MILK_TEST_SET", TokenCmd: "echo k"})
	if !strings.Contains(got, "key from $MILK_TEST_SET") || strings.Contains(got, "token_cmd") {
		t.Errorf("combined key sources:\n%s", got)
	}
}
