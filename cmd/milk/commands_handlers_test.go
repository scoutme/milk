package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/oversight"
	"github.com/scoutme/milk/internal/session"
	"github.com/scoutme/milk/internal/tasks"
	"github.com/scoutme/milk/internal/testutil"
	"github.com/scoutme/milk/internal/updater"
)

// newCmdTestModel builds a model on a sandboxed HOME and a fresh temp cwd so
// config saves land in the sandbox and project-local config can be created on
// demand. Notifier is Noop; the router is nil (these handlers never dispatch).
func newCmdTestModel(t *testing.T) model {
	t.Helper()
	testutil.SandboxHome(t)
	dir := t.TempDir()
	sess, err := session.New(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	st := &interactiveState{sess: sess, cwd: dir, notifier: oversight.Noop{}}
	m := newModel(context.Background(), st, nil, dispatchAgents{}, nil)
	m.width = 400
	return m
}

// cmdOut returns the transcript text of the model a handler returned.
func cmdOut(t *testing.T, tm tea.Model, cmd string) string {
	t.Helper()
	m, ok := tm.(model)
	if !ok {
		t.Fatalf("%s: handler returned %T, want model", cmd, tm)
	}
	return m.transcript.String()
}

// --- /config -------------------------------------------------------------

// TestHandleConfigCmd_CoversBareShowAndUsage dispatches /config through the
// real slash entry point: bare renders the merged JSON, show renders the
// annotated view (both with and without a local config file), and an unknown
// subcommand gets the usage line.
func TestHandleConfigCmd_CoversBareShowAndUsage(t *testing.T) {
	m := newCmdTestModel(t)

	up, _ := m.handleSlashInput(cmdConfig, "")
	out := cmdOut(t, up, "/config")
	if !strings.Contains(out, "```json") {
		t.Errorf("/config bare = %q, want JSON block", out)
	}

	up, _ = m.handleSlashInput(cmdConfig, "show")
	out = cmdOut(t, up, "/config show")
	if !strings.Contains(out, "no local config") {
		t.Errorf("/config show (no local) = %q, want the no-local-config line", out)
	}

	// A project-local config flips renderConfigShow onto the annotated path.
	localDir := filepath.Join(m.st.cwd, config.LocalConfigDir)
	if err := os.MkdirAll(localDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localDir, "config.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	up, _ = m.handleSlashInput(cmdConfig, "show")
	out = cmdOut(t, up, "/config show local")
	if !strings.Contains(out, "merged config") || !strings.Contains(out, "[local]") && !strings.Contains(out, "[default]") {
		t.Errorf("/config show (local) = %q, want annotated merged config", out)
	}

	up, _ = m.handleSlashInput(cmdConfig, "wat")
	out = cmdOut(t, up, "/config wat")
	if !strings.Contains(out, "usage: /config") {
		t.Errorf("/config wat = %q, want usage line", out)
	}
}

// TestHandleConfigOpen_NoEditorAndEditor covers both /config open branches:
// no resolvable editor → transcript error; a resolvable one → the suspended
// open command (never executed here) plus the transcript notice.
func TestHandleConfigOpen_NoEditorAndEditor(t *testing.T) {
	m := newCmdTestModel(t)
	t.Setenv("EDITOR", "")
	t.Setenv("VISUAL", "")

	// No editor: the configured candidate does not exist in PATH.
	m.st.cfg.ConfigEditors = []string{"milk-no-such-editor-for-tests"}
	up, _ := m.handleSlashInput(cmdConfig, "open")
	out := cmdOut(t, up, "/config open (no editor)")
	if !strings.Contains(out, "no editor found") {
		t.Errorf("/config open without editor = %q, want the no-editor notice", out)
	}

	// Editor found: returns the suspend command; do not run it.
	m.st.cfg.ConfigEditors = []string{"cat"}
	up, cmd := m.handleSlashInput(cmdConfig, "open")
	out = cmdOut(t, up, "/config open")
	if !strings.Contains(out, "opening") {
		t.Errorf("/config open = %q, want the opening notice", out)
	}
	if cmd == nil {
		t.Error("/config open with an editor must return the ExecProcess command")
	}
}

// TestHandleOpenCmd_MsgAndEditor covers /open path resolution (usage, @
// prefix, relative join against the session cwd) and handleOpenFileMsg's
// no-editor and editor branches, including the agent respCh reply.
func TestHandleOpenCmd_MsgAndEditor(t *testing.T) {
	m := newCmdTestModel(t)
	t.Setenv("EDITOR", "")
	t.Setenv("VISUAL", "")

	up, cmd := m.handleSlashInput(cmdOpen, "")
	out := cmdOut(t, up, "/open")
	if !strings.Contains(out, "usage: /open") {
		t.Errorf("/open bare = %q, want usage", out)
	}

	up, cmd = m.handleSlashInput(cmdOpen, "@cmd/milk/repl.go")
	if cmd == nil {
		t.Fatal("/open must return a command producing openFileMsg")
	}
	msg, ok := cmd().(openFileMsg)
	if !ok {
		t.Fatalf("/open cmd produced %T, want openFileMsg", cmd())
	}
	if want := filepath.Join(m.st.cwd, "cmd/milk/repl.go"); msg.path != want {
		t.Errorf("/open @path = %q, want %q", msg.path, want)
	}

	// handleOpenFileMsg with no editor: transcript error + agent reply.
	m.st.cfg.ConfigEditors = []string{"milk-no-such-editor-for-tests"}
	respCh := make(chan error, 1)
	up, _ = m.handleOpenFileMsg(openFileMsg{path: "/tmp/x.go", respCh: respCh})
	out = cmdOut(t, up, "openFileMsg (no editor)")
	if !strings.Contains(out, "no editor found") {
		t.Errorf("openFileMsg without editor = %q, want the no-editor notice", out)
	}
	if err := <-respCh; err == nil {
		t.Error("respCh must receive the no-editor error")
	}

	// handleOpenFileMsg with an editor: notice + ExecProcess (not run here).
	m.st.cfg.ConfigEditors = []string{"cat"}
	up, cmd = m.handleOpenFileMsg(openFileMsg{path: "/tmp/x.go"})
	out = cmdOut(t, up, "openFileMsg")
	if !strings.Contains(out, "opening") {
		t.Errorf("openFileMsg = %q, want the opening notice", out)
	}
	if cmd == nil {
		t.Error("openFileMsg with an editor must return the ExecProcess command")
	}
}

// --- /forget -------------------------------------------------------------

// forgetTestModel seeds a store with two percepts whose content shares the
// word "cache" and returns a model bound to it.
func forgetTestModel(t *testing.T) model {
	t.Helper()
	dir := t.TempDir()
	seed := `{"percepts":[` +
		`{"id":"aaaa1111bbbb2222","content":"cache warming percept","producer":"primary","w":0.5,"roles":{},"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"},` +
		`{"id":"cccc3333dddd4444","content":"cache invalidation percept","producer":"primary","w":0.5,"roles":{},"created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:00Z"}` +
		`],"engrams":[],"edges":[]}`
	if err := os.WriteFile(filepath.Join(dir, "global.json"), []byte(seed), 0o600); err != nil {
		t.Fatal(err)
	}
	mem, err := memory.NewStoreParams(dir, "sess", memory.Params{GlobalArchiveAfterDays: 14})
	if err != nil {
		t.Fatal(err)
	}
	m := newCmdTestModel(t)
	m.st.mem = mem
	m.mem = mem
	return m
}

// mustForgetPending runs /forget with term against m and returns the updated
// model with pendingForget armed (candidates found); it fails the test if the
// prompt was not armed or matched nothing.
func mustForgetPending(t *testing.T, m model, term string) model {
	t.Helper()
	up, _ := m.handleSlashInput(cmdForget, term)
	mm := up.(model)
	if mm.pendingForget == nil || len(mm.pendingForget.candidates) == 0 {
		t.Fatalf("/forget %q did not arm pendingForget: %#v", term, mm.pendingForget)
	}
	return mm
}

// TestHandleForgetCmd_SearchAndPrompt covers the /forget search surface:
// usage, store-less, no match, multiple matches (numbered list + position
// prompt) and the single-match y/N confirmation.
func TestHandleForgetCmd_SearchAndPrompt(t *testing.T) {
	m := forgetTestModel(t)

	up, _ := m.handleSlashInput(cmdForget, "")
	out := cmdOut(t, up, "/forget")
	if !strings.Contains(out, "usage: /forget") {
		t.Errorf("/forget bare = %q, want usage", out)
	}

	// Model without a memory store.
	bare := newCmdTestModel(t)
	up, _ = bare.handleSlashInput(cmdForget, "anything")
	out = cmdOut(t, up, "/forget (no store)")
	if !strings.Contains(out, "memory store not available") {
		t.Errorf("/forget without store = %q, want the no-store notice", out)
	}

	up, _ = m.handleSlashInput(cmdForget, "zzz-no-such-percept")
	out = cmdOut(t, up, "/forget (no match)")
	if !strings.Contains(out, "no percepts match") {
		t.Errorf("/forget no match = %q, want the no-match notice", out)
	}

	// Two candidates: numbered list + position prompt.
	up, _ = m.handleSlashInput(cmdForget, "cache")
	out = cmdOut(t, up, "/forget (multi)")
	if !strings.Contains(out, "aaaa11") || !strings.Contains(out, "cccc33") {
		t.Errorf("/forget multi = %q, want both short ids listed", out)
	}
	if !strings.Contains(out, "enter position (1-2)") {
		t.Errorf("/forget multi = %q, want the position prompt", out)
	}
	if mm := up.(model); mm.pendingForget == nil || len(mm.pendingForget.candidates) != 2 {
		t.Fatalf("pendingForget = %#v, want 2 candidates", mm.pendingForget)
	}

	// Single match: y/N confirmation instead.
	up, _ = m.handleSlashInput(cmdForget, "#aaaa1111bbbb2222")
	out = cmdOut(t, up, "/forget (single)")
	if !strings.Contains(out, "delete this percept? [y/N]") {
		t.Errorf("/forget single = %q, want the y/N prompt", out)
	}
	if up.(model).pendingForget == nil || len(up.(model).pendingForget.candidates) != 1 {
		t.Fatalf("pendingForget = %#v, want 1 candidate", up.(model).pendingForget)
	}
}

// TestResolveForget_Answers covers the confirmation answers: cancel words,
// y on a single match, numeric position, #id and bare-hex prefixes,
// unrecognised input, and the actual deletion against the store.
func TestResolveForget_Answers(t *testing.T) {
	// Cancel words.
	m := forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	m = m.resolveForget("")
	if !strings.Contains(m.transcript.String(), "cancelled") {
		t.Errorf("empty answer = %q, want cancelled", m.transcript.String())
	}
	if m.pendingForget != nil {
		t.Error("pendingForget must be cleared by resolveForget")
	}

	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	m = m.resolveForget("n")
	if !strings.Contains(m.transcript.String(), "cancelled") {
		t.Errorf("n answer = %q, want cancelled", m.transcript.String())
	}

	// Numeric position deletes one of two.
	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	m = m.resolveForget("2")
	out := m.transcript.String()
	if !strings.Contains(out, "deleted percept") {
		t.Errorf("position answer = %q, want deleted percept", out)
	}
	if left := m.mem.List(memory.ListOpts{Pattern: "cache", AllSessions: true}); len(left) != 1 {
		t.Errorf("after position delete: %d percepts, want 1", len(left))
	}

	// #id prefix deletes the named percept.
	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	m = m.resolveForget("#cccc3333dddd4444")
	if !strings.Contains(m.transcript.String(), "deleted percept") {
		t.Errorf("#id answer = %q, want deleted percept", m.transcript.String())
	}

	// Bare hex prefix (no #) also resolves to a candidate.
	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	m = m.resolveForget("aaaa1111")
	if !strings.Contains(m.transcript.String(), "deleted percept") {
		t.Errorf("hex answer = %q, want deleted percept", m.transcript.String())
	}

	// Single match via y.
	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "#aaaa1111bbbb2222")
	m = m.resolveForget("y")
	if !strings.Contains(m.transcript.String(), "deleted percept") {
		t.Errorf("y answer = %q, want deleted percept", m.transcript.String())
	}

	// Unrecognised selection cancels without deleting.
	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	before := m.mem.List(memory.ListOpts{Pattern: "cache", AllSessions: true})
	m = m.resolveForget("zzz")
	if !strings.Contains(m.transcript.String(), "unrecognised selection") {
		t.Errorf("bad answer = %q, want unrecognised selection", m.transcript.String())
	}
	after := m.mem.List(memory.ListOpts{Pattern: "cache", AllSessions: true})
	if len(after) != len(before) {
		t.Errorf("unrecognised answer deleted a percept: %d → %d", len(before), len(after))
	}
}

// TestIsHexPrefix pins the ID-prefix heuristic /forget relies on.
func TestIsHexPrefix(t *testing.T) {
	cases := map[string]bool{
		"":                      false,
		"ab":                    false, // too short
		"abc1":                  true,
		"ABCDEF12":              true,
		"xyz1":                  false, // non-hex
		"abc1g":                 false,
		strings.Repeat("a", 64): true,
		strings.Repeat("a", 65): false, // too long
	}
	for in, want := range cases {
		if got := isHexPrefix(in); got != want {
			t.Errorf("isHexPrefix(%q) = %v, want %v", in, got, want)
		}
	}
}

// TestHandleForgetKey covers the pending-confirmation key handler: Esc
// cancels, Enter reads the textarea answer through resolveForget, and other
// keys fall through to the textarea.
func TestHandleForgetKey(t *testing.T) {
	// Esc cancels.
	m := forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	up, _ := m.handleForgetKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !strings.Contains(cmdOut(t, up, "forget esc"), "cancelled") {
		t.Error("Esc must cancel the pending forget")
	}
	if up.(model).pendingForget != nil {
		t.Error("Esc must clear pendingForget")
	}

	// Enter with "y" deletes the single match.
	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "#aaaa1111bbbb2222")
	m.ta.SetValue("y")
	up, _ = m.handleForgetKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	out := cmdOut(t, up, "forget enter")
	if !strings.Contains(out, "deleted percept") {
		t.Errorf("Enter y = %q, want deleted percept", out)
	}

	// Any other key goes to the textarea without resolving.
	m = forgetTestModel(t)
	m = mustForgetPending(t, m, "cache")
	up, _ = m.handleForgetKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	if up.(model).pendingForget == nil {
		t.Error("a printable key must not resolve the pending forget")
	}
}

