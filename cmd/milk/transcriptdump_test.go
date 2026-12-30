package main

// /dump + milk tuitester: the dump file format (write → parse roundtrip,
// hand-edited-file fallback, marker safety), the /dump handler (default and
// explicit paths, metadata, failure notice), the shared renderer (the real
// pipeline at a chosen mode/width — including the fence-poison shape that
// motivated the tool), the viewer's keys, and the cobra surface (arg and
// flag validation must fail BEFORE any TUI starts).

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/config"
)

func TestTranscriptDumpRoundtrip(t *testing.T) {
	meta := [][2]string{{"version", "v1.2.3"}, {"colorize", "balanced"}, {"width", "100"}}
	input := "mimo-local: a reply with **bold**\n```go\nfunc x() {}\n```\r\nCRLF line\n\x1b[1mbold-tagged\x1b[0m\n"
	rendered := "\x1b[1mbold\x1b[0m painted\n▸ bash · x — 3 lines\n"

	gotMeta, gotIn, gotRendered, err := parseTranscriptDump(transcriptDumpBytes(meta, input, rendered))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if gotIn != input {
		t.Errorf("input roundtrip mismatch:\n got %q\nwant %q", gotIn, input)
	}
	if gotRendered != rendered {
		t.Errorf("rendered roundtrip mismatch:\n got %q\nwant %q", gotRendered, rendered)
	}
	for _, kv := range meta {
		if gotMeta[kv[0]] != kv[1] {
			t.Errorf("meta[%s] = %q, want %q", kv[0], gotMeta[kv[0]], kv[1])
		}
	}
}

// Marker safety: content that merely CONTAINS a marker string mid-line (or
// as part of a longer line) must not split the sections — markers only
// count on lines of their own.
func TestTranscriptDumpMarkerSafety(t *testing.T) {
	input := "see <<<milk-rendered>>> mid-line\nand a line that is exactly <<<milk-input>>> again\n"
	data := transcriptDumpBytes(nil, input, "painted\n")
	_, gotIn, gotRendered, err := parseTranscriptDump(data)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if gotIn != input {
		t.Errorf("mid-line marker text split the input:\n got %q\nwant %q", gotIn, input)
	}
	if gotRendered != "painted\n" {
		t.Errorf("rendered = %q, want %q", gotRendered, "painted\n")
	}
}

// A file without the dump header is a plain transcript: the whole file is
// the input (the hand-written / hand-trimmed case), no error.
func TestTranscriptDumpPlainFileFallback(t *testing.T) {
	plain := "# not a dump, just markdown\nhello **world**\n"
	meta, input, rendered, err := parseTranscriptDump([]byte(plain))
	if err != nil {
		t.Fatalf("plain file must parse: %v", err)
	}
	if input != plain || rendered != "" || meta != nil {
		t.Errorf("plain file: meta=%v input=%q rendered=%q", meta, input, rendered)
	}
}

func TestTranscriptDumpHeaderWithoutMarker(t *testing.T) {
	if _, _, _, err := parseTranscriptDump([]byte(dumpFileHeader + "\n# x: y\n")); err == nil {
		t.Error("header without an input marker must be an error, not silent data loss")
	}
}

// /dump with an explicit path writes header + metadata + both sections and
// says so in the transcript, pointing at the tuitester command.
func TestHandleDumpCmd_ExplicitPath(t *testing.T) {
	m := newRebuildTestModel(t, config.Config{})
	m.colorizeMode = ColorizeBalanced
	m.appendTranscript("hello **world**\n")
	path := filepath.Join(t.TempDir(), "nested", "dump.txt")

	m = m.handleDumpCmd(path)
	if !strings.Contains(m.transcript.String(), "transcript dumped to "+path) {
		t.Fatalf("dump notice missing: %q", m.transcript.String())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read dump: %v", err)
	}
	meta, input, rendered, err := parseTranscriptDump(data)
	if err != nil {
		t.Fatalf("parse written dump: %v", err)
	}
	if !strings.Contains(input, "hello **world**") {
		t.Errorf("input section missing transcript: %q", input)
	}
	if rendered == "" {
		t.Error("rendered section must carry the as-painted bytes")
	}
	if meta["colorize"] != "balanced" {
		t.Errorf("meta colorize = %q, want balanced", meta["colorize"])
	}
	if meta["version"] != version {
		t.Errorf("meta version = %q, want %q", meta["version"], version)
	}
}

