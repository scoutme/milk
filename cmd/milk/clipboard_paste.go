package main

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"os"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// A clipboard paste of non-text content runs in three visible steps so the
// user is never left looking at a silent prompt (an image can take seconds to
// read from the clipboard and shrink, and they used to paste again meanwhile):
//
//  1. startClipboardProbe prints "reading clipboard…" at once and marks the
//     paste busy (a second paste while busy is declined with a message);
//  2. the probe finishes → clipboardReadMsg ("got N KB, optimizing…");
//  3. the attachment is loaded and shrunk off the UI goroutine → clipboardAttachMsg,
//     which stages it. Every path ends in one of clipboardAttachMsg /
//     clipboardNoToolMsg / clipboardDoneMsg, each of which clears the busy flag.

// clipboardReadMsg is sent when a clipboard probe extracted non-text content
// and saved it to a temp file; the (possibly slow) load/shrink step follows.
type clipboardReadMsg struct {
	path string // temp file path; the load step removes it
	mime string
	tool string // "xclip", "wl-paste" or "powershell"
	size int
}

// clipboardAttachMsg carries the loaded (and, for images, already shrunk)
// attachment, ready to stage.
type clipboardAttachMsg struct {
	att  PendingAttachment
	tool string
}

// clipboardNoToolMsg is sent when a clipboard probe finds no suitable tool.
type clipboardNoToolMsg struct{}

// clipboardDoneMsg ends a paste that produced nothing to stage (clipboard held
// only text, or reading it failed); note explains why.
type clipboardDoneMsg struct{ note string }

// startClipboardProbe begins a clipboard paste unless one is already running.
func (m model) startClipboardProbe() (model, tea.Cmd) {
	if m.clipboardBusy {
		m.appendTranscript(milkTag() + " still processing the previous paste — wait for it to finish\n")
		return m, nil
	}
	m.clipboardBusy = true
	m.appendTranscript(milkTag() + " reading clipboard…\n")
	return m, m.probeClipboardCmd()
}

// probeClipboardCmd probes the clipboard off the main goroutine.
func (m model) probeClipboardCmd() tea.Cmd {
	return func() tea.Msg {
		r, err := probeClipboard()
		if err == errClipboardNoTool {
			return clipboardNoToolMsg{}
		}
		if err != nil {
			return clipboardDoneMsg{note: "clipboard has nothing to attach (text only or empty)"}
		}
		path, err := saveClipboardTemp(r.data, r.mimeType)
		if err != nil {
			return clipboardDoneMsg{note: "could not save the clipboard content: " + err.Error()}
		}
		return clipboardReadMsg{path: path, mime: r.mimeType, tool: r.tool, size: len(r.data)}
	}
}

// loadClipboardCmd loads the saved clipboard file as an attachment — for an
// image this includes the shrink step, the slow part — off the UI goroutine.
func loadClipboardCmd(msg clipboardReadMsg) tea.Cmd {
	return func() tea.Msg {
		defer os.Remove(msg.path)
		a, err := loadAttachmentMIME(msg.path, msg.mime)
		if err != nil {
			return clipboardDoneMsg{note: "error: " + err.Error()}
		}
		return clipboardAttachMsg{att: a, tool: msg.tool}
	}
}

// clipboardProbeResult holds the result of a clipboard probe attempt.
type clipboardProbeResult struct {
	data     []byte
	mimeType string // e.g. "image/png", "application/pdf"
	tool     string // "xclip" or "wl-paste"
}

// probeClipboard checks whether the system clipboard contains non-text content.
// It detects the environment (Wayland vs X11) and calls wl-paste or xclip
// accordingly. Returns (result, nil) on success, (nil, errClipboardNoTool) when
// no suitable tool is installed, and (nil, errClipboardNoContent) when the
// clipboard holds only text or is empty.
var (
	errClipboardNoTool    = fmt.Errorf("no clipboard tool found (install xclip or wl-paste)")
	errClipboardNoContent = fmt.Errorf("clipboard contains no non-text content")
)

func probeClipboard() (*clipboardProbeResult, error) {
	// WSL2: Windows clipboard is the canonical source regardless of whether an
	// X/Wayland server is also running. Try powershell.exe first, fall back to
	// the Linux tools only if it finds nothing.
	if isWSL() {
		if r, err := probePowerShell(); err == nil {
			return r, nil
		}
		// powershell found nothing non-text; don't bother with X/Wayland.
		return nil, errClipboardNoContent
	}
	if os.Getenv("WAYLAND_DISPLAY") != "" {
		return probeWlPaste()
	}
	if os.Getenv("DISPLAY") != "" {
		return probeXclip()
	}
	// No display env at all — try both Linux tools as a last resort.
	if r, err := probeXclip(); err == nil {
		return r, nil
	}
	if r, err := probeWlPaste(); err == nil {
		return r, nil
	}
	return nil, errClipboardNoTool
}

// isWSL reports whether we are running inside WSL.
func isWSL() bool {
	data, err := os.ReadFile("/proc/version")
	if err != nil {
		return false
	}
	lower := strings.ToLower(string(data))
	return strings.Contains(lower, "microsoft") || strings.Contains(lower, "wsl")
}

