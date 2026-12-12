package main

import (
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/updater"
)

// stubChannel replaces the channel seam for one test (issue #508).
func stubChannel(t *testing.T, ch updater.Channel) {
	t.Helper()
	old := currentChannel
	currentChannel = func() updater.Channel { return ch }
	t.Cleanup(func() { currentChannel = old })
}

// TestUpdateChannelGate pins issue #508's routing matrix: package-managed
// channels (pypi, npm) refuse an in-place update without force and warn with
// one; install.sh and unstamped binaries pass silently in both modes.
func TestUpdateChannelGate(t *testing.T) {
	const forceSyntax = "/update install force"
	cases := []struct {
		name            string
		ch              updater.Channel
		force           bool
		wantRefusal     bool
		wantWarning     bool
		refusalContains string
	}{
		{"unknown passes", updater.ChannelUnknown, false, false, false, ""},
		{"unknown passes forced", updater.ChannelUnknown, true, false, false, ""},
		{"install.sh passes", updater.ChannelInstallSh, false, false, false, ""},
		{"install.sh passes forced", updater.ChannelInstallSh, true, false, false, ""},
		{"pip refuses", updater.ChannelPyPI, false, true, false, "pip install -U milkai"},
		{"pip forced warns", updater.ChannelPyPI, true, false, true, ""},
		{"npm refuses", updater.ChannelNPM, false, true, false, "npm install -g milkai@latest"},
		{"npm forced warns", updater.ChannelNPM, true, false, true, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			stubChannel(t, c.ch)
			refusal, warning := updateChannelGate(c.force, forceSyntax)
			if got := refusal != ""; got != c.wantRefusal {
				t.Errorf("refusal = %q, want present=%v", refusal, c.wantRefusal)
			}
			if got := warning != ""; got != c.wantWarning {
				t.Errorf("warning = %q, want present=%v", warning, c.wantWarning)
			}
			if c.refusalContains != "" && !strings.Contains(refusal, c.refusalContains) {
				t.Errorf("refusal = %q, want it to contain %q", refusal, c.refusalContains)
			}
			// The refusal must teach the surface's own force syntax.
			if refusal != "" && !strings.Contains(refusal, forceSyntax) {
				t.Errorf("refusal = %q, want it to contain the force hint %q", refusal, forceSyntax)
			}
			// The forced warning must keep the revert caveat.
			if warning != "" && !strings.Contains(warning, "revert") {
				t.Errorf("warning = %q, want the revert caveat", warning)
			}
		})
	}
}

// TestParseUpdateSub pins the accepted /update argument shapes (issue #508):
// the bare verb set, "install force", the "force" shorthand, and rejection of
// everything else so unknown input still prints the usage line.
func TestParseUpdateSub(t *testing.T) {
	cases := []struct {
		in    string
		verb  string
		force bool
		ok    bool
	}{
		{"", "", false, true},
		{"check", "check", false, true},
		{"status", "status", false, true},
		{"install", "install", false, true},
		{"skip", "skip", false, true},
		{"force", "install", true, true},
		{"install force", "install", true, true},
		{"install  force", "install", true, true}, // multi-space tolerated
		{"wat", "wat", false, true},               // unknown verb reaches the switch's usage
		{"install now", "", false, false},
		{"check force", "", false, false}, // force is install-only
		{"force extra", "", false, false},
		{"install force extra", "", false, false},
	}
	for _, c := range cases {
		verb, force, ok := parseUpdateSub(c.in)
		if verb != c.verb || force != c.force || ok != c.ok {
			t.Errorf("parseUpdateSub(%q) = (%q, %v, %v), want (%q, %v, %v)",
				c.in, verb, force, ok, c.verb, c.force, c.ok)
		}
	}
}

