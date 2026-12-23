package main

// Coverage for the agent-add wizard's model layer (wizards.go) — top-up
// wave. Models are built on the mvState fixture (sandboxed home + cwd,
// canned config), answers go through the textarea + Enter, exactly like
// agenttool_wizard_test.go does for the tool wizard.

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/scoutme/milk/internal/config"
)

func keyEnter() tea.KeyPressMsg  { return tea.KeyPressMsg{Code: tea.KeyEnter} }
func keyEscape() tea.KeyPressMsg { return tea.KeyPressMsg{Code: tea.KeyEscape} }

// wizModel is the fixture for the /agent add and /mcp add wizards.
func wizModel(t *testing.T) model {
	t.Helper()
	return model{
		transcript: &strings.Builder{},
		st:         mvState(t),
		ta:         textarea.New(),
	}
}

// wizEnter sets the textarea answer and presses Enter.
func wizAgentEnter(t *testing.T, m model, answer string) model {
	t.Helper()
	m.ta.SetValue(answer)
	nm, _ := m.handleAddAgentKey(keyEnter())
	out, ok := nm.(model)
	if !ok {
		t.Fatalf("handleAddAgentKey returned %T, want model", nm)
	}
	return out
}

func TestTopupStartAddAgent(t *testing.T) {
	// fully specified → committed immediately, no wizard.
	m := wizModel(t)
	m = m.startAddAgent("name=inline1 provider=openai url=http://x/v1 model=m1")
	if m.pendingAdd != nil {
		t.Fatal("complete inline must not open the wizard")
	}
	if !strings.Contains(m.transcript.String(), "added agent") {
		t.Fatalf("commit line missing:\n%s", m.transcript.String())
	}
	if !strings.Contains(m.transcript.String(), "use /agent switch") {
		t.Fatalf("non-first hint missing:\n%s", m.transcript.String())
	}

	// claude-cli needs no url/model → also commits inline (bin default shown).
	m = wizModel(t)
	m = m.startAddAgent("name=cc1 provider=claude-cli")
	if m.pendingAdd != nil {
		t.Fatal("complete claude-cli inline must commit")
	}
	if !strings.Contains(m.transcript.String(), "bin=claude") {
		t.Fatalf("default bin missing:\n%s", m.transcript.String())
	}

	// incomplete → wizard opens at the first missing field.
	m = wizModel(t)
	m = m.startAddAgent("provider=openai url=http://x/v1")
	if m.pendingAdd == nil {
		t.Fatal("incomplete inline must open the wizard")
	}
	if m.pendingAdd.step != addStepName {
		t.Fatalf("first missing step = %v, want name", m.pendingAdd.step)
	}
	if !strings.Contains(m.transcript.String(), "name:") {
		t.Fatalf("prompt missing:\n%s", m.transcript.String())
	}
}

