package main

// Coverage for the clipboard-paste probe (clipboard_paste.go) — top-up
// wave. Tools are fake scripts behind a PATH shim, display envs are set
// explicitly, and the WSL/PowerShell branch is exercised with a fake
// powershell.exe so both environment families are covered regardless of
// where the test runs.

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// writeTool drops an executable fake into a fresh PATH dir and points PATH
// at it (replacing whatever was there).
func writeTool(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	return dir
}

func TestTopupPickNonTextMIME(t *testing.T) {
	cases := []struct {
		name  string
		types []string
		want  string
	}{
		{"empty", nil, ""},
		{"only text", []string{"text/plain;charset=utf-8", "UTF8_STRING", "TARGETS", "TIMESTAMP"}, ""},
		{"image wins", []string{"text/plain", "image/png", "application/pdf"}, "image/png"},
		{"pdf beats other", []string{"application/octet-stream", "application/pdf"}, "application/pdf"},
		{"first non-text kept", []string{"application/octet-stream", "text/plain"}, "application/octet-stream"},
		{"x-special skipped", []string{"x-special/gnome-icon-list", "image/jpeg"}, "image/jpeg"},
		{"whitespace trimmed", []string{"  image/gif  "}, "image/gif"},
		{"ambiguous targets skipped", []string{"MULTIPLE", "SAVE_TARGETS", "STRING", "TEXT", "COMPOUND_TEXT", "image/webp"}, "image/webp"},
	}
	for _, tc := range cases {
		if got := pickNonTextMIME(tc.types); got != tc.want {
			t.Errorf("%s: pickNonTextMIME(%v) = %q, want %q", tc.name, tc.types, got, tc.want)
		}
	}
}

func TestTopupMimeExtension(t *testing.T) {
	cases := map[string]string{
		"image/png":         ".png",
		"image/jpeg":        ".jpg",
		"image/gif":         ".gif",
		"image/webp":        ".webp",
		"image/svg+xml":     ".svg",
		"application/pdf":   ".pdf",
		"image/bmp":         ".bmp", // image/* default keeps the subtype
		"image/has spaces":  ".bin", // subtype with unsafe chars → generic
		"application/x-foo": ".bin",
		"":                  ".bin",
	}
	for mime, want := range cases {
		if got := mimeExtension(mime); got != want {
			t.Errorf("mimeExtension(%q) = %q, want %q", mime, got, want)
		}
	}
}

func TestTopupSaveClipboardTemp(t *testing.T) {
	p, err := saveClipboardTemp([]byte("PNGDATA"), "image/png")
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	defer os.Remove(p)
	if !strings.HasSuffix(p, ".png") {
		t.Fatalf("suffix: %q", p)
	}
	got, err := os.ReadFile(p)
	if err != nil || string(got) != "PNGDATA" {
		t.Fatalf("content: %q, %v", got, err)
	}

	// CreateTemp failure (TMPDIR points at a regular file) → error path.
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", blocker)
	if _, err := saveClipboardTemp([]byte("x"), "image/png"); err == nil {
		t.Fatal("expected CreateTemp failure")
	}
}

func TestTopupProbeWlPaste(t *testing.T) {
	// success path: list types, then fetch the preferred one.
	writeTool(t, "wl-paste", `if [ "$1" = "--list-types" ]; then printf 'text/plain\nimage/png\n'; else printf 'PNGDATA'; fi`)
	r, err := probeWlPaste()
	if err != nil {
		t.Fatalf("wl-paste: %v", err)
	}
	if r.mimeType != "image/png" || string(r.data) != "PNGDATA" || r.tool != "wl-paste" {
		t.Fatalf("result: %+v", r)
	}

	// list fails → no content.
	writeTool(t, "wl-paste", `exit 1`)
	if _, err := probeWlPaste(); err != errClipboardNoContent {
		t.Fatalf("list failure: %v", err)
	}

	// text-only clipboard → no content.
	writeTool(t, "wl-paste", `if [ "$1" = "--list-types" ]; then printf 'text/plain\n'; else printf 'nope'; fi`)
	if _, err := probeWlPaste(); err != errClipboardNoContent {
		t.Fatalf("text only: %v", err)
	}

	// empty payload → no content.
	writeTool(t, "wl-paste", `if [ "$1" = "--list-types" ]; then printf 'image/png\n'; fi`)
	if _, err := probeWlPaste(); err != errClipboardNoContent {
		t.Fatalf("empty data: %v", err)
	}

	// tool missing → no tool.
	t.Setenv("PATH", t.TempDir())
	if _, err := probeWlPaste(); err != errClipboardNoTool {
		t.Fatalf("missing tool: %v", err)
	}
}

