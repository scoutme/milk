package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/testutil"
)

// The /alternates command (issue #596's setter): view, set, clear — with the
// write going through config.PatchUserConfig into the sandboxed config root
// (never the developer's ~/.milk), the effective config re-merged, and the
// runners rebuilt so the standby serves without a restart.

// altSandbox points every config read/write at a temp root and returns the
// path of the global config.json the command patches (no project-local
// config exists under the model's temp cwd, so scope resolves to global).
func altSandbox(t *testing.T) string {
	t.Helper()
	testutil.SandboxHome(t)
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	t.Setenv("MILK_CONFIG", "")
	dir, err := config.Dir()
	if err != nil {
		t.Fatalf("config.Dir: %v", err)
	}
	return filepath.Join(dir, "config.json")
}

// altModel builds the model /alternates runs on: two agents so a standby can
// be selected, no primary alternate configured yet. The base config is saved
// to the sandboxed root first — a real session always has its config on disk
// (Load materializes it at startup), and the command's re-merge must see the
// agents exactly as a live run would. The agents point at a live httptest
// server because rebuildRunners PINGS the primary synchronously with the
// model's unbounded context: a dead or blackholed address would hang the
// rebuild (and this test) until the OS gives up on the connection.
func altModel(t *testing.T) model {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	t.Cleanup(srv.Close)
	cfg := config.Config{
		Agent: "main",
		Agents: []config.AgentConfig{
			{Name: "main", Provider: "local", URL: srv.URL, Model: "m"},
			{Name: "standby", Provider: "local", URL: srv.URL, Model: "m"},
		},
	}
	if err := config.Save(cfg); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	return newRebuildTestModel(t, cfg)
}

// altRaw reads the patched config file as raw JSON.
func altRaw(t *testing.T, path string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read config: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("parse config: %v", err)
	}
	return m
}

// TestAlternatesCmd_ShowSetRebuild pins the setter's happy path: the bare
// query shows both fields as unset, a set lands only its own key in the
// config file (no defaults materialized), the effective config re-merges,
// and the runners rebuild — the standby is wired without a restart.
func TestAlternatesCmd_ShowSetRebuild(t *testing.T) {
	path := altSandbox(t)
	m := altModel(t)

	// Bare query: both fields visible, unset spelled out.
	m, _ = m.handleAlternatesCmd("")
	got := m.transcript.String()
	if !strings.Contains(got, "primary_alternative: (unset)") {
		t.Errorf("show must render the unset primary alternate; transcript:\n%s", got)
	}
	if !strings.Contains(got, "escalation_alternative: (unset)") {
		t.Errorf("show must render the unset escalation alternate; transcript:\n%s", got)
	}
	if !strings.Contains(got, "/alternates primary <agent>") {
		t.Errorf("show must teach the set syntax; transcript:\n%s", got)
	}

	// Set: confirm line, file key, re-merged config, rebuilt runners.
	m2, _ := m.handleAlternatesCmd("primary standby")
	if got := m2.transcript.String(); !strings.Contains(got, `primary_alternative set to "standby" (saved)`) {
		t.Errorf("set must confirm with the saved value; transcript:\n%s", got)
	}
	raw := altRaw(t, path)
	if raw["primary_alternative"] != "standby" {
		t.Errorf("config file primary_alternative = %v, want standby", raw["primary_alternative"])
	}
	if _, ok := raw["colorization"]; ok {
		t.Error("the set path materialized defaults into the config file")
	}
	if m2.st.cfg.PrimaryAlternative != "standby" {
		t.Errorf("effective config not re-merged: PrimaryAlternative = %q", m2.st.cfg.PrimaryAlternative)
	}
	if m2.agents.primary == nil {
		t.Error("runners were not rebuilt after the set")
	}

	// The escalation alternate sets through the same path.
	m3, _ := m2.handleAlternatesCmd("escalation standby")
	if got := m3.transcript.String(); !strings.Contains(got, `escalation_alternative set to "standby" (saved)`) {
		t.Errorf("escalation set must confirm; transcript:\n%s", got)
	}
	if raw := altRaw(t, path); raw["escalation_alternative"] != "standby" {
		t.Errorf("config file escalation_alternative = %v, want standby", raw["escalation_alternative"])
	}
	if m3.st.cfg.EscalationAlternative != "standby" {
		t.Errorf("effective escalation_alternative = %q, want standby", m3.st.cfg.EscalationAlternative)
	}
}

