package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestStartClipboardProbe_AnnouncesAtOnceAndDeclinesASecondPaste pins the
// feedback contract: the first paste prints a line immediately and goes busy
// (a command is returned); a second paste while busy returns no command and
// says why instead of silently starting a duplicate.
func TestStartClipboardProbe_AnnouncesAtOnceAndDeclinesASecondPaste(t *testing.T) {
	m := testModel()
	m, cmd := m.startClipboardProbe()
	if cmd == nil {
		t.Fatal("the first paste must start a probe")
	}
	if !m.clipboardBusy {
		t.Fatal("a running paste must mark the model busy")
	}
	if !strings.Contains(m.transcript.String(), "reading clipboard") {
		t.Errorf("no immediate feedback line, transcript:\n%s", m.transcript.String())
	}

	m, cmd = m.startClipboardProbe()
	if cmd != nil {
		t.Error("a second paste while busy must not start another probe")
	}
	if !strings.Contains(m.transcript.String(), "still processing the previous paste") {
		t.Errorf("a declined paste must explain itself, transcript:\n%s", m.transcript.String())
	}
}

// TestLoadClipboardCmd_LoadsOffThreadAndRemovesTheTempFile: the load step
// (which includes the image shrink) returns a ready attachment and cleans up.
func TestLoadClipboardCmd_LoadsOffThreadAndRemovesTheTempFile(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 8, 8))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "milk-paste-test.png")
	if err := os.WriteFile(path, buf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	msg := loadClipboardCmd(clipboardReadMsg{path: path, mime: "image/png", tool: "xclip", size: buf.Len()})()
	got, ok := msg.(clipboardAttachMsg)
	if !ok {
		t.Fatalf("expected clipboardAttachMsg, got %T (%v)", msg, msg)
	}
	if !got.att.isImage() || len(got.att.Data) == 0 {
		t.Errorf("attachment not loaded: %+v", got.att)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("the clipboard temp file must be removed after loading")
	}
}

// TestLoadClipboardCmd_MissingFileEndsTheBusyState: a failed load still sends a
// terminating message, so the busy flag can never stick.
func TestLoadClipboardCmd_MissingFileEndsTheBusyState(t *testing.T) {
	msg := loadClipboardCmd(clipboardReadMsg{path: filepath.Join(t.TempDir(), "gone.png"), mime: "image/png"})()
	done, ok := msg.(clipboardDoneMsg)
	if !ok || !strings.Contains(done.note, "error") {
		t.Fatalf("expected a clipboardDoneMsg with an error note, got %T %+v", msg, msg)
	}
}

// TestStageAttachment_StagesAndReports: the shared staging step used by the
// clipboard and /attach paths.
func TestStageAttachment_StagesAndReports(t *testing.T) {
	m := testModel()
	m = m.stageAttachment(PendingAttachment{Name: "milk-paste-1.jpg", MIMEType: "image/jpeg", Data: []byte("x"), Note: "image milk-paste-1.png resized 4×4 → 2×2"})
	if len(m.pendingAttachments) != 1 {
		t.Fatalf("expected 1 pending attachment, got %d", len(m.pendingAttachments))
	}
	out := m.transcript.String()
	if !strings.Contains(out, "staged image") || !strings.Contains(out, "resized") {
		t.Errorf("staging must report the attachment and its shrink note:\n%s", out)
	}
}