// Bare /dump writes under <state-root>/dumps/transcript-<ts>.txt.
func TestHandleDumpCmd_DefaultPath(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	m := newRebuildTestModel(t, config.Config{})
	m.appendTranscript("content\n")

	m = m.handleDumpCmd("")
	if !strings.Contains(m.transcript.String(), filepath.Join(root, "dumps", "transcript-")) {
		t.Fatalf("default path notice missing: %q", m.transcript.String())
	}
	matches, err := filepath.Glob(filepath.Join(root, "dumps", "transcript-*.txt"))
	if err != nil || len(matches) != 1 {
		t.Fatalf("expected exactly one default dump, got %v (err=%v)", matches, err)
	}
}

// A failing write (parent path is a file) reports in the transcript instead
// of panicking or silently doing nothing.
func TestHandleDumpCmd_WriteFailure(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	m := newRebuildTestModel(t, config.Config{})
	m.appendTranscript("content\n")

	m = m.handleDumpCmd(filepath.Join(blocker, "sub", "dump.txt"))
	if !strings.Contains(m.transcript.String(), "dump failed") {
		t.Fatalf("failure notice missing: %q", m.transcript.String())
	}
}

// renderTranscriptFile runs the REAL pipeline: balanced styles bold and
// keeps fences fenced (the 2026-12-30 fence-poison shape — a fenced block
// inside a turn followed by markdown must not flatten later messages),
// while off mode leaves the markdown markers literal.
func TestRenderTranscriptFile_ModeSwitch(t *testing.T) {
	input := "mimo-local: first reply with **bold**\n" +
		"```\nfenced body\n```\n" +
		"mimo-local: second reply with **more bold**\n"

	balanced := renderTranscriptFile(input, ColorizeBalanced, 100)
	if strings.Contains(ansi.Strip(balanced), "**bold**") {
		t.Errorf("balanced must style bold, got:\n%s", balanced)
	}
	if !strings.Contains(balanced, "\x1b[1mbold\x1b[0m") {
		t.Errorf("balanced must emit a bold SGR span, got:\n%q", balanced)
	}
	for _, line := range strings.Split(balanced, "\n") {
		if w := ansi.StringWidth(line); w > 100 {
			t.Errorf("line exceeds width 100 (%d): %q", w, line)
		}
	}

	off := renderTranscriptFile(input, ColorizeOff, 100)
	if !strings.Contains(off, "**bold**") {
		t.Errorf("off mode must leave markdown markers literal, got:\n%s", off)
	}
}

func TestNextColorizeModeCycle(t *testing.T) {
	want := []ColorizeMode{ColorizeFenced, ColorizeBalanced, ColorizeFull, ColorizeOff}
	got := ColorizeOff
	for _, w := range want {
		got = nextColorizeMode(got)
		if got != w {
			t.Fatalf("cycle = %q, want %q", got, w)
		}
	}
}

