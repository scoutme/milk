package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetFileChangeListenerAndRemove(t *testing.T) {
	orig := fileChangeListener
	defer func() { fileChangeListener = orig }()

	var got []string
	SetFileChangeListener(func(id string) { got = append(got, id) })
	if fileChangeListener == nil {
		t.Fatal("listener not registered")
	}

	RecordFileChange("sess-1", "/tmp/a.go", ChangeModified)
	RecordFileChange("", "/tmp/a.go", ChangeModified) // empty id: no callback
	RecordFileChange("sess-1", "", ChangeModified)    // empty path: no callback
	RemoveFileChange("sess-1", "/tmp/a.go")
	RemoveFileChange("sess-1", "/tmp/never") // absent path: still notifies
	RemoveFileChange("missing-sess", "/x")   // absent session: no panic

	if len(got) != 4 {
		t.Fatalf("listener calls = %v, want 4 entries", got)
	}
	for _, id := range got[:3] {
		if id != "sess-1" {
			t.Errorf("listener got %q, want sess-1", id)
		}
	}
	if got[3] != "missing-sess" {
		t.Errorf("4th listener call = %q, want missing-sess (listener fires even for absent sessions)", got[3])
	}
	if _, ok := FileChange("sess-1", "/tmp/a.go"); ok {
		t.Error("path must be dropped after RemoveFileChange")
	}

	SetFileChangeListener(nil)
	if fileChangeListener != nil {
		t.Fatal("SetFileChangeListener(nil) must unset")
	}
	RecordFileChange("sess-1", "/tmp/b.go", ChangeModified) // no callback, no panic
}

func TestExportTextColorizedWithOptions(t *testing.T) {
	s := &Session{
		ID:        "exp-1",
		Name:      "demo",
		CWD:       "/work",
		CreatedAt: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
		State:     StateLocal,
		History: []Turn{
			{Role: RoleUser, Content: "hello", Timestamp: time.Now()},
			{Role: RoleAssistant, Content: "world", Timestamp: time.Now()},
		},
	}
	got := ExportTextColorizedWithOptions(s, ExportOptions{})
	if !strings.Contains(got, "session: exp-1") {
		t.Errorf("missing session header:\n%s", got)
	}
	if !strings.Contains(got, "\x1b[") {
		t.Errorf("colorized output missing ANSI escapes:\n%q", got)
	}
	// NoReasoning also flows through the colorized variant.
	got2 := ExportTextColorizedWithOptions(s, ExportOptions{NoReasoning: true})
	if !strings.Contains(got2, "\x1b[") {
		t.Error("NoReasoning colorized output missing ANSI escapes")
	}
	plain := ExportText(s)
	if strings.Contains(plain, "\x1b[") {
		t.Error("ExportText must not colorize")
	}
}

func TestSessionClone(t *testing.T) {
	s := &Session{
		ID:      "c1",
		Name:    "n",
		State:   StateLocal,
		History: []Turn{{Role: RoleUser, Content: "a"}},
		Tokens:  map[string]*TokenUsage{"m\x00role": {Model: "m", Agent: "role", Prompt: 10}},
	}
	c := s.Clone()
	if c == s {
		t.Fatal("Clone must return a different pointer")
	}
	if c.ID != "c1" || len(c.History) != 1 {
		t.Fatalf("clone fields: %+v", c)
	}
	// Deep copies: mutating the clone's history/tokens must not touch the original.
	c.History = append(c.History, Turn{Role: RoleAssistant, Content: "b"})
	c.Tokens["m\x00role"].Prompt = 999
	if len(s.History) != 1 {
		t.Error("original history mutated")
	}
	if s.Tokens["m\x00role"].Prompt != 10 {
		t.Error("original tokens mutated")
	}
	// Nil tokens clone fine.
	empty := &Session{ID: "e"}
	if ec := empty.Clone(); ec.Tokens != nil {
		t.Error("nil tokens must clone to nil")
	}
}

