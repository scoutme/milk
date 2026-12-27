package main

// Regression coverage for drainACPSessions (the
// TestACPServer_SessionList_SortedFilteredTitled cross-test pollution fix):
// the drain must gate every async path that could persist a session after
// the test returned — the closed flag + the deliberately-held turnMu stop a
// straggler follow-up, and background jobs are waited out.

import (
	"testing"
	"time"
)

func TestDrainACPSessions_GatesFollowupsAndWaitsForJobs(t *testing.T) {
	server, conn := acpTestServer(t, "ok")
	id := acpNewSession(t, server)
	as := server.session(id)
	if as.mgr == nil {
		t.Fatal("session has no background manager — the gate test would pass trivially")
	}

	// A live background job at drain time: the drain must wait it out
	// (step 3), not return while its completion callback is still pending.
	jobMsg := as.spawnUserJob("write one haiku", "")
	if as.mgr.ActiveCount() != 1 {
		t.Fatalf("spawnUserJob did not start a job: %s", jobMsg)
	}

	drainACPSessions(t, server)

	if !as.closed.Load() {
		t.Error("drain left the session open — requestFollowup would still run")
	}
	if as.mgr.ActiveCount() != 0 {
		t.Errorf("drain returned with %d background job(s) still active", as.mgr.ActiveCount())
	}
	if as.turnMu.TryLock() {
		as.turnMu.Unlock()
		t.Error("turnMu unheld after drain — a straggler follow-up could still start a turn")
	}

	// The straggler shape the flake took: a requestFollowup that slipped
	// past the closed check before the drain. Even force-fed directly it
	// must not produce a turn (no chunks, no model call).
	before := len(acpChunks(conn))
	as.requestFollowup(false)
	as.requestFollowup(true)
	time.Sleep(50 * time.Millisecond)
	if got := len(acpChunks(conn)); got != before {
		t.Errorf("follow-up ran after the drain: %d new chunk(s)", got-before)
	}

	// The factory's cleanup drain sees these sessions already drained and
	// must return at once instead of blocking on the held turnMu.
	done := make(chan struct{})
	go func() {
		drainACPSessions(t, server) //nolint:staticcheck // deliberate re-entry check
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("second drain blocked — acpDrained dedup is broken")
	}
}
