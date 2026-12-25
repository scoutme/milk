package main

import (
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/session"
)

// newACPHostNoteSession builds the minimal acpSession the slash path needs:
// an interactiveState bound to an in-memory session. No conn — /tasks never
// notifies, and recordSlashNote only touches the state's queue.
func newACPHostNoteSession() *acpSession {
	return &acpSession{st: &interactiveState{sess: &session.Session{}}}
}

// hostNoteCount counts history turns that are host notes: RoleUser turns with
// no agent that carry the [milk] prefix.
func hostNoteCount(sess *session.Session) int {
	n := 0
	for _, t := range sess.History {
		if t.Role == session.RoleUser && t.Agent == "" && strings.HasPrefix(t.Content, "[milk]") {
			n++
		}
	}
	return n
}

// A slash result must land in session history as a host note, not only in the
// client echo — the pre-#575 TUI bug over ACP (issue #576).
func TestACPSlashCommandResultReachesSession(t *testing.T) {
	as := newACPHostNoteSession()
	handled, out, dispatch := as.runSlashCommand(nil, "/tasks")
	if !handled {
		t.Fatal("/tasks was not handled as a command")
	}
	if dispatch != "" {
		t.Fatalf("unexpected dispatch %q", dispatch)
	}
	if out == "" {
		t.Fatal("empty command output")
	}
	if hostNoteCount(as.st.sess) != 1 {
		t.Fatalf("host note not recorded: history has %d host notes", hostNoteCount(as.st.sess))
	}
	if got := as.st.sess.History[len(as.st.sess.History)-1].Content; got != out {
		t.Fatalf("recorded note %q != output %q", got, out)
	}
}

// The TUI-only fallback (a registry command deliberately absent from the ACP
// table — /panel is TUI-bound) is client UX and must not enter history; so
// must session-switch commands (hostNoteEligible).
func TestACPSlashCommandFallbackAndSwitchNotRecorded(t *testing.T) {
	as := newACPHostNoteSession()
	handled, out, _ := as.runSlashCommand(nil, "/panel")
	if !handled || !strings.Contains(out, "only available in the milk TUI") {
		t.Fatalf("fallback message missing: handled=%v out=%q", handled, out)
	}
	if n := hostNoteCount(as.st.sess); n != 0 {
		t.Fatalf("fallback message recorded: %d host notes", n)
	}

	as.recordSlashNote(cmdNew, "switched session")
	if n := hostNoteCount(as.st.sess); n != 0 {
		t.Fatalf("session-switch output recorded: %d host notes", n)
	}
}

// Mid-turn results (busy-safe commands) must queue, not append: the running
// turn's goroutine owns History. The turn's drain then records them.
func TestACPHostNoteQueuesWhileTurnRuns(t *testing.T) {
	as := newACPHostNoteSession()
	as.st.queueHostNote("[milk] permissions: allow-all", true)
	if n := hostNoteCount(as.st.sess); n != 0 {
		t.Fatalf("note drained while turn running: %d host notes", n)
	}
	as.st.drainHostNotes()
	if n := hostNoteCount(as.st.sess); n != 1 {
		t.Fatalf("note not drained after turn: %d host notes", n)
	}
	// A second drain is a no-op — the queue was emptied, not copied.
	as.st.drainHostNotes()
	if n := hostNoteCount(as.st.sess); n != 1 {
		t.Fatalf("drain not idempotent: %d host notes", n)
	}
}

// Eligible results drain immediately when no turn runs (idle queue-time).
func TestACPHostNoteDrainsWhenIdle(t *testing.T) {
	as := newACPHostNoteSession()
	as.st.queueHostNote("[milk] task 12345678 marked done", false)
	if n := hostNoteCount(as.st.sess); n != 1 {
		t.Fatalf("idle note not drained: %d host notes", n)
	}
}

// The queue's defensive guards are no-ops, never panics: a nil state (the
// TUI wrapper pre-checks, but the state method guards itself), an empty note,
// and a state whose session is not bound yet — where a queued note waits
// instead of being lost, and flushes once a session arrives.
func TestACPHostNoteQueueGuards(t *testing.T) {
	var nilState *interactiveState
	nilState.queueHostNote("[milk] x", false)
	nilState.drainHostNotes()

	unbound := &interactiveState{}
	unbound.queueHostNote("", false)         // empty: dropped, never queued
	unbound.queueHostNote("[milk] x", false) // queued; nothing to drain into yet
	unbound.drainHostNotes()
	if unbound.sess != nil {
		t.Fatal("nil-sess drain bound a session")
	}

	unbound.sess = &session.Session{}
	unbound.drainHostNotes()
	if n := hostNoteCount(unbound.sess); n != 1 {
		t.Fatalf("queued note lost across the unbound window: %d host notes", n)
	}
}
