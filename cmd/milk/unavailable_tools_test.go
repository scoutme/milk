package main

import (
	"context"
	"slices"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func TestUnavailableTools(t *testing.T) {
	implicit := config.Config{Agent: "p", Agents: []config.AgentConfig{{Name: "p"}}}
	explicit := config.Config{Agent: "p", EscalationAgent: "e", Agents: []config.AgentConfig{{Name: "p"}, {Name: "e"}}}
	if !implicit.EscalationAgentIsImplicit() || explicit.EscalationAgentIsImplicit() {
		t.Fatal("fixture: implicit/explicit escalation configs are wrong")
	}
	headless := withEscalationUnavailable(context.Background())
	asks := context.Background()
	host := TurnCallbacks{WorkflowHost: true}
	cases := []struct {
		name string
		ctx  context.Context
		cfg  config.Config
		role AgentRole
		cbs  TurnCallbacks
		want []string
	}{
		{"implicit default, headless", headless, implicit, RolePrimary, host, []string{"escalate"}},
		{"implicit default, consent can be asked", asks, implicit, RolePrimary, host, nil},
		{"explicit escalation agent, headless", headless, explicit, RolePrimary, host, nil},
		{"escalation role never loses escalate here", headless, implicit, RoleEscalation, host, nil},
		{"no workflow host", asks, explicit, RolePrimary, TurnCallbacks{}, []string{"start_workflow"}},
		{"both", headless, implicit, RolePrimary, TurnCallbacks{}, []string{"escalate", "start_workflow"}},
	}
	for _, tc := range cases {
		if got := unavailableTools(tc.ctx, tc.cfg, tc.role, tc.cbs); !slices.Equal(got, tc.want) {
			t.Errorf("%s: unavailableTools = %v, want %v", tc.name, got, tc.want)
		}
	}
}