// --- /queue --------------------------------------------------------------

// TestHandleQueueCmd covers the busy-safe queue review surface: empty and
// populated listings, show (valid, missing arg, out of range), drop
// (all/last/index/empty/invalid), clear and the usage line.
func TestHandleQueueCmd(t *testing.T) {
	m := newCmdTestModel(t)
	st := m.st

	// Empty list.
	up, _ := m.handleSlashInput(cmdQueue, "")
	if !strings.Contains(cmdOut(t, up, "/queue"), "no queued prompts") {
		t.Error("empty /queue must say there are no queued prompts")
	}

	// Populated list, including the attachments hint on show.
	st.queuedPrompts = []queuedPrompt{
		{text: "first prompt", queuedAt: time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)},
		{text: "second prompt", queuedAt: time.Date(2026, 1, 1, 12, 1, 0, 0, time.UTC),
			attachments: []PendingAttachment{{Name: "a.txt", MIMEType: "text/plain", Data: []byte("x")}}},
		{text: "third prompt", queuedAt: time.Date(2026, 1, 1, 12, 2, 0, 0, time.UTC)},
	}

	up, _ = m.handleSlashInput(cmdQueue, "")
	out := cmdOut(t, up, "/queue list")
	if !strings.Contains(out, "3 queued prompt(s)") || !strings.Contains(out, "first prompt") {
		t.Errorf("/queue list = %q, want the 3 entries", out)
	}

	up, _ = m.handleSlashInput(cmdQueue, "show 2")
	out = cmdOut(t, up, "/queue show 2")
	if !strings.Contains(out, "second prompt") || !strings.Contains(out, "1 attachment(s)") {
		t.Errorf("/queue show 2 = %q, want entry text and attachment hint", out)
	}

	up, _ = m.handleSlashInput(cmdQueue, "show")
	if !strings.Contains(cmdOut(t, up, "/queue show"), "usage: /queue") {
		t.Error("/queue show without arg must show usage")
	}
	up, _ = m.handleSlashInput(cmdQueue, "show 9")
	if !strings.Contains(cmdOut(t, up, "/queue show 9"), "usage: /queue") {
		t.Error("/queue show out of range must show usage")
	}
	up, _ = m.handleSlashInput(cmdQueue, "show x")
	if !strings.Contains(cmdOut(t, up, "/queue show x"), "usage: /queue") {
		t.Error("/queue show non-numeric must show usage")
	}

	// drop by index.
	up, _ = m.handleSlashInput(cmdQueue, "drop 2")
	out = cmdOut(t, up, "/queue drop 2")
	if !strings.Contains(out, "dropped 1 queued prompt(s)") || len(st.queuedPrompts) != 2 {
		t.Errorf("drop 2: out=%q remaining=%d, want 1 dropped / 2 left", out, len(st.queuedPrompts))
	}

	// drop last.
	up, _ = m.handleSlashInput(cmdQueue, "drop")
	out = cmdOut(t, up, "/queue drop")
	if !strings.Contains(out, "dropped 1 queued prompt(s)") || len(st.queuedPrompts) != 1 {
		t.Errorf("drop last: out=%q remaining=%d, want 1 dropped / 1 left", out, len(st.queuedPrompts))
	}

	// drop with a bad index shows usage and keeps the queue.
	up, _ = m.handleSlashInput(cmdQueue, "drop 9")
	if !strings.Contains(cmdOut(t, up, "/queue drop 9"), "usage: /queue") || len(st.queuedPrompts) != 1 {
		t.Errorf("drop 9: want usage and unchanged queue, remaining=%d", len(st.queuedPrompts))
	}

	// drop all.
	up, _ = m.handleSlashInput(cmdQueue, "drop all")
	out = cmdOut(t, up, "/queue drop all")
	if !strings.Contains(out, "dropped 1 queued prompt(s)") || st.queuedPrompts != nil {
		t.Errorf("drop all: out=%q remaining=%#v, want queue emptied", out, st.queuedPrompts)
	}

	// drop all on an empty queue still reports zero dropped.
	up, _ = m.handleSlashInput(cmdQueue, "drop all")
	if !strings.Contains(cmdOut(t, up, "/queue drop all (empty)"), "dropped 0 queued prompt(s)") {
		t.Error("drop all on empty queue must report 0 dropped")
	}

	// clear.
	st.queuedPrompts = []queuedPrompt{{text: "x", queuedAt: time.Now()}}
	up, _ = m.handleSlashInput(cmdQueue, "clear")
	out = cmdOut(t, up, "/queue clear")
	if !strings.Contains(out, "dropped 1 queued prompt(s)") || st.queuedPrompts != nil {
		t.Errorf("clear: out=%q, want queue emptied", out)
	}

	// Unknown subcommand → usage.
	up, _ = m.handleSlashInput(cmdQueue, "frobnicate")
	if !strings.Contains(cmdOut(t, up, "/queue frobnicate"), "usage: /queue") {
		t.Error("unknown /queue subcommand must show usage")
	}
}

