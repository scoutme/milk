package main

// Coverage for the tuitester command's setup path: with runTuitesterProgram
// swapped for a capture stub, Execute must read, parse, resolve the mode
// (flag over dump metadata) and hand a fully-built view to the loop — and a
// malformed dump must fail before any loop starts.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

func writeDumpFile(t *testing.T, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "dump.txt")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTuitesterCmd_SetupWithoutTUI(t *testing.T) {
	f := writeDumpFile(t, dumpFileHeader+"\n# colorize: balanced\n"+dumpInputMark+"\nhello **x**\n"+
		dumpRenderedMark+"\n\x1b[1mbold\x1b[0m painted\n")

	var got tuitesterView
	old := runTuitesterProgram
	runTuitesterProgram = func(v tuitesterView) error { got = v; return nil }
	defer func() { runTuitesterProgram = old }()

	// No --mode: the dump's own mode wins.
	cmd := newTuitesterCmd()
	cmd.SetArgs([]string{f})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got.mode != ColorizeBalanced {
		t.Errorf("mode from dump metadata = %q, want balanced", got.mode)
	}
	if got.raw {
		t.Error("without --raw the view must re-render the input")
	}

	// --mode overrides the dump; --raw starts on the as-painted section.
	cmd = newTuitesterCmd()
	cmd.SetArgs([]string{f, "--mode", "off", "--raw"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got.mode != ColorizeOff {
		t.Errorf("--mode off = %q", got.mode)
	}
	if !got.raw {
		t.Error("--raw must arm the as-painted replay")
	}
	if !got.modeOvr {
		t.Error("--mode must pin the mode against the dump's own")
	}
	if !strings.Contains(strings.Join(got.lines, "\n"), "painted") {
		t.Errorf("raw view must show the rendered section, lines=%q", got.lines)
	}

	// --refresh arms auto-refresh (off by default: the view's zero value is
	// overwritten by the flag's -1).
	cmd = newTuitesterCmd()
	cmd.SetArgs([]string{f, "--refresh", "3"})
	if err := cmd.Execute(); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if got.refresh != 3 || !got.auto {
		t.Errorf("--refresh 3 wired as refresh=%d auto=%v", got.refresh, got.auto)
	}
	if got.modeOvr {
		t.Error("without --mode the view must keep following the dump")
	}
}

// A dump header without its input marker fails during setup — before the
// program loop starts.
func TestTuitesterCmd_MalformedDumpFails(t *testing.T) {
	f := writeDumpFile(t, dumpFileHeader+"\n# colorize: off\nno marker here\n")
	cmd := newTuitesterCmd()
	cmd.SetArgs([]string{f})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "input marker") {
		t.Errorf("malformed dump must fail with the marker error, got %v", err)
	}
}

// A missing file fails at setup — before any loop starts; so does a path
// that stats fine but cannot be read (a directory), which is the read side
// of the same guard.
func TestTuitesterCmd_MissingFileFails(t *testing.T) {
	cmd := newTuitesterCmd()
	cmd.SetArgs([]string{filepath.Join(t.TempDir(), "nope.txt")})
	if err := cmd.Execute(); err == nil {
		t.Error("a missing file must fail before the loop")
	}
	cmd = newTuitesterCmd()
	cmd.SetArgs([]string{t.TempDir()}) // stat ok, read EISDIR
	if err := cmd.Execute(); err == nil {
		t.Error("an unreadable path must fail before the loop")
	}
}

// ttFeed drives one message through the view's Update, the way the program
// loop does.
func ttFeed(v tuitesterView, msg tea.Msg) tuitesterView {
	nm, _ := v.Update(msg)
	return nm.(tuitesterView)
}

func appendLines(t *testing.T, p, s string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString(s); err != nil {
		t.Fatal(err)
	}
}

// The tester owns the terminal (alt screen — the real scrollback never
// moves) and draws milk's own scrollbar: dim track with a thumb while the
// content overflows, a blank column when it fits.
func TestTuitester_AltScreenAndScrollbar(t *testing.T) {
	// The long line forces full-width wrapped rows (pad clamp included).
	content := strings.Repeat("line\n", 25) + strings.Repeat("x", 130) + "\n"
	v := newTuitesterView("dump.txt", nil, content, "", ColorizeBalanced, 60)
	if !v.View().AltScreen {
		t.Error("the tester must run on the alt screen — the terminal's scrollback must never move")
	}
	v.height = 10
	view := v.viewString()
	if !strings.Contains(view, scrollThumbGlyph()) {
		t.Error("overflowing content must draw the scrollbar thumb")
	}
	if !strings.Contains(view, scrollTrackGlyph()) {
		t.Error("overflowing content must draw the scrollbar track")
	}
	short := newTuitesterView("dump.txt", nil, "one\ntwo\n", "", ColorizeBalanced, 60)
	short.height = 10
	if s := short.viewString(); strings.Contains(s, "│") || strings.Contains(s, "▌") || strings.Contains(s, "┃") {
		t.Errorf("content that fits must not draw a scrollbar: %q", s)
	}
	// A row wider than the viewport (only craftable by feeding lines
	// directly — the pipeline wraps) clamps the pad instead of panicking
	// in strings.Repeat.
	wide := v
	wide.lines = []string{strings.Repeat("x", 70)}
	if s := wide.viewString(); strings.Contains(s, "panic") {
		t.Error("an over-wide row must clamp its pad")
	}
}

// The --refresh contract: the view starts bottomed; a refresh reloads a
// changed file while keeping the exact scroll position (a bottomed view
// follows the end); an unchanged or vanished file never disturbs the view.
func TestTuitester_RefreshKeepsScroll(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dump.txt")
	base := strings.Repeat("line\n", 30)
	if err := os.WriteFile(p, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	v := newTuitesterView(p, nil, base, "", ColorizeBalanced, 60)
	v.refresh = 0
	v.auto = true
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	v.stamp(fi)

	// Start bottomed on the first resize.
	v = ttFeed(v, tea.WindowSizeMsg{Width: 60, Height: 10})
	if v.maxOffset() == 0 || v.offset != v.maxOffset() {
		t.Fatalf("must start bottomed: offset=%d max=%d", v.offset, v.maxOffset())
	}

	// Scrolled up: a refresh keeps the exact position.
	v = ttFeed(v, tea.KeyPressMsg{Code: 'k'})
	v = ttFeed(v, tea.KeyPressMsg{Code: 'k'})
	kept := v.offset
	appendLines(t, p, "tail one\ntail two\n")
	v = ttFeed(v, refreshTickMsg{})
	if !strings.Contains(strings.Join(v.lines, "\n"), "tail two") {
		t.Error("a changed file must be reloaded on refresh")
	}
	if v.offset != kept {
		t.Errorf("refresh moved a scrolled view: %d → %d", kept, v.offset)
	}
	if v.flash != "refreshed" {
		t.Errorf("flash = %q, want refreshed", v.flash)
	}
	if !strings.Contains(v.viewString(), "auto:file") {
		t.Error("status must show the auto-refresh mode")
	}

	// A later resize must not re-bottom a user-scrolled view.
	v = ttFeed(v, tea.WindowSizeMsg{Width: 60, Height: 10})
	if v.offset != kept {
		t.Errorf("resize re-scrolled: %d → %d", kept, v.offset)
	}

	// An unchanged file does not re-render.
	v.flash = ""
	v = ttFeed(v, refreshTickMsg{})
	if v.flash != "" {
		t.Errorf("unchanged file re-rendered: flash=%q", v.flash)
	}

	// A bottomed view follows the end across refreshes.
	v = ttFeed(v, tea.KeyPressMsg{Code: 'G'})
	if v.offset != v.maxOffset() {
		t.Fatalf("end must bottom: offset=%d max=%d", v.offset, v.maxOffset())
	}
	appendLines(t, p, "more\nmore\n")
	v = ttFeed(v, refreshTickMsg{})
	if v.offset != v.maxOffset() {
		t.Errorf("a bottomed view must follow the end: offset=%d max=%d", v.offset, v.maxOffset())
	}

	// A vanished file keeps the last render, silently.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	v.flash = ""
	before := strings.Join(v.lines, "\n")
	v = ttFeed(v, refreshTickMsg{})
	if strings.Join(v.lines, "\n") != before || v.flash != "" {
		t.Error("a vanished file must keep the last render without noise")
	}
}

// Off arms nothing and a stray tick never reloads; the armed modes both
// schedule the next check and name themselves in the status bar.
func TestTuitester_RefreshOffAndInterval(t *testing.T) {
	p := filepath.Join(t.TempDir(), "dump.txt")
	if err := os.WriteFile(p, []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v := newTuitesterView(p, nil, "hello\n", "", ColorizeBalanced, 60)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	v.stamp(fi)

	off := v
	off.refresh = -1
	if off.Init() != nil {
		t.Error("refresh off must not arm a tick")
	}
	appendLines(t, p, "changed\n")
	off = ttFeed(off, refreshTickMsg{})
	if strings.Contains(strings.Join(off.lines, "\n"), "changed") {
		t.Error("a stray tick with refresh off must not reload")
	}

	poll := v
	poll.refresh = 0
	poll.auto = true
	cmd := poll.Init()
	if cmd == nil {
		t.Error("refresh=0 must arm the change poll")
	}
	// Invoking the armed command waits out the poll period and yields the
	// tick message the loop feeds back into Update.
	if _, ok := cmd().(refreshTickMsg); !ok {
		t.Error("the armed command must deliver a refresh tick")
	}
	per := v
	per.refresh = 5
	per.auto = true
	if per.Init() == nil {
		t.Error("refresh=5 must arm the period")
	}
	per.height = 5
	if s := per.viewString(); !strings.Contains(s, "auto:5s") {
		t.Errorf("status must show the period: %q", s)
	}
}

// The mode follows the dump's own metadata on refresh until the user pins
// it (--mode or the m key), which stops the follow.
func TestTuitester_RefreshModeFollowsDump(t *testing.T) {
	p := writeDumpFile(t, dumpFileHeader+"\n# colorize: balanced\n"+dumpInputMark+"\nhello\n")
	v := newTuitesterView(p, nil, "hello\n", "", ColorizeBalanced, 60)
	v.refresh = 0
	v.auto = true
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	v.stamp(fi)

	if err := os.WriteFile(p, []byte(dumpFileHeader+"\n# colorize: off\n"+dumpInputMark+"\nhello **x**\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v = ttFeed(v, refreshTickMsg{})
	if v.mode != ColorizeOff {
		t.Errorf("mode must follow the dump: %v", v.mode)
	}

	// The m key pins the mode: later dump changes must not take it over.
	v = ttFeed(v, tea.KeyPressMsg{Code: 'm'}) // off → fenced
	if !v.modeOvr {
		t.Error("m must pin the mode")
	}
	if err := os.WriteFile(p, []byte(dumpFileHeader+"\n# colorize: balanced\n"+dumpInputMark+"\nhello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v = ttFeed(v, refreshTickMsg{})
	if v.mode != ColorizeFenced {
		t.Errorf("a pinned mode must not follow the dump: %v", v.mode)
	}
}

// Read and parse failures during refresh keep the last render and flash a
// diagnostic — a half-written or broken file never blanks the view, and the
// next tick retries.
func TestTuitester_RefreshReadAndParseErrors(t *testing.T) {
	p := writeDumpFile(t, dumpFileHeader+"\n# colorize: balanced\n"+dumpInputMark+"\nhello\n")
	v := newTuitesterView(p, nil, "hello\n", "", ColorizeBalanced, 60)
	v.refresh = 0
	v.auto = true
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	v.stamp(fi)
	before := strings.Join(v.lines, "\n")

	// Read error: the path becomes a directory (EISDIR on read).
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(p, 0o755); err != nil {
		t.Fatal(err)
	}
	v = ttFeed(v, refreshTickMsg{})
	if strings.Join(v.lines, "\n") != before {
		t.Error("a read failure must keep the last render")
	}
	if !strings.HasPrefix(v.flash, "refresh: ") {
		t.Errorf("flash = %q", v.flash)
	}

	// Parse error: a marked dump that lost its input marker.
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(dumpFileHeader+"\n# colorize: balanced\nno marker here\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	v.flash = ""
	v = ttFeed(v, refreshTickMsg{})
	if strings.Join(v.lines, "\n") != before {
		t.Error("a parse failure must keep the last render")
	}
	if !strings.HasPrefix(v.flash, "refresh: ") {
		t.Errorf("flash = %q", v.flash)
	}
}

// Every scroll key marks the view user-scrolled (so no later resize
// re-bottoms it), and the extremes still land: g tops, G bottoms.
func TestTuitester_ScrollKeys(t *testing.T) {
	v := newTuitesterView("f", nil, strings.Repeat("line\n", 40), "", ColorizeBalanced, 60)
	// Scrolling before the first resize: userScrolled is what guards the
	// start-bottom, so the first resize must NOT yank the view to the end.
	v = ttFeed(v, tea.KeyPressMsg{Code: 'k'})
	v = ttFeed(v, tea.WindowSizeMsg{Width: 60, Height: 10})
	if v.offset == v.maxOffset() && v.maxOffset() > 0 {
		t.Error("a view scrolled before the first resize must not be bottomed")
	}
	for _, k := range []tea.KeyPressMsg{
		{Code: 'j'}, {Code: 'k'},
		{Code: tea.KeyPgUp}, {Code: tea.KeyPgDown},
		{Code: 'g'}, {Code: 'G'},
	} {
		v = ttFeed(v, k)
	}
	if v.offset != v.maxOffset() {
		t.Errorf("G must bottom: offset=%d max=%d", v.offset, v.maxOffset())
	}
	v = ttFeed(v, tea.KeyPressMsg{Code: 'g'})
	if v.offset != 0 {
		t.Errorf("g must top: offset=%d", v.offset)
	}
}

// Refresh diagnostics are length-capped so a long error cannot shove the
// status bar around.
// TestTuitester_WheelScroll: the wheel scrolls like the main TUI's
// transcript — scrollWheelLines per tick, wheel-up shows earlier lines —
// a wheel-scrolled view is never re-bottomed by a later resize, and both
// ends clamp.
func TestTuitester_WheelScroll(t *testing.T) {
	v := newTuitesterView("f", nil, strings.Repeat("line\n", 40), "", ColorizeBalanced, 60)
	v.height = 10 // visibleLines 9, maxOffset 31

	v = ttFeed(v, tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if v.offset != scrollWheelLines {
		t.Errorf("wheel down: offset=%d want %d", v.offset, scrollWheelLines)
	}
	if !v.userScrolled {
		t.Error("the wheel must mark the view user-scrolled")
	}
	for i := 0; i < 20; i++ {
		v = ttFeed(v, tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	}
	if v.offset != v.maxOffset() {
		t.Errorf("clamped offset=%d want %d", v.offset, v.maxOffset())
	}
	for i := 0; i < 30; i++ {
		v = ttFeed(v, tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	}
	if v.offset != 0 {
		t.Errorf("top offset=%d want 0", v.offset)
	}
	// A wheel-scrolled view keeps its position through a resize.
	v = ttFeed(v, tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	v = ttFeed(v, tea.WindowSizeMsg{Width: 60, Height: 10})
	if v.offset != scrollWheelLines {
		t.Errorf("resize re-bottomed the wheel-scrolled view: offset=%d want %d",
			v.offset, scrollWheelLines)
	}
}

func TestTuitester_FlashNoteCaps(t *testing.T) {
	var v tuitesterView
	v.flashNote(strings.Repeat("e", 100))
	if len(v.flash) != 72 {
		t.Errorf("capped flash length = %d, want 72", len(v.flash))
	}
	v.flashNote("short")
	if v.flash != "short" {
		t.Errorf("flash = %q", v.flash)
	}
}
