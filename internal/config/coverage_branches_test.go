package config

import (
	"strings"
	"testing"
)

// Coverage for the accessor fallback branches that the wave-2 accessor
// suite did not reach: ContextBudget, PerceptRelevanceGateEnabled,
// AgentMemoryReinjectionByteThreshold and the debug-log path helpers.

func TestContextBudgetBranches(t *testing.T) {
	var c Config
	if got := c.ContextBudget(); got != 3000 {
		t.Errorf("ContextBudget default = %d, want 3000", got)
	}
	c.ContextBudgetChars = 9000
	if got := c.ContextBudget(); got != 9000 {
		t.Errorf("ContextBudget = %d, want 9000", got)
	}
	c.ContextBudgetChars = -5
	if got := c.ContextBudget(); got != 3000 {
		t.Errorf("negative ContextBudgetChars = %d, want the 3000 fallback", got)
	}
}

func TestPerceptRelevanceGateBranches(t *testing.T) {
	var c Config
	if !c.PerceptRelevanceGateEnabled() {
		t.Error("unset gate must default to enabled")
	}
	off := false
	c.PerceptRelevanceGate = &off
	if c.PerceptRelevanceGateEnabled() {
		t.Error("explicit false must disable the gate")
	}
	on := true
	c.PerceptRelevanceGate = &on
	if !c.PerceptRelevanceGateEnabled() {
		t.Error("explicit true must keep the gate enabled")
	}
}

func TestAgentMemoryReinjectionThresholdBranches(t *testing.T) {
	var c Config

	// Agent limit wins when present: negative clamps to 0, zero falls
	// back to the documented default via intOr, positive passes through.
	neg := -1
	if got := c.AgentMemoryReinjectionByteThreshold(AgentConfig{
		Limits: &AgentLimits{MemoryReinjectionBytes: &neg},
	}, false); got != 0 {
		t.Errorf("negative agent limit = %d, want 0", got)
	}
	zero := 0
	if got := c.AgentMemoryReinjectionByteThreshold(AgentConfig{
		Limits: &AgentLimits{MemoryReinjectionBytes: &zero},
	}, false); got != 40000 {
		t.Errorf("zero agent limit = %d, want the 40000 default", got)
	}
	pos := 1234
	if got := c.AgentMemoryReinjectionByteThreshold(AgentConfig{
		Limits: &AgentLimits{MemoryReinjectionBytes: &pos},
	}, true); got != 1234 {
		t.Errorf("positive agent limit = %d, want 1234", got)
	}

	// No agent limit: useLocalDefault picks which global accessor answers.
	if got, want := c.AgentMemoryReinjectionByteThreshold(AgentConfig{}, true), c.LocalMemoryReinjectionByteThreshold(); got != want {
		t.Errorf("local default path = %d, want %d", got, want)
	}
	if got, want := c.AgentMemoryReinjectionByteThreshold(AgentConfig{}, false), c.MemoryReinjectionByteThreshold(); got != want {
		t.Errorf("global default path = %d, want %d", got, want)
	}
}

func TestDebugLogPathHelpers(t *testing.T) {
	cli, err := CLIDebugLogPath()
	if err != nil {
		t.Fatalf("CLIDebugLogPath: %v", err)
	}
	if !strings.HasSuffix(cli, "claude_debug.ndjson") || cli == "" {
		t.Errorf("CLIDebugLogPath = %q, want a claude_debug.ndjson path", cli)
	}
	local, err := LocalDebugLogPath()
	if err != nil {
		t.Fatalf("LocalDebugLogPath: %v", err)
	}
	if !strings.HasSuffix(local, "local_debug.log") {
		t.Errorf("LocalDebugLogPath = %q, want a local_debug.log path", local)
	}
	if cli == local {
		t.Error("CLI and local debug logs must not collide")
	}
}