func TestTopupHandleAddAgentKeyFullWalk(t *testing.T) {
	// empty name → required re-prompt.
	m := wizModel(t)
	m = m.startAddAgent("")
	if m.pendingAdd == nil || m.pendingAdd.step != addStepName {
		t.Fatalf("wizard state: %+v", m.pendingAdd)
	}
	m = wizAgentEnter(t, m, "")
	if m.pendingAdd == nil || m.pendingAdd.step != addStepName {
		t.Fatal("blank name must re-prompt")
	}
	if !strings.Contains(m.transcript.String(), "name is required") {
		t.Fatalf("required note missing:\n%s", m.transcript.String())
	}

	// name → provider (empty = local) → url required → run_cmd injected for local.
	m = wizAgentEnter(t, m, "wiz1")
	if m.pendingAdd.step != addStepProvider {
		t.Fatalf("step after name = %v", m.pendingAdd.step)
	}
	// Blank provider does NOT skip to the next field: firstMissingStep still
	// sees an empty Provider and re-asks (documented as-is — the prompt says
	// "enter to skip" but the skip only works for a typed value).
	m = wizAgentEnter(t, m, "")
	if m.pendingAdd.step != addStepProvider {
		t.Fatalf("blank provider must re-ask, got %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "local")
	if m.pendingAdd.step != addStepURL {
		t.Fatalf("step after provider = %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "")
	if m.pendingAdd.step != addStepURL || !strings.Contains(m.transcript.String(), "url is required") {
		t.Fatalf("blank url must re-prompt: step=%v\n%s", m.pendingAdd.step, m.transcript.String())
	}
	m = wizAgentEnter(t, m, "http://127.0.0.1:8080")
	if m.pendingAdd.step != addStepRunCmd {
		t.Fatalf("local provider must inject run_cmd, got %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "") // run_cmd skipped
	if m.pendingAdd.step != addStepModel {
		t.Fatalf("step after run_cmd = %v", m.pendingAdd.step)
	}

	// model → limits (numeric answer) → prompt (file= form) → commit.
	m = wizAgentEnter(t, m, "")
	if !strings.Contains(m.transcript.String(), "model is required") {
		t.Fatal("blank model must re-prompt")
	}
	m = wizAgentEnter(t, m, "m1")
	if m.pendingAdd.step != addStepLimits {
		t.Fatalf("step after model = %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "4096")
	if m.pendingAdd.ac.ContextWindowTokens != 4096 {
		t.Fatalf("limits: %+v", m.pendingAdd.ac)
	}
	if m.pendingAdd.step != addStepPrompt {
		t.Fatalf("step after limits = %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "file=/tmp/behaviour.md")
	// commit ran on that same Enter: wizard closed, agent present, confirmation printed.
	if m.pendingAdd != nil {
		t.Fatalf("wizard must close after the last step: %+v", m.pendingAdd)
	}
	if !strings.Contains(m.transcript.String(), "added agent wiz1") {
		t.Fatalf("commit line missing:\n%s", m.transcript.String())
	}
	var found *config.AgentConfig
	for i := range m.st.cfg.Agents {
		if m.st.cfg.Agents[i].Name == "wiz1" {
			found = &m.st.cfg.Agents[i]
		}
	}
	if found == nil {
		t.Fatalf("agent not saved: %+v", m.st.cfg.Agents)
	}
	if found.ContextWindowTokens != 4096 || found.PromptFile != "/tmp/behaviour.md" || found.URL == "" {
		t.Fatalf("saved agent: %+v", found)
	}
}

func TestTopupHandleAddAgentKeyBearerAndBedrock(t *testing.T) {
	// bearer: model → api_key step → limits skipped-lookup → plain prompt → commit.
	m := wizModel(t)
	m = m.startAddAgent("")
	m = wizAgentEnter(t, m, "bear1")
	m = wizAgentEnter(t, m, "bearer")
	if m.pendingAdd.step != addStepURL {
		t.Fatalf("bearer url step = %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "https://openrouter.ai/api/v1")
	m = wizAgentEnter(t, m, "openai/gpt-4o")
	if m.pendingAdd.step != addStepAPIKey {
		t.Fatalf("bearer must ask api_key, got %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "sk-test")
	if m.pendingAdd.step != addStepLimits {
		t.Fatalf("step after api key = %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "") // blank limits: models.dev miss → skip
	if m.pendingAdd.step != addStepPrompt {
		t.Fatalf("step after blank limits = %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "be nice")
	// that Enter commits: wizard closes and the prompt lands on the saved agent.
	if m.pendingAdd != nil || !strings.Contains(m.transcript.String(), "added agent bear1") {
		t.Fatalf("commit: wizard=%v\n%s", m.pendingAdd, m.transcript.String())
	}
	var bear *config.AgentConfig
	for i := range m.st.cfg.Agents {
		if m.st.cfg.Agents[i].Name == "bear1" {
			bear = &m.st.cfg.Agents[i]
		}
	}
	if bear == nil || bear.Prompt != "be nice" || bear.APIKey != "sk-test" {
		t.Fatalf("saved bearer agent: %+v", bear)
	}

	// bedrock: api_key skipped, aws_region asked instead.
	m = wizModel(t)
	m = m.startAddAgent("")
	m = wizAgentEnter(t, m, "br1")
	m = wizAgentEnter(t, m, "bedrock")
	m = wizAgentEnter(t, m, "https://bedrock-runtime.us-east-1.amazonaws.com")
	m = wizAgentEnter(t, m, "arn:aws:bedrock:us-east-1:1:model")
	if m.pendingAdd.step != addStepAWSRegion {
		t.Fatalf("bedrock must ask aws_region, got %v", m.pendingAdd.step)
	}
	m = wizAgentEnter(t, m, "us-east-1")
	if m.pendingAdd.ac.AWSRegion != "us-east-1" {
		t.Fatalf("region: %+v", m.pendingAdd.ac)
	}
	// walk the optional steps out.
	m = wizAgentEnter(t, m, "")
	m = wizAgentEnter(t, m, "")
	if m.pendingAdd != nil || !strings.Contains(m.transcript.String(), "added agent br1") {
		t.Fatalf("commit: wizard=%v\n%s", m.pendingAdd, m.transcript.String())
	}
}

func TestTopupHandleAddAgentKeyCancelAndCollision(t *testing.T) {
	// esc cancels the wizard.
	m := wizModel(t)
	m = m.startAddAgent("")
	nm, _ := m.handleAddAgentKey(keyEscape())
	m = nm.(model)
	if m.pendingAdd != nil {
		t.Fatal("esc must close the wizard")
	}
	if !strings.Contains(m.transcript.String(), "cancelled") {
		t.Fatalf("cancel note missing:\n%s", m.transcript.String())
	}

	// colliding name → refused, config untouched.
	m = wizModel(t)
	before := len(m.st.cfg.Agents)
	m = m.startAddAgent("name=local provider=openai url=http://x/v1 model=m")
	if !strings.Contains(m.transcript.String(), "already exists") {
		t.Fatalf("collision message missing:\n%s", m.transcript.String())
	}
	if len(m.st.cfg.Agents) != before {
		t.Fatalf("collision must not append: %+v", m.st.cfg.Agents)
	}
}

func TestTopupCommitAddAgentFirstBecomesPrimary(t *testing.T) {
	// empty agent list → the new agent activates as primary (rebuild path).
	m := wizModel(t)
	m.st.cfg.Agents = nil
	m.st.cfg.Agent = ""
	m = m.startAddAgent("name=solo provider=openai url=http://x/v1 model=m")
	if m.pendingAdd != nil {
		t.Fatal("inline must commit")
	}
	if m.st.cfg.Agent != "solo" {
		t.Fatalf("first agent must become primary: %q", m.st.cfg.Agent)
	}
	if !m.hasInferenceAgent {
		t.Fatal("hasInferenceAgent must be set on commit")
	}
	if !strings.Contains(m.transcript.String(), "activated as the default provider") {
		t.Fatalf("activation note missing:\n%s", m.transcript.String())
	}
}
