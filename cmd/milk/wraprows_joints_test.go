package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/livebuf"
)

// Copy must reproduce content structure, not display structure: soft
// word-wrap rows rejoin with the gap the wrap consumed (usually a space),
// hard line breaks rejoin with their newlines.

func joinRows(rows, joints []string) string {
	var sb strings.Builder
	for i, r := range rows {
		sb.WriteString(r)
		if i < len(joints) {
			sb.WriteString(joints[i])
		}
	}
	return sb.String()
}

func TestWrapRowsJoints_Reassembly(t *testing.T) {
	cases := []string{
		"hello world",         // soft break drops the space
		"hello  world",        // multi-space gap must survive
		"abcdefghij",          // mid-word hard wrap: gap ""
		"word\n\nafter blank", // blank line must survive
		"alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu",
		"no-wrap here",
		"",
		"one",
		"tab\tstop text goes right here past eight columns for sure",
	}
	for _, in := range cases {
		rowsText, joints := wrapRowsJoints(in, 8)
		rows := strings.Split(rowsText, "\n")
		if len(joints) != len(rows)-1 {
			t.Fatalf("in=%q: %d joints for %d rows", in, len(joints), len(rows))
		}
		want := ansi.Strip(expandTabsForWrap(in))
		if got := joinRows(rows, joints); got != want {
			t.Errorf("reassembly in=%q:\n got=%q\nwant=%q", in, got, want)
		}
	}
}

func TestWrapRowsJoints_ReassemblyStyled(t *testing.T) {
	in := "\x1b[1mhello world\x1b[0m tail end of the styled line"
	rowsText, joints := wrapRowsJoints(in, 8)
	rows := strings.Split(rowsText, "\n")
	if len(joints) != len(rows)-1 {
		t.Fatalf("%d joints for %d rows", len(joints), len(rows))
	}
	plain := make([]string, len(rows))
	for i, r := range rows {
		plain[i] = ansi.Strip(r)
	}
	if got := joinRows(plain, joints); got != ansi.Strip(expandTabsForWrap(in)) {
		t.Errorf("styled reassembly:\n got=%q\nwant=%q", got, ansi.Strip(expandTabsForWrap(in)))
	}
}

func TestRowsJoints_FallbackToHardBreaks(t *testing.T) {
	rowsText, _ := wrapRowsJoints("hello world", 8) // rows "hello","world"
	joints := rowsJoints(rowsText, "something entirely different")
	if len(joints) != 1 || joints[0] != "\n" {
		t.Fatalf("fallback joints = %q, want [\\n]", joints)
	}
}

func TestSelectedTextJ_JoinsWithRealGaps(t *testing.T) {
	rows := []string{"hello", "world", "second"}
	joints := []string{" ", "\n"}

	got := selectedTextJ(rows, joints, 0, 0, 2, 6)
	if want := "hello world\nsecond"; got != want {
		t.Errorf("full selection = %q, want %q", got, want)
	}
	got = selectedTextJ(rows, joints, 0, 1, 1, 3)
	if want := "ello wor"; got != want {
		t.Errorf("partial across soft break = %q, want %q", got, want)
	}
	// nil joints = legacy behaviour: every row break is a newline.
	got = selectedTextJ(rows, nil, 0, 0, 1, 5)
	if want := "hello\nworld"; got != want {
		t.Errorf("nil joints = %q, want %q", got, want)
	}
}

// End-to-end through the real transcript pipeline: a drag selection over a
// soft-wrapped line and a real second line must copy with exactly one
// newline — the content one.
func TestTranscriptCopy_SoftWrapDoesNotCopyNewlines(t *testing.T) {
	m := dragTestModel()
	words := strings.Repeat("wrapme ", 39) + "wrapme" // 279 chars, wraps at ~199
	content := words + "\nsecond line"
	m.appendTranscript(content + "\n")
	m.setViewportContent()
	top, _ := m.viewportRows()
	if len(m.transcriptPlainLines()) < 3 {
		t.Fatalf("fixture must wrap into 3+ display rows, got %d", len(m.transcriptPlainLines()))
	}

	m.handleMouse(mouseEvent{X: 0, Y: top, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 5, Y: top + 1, Button: tea.MouseLeft, Action: mouseMotion}.msg())
	m.handleMouse(mouseEvent{X: 11, Y: top + 2, Button: tea.MouseLeft, Action: mouseMotion}.msg())
	m.handleMouse(mouseEvent{X: 11, Y: top + 2, Button: tea.MouseLeft, Action: mouseRelease}.msg())

	if m.selText != content {
		t.Errorf("copied text does not match the content:\n got=%q\nwant=%q", m.selText, content)
	}
	if n := strings.Count(m.selText, "\n"); n != 1 {
		t.Errorf("copied %d newlines, want exactly 1 (the content break)", n)
	}
}

// The attach view shares the fix: soft-wrapped body rows must copy without
// spurious newlines too.
func TestAttachCopy_SoftWrapDoesNotCopyNewlines(t *testing.T) {
	m := dragTestModel()
	buf := livebuf.New(1 << 20)
	words := strings.Repeat("wrapme ", 39) + "wrapme"
	buf.Append([]byte(words + "\nsecond line"))
	m.attached = &attachState{buf: buf, label: "test"}
	lines, joints := m.attachContentRowsJ()
	if len(joints) != len(lines)-1 {
		t.Fatalf("%d joints for %d rows", len(joints), len(lines))
	}
	// The body rows must rejoin to the body text (soft wraps gone).
	bodyStart := 2 // header, blank
	got := selectedTextJ(lines, joints, bodyStart, 0, bodyStart+2, 11)
	if want := words + "\nsecond line"; got != want {
		t.Errorf("attach copy:\n got=%q\nwant=%q", got, want)
	}
}