// TestHandleUpdateCmd_ChannelRouting pins the TUI half of issue #508: a
// package-managed install refuses before any install state is set, the force
// variants proceed with the revert warning, and direct installs never mention
// the channel at all.
func TestHandleUpdateCmd_ChannelRouting(t *testing.T) {
	newModel := func(t *testing.T) model {
		t.Helper()
		m := newTestModelForPanels(t)
		m.st.cfg = config.Config{}
		m.pendingUpdate = &updater.Release{Tag: "v9.9.9"}
		return m
	}

	// pip: plain install refuses, sets no state, returns no cmd.
	stubChannel(t, updater.ChannelPyPI)
	mm, cmd := newModel(t).handleUpdateCmd("install")
	got := mm.(model)
	out := got.transcript.String()
	if !strings.Contains(out, "installed via pip") || !strings.Contains(out, "/update install force") {
		t.Errorf("refusal transcript = %q, want the pip routing with the force hint", out)
	}
	if got.updateInstalling {
		t.Error("updateInstalling set despite the channel refusal")
	}
	if cmd != nil {
		t.Error("refusal returned an install cmd")
	}

	// pip: "install force" proceeds with the revert warning.
	mm, cmd = newModel(t).handleUpdateCmd("install force")
	got = mm.(model)
	out = got.transcript.String()
	if !strings.Contains(out, "will revert it") {
		t.Errorf("forced transcript = %q, want the revert warning", out)
	}
	if !got.updateInstalling {
		t.Error("force did not start the install")
	}
	if cmd == nil {
		t.Error("force returned no install cmd")
	}

	// The bare "force" shorthand behaves identically.
	mm, cmd = newModel(t).handleUpdateCmd("force")
	got = mm.(model)
	if !got.updateInstalling || cmd == nil {
		t.Errorf("shorthand: installing=%v cmd=%v, want both set", got.updateInstalling, cmd != nil)
	}
	if !strings.Contains(got.transcript.String(), "revert") {
		t.Errorf("shorthand transcript = %q, want the revert warning", got.transcript.String())
	}

	// Direct channel: silent proceed, no channel text.
	stubChannel(t, updater.ChannelInstallSh)
	mm, cmd = newModel(t).handleUpdateCmd("install")
	got = mm.(model)
	if !got.updateInstalling || cmd == nil {
		t.Errorf("install.sh: installing=%v cmd=%v, want both set", got.updateInstalling, cmd != nil)
	}
	if strings.Contains(got.transcript.String(), "installed via") {
		t.Errorf("install.sh transcript mentions the channel: %q", got.transcript.String())
	}
}

// TestHandleUpdateCmd_UsageListsForce pins the usage line of both the
// unknown-verb and rejected-argument paths (issue #508): it must advertise
// the force forms the parser accepts.
func TestHandleUpdateCmd_UsageListsForce(t *testing.T) {
	for _, in := range []string{"wat", "install now"} {
		m := newTestModelForPanels(t)
		mm, _ := m.handleUpdateCmd(in)
		out := mm.(model).transcript.String()
		if !strings.Contains(out, "usage: /update [check|status|install|force|skip]") {
			t.Errorf("handleUpdateCmd(%q) = %q, want the usage line listing force", in, out)
		}
	}
}

// TestACPUpdateInstall_ChannelRouting pins the ACP half of issue #508: the
// refusal returns as the turn's reply before any install starts, and force
// proceeds through the stubbed apply.
func TestACPUpdateInstall_ChannelRouting(t *testing.T) {
	server, conn := acpTestServer(t, "ok")
	stubReleaseFeed(t, "v9.9.9", nil)
	calls := stubUpdateApply(t, nil)
	id := acpNewSession(t, server)

	// pip: plain install refuses — no apply, reply carries the routing.
	stubChannel(t, updater.ChannelPyPI)
	acpPromptText(t, server, id, "/update install")
	if *calls != 0 {
		t.Errorf("apply called %d× despite the channel refusal", *calls)
	}
	refusal := chunksContaining(conn, "installed via pip")
	if len(refusal) == 0 {
		t.Fatalf("no refusal chunk; chunks = %q", acpChunks(conn))
	}
	if !strings.Contains(refusal[0], "/update install force") {
		t.Errorf("refusal = %q, want the force hint", refusal[0])
	}

	// pip: install force proceeds (warning chunk + one apply).
	acpPromptText(t, server, id, "/update install force")
	if *calls != 1 {
		t.Errorf("apply called %d×, want 1 after force", *calls)
	}
	if warn := chunksContaining(conn, "will revert it"); len(warn) == 0 {
		t.Errorf("no revert warning chunk; chunks = %q", acpChunks(conn))
	}

	// The bare shorthand works over ACP too.
	calls2 := stubUpdateApply(t, nil)
	acpPromptText(t, server, id, "/update force")
	if *calls2 != 1 {
		t.Errorf("shorthand apply called %d×, want 1", *calls2)
	}
}
