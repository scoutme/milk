package showcase

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/session"
)

// buildDeriveFixture mirrors a real session's shape (verified against live
// session files): human turns carry Agent=primary, escalation injections
// carry Agent=escalation, and BOTH turns of a pair share one flush stamp.
func buildDeriveFixture(t0, t1, t2 time.Time) *session.Session {
	return &session.Session{
		ID:  "sess-derive",
		CWD: "/tmp/ws",
		History: []session.Turn{
			{Role: session.RoleUser, Agent: session.AgentLocal, Content: "hello world", Timestamp: t0},
			{Role: session.RoleAssistant, Agent: session.AgentLocal, Content: "hi", Timestamp: t0},
			// Escalation-injected user turn: not typed by a human, must be skipped.
			{Role: session.RoleUser, Agent: session.AgentEscalation, Content: "injected escalation prompt", Timestamp: t1},
			// Context block + multi-line prompt: cleaned to what a human would type.
			{Role: session.RoleUser, Agent: session.AgentLocal,
				Content:   "<milk-context>\n[Remembered facts]\n- secret\n</milk-context>\nFix the\n  bug\n",
				Timestamp: t2},
			{Role: session.RoleAssistant, Agent: session.AgentLocal, Content: "done", Timestamp: t2},
		},
	}
}

func TestDeriveSession_OneBeatPerHumanTurn(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(30 * time.Second)
	t2 := t0.Add(5 * time.Second)

	m, err := DeriveSession(buildDeriveFixture(t0, t1, t2), DeriveOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Beats) != 2 {
		t.Fatalf("got %d beats, want 2 (escalation turn skipped)", len(m.Beats))
	}

	// Beat 1: no sleep (first turn), the proven turn pair, the raw prompt.
	b1 := m.Beats[0]
	if b1.ID != "turn-1" {
		t.Errorf("beat 1 id = %q", b1.ID)
	}
	if len(b1.Steps) != 3 {
		t.Fatalf("beat 1 steps = %d, want 3 (type, enter+wait, wait_absent)", len(b1.Steps))
	}
	if b1.Steps[0].Type != "hello world" || b1.Steps[0].SleepMS != 0 {
		t.Errorf("beat 1 first step = %+v, want type=hello world with no sleep", b1.Steps[0])
	}
	if b1.Steps[1].Key != "Enter" || b1.Steps[1].Wait != "role:PRIMARY" {
		t.Errorf("beat 1 enter step = %+v, want Enter + wait role:PRIMARY", b1.Steps[1])
	}
	if b1.Steps[2].WaitAbsent != "role:PRIMARY" {
		t.Errorf("beat 1 last step = %+v, want wait_absent role:PRIMARY", b1.Steps[2])
	}

	// Beat 2: idle gap = t2 - t0 (pair stamps), context stripped, one line.
	b2 := m.Beats[1]
	if got := b2.Steps[0].SleepMS; got != 5000 {
		t.Errorf("beat 2 sleep = %dms, want 5000 (pair-flush delta)", got)
	}
	if got := b2.Steps[1].Type; got != "Fix the bug" {
		t.Errorf("beat 2 prompt = %q, want %q (context stripped, whitespace collapsed)", got, "Fix the bug")
	}
	if strings.Contains(strings.Join([]string{b2.Steps[1].Type, b2.Note}, " "), "milk-context") {
		t.Error("context block leaked into the typed prompt or note")
	}

	// Manifest-level fields.
	if m.Workdir != "/tmp/ws" || m.Launch != "--new" || !m.AllowTools {
		t.Errorf("manifest wiring: workdir=%q launch=%q allowTools=%v", m.Workdir, m.Launch, m.AllowTools)
	}
	if m.Timeout != 120*time.Second {
		t.Errorf("timeout = %v, want 120s (live-model headroom)", m.Timeout)
	}
	if m.Terminal.Cols != 226 || m.Terminal.Width != 1900 {
		t.Errorf("terminal defaults: %+v", m.Terminal)
	}
}

// replay_session is the source's ABSOLUTE path when known: the subject
// runs under the showcase's config root, where a bare id from another
// root would not resolve. Without a path the bare id stays (same-root
// re-records keep working).
func TestDeriveSession_StampsSourcePath(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	sess := buildDeriveFixture(t0, t0.Add(30*time.Second), t0.Add(5*time.Second))

	m, err := DeriveSession(sess, DeriveOpts{SessionPath: "/store/sessions/abc.json"})
	if err != nil {
		t.Fatal(err)
	}
	if m.ReplaySession != "/store/sessions/abc.json" {
		t.Errorf("replay_session = %q, want the absolute source path", m.ReplaySession)
	}

	m, err = DeriveSession(sess, DeriveOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if m.ReplaySession != sess.ID {
		t.Errorf("replay_session = %q, want the bare id when no path is known", m.ReplaySession)
	}
}

func TestDeriveSession_GapClamps(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	opts := DeriveOpts{MinGapMS: 600, MaxGapMS: 8000}

	// Idle shorter than the floor (300ms of dead air must still show a beat
	// boundary on camera).
	m, err := DeriveSession(buildDeriveFixture(t0, t0.Add(time.Second), t0.Add(300*time.Millisecond)), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Beats[1].Steps[0].SleepMS; got != 600 {
		t.Errorf("short gap clamped to %d, want floor 600", got)
	}

	// Idle longer than the cap (an overnight session must not become dead air).
	m, err = DeriveSession(buildDeriveFixture(t0, t0.Add(time.Hour), t0.Add(2*time.Hour)), opts)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Beats[1].Steps[0].SleepMS; got != 8000 {
		t.Errorf("long gap clamped to %d, want cap 8000", got)
	}
}

func TestDeriveSession_RejectsEmptySession(t *testing.T) {
	if _, err := DeriveSession(&session.Session{ID: "x"}, DeriveOpts{}); err == nil {
		t.Fatal("a session with no human turns must be an error, not an empty manifest")
	}
	if _, err := DeriveSession(nil, DeriveOpts{}); err == nil {
		t.Fatal("nil session must be an error")
	}
}

// TestMarshalDerive_RoundTrips through the real Load(): the emitted YAML
// must be a manifest Load accepts (the timeout rewrite is the one transform
// beyond yaml.Marshal).
func TestMarshalDerive_RoundTrips(t *testing.T) {
	t0 := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m, err := DeriveSession(buildDeriveFixture(t0, t0, t0.Add(3*time.Second)), DeriveOpts{})
	if err != nil {
		t.Fatal(err)
	}
	data, err := MarshalDerive(m)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "timeout: 2m0s") {
		t.Errorf("timeout not human-readable in output:\n%s", data)
	}
	path := filepath.Join(t.TempDir(), "derived.yaml")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatalf("derived manifest must Load(): %v\n%s", err, data)
	}
	if len(loaded.Beats) != len(m.Beats) {
		t.Errorf("round-trip beats = %d, want %d", len(loaded.Beats), len(m.Beats))
	}
	if loaded.Timeout != 120*time.Second {
		t.Errorf("round-trip timeout = %v, want 120s", loaded.Timeout)
	}
}