// --- /server -------------------------------------------------------------

// TestHandleServerCmd covers the sync surface of /server: agent resolution
// failures, status rendering, the no-run_cmd refusal, the start/stop
// hand-offs (their commands are returned but never executed — they would
// probe or manage a live process) and the usage line. The status probes only
// loopback, so a closed port fails fast without touching the network.
func TestHandleServerCmd(t *testing.T) {
	m := newCmdTestModel(t)
	m.st.cfg.Agents = []config.AgentConfig{
		{Name: "alpha", URL: "http://127.0.0.1:1", RunCmd: ""},
		{Name: "beta", URL: "http://127.0.0.1:1", RunCmd: "true"},
	}

	// Unknown agent on status.
	up, _ := m.handleSlashInput(cmdServer, "status ghost")
	if !strings.Contains(cmdOut(t, up, "/server status ghost"), `no agent named "ghost"`) {
		t.Error("/server status for unknown agent must report no such agent")
	}

	// Known agent status (loopback refused → stopped).
	up, _ = m.handleSlashInput(cmdServer, "status alpha")
	if !strings.Contains(cmdOut(t, up, "/server status alpha"), "url=") {
		t.Error("/server status must render the server status line")
	}

	// start for an agent with no run_cmd configured.
	up, _ = m.handleSlashInput(cmdServer, "start for alpha")
	if !strings.Contains(cmdOut(t, up, "/server start alpha"), "no run_cmd configured") {
		t.Error("/server start without run_cmd must refuse")
	}

	// start for an agent whose run_cmd exists but whose server is down:
	// returns the start command — do not run it (it would wait on a live
	// server).
	up, cmd := m.handleSlashInput(cmdServer, "start for beta")
	if !strings.Contains(cmdOut(t, up, "/server start beta"), "starting server") {
		t.Error("/server start must announce the start")
	}
	if cmd == nil {
		t.Error("/server start must return the start command")
	}

	// stop hands off to a command too — not executed here.
	up, cmd = m.handleSlashInput(cmdServer, "stop alpha")
	if cmd == nil {
		t.Error("/server stop must return the stop command")
	}

	// stop for an unknown agent fails before any hand-off.
	up, _ = m.handleSlashInput(cmdServer, "stop ghost")
	if !strings.Contains(cmdOut(t, up, "/server stop ghost"), `no agent named "ghost"`) {
		t.Error("/server stop for unknown agent must report no such agent")
	}

	// Unknown verb → usage.
	up, _ = m.handleSlashInput(cmdServer, "frobnicate")
	if !strings.Contains(cmdOut(t, up, "/server frobnicate"), "usage: /server") {
		t.Error("unknown /server verb must show usage")
	}
}

