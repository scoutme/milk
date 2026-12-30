package main

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/session"
)

// setupReplay resolves a session id against the state root, starts its
// loopback server (which must answer the availability ping's GET /health —
// without it a --replay run dies at the startup probe) and exposes the
// dispatch iterator. A failed setup must leave no server behind.
func TestSetupReplay(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "replayselftest"
	body := `{"id":"` + id + `","history":[` +
		`{"role":"user","content":"say hi","timestamp":"2026-12-14T10:00:00Z"},` +
		`{"role":"assistant","content":"hello from the recording","timestamp":"2026-12-14T10:00:05Z"}]}`
	if err := os.WriteFile(filepath.Join(sessions, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := setupReplay(id); err != nil {
		t.Fatalf("setupReplay: %v", err)
	}
	defer teardownReplay()

	if replayRunning == nil || replayRunning.it == nil || replayRunning.srv == nil {
		t.Fatal("setupReplay must expose server + iterator")
	}
	resp, err := http.Get(replayRunning.srv.URL() + "/health")
	if err != nil {
		t.Fatalf("health probe: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Errorf("health status = %d, want 200 (availability ping)", resp.StatusCode)
	}

	// Unknown id: error, and no half-started server lingers.
	teardownReplay()
	if err := setupReplay("no-such-session"); err == nil {
		t.Fatal("expected an error for an unknown session id")
	}
	if replayRunning != nil {
		t.Fatal("failed setup must not leave a running server")
	}
}

// buildRoleRunner rewrites the agent URL onto the replay server while one
// is running — the single choke point every local runner is built through
// (issue #596's rename made this a patch line). The built runner's
// availability ping answering the replay server's /health proves the patch
// landed: the configured URL is a closed port that could never answer.
func TestBuildRoleRunnerReplayURLPatch(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	sessions := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	const id = "replaysubject"
	body := `{"id":"` + id + `","history":[` +
		`{"role":"user","content":"say hi","timestamp":"2026-12-14T10:00:00Z"},` +
		`{"role":"assistant","content":"hello from the recording","timestamp":"2026-12-14T10:00:05Z"}]}`
	if err := os.WriteFile(filepath.Join(sessions, id+".json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setupReplay(id); err != nil {
		t.Fatalf("setupReplay: %v", err)
	}
	defer teardownReplay()

	cfg := config.Config{
		Agent:  "p",
		Agents: []config.AgentConfig{{Name: "p", Provider: "local", URL: "http://127.0.0.1:9/v1", Model: "m"}},
	}
	r, _, err := buildRoleRunner(context.Background(), cfg, "/work", &session.Session{}, cfg.ActiveAgent(), false)
	if err != nil {
		t.Fatalf("buildRoleRunner under replay: %v", err)
	}
	if err := r.Ping(); err != nil {
		t.Fatalf("the runner must ping the replay server, not the configured dead URL: %v", err)
	}
}