func TestTopupProbeXclip(t *testing.T) {
	// success: TARGETS listing, then the typed fetch.
	writeTool(t, "xclip", `for a in "$@"; do prev="$cur"; cur="$a"; done
if [ "$prev" = "TARGETS" ]; then printf 'STRING\nimage/jpeg\n'; else printf 'JPEGDATA'; fi`)
	r, err := probeXclip()
	if err != nil {
		t.Fatalf("xclip: %v", err)
	}
	if r.mimeType != "image/jpeg" || string(r.data) != "JPEGDATA" || r.tool != "xclip" {
		t.Fatalf("result: %+v", r)
	}

	// listing fails → no content.
	writeTool(t, "xclip", `exit 1`)
	if _, err := probeXclip(); err != errClipboardNoContent {
		t.Fatalf("list failure: %v", err)
	}

	// text-only → no content.
	writeTool(t, "xclip", `for a in "$@"; do prev="$cur"; cur="$a"; done
if [ "$prev" = "TARGETS" ]; then printf 'STRING\n'; else printf 'nope'; fi`)
	if _, err := probeXclip(); err != errClipboardNoContent {
		t.Fatalf("text only: %v", err)
	}

	// missing tool → no tool.
	t.Setenv("PATH", t.TempDir())
	if _, err := probeXclip(); err != errClipboardNoTool {
		t.Fatalf("missing tool: %v", err)
	}
}

func TestTopupProbeClipboardDispatch(t *testing.T) {
	if isWSL() {
		// WSL: PowerShell is the canonical source. A fake that emits valid
		// base64 covers the image-decode success path...
		writeTool(t, "powershell.exe", `printf '%s' '`+base64.StdEncoding.EncodeToString([]byte("PNGDATA"))+`'`)
		r, err := probeClipboard()
		if err != nil {
			t.Fatalf("wsl probe: %v", err)
		}
		if r.tool != "powershell" || r.mimeType != "image/png" || string(r.data) != "PNGDATA" {
			t.Fatalf("wsl result: %+v", r)
		}

		// ...and one that fails covers the no-content fallback (the WSL
		// branch deliberately stops there instead of probing X/Wayland).
		writeTool(t, "powershell.exe", `exit 1`)
		if _, err := probeClipboard(); err != errClipboardNoContent {
			t.Fatalf("wsl fallback: %v", err)
		}
		return
	}

	// Non-WSL: Wayland first, then X11, then the no-display fallback.
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("DISPLAY", "")
	writeTool(t, "wl-paste", `if [ "$1" = "--list-types" ]; then printf 'image/png\n'; else printf 'PNGDATA'; fi`)
	r, err := probeClipboard()
	if err != nil || r.tool != "wl-paste" {
		t.Fatalf("wayland dispatch: %+v %v", r, err)
	}

	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", ":0")
	writeTool(t, "xclip", `for a in "$@"; do prev="$cur"; cur="$a"; done
if [ "$prev" = "TARGETS" ]; then printf 'image/gif\n'; else printf 'GIFDATA'; fi`)
	r, err = probeClipboard()
	if err != nil || r.tool != "xclip" {
		t.Fatalf("x11 dispatch: %+v %v", r, err)
	}

	// no display, no tools → no tool.
	t.Setenv("PATH", t.TempDir())
	if _, err := probeClipboard(); err != errClipboardNoTool {
		t.Fatalf("no tool: %v", err)
	}
}

