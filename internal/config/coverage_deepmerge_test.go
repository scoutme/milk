package config

import "testing"

// TestDeepMergeFullOverrides drives DeepMerge with every override class
// populated at once — scalars, bools, strings, pointers, slices, the
// Rules/Otel sub-structs and the pointer sub-structs — so each override
// branch runs its body at least once.

func TestDeepMergeFullOverrides(t *testing.T) {
	dst := Config{
		Agent:                  "old-primary",
		EscalationAgent:        "old-esc",
		ContextBudgetChars:     111,
		MemoryReinjectionTurns: 1,
		Theme:                  "old-theme",
		Rules: Rules{
			EscalateAboveTokens: 1,
			LocalBelowTokens:    2,
			ClassifierFallback:  "old-fallback",
		},
		Otel: OtelConfig{Enabled: true, LogLevel: "info", WarnMB: 1},
	}
	tru, fls := true, false
	src := Config{
		Agent:                             "new-primary",
		EscalationAgent:                   "new-esc",
		Colorization:                      "full",
		ContextBudgetChars:                999,
		MemoryReinjectionTurns:            7,
		MemoryReinjectionBytes:            8000,
		PerceptInjectMax:                  12,
		PerceptInjectMaxBytes:             4096,
		PerceptInjectMinW:                 25,
		PerceptStoreMax:                   500,
		LocalMemoryResultMaxBytes:         60000,
		LocalToolResultMaxBytes:           30000,
		LocalMemoryReinjectionTurns:       4,
		LocalMemoryReinjectionBytes:       5000,
		LocalContextBudgetChars:           777,
		LocalMaxToolIterations:            40,
		ReturningFreshStartLocalTurns:     3,
		NeedExpiryHours:                   48,
		MaxBackgroundAgents:               5,
		BackgroundAgent:                   "side",
		BackgroundAgentTimeoutMinutes:     45,
		DebugCLILog:                       true,
		DebugLocalLog:                     true,
		DebugSubprocessLog:                true,
		AWSAuthRefresh:                    true,
		ExperimentalPermissionManagement:  true,
		ExperimentalLazyHistoryManagement: true,
		DirectBash:                        true,
		Theme:                             "dark",
		ThinkFoldDefault:                  "folded",
		ShowReasoning:                     &tru,
		ShowTips:                          &fls,
		QueueWhileBusy:                    &tru,
		Animations:                        &fls,
		CopyOnSelect:                      &tru,
		RememberPanelState:                &tru,
		MaxShownPanels:                    4,
		ConfigConsent:                     "given",
		PanelAutoOpen:                     &tru,
		StickyEscalation:                  &tru,
		PerceptRelevanceGate:              &fls,
		UpdateCheck:                       &tru,
		ACPResume:                         &tru,
		UpdateChannel:                     "stable",
		UpdateSkippedVersion:              "v1.0.0",
		UpdateLastCheck:                   "2026-12-22T00:00:00Z",
		ShellHistoryCmd:                   "history",
		ConfigEditors:                     []string{"vim"},
		DirectBashAllow:                   []string{"git"},
		ShellBinaries:                     []string{"/bin/sh"},
		LoopDetection:                     &LoopDetectionConfig{},
		Permissions:                       &PermissionsConfig{},
		Rules: Rules{
			EscalateAboveTokens:         100,
			LocalBelowTokens:            50,
			EscalateThreshold:           3,
			LocalThreshold:              4,
			LocalVerbWeight:             5,
			EscalateVerbWeight:          6,
			PathRefWeight:               7,
			CodeBlockWeight:             8,
			OpenQuestionWeight:          9,
			ClassifierFallback:          "new-fallback",
			EscalateKeywords:            []string{"urgent"},
			LocalVerbs:                  []string{"explain"},
			EscalateVerbs:               []string{"deploy"},
			OpenQuestionPrefixes:        []string{"? "},
			ConfirmationPhrases:         []string{"ok"},
			ConfirmationNewScopeMarkers: []string{"new scope"},
		},
		Otel: OtelConfig{
			Enabled: false, LogLevel: "debug", LogFormat: "json", LogContext: true,
			Traces: true, Metrics: true, WarnMB: 9, MaxMB: 512, MetricsFlushMinutes: 3,
		},
	}

	got := DeepMerge(dst, src)
	if got.Agent != "new-primary" || got.EscalationAgent != "new-esc" || got.Colorization != "full" {
		t.Errorf("scalar overrides = %q/%q/%q", got.Agent, got.EscalationAgent, got.Colorization)
	}
	if got.ContextBudgetChars != 999 || got.MaxBackgroundAgents != 5 || got.BackgroundAgentTimeoutMinutes != 45 {
		t.Errorf("int overrides = %d/%d/%d", got.ContextBudgetChars, got.MaxBackgroundAgents, got.BackgroundAgentTimeoutMinutes)
	}
	if !got.DebugCLILog || !got.DirectBash || !got.AWSAuthRefresh {
		t.Error("bool overrides must apply")
	}
	if got.Theme != "dark" || got.ThinkFoldDefault != "folded" || got.UpdateChannel != "stable" {
		t.Errorf("string overrides = %q/%q/%q", got.Theme, got.ThinkFoldDefault, got.UpdateChannel)
	}
	if got.ShowReasoning == nil || !*got.ShowReasoning {
		t.Error("ShowReasoning pointer override must apply")
	}
	if got.PerceptRelevanceGate == nil || *got.PerceptRelevanceGate {
		t.Error("PerceptRelevanceGate explicit-false pointer override must apply")
	}
	if len(got.ConfigEditors) != 1 || got.ConfigEditors[0] != "vim" || len(got.ShellBinaries) != 1 {
		t.Error("slice overrides must replace")
	}
	if got.LoopDetection == nil || got.Permissions == nil {
		t.Error("pointer sub-struct overrides must apply")
	}
	// Rules: every populated field overrides, unset fields keep dst.
	if got.Rules.EscalateAboveTokens != 100 || got.Rules.LocalVerbWeight != 5 || got.Rules.ClassifierFallback != "new-fallback" {
		t.Errorf("rules override = %+v", got.Rules)
	}
	if len(got.Rules.EscalateKeywords) != 1 || len(got.Rules.ConfirmationNewScopeMarkers) != 1 {
		t.Error("rules slice overrides must apply")
	}
	// Otel: diverging bools override, populated scalars override.
	if got.Otel.Enabled || !got.Otel.Traces || got.Otel.LogLevel != "debug" || got.Otel.MaxMB != 512 {
		t.Errorf("otel override = %+v", got.Otel)
	}

	// Zero-value src must not clobber dst anywhere.
	untouched := DeepMerge(got, Config{})
	if untouched.Agent != got.Agent || untouched.Theme != got.Theme || untouched.ContextBudgetChars != got.ContextBudgetChars {
		t.Error("zero-value src must leave dst unchanged")
	}
	if untouched.Rules.EscalateAboveTokens != got.Rules.EscalateAboveTokens || untouched.Otel.LogLevel != got.Otel.LogLevel {
		t.Error("zero-value src must leave sub-structs unchanged")
	}
}