func TestTokensSnapshot(t *testing.T) {
	s := &Session{}
	if got := s.TokensSnapshot(); len(got) != 0 {
		t.Errorf("empty snapshot = %v", got)
	}
	s.AddTokens("model-a", "local", 100, 50)
	s.AddTokensFull("model-a", "local", 10, 5, 3, 2)
	snap := s.TokensSnapshot()
	u, ok := snap["model-a\x00local"]
	if !ok || u.Prompt != 110 || u.Completion != 55 || u.CacheRead != 3 || u.CacheCreation != 2 {
		t.Fatalf("snapshot entry: %+v ok=%v", u, ok)
	}
	// Snapshot is a copy: mutating it must not affect the session.
	u.Prompt = -1
	if s.TokensSnapshot()["model-a\x00local"].Prompt == -1 {
		t.Error("snapshot must be a copy")
	}
}

func TestTurnCountHelpers(t *testing.T) {
	s := &Session{}
	s.History = []Turn{
		{Role: RoleUser, Agent: AgentLocal, Content: "u1"},
		{Role: RoleAssistant, Agent: AgentEscalation, Content: "esc1"},
		{Role: RoleUser, Agent: AgentEscalation, Content: "u2"},
		{Role: RoleAssistant, Agent: AgentLocal, Content: "l1"},
		{Role: RoleAssistant, Agent: AgentEscalation, Content: "esc2"},
	}
	if got := s.EscalationTurnCount(); got != 2 {
		t.Errorf("EscalationTurnCount = %d, want 2", got)
	}
	if got := s.LocalTurnCount(); got != 1 {
		t.Errorf("LocalTurnCount = %d, want 1", got)
	}
	if got := s.LocalUserTurnCount(); got != 1 {
		t.Errorf("LocalUserTurnCount = %d, want 1", got)
	}
	if got := s.UserTurnCount(); got != 2 {
		t.Errorf("UserTurnCount = %d, want 2", got)
	}
	if got := s.EscalationOutputBytesSince(0); got != len("esc1")+len("esc2") {
		t.Errorf("EscalationOutputBytesSince(0) = %d", got)
	}
	if got := s.EscalationOutputBytesSince(1); got != len("esc2") {
		t.Errorf("EscalationOutputBytesSince(1) = %d, want %d", got, len("esc2"))
	}
	if got := s.EscalationOutputBytesSince(5); got != 0 {
		t.Errorf("EscalationOutputBytesSince(5) = %d, want 0", got)
	}
	if got := s.LocalOutputBytesSince(0); got != len("l1") {
		t.Errorf("LocalOutputBytesSince = %d", got)
	}
}

func TestPrimaryEverActive(t *testing.T) {
	esc := &Session{History: []Turn{{Role: RoleAssistant, Agent: AgentEscalation}}}
	if PrimaryEverActive(esc) {
		t.Error("escalation-only session must report primary inactive")
	}
	mixed := &Session{History: []Turn{
		{Role: RoleAssistant, Agent: AgentEscalation},
		{Role: RoleUser, Agent: AgentLocal},
	}}
	if !PrimaryEverActive(mixed) {
		t.Error("session with a local turn must report primary active")
	}
}

func TestNoticeAndSteeredInput(t *testing.T) {
	s := &Session{}
	s.AddNotice("first")
	s.AddNotice("second")
	if len(s.PendingNotices) != 2 || s.PendingNotices[0] != "first" {
		t.Fatalf("notices = %v", s.PendingNotices)
	}
	s.AddSteeredInput("line1")
	s.AddSteeredInput("line2")
	if len(s.SteeredPending) != 2 || s.SteeredPending[1] != "line2" {
		t.Fatalf("steered = %v", s.SteeredPending)
	}
}