func TestTopupProbeClipboardCmdAndStart(t *testing.T) {
	// startClipboardProbe: busy → declined with a note, no command.
	m := model{transcript: &strings.Builder{}, clipboardBusy: true}
	m2, cmd := m.startClipboardProbe()
	if cmd != nil {
		t.Fatal("busy paste must not start a probe")
	}
	if !strings.Contains(m2.transcript.String(), "still processing") {
		t.Fatalf("busy note: %q", m2.transcript.String())
	}

	// idle → busy set, command returned, note printed.
	m = model{transcript: &strings.Builder{}}
	m2, cmd = m.startClipboardProbe()
	if cmd == nil || !m2.clipboardBusy {
		t.Fatalf("idle paste must start a probe (cmd=%v busy=%v)", cmd == nil, m2.clipboardBusy)
	}
	if !strings.Contains(m2.transcript.String(), "reading clipboard") {
		t.Fatalf("start note: %q", m2.transcript.String())
	}

	// no tool → NoTool message (on WSL the PowerShell branch reports the
	// same situation as "no content" by design — probeClipboard stops there).
	t.Setenv("PATH", t.TempDir())
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DISPLAY", "")
	msg := cmd()
	if isWSL() {
		if _, ok := msg.(clipboardDoneMsg); !ok {
			t.Fatalf("wsl no-tool message: %T", msg)
		}
	} else if _, ok := msg.(clipboardNoToolMsg); !ok {
		t.Fatalf("no-tool message: %T", msg)
	}

	// tools present but the clipboard is unusable → a terminal message.
	// (WSL reports NoContent after the PowerShell miss; the non-WSL
	// fallback reports NoTool — both end the paste, env-dependent.)
	writeTool(t, "xclip", `exit 1`)
	m = model{transcript: &strings.Builder{}}
	_, cmd = m.startClipboardProbe()
	msg = cmd()
	switch msg.(type) {
	case clipboardDoneMsg, clipboardNoToolMsg:
	default:
		t.Fatalf("terminal message: %#v", msg)
	}

	// success → Read message with size, via whichever tool this env uses.
	if isWSL() {
		writeTool(t, "powershell.exe", `printf '%s' '`+base64.StdEncoding.EncodeToString([]byte("PNGDATA"))+`'`)
	} else {
		writeTool(t, "xclip", `for a in "$@"; do prev="$cur"; cur="$a"; done
if [ "$prev" = "TARGETS" ]; then printf 'image/png\n'; else printf 'PNGDATA'; fi`)
	}
	m = model{transcript: &strings.Builder{}}
	_, cmd = m.startClipboardProbe()
	msg = cmd()
	read, ok := msg.(clipboardReadMsg)
	if !ok {
		t.Fatalf("read message: %#v", msg)
	}
	if read.size != len("PNGDATA") || read.mime != "image/png" {
		t.Fatalf("read msg: %+v", read)
	}

	// load step: valid text attachment → attach message + temp file removed.
	loadMsg := loadClipboardCmd(read)
	// read.path points at the file saveClipboardTemp wrote — recreate it.
	if err := os.WriteFile(read.path, []byte("PNGDATA"), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded := loadMsg()
	if _, ok := loaded.(clipboardAttachMsg); !ok {
		if done, ok2 := loaded.(clipboardDoneMsg); ok2 && strings.Contains(done.note, "error:") {
			t.Fatalf("load failed: %s", done.note)
		}
		t.Fatalf("load message: %#v", loaded)
	}
	if _, err := os.Stat(read.path); !os.IsNotExist(err) {
		t.Fatal("load step must remove the temp file")
	}

	// load step: missing file → Done with an error note.
	missing := loadClipboardCmd(clipboardReadMsg{path: filepath.Join(t.TempDir(), "gone"), mime: "text/plain", tool: "xclip"})
	if done, ok := missing().(clipboardDoneMsg); !ok || !strings.HasPrefix(done.note, "error:") {
		t.Fatalf("missing file message: %#v", missing())
	}
}

var _ = tea.Msg(nil) // keep the tea import honest if msg types change