// --- /bash ---------------------------------------------------------------

// TestExecBash covers the direct_bash_allow list management: empty and
// populated listings, allow (new, duplicate, empty), deny (missing, empty,
// present) and the usage fallback, each save landing in the sandboxed HOME.
func TestExecBash(t *testing.T) {
	testutil.SandboxHome(t)
	dir := t.TempDir()
	st := &interactiveState{cwd: dir, notifier: oversight.Noop{}, cfg: config.Config{}}

	if out := execBash("", st); !strings.Contains(out, "(empty — all commands prompt for confirmation)") {
		t.Errorf("bare /bash = %q, want the empty-list notice", out)
	}
	if out := execBash("list", st); !strings.Contains(out, "(empty") {
		t.Errorf("/bash list = %q, want the empty-list notice", out)
	}

	if out := execBash("allow git ", st); !strings.Contains(out, `added "git"`) {
		t.Errorf("/bash allow = %q, want the added notice", out)
	}
	if out := execBash("allow git", st); !strings.Contains(out, `already in the allow list`) {
		t.Errorf("/bash allow dup = %q, want the duplicate notice", out)
	}
	if out := execBash("allow  ", st); !strings.Contains(out, "usage: /bash list") {
		t.Errorf("/bash allow empty = %q, want the generic usage (TrimSpace folds \"allow  \" to bare \"allow\", so the specific allow-usage line is unreachable)", out)
	}
	if out := execBash("list", st); !strings.Contains(out, "git") {
		t.Errorf("/bash list after allow = %q, want git listed", out)
	}

	if out := execBash("deny cargo", st); !strings.Contains(out, `not found in allow list`) {
		t.Errorf("/bash deny missing = %q, want the not-found notice", out)
	}
	if out := execBash("deny  ", st); !strings.Contains(out, "usage: /bash list") {
		t.Errorf("/bash deny empty = %q, want the generic usage (same TrimSpace fold as allow)", out)
	}
	if out := execBash("deny git", st); !strings.Contains(out, `removed "git"`) {
		t.Errorf("/bash deny = %q, want the removed notice", out)
	}
	if out := execBash("list", st); !strings.Contains(out, "(empty") {
		t.Errorf("/bash list after deny = %q, want the empty-list notice", out)
	}

	if out := execBash("frobnicate", st); !strings.Contains(out, "usage: /bash list") {
		t.Errorf("/bash unknown = %q, want usage", out)
	}

	// One dispatch through the slash entry point for the generic path.
	m := newCmdTestModel(t)
	up, _ := m.handleSlashInput(cmdBash, "list")
	if !strings.Contains(cmdOut(t, up, "/bash list"), "direct_bash_allow") {
		t.Error("/bash through handleSlashInput must render the allow list")
	}
}