// probePowerShell extracts non-text clipboard content via powershell.exe.
// Supports images (returned as PNG bytes) and file paths.
func probePowerShell() (*clipboardProbeResult, error) {
	if _, err := exec.LookPath("powershell.exe"); err != nil {
		return nil, errClipboardNoTool
	}
	// Try image first: save clipboard bitmap as PNG, encode as base64.
	const psImage = `Add-Type -AssemblyName System.Windows.Forms,System.Drawing; ` +
		`$img = [System.Windows.Forms.Clipboard]::GetImage(); ` +
		`if ($img -eq $null) { exit 1 }; ` +
		`$ms = New-Object System.IO.MemoryStream; ` +
		`$img.Save($ms, [System.Drawing.Imaging.ImageFormat]::Png); ` +
		`[System.Convert]::ToBase64String($ms.ToArray())`
	out, err := exec.Command("powershell.exe", "-NoProfile", "-NonInteractive", "-Command", psImage).Output()
	if err == nil && len(out) > 0 {
		b64 := strings.TrimSpace(string(out))
		data, err := base64.StdEncoding.DecodeString(b64)
		if err == nil && len(data) > 0 {
			return &clipboardProbeResult{data: data, mimeType: "image/png", tool: "powershell"}, nil
		}
	}
	return nil, errClipboardNoContent
}

func probeWlPaste() (*clipboardProbeResult, error) {
	if _, err := exec.LookPath("wl-paste"); err != nil {
		return nil, errClipboardNoTool
	}
	// List available MIME types.
	out, err := exec.Command("wl-paste", "--list-types").Output()
	if err != nil {
		return nil, errClipboardNoContent
	}
	mime := pickNonTextMIME(strings.Split(strings.TrimSpace(string(out)), "\n"))
	if mime == "" {
		return nil, errClipboardNoContent
	}
	data, err := exec.Command("wl-paste", "--type", mime).Output()
	if err != nil || len(data) == 0 {
		return nil, errClipboardNoContent
	}
	return &clipboardProbeResult{data: data, mimeType: mime, tool: "wl-paste"}, nil
}

func probeXclip() (*clipboardProbeResult, error) {
	if _, err := exec.LookPath("xclip"); err != nil {
		return nil, errClipboardNoTool
	}
	// List available MIME types.
	out, err := exec.Command("xclip", "-selection", "clipboard", "-t", "TARGETS", "-o").Output()
	if err != nil {
		return nil, errClipboardNoContent
	}
	mime := pickNonTextMIME(strings.Split(strings.TrimSpace(string(out)), "\n"))
	if mime == "" {
		return nil, errClipboardNoContent
	}
	data, err := exec.Command("xclip", "-selection", "clipboard", "-t", mime, "-o").Output()
	if err != nil || len(data) == 0 {
		return nil, errClipboardNoContent
	}
	return &clipboardProbeResult{data: data, mimeType: mime, tool: "xclip"}, nil
}

// pickNonTextMIME selects the best non-text MIME type from a list of candidates.
// Preference order: image/* > application/pdf > other non-text.
// text/* and generic/ambiguous targets (TARGETS, TIMESTAMP, etc.) are skipped.
func pickNonTextMIME(types []string) string {
	var best string
	for _, t := range types {
		t = strings.TrimSpace(t)
		if t == "" {
			continue
		}
		// Skip X selection meta-targets and text types.
		if strings.HasPrefix(t, "text/") ||
			strings.HasPrefix(t, "x-special/") ||
			t == "TARGETS" || t == "TIMESTAMP" || t == "MULTIPLE" ||
			t == "SAVE_TARGETS" || t == "UTF8_STRING" || t == "STRING" ||
			t == "TEXT" || t == "COMPOUND_TEXT" {
			continue
		}
		if best == "" {
			best = t
		}
		// Prefer image/* and application/pdf over other types.
		if strings.HasPrefix(t, "image/") || t == "application/pdf" {
			best = t
			break
		}
	}
	return best
}

// saveClipboardTemp writes data to a temp file and returns the path.
// The caller is responsible for removing the file after loadAttachment consumes it.
func saveClipboardTemp(data []byte, mimeType string) (string, error) {
	ext := mimeExtension(mimeType)
	f, err := os.CreateTemp("", "milk-paste-*"+ext)
	if err != nil {
		return "", err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(f.Name())
		return "", err
	}
	f.Close()
	return f.Name(), nil
}

// mimeExtension returns a file extension for a MIME type.
func mimeExtension(mime string) string {
	switch mime {
	case "image/png":
		return ".png"
	case "image/jpeg":
		return ".jpg"
	case "image/gif":
		return ".gif"
	case "image/webp":
		return ".webp"
	case "image/svg+xml":
		return ".svg"
	case "application/pdf":
		return ".pdf"
	default:
		if strings.HasPrefix(mime, "image/") {
			sub := strings.TrimPrefix(mime, "image/")
			if !bytes.ContainsAny([]byte(sub), "/\\. ") {
				return "." + sub
			}
		}
		return ".bin"
	}
}
