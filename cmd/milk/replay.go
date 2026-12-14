package main

import (
	"fmt"

	"github.com/scoutme/milk/internal/replay"
)

// replayRunning is set for the life of a --replay process: the loopback
// server that serves a recorded session instead of a model, plus its call
// iterator. buildPrimaryRunner/buildEscalationRunner read it to point the
// agents (and therefore the availability ping) at the server, and the local
// dispatch path consumes the iterator — so a replay is zero-LLM and
// side-effect free end to end.
var replayRunning *replayState

type replayState struct {
	srv *replay.Server
	it  *replay.Iterator
}

// setupReplay loads the recorded session by id or id-prefix and starts its
// loopback server. Pacing is a typing rate so a re-recorded clip shows each
// answer arriving like the original instead of appearing instantly.
func setupReplay(idOrPrefix string) error {
	if replayRunning != nil {
		return nil // one replay per process (defensive: idempotent setup)
	}
	script, err := replay.LoadID(idOrPrefix)
	if err != nil {
		return err
	}
	srv := replay.NewServer(script, replay.Pace{Mode: replay.PaceRate, CharsPerSec: 300})
	replayRunning = &replayState{srv: srv, it: script.Iterator()}
	return nil
}

// teardownReplay stops the loopback server when the process exits.
func teardownReplay() {
	if replayRunning != nil {
		replayRunning.srv.Close()
		replayRunning = nil
	}
}

// replayErr wraps setup failures with the flag that caused them.
func replayErr(err error) error { return fmt.Errorf("--replay: %w", err) }