// --- /history ------------------------------------------------------------

// TestHandleHistoryCmd covers the three /history modes and the bang-mode
// footnote.
func TestHandleHistoryCmd(t *testing.T) {
	m := newCmdTestModel(t)
	m.sessionHistory = []string{"one"}
	m.globalHistory = []string{"one", "two"}

	up, _ := m.handleSlashInput(cmdHistory, "")
	out := cmdOut(t, up, "/history")
	if !strings.Contains(out, "history mode: session") || !strings.Contains(out, "session: 1 entries, global: 2 entries") {
		t.Errorf("/history bare = %q, want the mode line with counts", out)
	}
	if up.(model).useGlobalHistory {
		t.Error("bare /history must keep session mode")
	}

	up, _ = m.handleSlashInput(cmdHistory, "global")
	out = cmdOut(t, up, "/history global")
	if !strings.Contains(out, "history navigation: global") || !up.(model).useGlobalHistory {
		t.Errorf("/history global: out=%q useGlobal=%v", out, up.(model).useGlobalHistory)
	}
	if up.(model).histIdx != -1 {
		t.Error("/history global must reset the history index")
	}

	up, _ = m.handleSlashInput(cmdHistory, "session")
	out = cmdOut(t, up, "/history session")
	if !strings.Contains(out, "history navigation: session") || up.(model).useGlobalHistory {
		t.Errorf("/history session: out=%q useGlobal=%v", out, up.(model).useGlobalHistory)
	}

	// Bang mode appends its footnote.
	m.bangMode = true
	up, _ = m.handleSlashInput(cmdHistory, "")
	if !strings.Contains(cmdOut(t, up, "/history bang"), "bang-mode") {
		t.Error("/history in bang mode must append the bang-mode footnote")
	}
}

// --- /colorize -----------------------------------------------------------

// TestHandleColorizeCmd covers the mode query, the live mode switch (model
// fields + config save) and the unknown-mode rejection.
func TestHandleColorizeCmd(t *testing.T) {
	m := newCmdTestModel(t)

	up, _ := m.handleSlashInput(cmdColorize, "")
	out := cmdOut(t, up, "/colorize")
	if !strings.Contains(out, "colorization mode:") {
		t.Errorf("/colorize bare = %q, want the mode line", out)
	}

	modeBefore := m.colorizeMode
	up, _ = m.handleSlashInput(cmdColorize, "frobnicate")
	out = cmdOut(t, up, "/colorize bad")
	if !strings.Contains(out, `unknown mode "frobnicate"`) {
		t.Errorf("/colorize invalid = %q, want the unknown-mode notice", out)
	}
	if up.(model).colorizeMode != modeBefore {
		t.Errorf("an invalid mode must not change the live mode: %v → %v", modeBefore, up.(model).colorizeMode)
	}

	up, _ = m.handleSlashInput(cmdColorize, "fenced")
	out = cmdOut(t, up, "/colorize fenced")
	if !strings.Contains(out, "colorization set to") {
		t.Errorf("/colorize fenced = %q, want the set notice", out)
	}
	if got := up.(model).colorizeMode; got != ParseColorizeMode("fenced") {
		t.Errorf("live colorizeMode = %v, want fenced", got)
	}
	if !up.(model).colorizeForce {
		t.Error("a mode switch must force re-colorization")
	}
	if m.st.cfg.Colorization != "fenced" {
		t.Errorf("saved Colorization = %q, want fenced", m.st.cfg.Colorization)
	}
}

// --- /mcp ----------------------------------------------------------------