// The viewer's keys: WindowSize renders at the terminal size, navigation
// clamps to the content, m re-renders under the next mode, r swaps to the
// as-painted section, q quits.
func TestTuitesterViewKeys(t *testing.T) {
	input := "mimo-local: a reply with **bold**\nsecond line\n"
	rendered := "\x1b[1mbold\x1b[0m painted\n"
	v := newTuitesterView("dump.txt", nil, input, rendered, ColorizeBalanced, 0)

	// Before any WindowSizeMsg: View renders nothing, Init is nil, and a
	// key press still runs the clamp through visibleLines' height floor.
	if v.View().Content != "" {
		t.Errorf("pre-size View must be empty, got %q", v.View().Content)
	}
	if v.Init() != nil {
		t.Error("Init must be nil")
	}
	next, _ := v.Update(tea.KeyPressMsg{Code: 'j'})
	v = next.(tuitesterView)

	next, _ = v.Update(tea.WindowSizeMsg{Width: 100, Height: 10})
	v = next.(tuitesterView)
	if v.width != 100 || len(v.lines) == 0 {
		t.Fatalf("WindowSize must render: width=%d lines=%d", v.width, len(v.lines))
	}

	// paging and jump keys, then scroll down twice — offset clamps.
	next, _ = v.Update(tea.KeyPressMsg{Code: tea.KeyPgUp})
	v = next.(tuitesterView)
	next, _ = v.Update(tea.KeyPressMsg{Code: tea.KeyPgDown})
	v = next.(tuitesterView)
	next, _ = v.Update(tea.KeyPressMsg{Code: tea.KeyHome})
	v = next.(tuitesterView)
	next, _ = v.Update(tea.KeyPressMsg{Code: tea.KeyEnd})
	v = next.(tuitesterView)
	for i := 0; i < 50; i++ {
		next, _ = v.Update(tea.KeyPressMsg{Code: 'j'})
		v = next.(tuitesterView)
	}
	if v.offset > len(v.lines) {
		t.Errorf("offset %d past content %d", v.offset, len(v.lines))
	}
	next, _ = v.Update(tea.KeyPressMsg{Code: 'k'})
	v = next.(tuitesterView)
	for i := 0; i < 50; i++ {
		next, _ = v.Update(tea.KeyPressMsg{Code: 'k'})
		v = next.(tuitesterView)
	}
	if v.offset != 0 {
		t.Errorf("offset must clamp to 0, got %d", v.offset)
	}

	// m cycles the mode and re-renders (balanced → full from this view's
	// starting mode).
	next, _ = v.Update(tea.KeyPressMsg{Code: 'm'})
	v = next.(tuitesterView)
	if v.mode != ColorizeFull {
		t.Errorf("m must cycle to full, got %q", v.mode)
	}

	// r swaps to the as-painted section, and back to re-rendering.
	next, _ = v.Update(tea.KeyPressMsg{Code: 'r'})
	v = next.(tuitesterView)
	if !v.raw || !strings.Contains(v.View().Content, "painted") {
		t.Errorf("r must replay the rendered section, raw=%v view=%q", v.raw, v.View().Content)
	}
	next, _ = v.Update(tea.KeyPressMsg{Code: 'r'})
	v = next.(tuitesterView)
	if v.raw || !strings.Contains(v.flash, "re-rendering input") {
		t.Errorf("second r must return to the input render, raw=%v flash=%q", v.raw, v.flash)
	}

	// q quits.
	_, cmd := v.Update(tea.KeyPressMsg{Code: 'q'})
	if cmd == nil {
		t.Fatal("q must return a quit command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatalf("q must produce QuitMsg, got %T", cmd())
	}
}

// The cobra surface validates before any TUI starts: wrong arity, missing
// file and a bad --mode all return errors without calling Run. SetArgs is
// always explicit — Execute() would otherwise fall back to os.Args (the
// test binary's flags).
func TestTuitesterCmdValidation(t *testing.T) {
	zero := newTuitesterCmd()
	zero.SetArgs([]string{})
	if err := zero.Execute(); err == nil {
		t.Error("zero args must fail")
	}

	missing := newTuitesterCmd()
	missing.SetArgs([]string{"/no/such/dump.txt"})
	if err := missing.Execute(); err == nil {
		t.Error("missing file must fail")
	}

	f := filepath.Join(t.TempDir(), "plain.txt")
	if err := os.WriteFile(f, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := newTuitesterCmd()
	cmd.SetArgs([]string{f, "--mode", "nope"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "--mode") {
		t.Errorf("bad --mode must fail before the TUI, got %v", err)
	}
}

func TestEnsureTrailingNewline(t *testing.T) {
	if got := ensureTrailingNewline("x"); got != "x\n" {
		t.Errorf("append branch: %q", got)
	}
	if got := ensureTrailingNewline("x\n"); got != "x\n" {
		t.Errorf("already-terminated: %q", got)
	}
	if got := ensureTrailingNewline(""); got != "" {
		t.Errorf("empty stays empty: %q", got)
	}
}

// A dump with the input marker but no rendered section parses with an empty
// rendered half (a hand-trimmed file).
func TestTranscriptDumpInputOnly(t *testing.T) {
	raw := dumpFileHeader + "\n# colorize: off\n" + dumpInputMark + "\njust input\n"
	meta, input, rendered, err := parseTranscriptDump([]byte(raw))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if input != "just input\n" || rendered != "" || meta["colorize"] != "off" {
		t.Errorf("input-only: input=%q rendered=%q meta=%v", input, rendered, meta)
	}
}

// /dump through the real slash dispatch (handleSlashInput), not just the
// handler directly — this is the path the TUI actually takes.
func TestHandleSlashInput_DumpDispatch(t *testing.T) {
	m := newRebuildTestModel(t, config.Config{})
	m.appendTranscript("dispatch me\n")
	path := filepath.Join(t.TempDir(), "dispatched.txt")

	next, _ := m.handleSlashInput(cmdDump, path)
	m = next.(model)
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("dispatch must write the dump: %v", err)
	}
	if !strings.Contains(m.transcript.String(), "transcript dumped to "+path) {
		t.Errorf("notice missing: %q", m.transcript.String())
	}
}

// A model with a session records session id and cwd in the metadata.
func TestHandleDumpCmd_RecordsSession(t *testing.T) {
	m := newTestModelForPanels(t)
	m.appendTranscript("hello\n")
	path := filepath.Join(t.TempDir(), "s.txt")

	m = m.handleDumpCmd(path)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	meta, _, _, err := parseTranscriptDump(data)
	if err != nil {
		t.Fatal(err)
	}
	if meta["session"] == "" || meta["cwd"] != "/repo" {
		t.Errorf("session metadata: session=%q cwd=%q", meta["session"], meta["cwd"])
	}
}

// WriteFile failing (the target is an existing directory) reports instead of
// panicking — the second failure branch of handleDumpCmd.
func TestHandleDumpCmd_TargetIsDirectory(t *testing.T) {
	m := newRebuildTestModel(t, config.Config{})
	m.appendTranscript("x\n")

	m = m.handleDumpCmd(t.TempDir())
	if !strings.Contains(m.transcript.String(), "dump failed") {
		t.Fatalf("failure notice missing: %q", m.transcript.String())
	}
}

// The config-dir resolution failure branch: no override, whitespace root,
// no home directory → config.Dir errors and /dump says so.
func TestHandleDumpCmd_DirError(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", " ")
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	m := newRebuildTestModel(t, config.Config{})
	m.appendTranscript("x\n")

	m = m.handleDumpCmd("")
	if !strings.Contains(m.transcript.String(), "dump failed") {
		t.Fatalf("Dir() failure must surface: %q", m.transcript.String())
	}
}

// An empty transcript renders a placeholder instead of the milk welcome
// screen, and a degenerate width falls back to the default render width.
func TestTuitesterViewEmptyAndWidthFloor(t *testing.T) {
	v := newTuitesterView("empty.txt", nil, "", "", ColorizeBalanced, 0)
	if len(v.lines) != 1 || v.lines[0] != "(empty transcript)" {
		t.Fatalf("empty input lines = %q", v.lines)
	}
	if out := renderTranscriptFile("hello", ColorizeBalanced, 0); out == "" {
		t.Error("width floor must still render")
	}
}
