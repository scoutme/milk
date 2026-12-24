package main

import (
	"github.com/scoutme/milk/internal/session"
)

// Host notes make slash-command results visible to the model. The transcript
// is display-only (appendTranscript writes the viewport, never session
// history), so without a history record the next turn's model still believes
// its last known state: after `/task done` it would narrate the task as
// pending while "marked done" sat on screen. Found while recording the
// showcase tour (2026-12-24) — two recordings both ended with the model
// contradicting the completed task, because its most recent model-visible
// fact was its own create_task result (pending).
//
// Queue discipline: session.History is not synchronized, and dispatch turns
// append to it from their own goroutine — a UI-goroutine append while a turn
// runs would race (CI runs -race). Notes are therefore queued on
// interactiveState and drained only where no concurrent writer can exist:
//   - immediately at queue time while no turn is running (m.busy false),
//   - at turn completion (handleAgentDone — the dispatch goroutine has
//     finished; its completion message is happens-after its appends),
//   - at dispatchAgent start (the turn goroutine has not started yet).
//
// queue discipline: TUI — idle queue-time, handleAgentDone, dispatchAgent
// start; ACP — command execution under turnMu (no model turn of its own),
// busy-safe commands queue-only, runTurn drains at start and end (issue
// #576).

// hostNoteEligible reports whether a slash command's shared-tail output
// should be recorded for the model. Session-switch commands are excluded:
// their output describes the switch mechanics, which the freshly bound
// session has no use for.
//
// Commands handled outside the shared output tail never reach this check and
// are deliberately not recorded: display-only helpers (/help, /panel, /tips,
// /think, /colorize, /tools, /history, /queue, /root), /forget and /agent
// (their effects already reach the model through the memory and config
// layers), /bg (job results arrive with the follow-up prompt), and
// restart/reload notices (config reaches the model via prompt rebuild).
func hostNoteEligible(cmd string) bool {
	switch cmd {
	case cmdNew, cmdClear, cmdDrop, cmdResume:
		return false
	}
	return true
}

// queueHostNote appends a slash result to the shared queue and drains it
// immediately unless a turn is running elsewhere (turnRunning). It lives on
// interactiveState so both hosts share one implementation: the TUI wraps it
// with its m.busy flag, ACP with its own turn state (acp_commands.go /
// acp_session.go — issue #576).
func (st *interactiveState) queueHostNote(text string, turnRunning bool) {
	if st == nil || text == "" {
		return
	}
	st.hostNotesMu.Lock()
	st.hostNotes = append(st.hostNotes, text)
	st.hostNotesMu.Unlock()
	if !turnRunning {
		st.drainHostNotes()
	}
}

// drainHostNotes moves every queued note into session history as a user turn
// and persists the session. Callers must guarantee no turn is appending to
// History concurrently (see the queue discipline above).
func (st *interactiveState) drainHostNotes() {
	if st == nil || st.sess == nil {
		return
	}
	st.hostNotesMu.Lock()
	notes := st.hostNotes
	st.hostNotes = nil
	st.hostNotesMu.Unlock()
	if len(notes) == 0 {
		return
	}
	for _, n := range notes {
		st.sess.AddTurn(session.Turn{Role: session.RoleUser, Content: n})
	}
	_ = session.Save(st.sess)
}

// queueHostNote is the TUI wrapper: m.busy is this host's turn-running flag.
func (m *model) queueHostNote(text string) {
	if m.st == nil {
		return
	}
	m.st.queueHostNote(text, m.busy)
}

// flushHostNotesIfIdle drains the queue only when no turn is running —
// History must not be written from the UI goroutine while the dispatch
// goroutine is appending.
func (m *model) flushHostNotesIfIdle() {
	if m.busy {
		return
	}
	m.drainHostNotes()
}

// drainHostNotes is the TUI wrapper; callers guarantee no dispatch turn is
// appending concurrently (see the queue discipline above).
func (m *model) drainHostNotes() {
	m.st.drainHostNotes()
}
