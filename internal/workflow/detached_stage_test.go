package workflow

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The detached stage's YAML shape is the contract authors write against
// (ADR-0114): a `detached:` block with no `kind:` at all.

const detachedYAML = `name: teammate-demo
stages:
  - id: teammate
    detached:
      prompt: "Investigate {{.task}}"
      agent: mimo-local
      budget_turns: 8
      timeout: 45s
  - id: wrap
    kind: agent_turn
    role: designer
    prompt: "Teammate said: {{.teammate_out}}"
    save_as: wrap_out
`

func TestDetachedStage_YAMLShorthandParses(t *testing.T) {
	var def Definition
	if err := yaml.Unmarshal([]byte(detachedYAML), &def); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	st := def.Stages[0]
	if st.Kind != StageKindDetached {
		t.Errorf("Kind = %q, want %q (implied by the detached block)", st.Kind, StageKindDetached)
	}
	if st.Detached == nil {
		t.Fatal("Detached = nil")
	}
	if st.Detached.Prompt != "Investigate {{.task}}" {
		t.Errorf("Prompt = %q", st.Detached.Prompt)
	}
	if st.Detached.Agent != "mimo-local" {
		t.Errorf("Agent = %q", st.Detached.Agent)
	}
	if st.Detached.BudgetTurns != 8 {
		t.Errorf("BudgetTurns = %d, want 8", st.Detached.BudgetTurns)
	}
	if st.Detached.Timeout != "45s" {
		t.Errorf("Timeout = %q, want %q", st.Detached.Timeout, "45s")
	}
	if err := def.Stages[1].validate(def.Name, validateCtx{}); err != nil {
		t.Errorf("second stage validate: %v", err)
	}
}

func TestDetachedStage_JSONShorthandParses(t *testing.T) {
	body := `{"name":"j","stages":[{"id":"t","detached":{"prompt":"go","budget_turns":3}}]}`
	var def Definition
	if err := json.Unmarshal([]byte(body), &def); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	st := def.Stages[0]
	if st.Kind != StageKindDetached || st.Detached == nil || st.Detached.BudgetTurns != 3 {
		t.Errorf("stage = %+v", st)
	}
}

func TestDetachedStage_ExplicitKindAlsoParses(t *testing.T) {
	body := `{"name":"j","stages":[{"id":"t","kind":"detached","detached":{"prompt":"go"}}]}`
	var def Definition
	if err := json.Unmarshal([]byte(body), &def); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if err := def.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if def.Stages[0].Kind != StageKindDetached {
		t.Errorf("Kind = %q", def.Stages[0].Kind)
	}
}

func TestDetachedStage_Validation(t *testing.T) {
	cases := []struct {
		name    string
		stage   Stage
		wantErr string
	}{
		{
			name:    "missing detached block",
			stage:   Stage{ID: "t", Kind: StageKindDetached},
			wantErr: "missing detached block",
		},
		{
			name:    "missing prompt",
			stage:   Stage{ID: "t", Kind: StageKindDetached, Detached: &DetachedSpec{Agent: "x"}},
			wantErr: "missing detached.prompt",
		},
		{
			name:    "role rejected",
			stage:   Stage{ID: "t", Kind: StageKindDetached, Role: "designer", Detached: &DetachedSpec{Prompt: "go"}},
			wantErr: "role is not used",
		},
		{
			name:    "verdict rejected",
			stage:   Stage{ID: "t", Kind: StageKindDetached, Detached: &DetachedSpec{Prompt: "go"}, Verdict: map[string]VerdictRule{"ok": {Action: "break"}}},
			wantErr: "verdict is not supported",
		},
		{
			name:    "negative budget",
			stage:   Stage{ID: "t", Kind: StageKindDetached, Detached: &DetachedSpec{Prompt: "go", BudgetTurns: -1}},
			wantErr: "budget_turns must be >= 0",
		},
		{
			name:    "unparsable timeout",
			stage:   Stage{ID: "t", Kind: StageKindDetached, Detached: &DetachedSpec{Prompt: "go", Timeout: "soon"}},
			wantErr: "invalid detached timeout",
		},
		{
			name:    "non-positive timeout",
			stage:   Stage{ID: "t", Kind: StageKindDetached, Detached: &DetachedSpec{Prompt: "go", Timeout: "0s"}},
			wantErr: "must be > 0",
		},
		{
			name:    "detached block with a different kind",
			stage:   Stage{ID: "t", Kind: StageKindAgentTurn, Role: "r", Prompt: "p", Detached: &DetachedSpec{Prompt: "go"}},
			wantErr: "detached block requires kind \"detached\"",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.stage.validate("def", validateCtx{})
			if err == nil {
				t.Fatalf("validate: nil, want error containing %q", tc.wantErr)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want it to contain %q", err, tc.wantErr)
			}
		})
	}
}

func TestDetachedStage_MinimalValid(t *testing.T) {
	st := Stage{ID: "t", Kind: StageKindDetached, Detached: &DetachedSpec{Prompt: "go"}}
	if err := st.validate("def", validateCtx{}); err != nil {
		t.Errorf("validate: %v", err)
	}
}

func TestDetachedSpec_TimeoutDuration(t *testing.T) {
	// Default when unset.
	d, err := DetachedSpec{}.TimeoutDuration()
	if err != nil {
		t.Fatalf("unset: %v", err)
	}
	if d != DefaultDetachedTimeout {
		t.Errorf("default = %s, want %s", d, DefaultDetachedTimeout)
	}
	if d != 10*time.Minute {
		t.Errorf("default = %s, want 10m (below the child's 20m one-shot default)", d)
	}
	// Declared value wins.
	d, err = DetachedSpec{Timeout: "45s"}.TimeoutDuration()
	if err != nil {
		t.Fatalf("45s: %v", err)
	}
	if d != 45*time.Second {
		t.Errorf("45s → %s", d)
	}
	// Bad values error (Validate reports these at load time).
	for _, bad := range []string{"soon", "", "-5m"} {
		if bad == "" {
			continue // "" is the default path, covered above
		}
		if _, err := (DetachedSpec{Timeout: bad}).TimeoutDuration(); err == nil {
			t.Errorf("Timeout %q: expected error", bad)
		}
	}
}
