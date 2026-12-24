package main

import (
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/tasks"
)

// newHostNoteModel builds a minimal model whose slash results can be
// recorded: a real session (temp root) and shared interactive state.
func newHostNoteModel(t *testing.T) *model {
	t.Helper()
	sess, err := session.New(t.TempDir(), "hostnote-test")
	if err != nil {
		t.Fatalf("session.New: %v", err)
	}
	return &model{
		st:         &interactiveState{sess: sess},
		transcript: &strings.Builder{},
	}
}

func TestHostNoteEligible(t *testing.T) {
	for _, tc := range []struct {
		cmd  string
		want bool
	}{
		{"/task", true},
		{"/tasks", true},
		{"/config", true},
		{"/escalate", true},
		{"/mcp", true},
		// Session-switch mechanics: the freshly bound session has no use
		// for them.
		{"/new", false},
		{"/clear", false},
		{"/drop", false},
		{"/resume", false},
	} {
		if got := hostNoteEligible(tc.cmd); got != tc.want {
			t.Errorf("hostNoteEligible(%q) = %v, want %v", tc.cmd, got, tc.want)
		}
	}
}

func TestQueueHostNote_IdleFlushesIntoHistory(t *testing.T) {
	m := newHostNoteModel(t)
	m.queueHostNote("[milk] task abc123 marked done")

	if len(m.st.hostNotes) != 0 {
		t.Fatalf("queue not drained while idle: %v", m.st.hostNotes)
	}
	if len(m.st.sess.History) != 1 {
		t.Fatalf("want 1 recorded turn, got %d", len(m.st.sess.History))
	}
	h := m.st.sess.History[0]
	if h.Role != session.RoleUser {
		t.Errorf("role = %q, want %q (host note as user turn)", h.Role, session.RoleUser)
	}
	if h.Agent != "" {
		t.Errorf("agent = %q, want empty so every agent replays the note", h.Agent)
	}
	if !strings.Contains(h.Content, "marked done") {
		t.Errorf("content = %q, want the command result", h.Content)
	}
}

func TestQueueHostNote_BusyQueuesUntilDrained(t *testing.T) {
	m := newHostNoteModel(t)
	m.busy = true
	m.queueHostNote("note-while-busy")

	if len(m.st.sess.History) != 0 {
		t.Fatalf("history written from the UI goroutine while a turn runs (race)")
	}
	if len(m.st.hostNotes) != 1 {
		t.Fatalf("want 1 queued note, got %d", len(m.st.hostNotes))
	}

	// Turn completion (handleAgentDone) / next dispatch start drains.
	m.busy = false
	m.drainHostNotes()
	if len(m.st.sess.History) != 1 {
		t.Fatalf("queued note not landed at drain: %d turns", len(m.st.sess.History))
	}
	// Second drain is a no-op — notes are taken, not copied.
	m.drainHostNotes()
	if len(m.st.sess.History) != 1 {
		t.Fatalf("drain not idempotent: %d turns", len(m.st.sess.History))
	}
}

func TestQueueHostNote_NoSessionIsNoop(t *testing.T) {
	var m model          // no st at all
	m.queueHostNote("x") // must not panic

	m2 := &model{st: &interactiveState{}} // st without a session
	m2.queueHostNote("x")
	m2.drainHostNotes()
	if len(m2.st.hostNotes) != 1 {
		t.Fatalf("note without a session must stay queued, got %d", len(m2.st.hostNotes))
	}
}

// TestHandleTaskCmd_RecordsResultInHistory is the regression test for the
// showcase-tour bug: `/task done` must put `marked done` where the model's
// next turn can see it — the transcript alone was never enough.
func TestHandleTaskCmd_RecordsResultInHistory(t *testing.T) {
	m := newHostNoteModel(t)
	ts, err := tasks.New(t.TempDir(), "sess1")
	if err != nil {
		t.Fatalf("tasks.New: %v", err)
	}
	if _, err := ts.Create("hostnote-tour-demo", nil); err != nil {
		t.Fatalf("Create: %v", err)
	}
	m.taskStore = ts

	_, _ = m.handleTaskCmd("done hostnote-tour-demo")
	if !strings.Contains(m.transcript.String(), "marked done") {
		t.Errorf("transcript missing the result: %q", m.transcript.String())
	}
	if len(m.st.sess.History) != 1 {
		t.Fatalf("want the result recorded as a host note, got %d turns", len(m.st.sess.History))
	}
	h := m.st.sess.History[0]
	if h.Role != session.RoleUser || !strings.Contains(h.Content, "marked done") {
		t.Errorf("history turn = (%q, %q), want user turn carrying `marked done`", h.Role, h.Content)
	}
}
