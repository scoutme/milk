package local

import (
	"testing"

	"github.com/scoutme/milk/internal/config"
)

// TestNewFromConfig_ToolDescriptionTierDefaultsToLean pins the default: an
// agent that sets no tool_description_tier runs the lean diet, an explicit
// "full" keeps verbatim descriptions.
func TestNewFromConfig_ToolDescriptionTierDefaultsToLean(t *testing.T) {
	cases := map[string]string{"": "lean", "full": "full", "compact": "compact", "lean": "lean"}
	for in, want := range cases {
		a := NewFromConfig(config.AgentConfig{Name: "t", URL: "http://127.0.0.1:1", Model: "m", ToolDescriptionTier: in})
		if a.toolDescTier != want {
			t.Errorf("tool_description_tier %q → %q, want %q", in, a.toolDescTier, want)
		}
	}
}
