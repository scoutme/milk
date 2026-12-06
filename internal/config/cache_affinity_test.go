package config

import (
	"strings"
	"testing"
)

// TestValidate_CacheAffinityWarnings pins issue #509's typo visibility: an
// unknown cache_affinity mode warns instead of silently staying off, and the
// valid vocabulary (including the empty default) never warns.
func TestValidate_CacheAffinityWarnings(t *testing.T) {
	for _, mode := range []string{"", "off", "session", " Session "} {
		cfg := Config{Agents: []AgentConfig{{Name: "a", Provider: "bearer-x", CacheAffinity: mode}}}
		for _, w := range Validate(cfg) {
			if strings.Contains(w.Message, "cache_affinity") {
				t.Errorf("mode %q must not warn, got: %s", mode, w.Message)
			}
		}
	}
	cfg := Config{Agents: []AgentConfig{{Name: "a", Provider: "bearer-x", CacheAffinity: "sesssion"}}}
	found := false
	for _, w := range Validate(cfg) {
		if strings.Contains(w.Message, "cache_affinity") && strings.Contains(w.Message, "treating as off") {
			found = true
		}
	}
	if !found {
		t.Error("typo'd cache_affinity must warn with 'treating as off'")
	}
}