// TestHandleMCPCmd covers the stateless subcommand dispatch: the bare list,
// an unknown verb, the remove usage guard, the auth argument validation
// (the live OAuth hand-off needs a browser and is not run), and the
// interactive add wizard launch.
func TestHandleMCPCmd(t *testing.T) {
	m := newCmdTestModel(t)

	up, _ := m.handleSlashInput(cmdMCP, "")
	if !strings.Contains(cmdOut(t, up, "/mcp"), "MCP") {
		t.Error("/mcp bare must render the server list")
	}

	up, _ = m.handleSlashInput(cmdMCP, "frobnicate")
	if !strings.Contains(cmdOut(t, up, "/mcp frobnicate"), "unknown subcommand") {
		t.Error("unknown /mcp verb must be reported")
	}

	up, _ = m.handleSlashInput(cmdMCP, "remove")
	if !strings.Contains(cmdOut(t, up, "/mcp remove"), "usage: /mcp remove") {
		t.Error("/mcp remove without a name must show usage")
	}

	// /mcp auth argument validation (error branches only).
	up, _ = m.handleSlashInput(cmdMCP, "auth")
	if !strings.Contains(cmdOut(t, up, "/mcp auth"), "usage: /mcp auth") {
		t.Error("/mcp auth without a server must show usage")
	}
	up, _ = m.handleSlashInput(cmdMCP, "auth ghost")
	if !strings.Contains(cmdOut(t, up, "/mcp auth ghost"), `MCP server "ghost" not found`) {
		t.Error("/mcp auth for an unknown server must report not found")
	}

	// The explicit save scope flag is consumed before dispatch.
	up, _ = m.handleSlashInput(cmdMCP, "--global list")
	if m.st.saveScope != "global" {
		t.Errorf("saveScope = %q, want global from the --global flag", m.st.saveScope)
	}
	m.st.saveScope = ""

	// Bare add launches the interactive wizard.
	up, _ = m.handleSlashInput(cmdMCP, "add")
	if up.(model).pendingMCPAdd == nil {
		t.Error("/mcp add must launch the add wizard")
	}
	if !strings.Contains(cmdOut(t, up, "/mcp add"), "MCP") {
		t.Error("/mcp add must prompt for the first missing field")
	}
}

// --- /setup & the Telegram wizard ---------------------------------------

// TestHandleSetupCmd covers every /setup telegram subcommand: the wizard
// start, the status line, the off switch (works without credentials), the
// on/lite refusal without credentials, and the usage line. The credential
// commit path is excluded: it would arm a real Telegram notifier and send a
// test message over the network.
func TestHandleSetupCmd(t *testing.T) {
	m := newCmdTestModel(t)

	up, _ := m.handleSlashInput(cmdSetup, "wat")
	if !strings.Contains(cmdOut(t, up, "/setup wat"), "usage: /setup") {
		t.Error("unknown /setup arg must show usage")
	}

	up, _ = m.handleSlashInput(cmdSetup, "telegram")
	out := cmdOut(t, up, "/setup telegram")
	if !strings.Contains(out, "Bot token:") {
		t.Errorf("/setup telegram = %q, want the token prompt", out)
	}
	if up.(model).pendingTelegramSetup == nil || up.(model).pendingTelegramSetup.step != telegramStepToken {
		t.Errorf("pendingTelegramSetup = %#v, want the token step", up.(model).pendingTelegramSetup)
	}

	up, _ = m.handleSlashInput(cmdSetup, "telegram status")
	want := telegramStatusText(m.st.cfg)
	if !strings.Contains(cmdOut(t, up, "/setup telegram status"), want) {
		t.Errorf("/setup telegram status must render %q", want)
	}

	// off works without credentials.
	up, _ = m.handleSlashInput(cmdSetup, "telegram off")
	if !strings.Contains(cmdOut(t, up, "/setup telegram off"), "disabled") {
		t.Error("/setup telegram off must report the disable")
	}

	// on/lite refuse without credentials.
	up, _ = m.handleSlashInput(cmdSetup, "telegram on")
	if !strings.Contains(cmdOut(t, up, "/setup telegram on"), "no Telegram credentials") {
		t.Error("/setup telegram on without credentials must refuse")
	}
	up, _ = m.handleSlashInput(cmdSetup, "telegram lite")
	if !strings.Contains(cmdOut(t, up, "/setup telegram lite"), "no Telegram credentials") {
		t.Error("/setup telegram lite without credentials must refuse")
	}

	// on with credentials flips the level (the notifier is built but never
	// armed — the program handle is nil in tests).
	m.st.cfg.RemoteOversight = &config.RemoteOversightConfig{
		Backend:  "telegram",
		Telegram: &config.TelegramConfig{Token: "123456:ABCDEF", ChatID: 42},
	}
	up, _ = m.handleSlashInput(cmdSetup, "telegram on")
	if !strings.Contains(cmdOut(t, up, "/setup telegram on (creds)"), "enabled") {
		t.Error("/setup telegram on with credentials must enable")
	}
}

// TestHandleTelegramSetupKey covers the wizard key handler: Esc cancels,
// Enter with no token re-prompts, Enter with a token masks it and hands off
// to the validation command (never executed — it would call the Telegram
// API), and the chat-ID wait step hands off likewise.
func TestHandleTelegramSetupKey(t *testing.T) {
	// Esc cancels.
	m := newCmdTestModel(t)
	up, _ := m.handleSlashInput(cmdSetup, "telegram")
	wiz, ok := up.(model)
	if !ok || wiz.pendingTelegramSetup == nil {
		t.Fatal("expected pendingTelegramSetup")
	}
	up, _ = wiz.handleTelegramSetupKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	if !strings.Contains(cmdOut(t, up, "telegram esc"), "cancelled") || up.(model).pendingTelegramSetup != nil {
		t.Error("Esc must cancel the Telegram setup wizard")
	}

	// Enter with an empty token re-prompts.
	m = newCmdTestModel(t)
	up, _ = m.handleSlashInput(cmdSetup, "telegram")
	wiz, ok = up.(model)
	if !ok || wiz.pendingTelegramSetup == nil {
		t.Fatal("expected pendingTelegramSetup")
	}
	m = wiz
	up, _ = m.handleTelegramSetupKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	out := cmdOut(t, up, "telegram enter (empty)")
	if !strings.Contains(out, "token is required") {
		t.Errorf("empty token = %q, want the re-prompt", out)
	}

	// Enter with a token: masked display + validation hand-off (cmd not run).
	m.ta.SetValue("123456:ABCDEF123")
	up, cmd := m.handleTelegramSetupKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	out = cmdOut(t, up, "telegram enter (token)")
	if !strings.Contains(out, "validating token…") {
		t.Errorf("token enter = %q, want the validating notice", out)
	}
	if !strings.Contains(out, "**********DEF123") {
		t.Errorf("token enter = %q, want the masked token", out)
	}
	if cmd == nil {
		t.Error("token enter must return the validation command")
	}

	// The chat-ID wait step hands off to resolution (cmd not run).
	m = newCmdTestModel(t)
	m.pendingTelegramSetup = &telegramSetupState{step: telegramStepWaitMsg, token: "123456:ABCDEF123"}
	up, cmd = m.handleTelegramSetupKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	out = cmdOut(t, up, "telegram enter (wait)")
	if !strings.Contains(out, "looking for your chat ID") {
		t.Errorf("wait step = %q, want the chat-ID notice", out)
	}
	if cmd == nil {
		t.Error("wait step must return the resolution command")
	}
}

