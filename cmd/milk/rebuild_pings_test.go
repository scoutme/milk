package main

import (
	"context"
	"io"
	"net"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/agent/claude"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/oversight"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/testutil"
)

// blackholeURL starts a listener that accepts connections and reads requests
// but never answers — the shape of a firewalled or sleeping host at the HTTP
// level (the dial succeeds, the request hangs). An unbounded probe against it
// waits for the OS dial window (minutes); a bounded one returns at its
// deadline (issue #606). The listener dies with the test.
func blackholeURL(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving a port: %v", err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				io.Copy(io.Discard, conn) // read the request, never answer
				conn.Close()
			}()
		}
	}()
	return "http://" + ln.Addr().String()
}

// TestRebuildRunners_BlackholedPrimaryIsBounded pins issue #606 at the
// rebuildRunners primary site: the availability ping ran on the model's raw
// context, so a host that accepts TCP but never answers froze the TUI for the
// OS dial window on every config hot-reload, /resume or /alternates. The
// rebuild now probes through pingLocalAgent's availability window, like
// startup and per-turn already did (#388).
func TestRebuildRunners_BlackholedPrimaryIsBounded(t *testing.T) {
	testutil.SandboxHome(t)
	shrinkPingWindows(t, 100*time.Millisecond, 200*time.Millisecond)
	cfg := config.Config{
		Agent: "bh",
		Agents: []config.AgentConfig{
			{Name: "bh", Provider: "local", URL: blackholeURL(t), Model: "m"},
		},
	}
	m := newRebuildTestModel(t, cfg)
	start := time.Now()
	m, _ = m.rebuildRunners()
	elapsed := time.Since(start)

	if m.agents.localAvail {
		t.Error("a blackholed primary must not report available")
	}
	if elapsed < 200*time.Millisecond {
		t.Errorf("rebuild returned in %v — the probe must have waited out the ping window", elapsed)
	}
	if bound := 100*time.Millisecond + 200*time.Millisecond; elapsed > bound+2*time.Second {
		t.Errorf("rebuild took %v — it must be bounded by availPingTimeout+availPingGrace (%v), not the OS dial window", elapsed, bound)
	}
}

// TestRebuildRunners_BlackholedEscalationIsBounded pins the same bound at the
// rebuildRunners escalation site. The primary points at a closed port (refuses
// instantly), so the elapsed time is the escalation probe's alone.
func TestRebuildRunners_BlackholedEscalationIsBounded(t *testing.T) {
	testutil.SandboxHome(t)
	shrinkPingWindows(t, 100*time.Millisecond, 200*time.Millisecond)
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserving a port: %v", err)
	}
	closedURL := "http://" + closed.Addr().String()
	closed.Close() // nothing listens now — connections are refused
	cfg := config.Config{
		Agent: "p",
		Agents: []config.AgentConfig{
			{Name: "p", Provider: "local", URL: closedURL, Model: "m"},
			{Name: "e", Provider: "local", URL: blackholeURL(t), Model: "m"},
		},
		EscalationAgent: "e",
	}
	m := newRebuildTestModel(t, cfg)
	start := time.Now()
	m, _ = m.rebuildRunners()
	elapsed := time.Since(start)

	if m.agents.escalationAvail {
		t.Error("a blackholed escalation must not report available")
	}
	if elapsed < 200*time.Millisecond {
		t.Errorf("rebuild returned in %v — the escalation probe must have waited out the ping window", elapsed)
	}
	if bound := 100*time.Millisecond + 200*time.Millisecond; elapsed > bound+2*time.Second {
		t.Errorf("rebuild took %v — it must be bounded by availPingTimeout+availPingGrace (%v), not the OS dial window", elapsed, bound)
	}
}

// TestCredRefreshRebuild_BlackholedPingIsBounded pins the third site: the
// AWS credential-refresh rebuild inside the TUI message loop. A completed
// refresh must not freeze the UI when the freshly wired agent points at a
// host that never answers.
func TestCredRefreshRebuild_BlackholedPingIsBounded(t *testing.T) {
	testutil.SandboxHome(t)
	shrinkPingWindows(t, 100*time.Millisecond, 200*time.Millisecond)
	cfg := config.Config{
		Agent: "bh",
		Agents: []config.AgentConfig{
			{Name: "bh", Provider: "local", URL: blackholeURL(t), Model: "m"},
		},
	}
	sess, err := session.New("/repo", "")
	if err != nil {
		t.Fatal(err)
	}
	st := &interactiveState{sess: sess, cwd: "/repo", cfg: cfg, notifier: oversight.Noop{}}
	m := newModel(context.Background(), st, nil, dispatchAgents{}, nil)

	start := time.Now()
	updated, _ := m.Update(credRefreshReadyMsg{label: "AWS", creds: &claude.AWSCreds{AccessKeyID: "a", SecretAccessKey: "b"}})
	elapsed := time.Since(start)
	m2 := updated.(model)

	if m2.agents.localAvail {
		t.Error("a blackholed primary must not report available after a credential refresh")
	}
	if bound := 100*time.Millisecond + 200*time.Millisecond; elapsed > bound+2*time.Second {
		t.Errorf("credential-refresh rebuild took %v — it must be bounded by availPingTimeout+availPingGrace (%v), not the OS dial window", elapsed, bound)
	}
}