func TestTransitionAndForceState(t *testing.T) {
	s := &Session{State: StateRouting}
	if !s.Transition(StateLocal) || !s.Transition(StateEscalation) {
		t.Error("routing must allow local and escalation")
	}
	if s.Transition(StateEscalationWaiting) {
		t.Error("routing must not jump to escalation_waiting")
	}

	s.ForceState(StateEscalation)
	if s.State != StateEscalation {
		t.Fatalf("ForceState = %v", s.State)
	}
	if !s.Transition(StateEscalationWaiting) || !s.Transition(StateRouting) {
		t.Error("escalation transitions")
	}
	if s.Transition(StateLocal) {
		t.Error("escalation must not jump to local")
	}

	s.ForceState(StateEscalationWaiting)
	if !s.Transition(StateEscalation) || !s.Transition(StateRouting) {
		t.Error("escalation_waiting transitions")
	}
	if s.Transition(StateLocal) {
		t.Error("escalation_waiting must not jump to local")
	}

	s.ForceState(StateLocal)
	if !s.Transition(StateEscalation) || !s.Transition(StateRouting) {
		t.Error("local transitions")
	}
	if s.Transition(StateLocal) || s.Transition(StateEscalationWaiting) {
		t.Error("local must not self-transition or jump to waiting")
	}

	// Unknown state: no transition valid.
	s.ForceState(State("bogus"))
	if s.Transition(StateLocal) {
		t.Error("bogus state must reject transitions")
	}
}

func TestAmbiguousErrorString(t *testing.T) {
	err := &AmbiguousError{Ref: "abc", Matches: 3}
	got := err.Error()
	if !strings.Contains(got, `"abc"`) || !strings.Contains(got, "3 matches") {
		t.Errorf("Error() = %q", got)
	}
}

func TestStoreDir(t *testing.T) {
	dir, err := Dir()
	if err != nil {
		t.Fatalf("Dir: %v", err)
	}
	if !strings.HasSuffix(dir, "sessions") {
		t.Errorf("Dir = %q, want .../sessions", dir)
	}
	// indexPath/sessionPath are derived from the same root.
	ip, err := indexPath()
	if err != nil {
		t.Fatalf("indexPath: %v", err)
	}
	if filepath.Base(ip) != "index.json" || filepath.Dir(ip) != dir {
		t.Errorf("indexPath = %q", ip)
	}
	sp, err := sessionPath("xyz")
	if err != nil {
		t.Fatalf("sessionPath: %v", err)
	}
	if sp != filepath.Join(dir, "xyz.json") {
		t.Errorf("sessionPath = %q", sp)
	}
}

func TestLoadIndexErrors(t *testing.T) {
	dir, err := sessionsDir()
	if err != nil {
		t.Fatal(err)
	}
	// Invalid JSON in index.json → error (sandboxed root is ours for the run).
	path := filepath.Join(dir, "index.json")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.ReadFile(path)
	defer func() {
		if orig == nil {
			_ = os.Remove(path)
		} else {
			_ = os.WriteFile(path, orig, 0o600)
		}
	}()
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadIndex(); err == nil {
		t.Fatal("corrupt index must error")
	}
	// Restore a valid index so later tests in this package are unaffected.
	if orig != nil {
		if err := os.WriteFile(path, orig, 0o600); err != nil {
			t.Fatal(err)
		}
	} else {
		_ = os.Remove(path)
	}
}

func TestWriteFileAtomic_ErrorPaths(t *testing.T) {
	dir := t.TempDir()
	// Destination in a missing directory: tmp write fails.
	if err := writeFileAtomic(filepath.Join(dir, "missing", "f"), []byte("x"), 0o600); err == nil {
		t.Error("writeFileAtomic into missing dir must fail")
	}
	// Success path leaves no tmp behind.
	dst := filepath.Join(dir, "ok")
	if err := writeFileAtomic(dst, []byte("data"), 0o600); err != nil {
		t.Fatalf("writeFileAtomic: %v", err)
	}
	if _, err := os.Stat(dst + ".tmp"); !os.IsNotExist(err) {
		t.Error("tmp file left behind")
	}
	got, _ := os.ReadFile(dst)
	if string(got) != "data" {
		t.Errorf("content = %q", got)
	}
}

func TestSaveIndexAndLoadIndexRoundTrip(t *testing.T) {
	idx := index{
		"/cwd/a": {{ID: "s1", Name: "n1", LastUsed: time.Now().UTC().Truncate(time.Second)}},
	}
	if err := saveIndex(idx); err != nil {
		t.Fatalf("saveIndex: %v", err)
	}
	loaded, err := loadIndex()
	if err != nil {
		t.Fatalf("loadIndex: %v", err)
	}
	entries := loaded["/cwd/a"]
	if len(entries) != 1 || entries[0].ID != "s1" || entries[0].Name != "n1" {
		t.Fatalf("loaded = %+v", entries)
	}
}