// --- /update -------------------------------------------------------------

// TestHandleUpdateCmd_InstallAndSkip covers the /update verbs the status
// test does not: the check branch with a pending release, install's guards
// and gate, and skip's guards and commit. Commands that would hit the
// network or replace the binary are returned but never executed.
func TestHandleUpdateCmd_InstallAndSkip(t *testing.T) {
	m := newCmdTestModel(t)

	// check with a pending release reports it instead of re-checking.
	m.pendingUpdate = &updater.Release{Tag: "v9.9.9"}
	up, _ := m.handleSlashInput(cmdUpdate, "check")
	if !strings.Contains(cmdOut(t, up, "/update check pending"), "update available: v9.9.9") {
		t.Error("/update check with pending release must report it")
	}

	// install guards.
	m.updateInstalling = true
	up, _ = m.handleSlashInput(cmdUpdate, "install")
	if !strings.Contains(cmdOut(t, up, "/update install (busy)"), "already in progress") {
		t.Error("/update install while installing must say so")
	}
	up, _ = m.handleSlashInput(cmdUpdate, "check")
	if !strings.Contains(cmdOut(t, up, "/update check (pending)"), "update available") {
		t.Error("/update check while installing must still report the pending release")
	}
	m.updateInstalling = false

	m.pendingUpdate = nil
	up, _ = m.handleSlashInput(cmdUpdate, "install")
	if !strings.Contains(cmdOut(t, up, "/update install (none)"), "no update available") {
		t.Error("/update install without a pending release must refuse")
	}

	// install with a pending release: the channel gate either refuses or the
	// install command is handed off (not executed — it downloads and
	// replaces the binary).
	m.pendingUpdate = &updater.Release{Tag: "v9.9.9"}
	up, cmd := m.handleSlashInput(cmdUpdate, "install")
	out := cmdOut(t, up, "/update install")
	if !strings.Contains(out, "installing v9.9.9") && !strings.Contains(out, "installed via") {
		t.Errorf("/update install = %q, want the gate refusal or the install notice", out)
	}
	if !strings.Contains(out, "installing v9.9.9") && cmd != nil {
		t.Error("a gate refusal must not hand off an install command")
	}
	if strings.Contains(out, "installing v9.9.9") && cmd == nil {
		t.Error("the install notice must come with the install command")
	}

	// skip guards and commit.
	m.pendingUpdate = nil
	up, _ = m.handleSlashInput(cmdUpdate, "skip")
	if !strings.Contains(cmdOut(t, up, "/update skip (none)"), "no pending update") {
		t.Error("/update skip without a pending release must say so")
	}
	m.pendingUpdate = &updater.Release{Tag: "v9.9.8"}
	up, _ = m.handleSlashInput(cmdUpdate, "skip")
	out = cmdOut(t, up, "/update skip")
	if !strings.Contains(out, "update skipped") {
		t.Errorf("/update skip = %q, want the skip notice", out)
	}
	if up.(model).pendingUpdate != nil {
		t.Error("/update skip must clear the pending release")
	}
	if m.st.cfg.UpdateSkippedVersion != "v9.9.8" {
		t.Errorf("UpdateSkippedVersion = %q, want v9.9.8", m.st.cfg.UpdateSkippedVersion)
	}
}

// --- /attach -------------------------------------------------------------

