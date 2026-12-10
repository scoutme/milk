package config

import (
	"strings"
	"testing"
)

func TestAgentSmallContext(t *testing.T) {
	c := Config{DisableModelsDevLookup: true}
	cases := []struct {
		name    string
		profile string
		window  int
		want    bool
	}{
		{"unknown window stays standard", "", 0, false},
		{"32K is small", "", 32768, true},
		{"64K is small", "auto", SmallContextWindowTokens, true},
		{"64K+1 is standard", "", SmallContextWindowTokens + 1, false},
		{"explicit small wins", "small", 1 << 20, true},
		{"explicit standard wins", " Standard ", 16384, false},
	}
	for _, tc := range cases {
		a := AgentConfig{ContextProfile: tc.profile, ContextWindowTokens: tc.window}
		if got := c.AgentSmallContext(a); got != tc.want {
			t.Errorf("%s: AgentSmallContext = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestAgentToolSearchMinSavings(t *testing.T) {
	c := Config{DisableModelsDevLookup: true}
	cases := []struct {
		name string
		a    AgentConfig
		want int
	}{
		{"unknown window keeps the default", AgentConfig{}, DefaultToolSearchMinSavings},
		{"small profile always engages", AgentConfig{ContextWindowTokens: 32768}, -1},
		{"explicit value wins over the profile", AgentConfig{ContextWindowTokens: 32768, ToolSearchMinSavings: 500}, 500},
		{"96K scales to 1/64 of the window", AgentConfig{ContextWindowTokens: 98304}, 98304 * 4 / 64},
		{"128K and up keep the default", AgentConfig{ContextWindowTokens: 1 << 20}, DefaultToolSearchMinSavings},
		{"standard profile on a small window scales", AgentConfig{ContextWindowTokens: 16384, ContextProfile: "standard"}, 16384 * 4 / 64},
	}
	for _, tc := range cases {
		if got := c.AgentToolSearchMinSavings(tc.a); got != tc.want {
			t.Errorf("%s: AgentToolSearchMinSavings = %d, want %d", tc.name, got, tc.want)
		}
	}
}

func TestAgentTrailReplayBytes(t *testing.T) {
	c := Config{DisableModelsDevLookup: true}
	// Large window: the ADR-0112 defaults, unchanged.
	if h, l := c.AgentTrailReplayBytes(AgentConfig{ContextWindowTokens: 1 << 20}); h != DefaultTrailReplayHighBytes || l != DefaultTrailReplayLowBytes {
		t.Errorf("1M window: got %d/%d, want the defaults", h, l)
	}
	// 32K window: budget 98304 chars → high 2/5 of it, low 2/5 of high.
	h, l := c.AgentTrailReplayBytes(AgentConfig{ContextWindowTokens: 32768})
	if h != 98304*2/5 || l != h*2/5 {
		t.Errorf("32K window: got %d/%d, want %d/%d", h, l, 98304*2/5, 98304*2/5*2/5)
	}
	// Disabled budget keeps the defaults.
	off := -1
	if h, l := c.AgentTrailReplayBytes(AgentConfig{ContextWindowTokens: 32768, Limits: &AgentLimits{MessageBudgetChars: &off}}); h != DefaultTrailReplayHighBytes || l != DefaultTrailReplayLowBytes {
		t.Errorf("disabled budget: got %d/%d, want the defaults", h, l)
	}
}

func TestAgentContextProfileNotice(t *testing.T) {
	c := Config{DisableModelsDevLookup: true}
	n := c.AgentContextProfileNotice(AgentConfig{Name: "gemma", URL: "http://x", ContextWindowTokens: 32768}, "primary")
	if !strings.Contains(n, `"gemma"`) || !strings.Contains(n, "32768") || !strings.Contains(n, `"context_profile": "standard"`) {
		t.Errorf("auto small profile notice: %q", n)
	}
	for name, a := range map[string]AgentConfig{
		"large window":     {Name: "m", URL: "http://x", ContextWindowTokens: 1 << 20},
		"unknown window":   {Name: "m", URL: "http://x"},
		"explicit small":   {Name: "m", URL: "http://x", ContextWindowTokens: 1 << 20, ContextProfile: "small"},
		"explicit off":     {Name: "m", URL: "http://x", ContextWindowTokens: 32768, ContextProfile: "standard"},
		"external process": {Name: "c", Provider: "claude-cli", ContextWindowTokens: 32768},
	} {
		if n := c.AgentContextProfileNotice(a, "primary"); n != "" {
			t.Errorf("%s: want no notice, got %q", name, n)
		}
	}
}
