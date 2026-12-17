package main

import (
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

// The splash rule (welcome screen): automatic system notices must not
// dismiss the welcome screen of a fresh session. They are held while the
// transcript is empty and flush together with the content that ends the
// splash — the first user turn, the first response, or the first command
// output — so the hints stay up until then and nothing is ever dropped.

// TestAppendNotice_HeldWhileSplashUp: a notice arriving on an empty
// transcript is held, not appended — the splash keeps rendering and the
// notice only lands (ahead of the content) once real content arrives.
func TestAppendNotice_HeldWhileSplashUp(t *testing.T) {
	m := layoutTestModel(t, 100, 30)
	m.pendingNotices = &strings.Builder{}

	m.appendNotice("[milk] MCP servers reconnected to match current config\n")

	if m.transcript.Len() != 0 {
		t.Fatalf("notice must be held while the splash is up, transcript = %q", m.transcript.String())
	}
	if got := m.wrappedTranscriptUncached(); strings.Contains(got, "MCP servers reconnected") {
		t.Errorf("held notice leaked into the splash render: %q", got)
	}

	m.appendTranscript("hello\n")

	want := "[milk] MCP servers reconnected to match current config\nhello\n"
	if got := m.transcript.String(); got != want {
		t.Errorf("after first content transcript = %q, want %q", got, want)
	}
}

// TestAppendNotice_DirectWhenTranscriptHasContent: once the splash is gone
// (transcript has content) notices append immediately, like appendTranscript.
func TestAppendNotice_DirectWhenTranscriptHasContent(t *testing.T) {
	m := layoutTestModel(t, 100, 30)
	m.pendingNotices = &strings.Builder{}

	m.appendTranscript("existing\n")
	m.appendNotice("[milk] later banner\n")

	got := m.transcript.String()
	if !strings.Contains(got, "existing\n[milk] later banner\n") {
		t.Errorf("notice must append directly after existing content, got %q", got)
	}
	if m.pendingNotices.Len() != 0 {
		t.Errorf("nothing should be held once the transcript has content, held %q", m.pendingNotices.String())
	}
}

// TestAppendNotice_FlushedAheadOfStreamedContent: the first streamed
// response chunk picks up held notices before itself, so an auto-followup
// response (first subsequent response) dismisses the splash with the
// notices ordered above it.
func TestAppendNotice_FlushedAheadOfStreamedContent(t *testing.T) {
	m := layoutTestModel(t, 100, 30)
	m.pendingNotices = &strings.Builder{}

	m.appendNotice("[milk] agents rebuilt from config\n")
	m.appendTranscriptStreamed("the answer")

	want := "[milk] agents rebuilt from config\nthe answer"
	if got := m.transcript.String(); got != want {
		t.Errorf("streamed flush transcript = %q, want %q", got, want)
	}
	if m.pendingNotices.Len() != 0 {
		t.Errorf("flush must drain the held notices, still holding %q", m.pendingNotices.String())
	}
}

// TestAppendNotice_FlushedAheadOfThinkingBlock: a response opening with
// reasoning ends the splash too — the held notices land first and the new
// think block's anchor points past them, so the fold renders below the
// notices instead of on top of them.
func TestAppendNotice_FlushedAheadOfThinkingBlock(t *testing.T) {
	m := layoutTestModel(t, 100, 30)
	m.pendingNotices = &strings.Builder{}

	m.appendNotice("[milk] MCP servers reconnected to match current config\n")
	m.appendThinkingStreamed("let me think")

	if got := m.transcript.String(); !strings.Contains(got, "MCP servers reconnected") {
		t.Fatalf("thinking must flush held notices first, transcript = %q", got)
	}
	if len(m.thinkBlocks) != 1 {
		t.Fatalf("expected one think block, got %d", len(m.thinkBlocks))
	}
	if anchor := m.thinkBlocks[0].anchor; anchor != m.transcript.Len() {
		t.Errorf("think block anchor = %d, want %d (past the flushed notices)",
			anchor, m.transcript.Len())
	}
}

// TestSameMCPServers_NilAndEmptyAreTheSameState pins the startup-cache
// normalization: the wiring only records agents that actually have servers,
// so an unset cache entry and an empty list must compare equal — otherwise
// the first config reload of every MCP-less agent reports a phantom change
// and prints the "reconnected" banner over a fresh session's splash.
func TestSameMCPServers_NilAndEmptyAreTheSameState(t *testing.T) {
	srv := []config.MCPServerConfig{{Name: "gh"}}
	other := []config.MCPServerConfig{{Name: "fs"}}
	for _, tc := range []struct {
		name string
		a, b []config.MCPServerConfig
		want bool
	}{
		{"both nil", nil, nil, true},
		{"empty vs nil", []config.MCPServerConfig{}, nil, true},
		{"nil vs empty", nil, []config.MCPServerConfig{}, true},
		{"both empty", []config.MCPServerConfig{}, []config.MCPServerConfig{}, true},
		{"equal lists", srv, []config.MCPServerConfig{{Name: "gh"}}, true},
		{"servers vs unset", srv, nil, false},
		{"unset vs servers", nil, srv, false},
		{"different servers", srv, other, false},
	} {
		if got := sameMCPServers(tc.a, tc.b); got != tc.want {
			t.Errorf("%s: sameMCPServers() = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestRefreshMCPToolSets_NoServersNoBanner: a fresh session with no MCP
// servers configured must not produce the "reconnected" banner on a config
// reload — nothing was connected before, so nothing changed. This is the
// exact splash-dismissal path: startup's update-check write triggers a
// configReloadMsg, which calls refreshMCPToolSets before the first turn.
func TestRefreshMCPToolSets_NoServersNoBanner(t *testing.T) {
	config.SetPluginMCPServers(nil) // isolate from plugin-server wiring in other tests
	m := layoutTestModel(t, 100, 30)
	m.pendingNotices = &strings.Builder{}

	m = m.refreshMCPToolSets()

	if m.transcript.Len() != 0 {
		t.Errorf("no-MCP config reload must not append a banner, transcript = %q", m.transcript.String())
	}
	if m.pendingNotices.Len() != 0 {
		t.Errorf("no-MCP config reload must not hold a banner either, held %q", m.pendingNotices.String())
	}
}