// TestHandleAttachAndPathPaste covers /attach (usage, missing file, staged
// file), clipboardKind's naming, and the path-paste confirmation keys: "n"
// inserts an @reference into the textarea, "y" stages the file.
func TestHandleAttachAndPathPaste(t *testing.T) {
	m := newCmdTestModel(t)

	up, _ := m.handleSlashInput(cmdAttach, "")
	if !strings.Contains(cmdOut(t, up, "/attach"), "usage: /attach") {
		t.Error("/attach without a path must show usage")
	}

	up, _ = m.handleSlashInput(cmdAttach, filepath.Join(t.TempDir(), "missing.txt"))
	if !strings.Contains(cmdOut(t, up, "/attach missing"), "error:") {
		t.Error("/attach of a missing file must report an error")
	}

	path := filepath.Join(t.TempDir(), "note.txt")
	if err := os.WriteFile(path, []byte("hello attachment"), 0o600); err != nil {
		t.Fatal(err)
	}
	up, _ = m.handleSlashInput(cmdAttach, path)
	out := cmdOut(t, up, "/attach")
	if !strings.Contains(out, "staged") || !strings.Contains(out, "note.txt") {
		t.Errorf("/attach = %q, want the staged notice", out)
	}
	if len(up.(model).pendingAttachments) != 1 {
		t.Errorf("pendingAttachments = %d, want 1", len(up.(model).pendingAttachments))
	}

	// clipboardKind names content for progress lines.
	if got := clipboardKind("image/png"); got != "an image" {
		t.Errorf("clipboardKind(image/png) = %q", got)
	}
	if got := clipboardKind("text/plain"); got != "a file (text/plain)" {
		t.Errorf("clipboardKind(text/plain) = %q", got)
	}

	// Path-paste "n": insert the @reference as plain text.
	m.pendingPathPaste = path
	up, _ = m.handlePathPasteKey(tea.KeyPressMsg{Code: 'n', Text: "n"})
	out = cmdOut(t, up, "path paste n")
	if !strings.Contains(out, "n\n") {
		t.Errorf("path paste n = %q, want the plain-text answer echoed", out)
	}
	if got := up.(model).ta.Value(); !strings.Contains(got, "@"+path) {
		t.Errorf("textarea = %q, want the @path reference", got)
	}
	if up.(model).pendingPathPaste != "" {
		t.Error("pendingPathPaste must be consumed")
	}

	// Path-paste "y": stage the file instead.
	m.pendingPathPaste = path
	up, _ = m.handlePathPasteKey(tea.KeyPressMsg{Code: 'y', Text: "y"})
	out = cmdOut(t, up, "path paste y")
	if !strings.Contains(out, "staged") {
		t.Errorf("path paste y = %q, want the staged notice", out)
	}
	if len(up.(model).pendingAttachments) != 1 {
		t.Errorf("pendingAttachments after y = %d, want 1", len(up.(model).pendingAttachments))
	}
}

// --- /tasks --------------------------------------------------------------

// TestHandleTasksCmd covers both task shortcuts through the slash entry
// point: the listing (with and without a store) and /task done's usage and
// completion paths.
func TestHandleTasksCmd(t *testing.T) {
	m := newCmdTestModel(t)

	// No store attached.
	up, _ := m.handleSlashInput(cmdTasks, "")
	if !strings.Contains(cmdOut(t, up, "/tasks"), "task store not available") {
		t.Error("/tasks without a store must say so")
	}

	store, err := tasks.New(filepath.Join(t.TempDir(), "tasks"), "sess")
	if err != nil {
		t.Fatal(err)
	}
	m.taskStore = store
	task, err := store.Create("cover the task listing", nil)
	if err != nil {
		t.Fatal(err)
	}

	up, _ = m.handleSlashInput(cmdTasks, "")
	out := cmdOut(t, up, "/tasks")
	if !strings.Contains(out, "session:") || !strings.Contains(out, "cover the task listing") {
		t.Errorf("/tasks = %q, want the session task listing", out)
	}

	// /task done usage guards.
	up, _ = m.handleSlashInput(cmdTask, "frobnicate")
	if !strings.Contains(cmdOut(t, up, "/task frobnicate"), "usage: /task done") {
		t.Error("/task without the done prefix must show usage")
	}
	up, _ = m.handleSlashInput(cmdTask, "done ")
	if !strings.Contains(cmdOut(t, up, "/task done (empty)"), "usage: /task done") {
		t.Error("/task done without an id must show usage")
	}

	// /task done completes the task.
	up, _ = m.handleSlashInput(cmdTask, "done "+task.ID)
	out = cmdOut(t, up, "/task done")
	if !strings.Contains(out, "marked done") {
		t.Errorf("/task done = %q, want the completion notice", out)
	}

	// /task done for an unknown id reports the store error.
	up, _ = m.handleSlashInput(cmdTask, "done no-such-task")
	if !strings.Contains(cmdOut(t, up, "/task done missing"), "task \"no-such-task\"") {
		t.Error("/task done for an unknown id must report the error")
	}

	// /task done accepts a unique exact title — ids win, but a human-readable
	// argument must work too (a static showcase recording cannot type the
	// per-run random id the extract beat would capture).
	titleTask, err := store.Create("title-resolvable task", nil)
	if err != nil {
		t.Fatal(err)
	}
	up, _ = m.handleSlashInput(cmdTask, "done title-resolvable task")
	out = cmdOut(t, up, "/task done by title")
	if !strings.Contains(out, "marked done") {
		t.Errorf("/task done by title = %q, want the completion notice", out)
	}
	listed, _ := store.List(tasks.ListOpts{})
	for _, tk := range listed {
		if tk.ID == titleTask.ID && tk.Status != "done" {
			t.Errorf("title resolution left status %q, want done", tk.Status)
		}
	}

	// An ambiguous title is never guessed: Create dedups open titles, so two
	// OPEN tasks can only share one via a rename — resolve to the id error.
	if _, err := store.Create("rename target A", nil); err != nil {
		t.Fatal(err)
	}
	b, err := store.Create("rename target B", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Update(b.ID, tasks.StatusPending, "rename target A"); err != nil {
		t.Fatal(err)
	}
	up, _ = m.handleSlashInput(cmdTask, "done rename target A")
	if !strings.Contains(cmdOut(t, up, "/task done ambiguous"), "task \"rename target A\"") {
		t.Error("/task done with an ambiguous title must report the id error, not guess")
	}

	// Prefer the OPEN task when a title cycles done → recreated: createLocked
	// skips done duplicates, so resolution must land on the fresh open id.
	cyc, err := store.Create("cycled task", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Complete(cyc.ID); err != nil {
		t.Fatal(err)
	}
	cyc2, err := store.Create("cycled task", nil)
	if err != nil {
		t.Fatal(err)
	}
	if cyc2.ID == cyc.ID {
		t.Fatal("create after completion must hand back a fresh open task")
	}
	if rid, ok := resolveTaskTitle(store, "cycled task"); !ok || rid != cyc2.ID {
		t.Errorf("resolveTaskTitle(cycled) = %q,%v want open id %q", rid, ok, cyc2.ID)
	}
}
