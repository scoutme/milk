package main

import (
	"strings"
	"testing"
)

// Coverage for input.go: the reverse-cursor extraction/re-injection pair and
// the colorizeInput rewrite that both depend on the isTTY global.

func TestHighlightMatch(t *testing.T) {
	// colorize (and thus highlightMatch) is a no-op without a TTY.
	oldTTY := isTTY
	isTTY = true
	t.Cleanup(func() { isTTY = oldTTY })

	got := highlightMatch("hello world", "world")
	if !strings.Contains(got, "\x1b[1;33m") || !strings.Contains(got, "world") {
		t.Errorf("match not highlighted: %q", got)
	}
	if !strings.HasPrefix(got, "hello ") {
		t.Errorf("prefix lost: %q", got)
	}
	// Case-insensitive match.
	if got := highlightMatch("Hello World", "world"); !strings.Contains(got, "\x1b[1;33m") {
		t.Errorf("case-insensitive match not highlighted: %q", got)
	}
	// No match: unchanged.
	if got := highlightMatch("abc", "zzz"); got != "abc" {
		t.Errorf("no-match input changed: %q", got)
	}
}

func TestFindReverseCell(t *testing.T) {
	cases := []struct {
		name    string
		in      string
		wantOK  bool
		wantSeq string
	}{
		{"bubbletea v1 shape", "ab\x1b[7mX\x1b[mcd", true, "\x1b[7mX\x1b[m"},
		{"bubbletea v2 shape", "ab\x1b[7;37mX\x1b[mcd", true, "\x1b[7;37mX\x1b[m"},
		{"reverse not first attr", "ab\x1b[31;7mX\x1b[mcd", true, "\x1b[31;7mX\x1b[m"},
		{"no reverse attr", "ab\x1b[31mX\x1b[mcd", false, ""},
		{"truncated escape", "ab\x1b[7", false, ""},
		{"plain text", "no escapes here", false, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			idx, seq, ok := findReverseCell(c.in)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v", ok, c.wantOK)
			}
			if !ok {
				return
			}
			if seq != c.wantSeq {
				t.Errorf("seq = %q, want %q", seq, c.wantSeq)
			}
			if idx < 0 || idx >= len(c.in) || c.in[idx] != '\x1b' {
				t.Errorf("idx = %d does not point at the escape start", idx)
			}
		})
	}
}

func TestInjectReverseCell(t *testing.T) {
	// No cursor: no-op.
	lines := []string{"abc"}
	injectReverseCell(lines, nil)
	if lines[0] != "abc" {
		t.Errorf("nil cursor changed line: %q", lines[0])
	}
	// Cursor line gone: no-op.
	injectReverseCell(lines, &cursorSave{lineIdx: 5, visualCol: 0, escape: "\x1b[7m"})
	if lines[0] != "abc" {
		t.Errorf("out-of-range line changed: %q", lines[0])
	}
	// Wrap the rune at the saved visual column with reverse on/off.
	lines = []string{"abc"}
	injectReverseCell(lines, &cursorSave{lineIdx: 0, visualCol: 1, escape: "\x1b[7m"})
	if lines[0] != "a\x1b[7mb\x1b[27mc" {
		t.Errorf("wrap = %q", lines[0])
	}
	// ANSI runs are skipped when counting visual columns.
	lines = []string{"\x1b[31mab\x1b[m"}
	injectReverseCell(lines, &cursorSave{lineIdx: 0, visualCol: 0, escape: "\x1b[7m"})
	if lines[0] != "\x1b[31m\x1b[7ma\x1b[27mb\x1b[m" {
		t.Errorf("ansi-aware wrap = %q", lines[0])
	}
}

func TestColorizeInput(t *testing.T) {
	oldTTY := isTTY
	isTTY = true
	t.Cleanup(func() { isTTY = oldTTY })

	// Non-TTY: byte-for-byte passthrough.
	isTTY = false
	m := &model{ta: buildTextarea()}
	view := "\x1b[7m❯\x1b[m \x1b[7m/\x1b[mhelp"
	if got := m.colorizeInput(view); got != view {
		t.Errorf("non-TTY render changed the view: %q", got)
	}
	isTTY = true

	// Prompt + cursor cell: the cursor is extracted, the input tokens are
	// colorized, and the cursor is re-injected at its saved column.
	m = &model{ta: buildTextarea()}
	got := m.colorizeInput(view)
	if !strings.Contains(got, "\x1b[7m❯\x1b[27m") {
		t.Errorf("cursor not re-injected on the prompt: %q", got)
	}
	if !strings.Contains(got, "/help") {
		t.Errorf("input text lost: %q", got)
	}

	// No prompt on line 0 (ask/permission row replaced it): the extracted
	// cursor must still come back. The cursor cell is escape+char+close —
	// findReverseCell requires the closing SGR right after the char.
	m = &model{ta: buildTextarea()}
	got = m.colorizeInput("\x1b[7mo\x1b[mk rest")
	if !strings.Contains(got, "\x1b[7mo\x1b[27m") {
		t.Errorf("cursor lost on prompt-less view: %q", got)
	}

	// Continuation lines keep their structure.
	m = &model{ta: buildTextarea()}
	if got := m.colorizeInput("❯ abc\n  def"); got != "❯ abc\n  def" {
		t.Errorf("continuation line rewritten: %q", got)
	}

	// Search mode highlights the query through highlightMatch.
	m = &model{ta: buildTextarea(), searching: true, searchQuery: &strings.Builder{}}
	m.searchQuery.WriteString("elp")
	got = m.colorizeInput("❯ help")
	if !strings.Contains(got, "\x1b[1;33melp") {
		t.Errorf("search match not highlighted: %q", got)
	}

	// Keyboard selection applies the selection background to the input part.
	m = &model{ta: buildTextarea()}
	m.ta.SetValue("hello")
	m.taSelAnchor, m.taSelEnd = 0, 5
	got = m.colorizeInput("❯ hello")
	if !strings.Contains(got, inputSelectionOn) {
		t.Errorf("selection highlight missing: %q", got)
	}
}