// TestAlternatesCmd_ClearAndRefusals pins the edges: off deletes the key
// (absent, not ""), an unknown agent is refused WITHOUT writing, and
// malformed arguments answer with the usage line — every refusal leaves the
// file byte-identical.
func TestAlternatesCmd_ClearAndRefusals(t *testing.T) {
	path := altSandbox(t)
	m := altModel(t)

	m, _ = m.handleAlternatesCmd("primary standby")
	if m.st.cfg.PrimaryAlternative != "standby" {
		t.Fatalf("setup: set failed, PrimaryAlternative = %q", m.st.cfg.PrimaryAlternative)
	}

	// Clear: key deleted, effective config re-merged.
	m, _ = m.handleAlternatesCmd("primary off")
	if got := m.transcript.String(); !strings.Contains(got, "primary_alternative cleared (saved)") {
		t.Errorf("clear must confirm; transcript:\n%s", got)
	}
	if _, ok := altRaw(t, path)["primary_alternative"]; ok {
		t.Error("off must delete the key, not write \"\"")
	}
	if m.st.cfg.PrimaryAlternative != "" {
		t.Errorf("effective config not re-merged after clear: %q", m.st.cfg.PrimaryAlternative)
	}

	// Unknown agent: refused, file untouched.
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	m, _ = m.handleAlternatesCmd("primary ghost")
	if got := m.transcript.String(); !strings.Contains(got, `agent "ghost" not found in agents list`) {
		t.Errorf("unknown agent must be refused by name; transcript:\n%s", got)
	}
	after, _ := os.ReadFile(path)
	if string(after) != string(before) {
		t.Error("refused set modified the config file")
	}

	// Bad role and bad arity: usage, no write.
	for _, rest := range []string{"banana standby", "primary", "primary standby extra"} {
		m, _ = m.handleAlternatesCmd(rest)
		if got := m.transcript.String(); !strings.Contains(got, "usage: /alternates") {
			t.Errorf("%q must answer with the usage line; transcript:\n%s", rest, got)
		}
	}
	final, _ := os.ReadFile(path)
	if string(final) != string(before) {
		t.Error("usage refusals modified the config file")
	}
}

// TestAlternatesCmd_ErrorHonesty pins the confirm-from-effective rule: a
// patch that cannot be written, a reload that does not carry the value, and
// a clear that does not stick all answer with an error line — the command
// must never report "saved" for a change that did not land.
func TestAlternatesCmd_ErrorHonesty(t *testing.T) {
	t.Run("patch-refused", func(t *testing.T) {
		altSandbox(t)
		m := altModel(t)
		// An over-long state root makes the patch's stat refuse before any
		// lock is taken — the command must surface it, not claim success.
		prev := os.Getenv("MILK_CONFIG_ROOT")
		t.Setenv("MILK_CONFIG_ROOT", strings.Repeat("x", 300))
		m, _ = m.handleAlternatesCmd("primary standby")
		t.Setenv("MILK_CONFIG_ROOT", prev)
		got := m.transcript.String()
		if !strings.Contains(got, "primary_alternative could not be saved") {
			t.Errorf("refused patch must name the key and the failure; transcript:\n%s", got)
		}
		if strings.Contains(got, "(saved)") {
			t.Errorf("refused patch must not claim saved; transcript:\n%s", got)
		}
	})

	t.Run("reload-misses-value", func(t *testing.T) {
		altSandbox(t)
		m := altModel(t)
		// The patch lands in the state root, but the reload resolves through
		// MILK_CONFIG — a file that does not carry the key — so the effective
		// config disagrees with the intent and the command must say so.
		other := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(other, []byte(`{"agent":"other"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MILK_CONFIG", other)
		m, _ = m.handleAlternatesCmd("primary standby")
		got := m.transcript.String()
		if !strings.Contains(got, "primary_alternative could not be persisted") {
			t.Errorf("mismatched reload must be reported; transcript:\n%s", got)
		}
		if strings.Contains(got, "(saved)") {
			t.Errorf("mismatched reload must not claim saved; transcript:\n%s", got)
		}
	})

	t.Run("clear-does-not-stick", func(t *testing.T) {
		altSandbox(t)
		m := altModel(t)
		// The session has the alternate configured; the reload (through
		// MILK_CONFIG) still returns it, so the clear did not take effect
		// and must not be reported as cleared.
		m.st.cfg.PrimaryAlternative = "standby"
		other := filepath.Join(t.TempDir(), "config.json")
		if err := os.WriteFile(other, []byte(`{"primary_alternative":"standby"}`), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Setenv("MILK_CONFIG", other)
		m, _ = m.handleAlternatesCmd("primary off")
		got := m.transcript.String()
		if !strings.Contains(got, "primary_alternative could not be cleared") {
			t.Errorf("ineffective clear must be reported; transcript:\n%s", got)
		}
		if strings.Contains(got, "cleared (saved)") {
			t.Errorf("ineffective clear must not claim cleared; transcript:\n%s", got)
		}
	})
}
