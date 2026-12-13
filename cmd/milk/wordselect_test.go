package main

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// Double-click selects the word under the pointer - in the transcript and in
// the input area (enforced there too, per the feature request). A click that
// lands in the input rows must be handled as an input event and never leak
// into transcript selection.

func TestWordBoundsAt(t *testing.T) {
	cases := []struct {
		in   string
		col  int
		lo   int
		hi   int
		want string
	}{
		{"hello world", 2, 0, 5, "hello"},
		{"hello world", 0, 0, 5, "hello"},
		{"hello world", 4, 0, 5, "hello"},
		{"hello world", 6, 6, 11, "world"},
		{"hello world", 10, 6, 11, "world"},
		{"fix nil-pointer", 5, 4, 15, "nil-pointer"}, // path/identifier-friendly word run
		{"a_b.c", 1, 0, 5, "a_b.c"},
		{"foo!bar", 3, 3, 4, "!"},                              // non-word rune selects itself
		{"https://milkai.dev", 2, 0, 18, "https://milkai.dev"}, // URL = one word (colon included)
		{"note: hi", 1, 0, 5, "note:"},                         // accepted prose trade-off
		{"a?b=c", 1, 1, 2, "?"},                                // '?' stays sentence punctuation
		{"", 0, 0, 0, ""},
		{"ab", 99, 0, 2, "ab"}, // clamp
	}
	for _, c := range cases {
		runes := []rune(c.in)
		lo, hi := wordBoundsAt(runes, c.col)
		got := ""
		if lo >= 0 && hi <= len(runes) && lo <= hi {
			got = string(runes[lo:hi])
		}
		if lo != c.lo || hi != c.hi || got != c.want {
			t.Errorf("wordBoundsAt(%q, %d) = (%d,%d,%q), want (%d,%d,%q)",
				c.in, c.col, lo, hi, got, c.lo, c.hi, c.want)
		}
	}
}

func TestTranscript_DoubleClickSelectsWord(t *testing.T) {
	m, y := selTestModel(t) // transcript "hello world\nsecond line\n"

	click := func(x, y int) {
		m.handleMouse(mouseEvent{X: x, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
		m.handleMouse(mouseEvent{X: x, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	}
	click(2, y) // first click (also toggles nothing; leaves anchor)
	click(3, y) // second click within the double-click window, same word

	if m.selText != "hello" {
		t.Fatalf("double-click selection = %q, want %q", m.selText, "hello")
	}
	if !m.transcriptSelActive() {
		t.Error("a word selection must be active")
	}
	if m.selEndCol <= m.selAnchorCol {
		t.Errorf("selection not expanded: anchor %d end %d", m.selAnchorCol, m.selEndCol)
	}
}

func TestTranscript_DoubleClickExpiredSelectsNothing(t *testing.T) {
	m, y := selTestModel(t)
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 2, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	m.lastTxClickAt = time.Now().Add(-time.Second) // cadence expired

	m.handleMouse(mouseEvent{X: 3, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 3, Y: y, Button: tea.MouseLeft, Action: mouseRelease}.msg())

	if m.selText != "" {
		t.Fatalf("an expired cadence must not word-select, got %q", m.selText)
	}
	if m.transcriptSelActive() {
		t.Error("expired double-click leaves only the zero-length click state")
	}
}

func TestInputClick_RoutedToInputNotTranscript(t *testing.T) {
	m, y := selTestModel(t)
	m.ta.SetValue("fix the widget")
	m.setViewportContent()
	inputTop := y + len(m.txLinesCache) // first input row on screen

	// A plain click in the input area must not create a transcript anchor.
	m.handleMouse(mouseEvent{X: 4, Y: inputTop, Button: tea.MouseLeft, Action: mousePress}.msg())
	m.handleMouse(mouseEvent{X: 4, Y: inputTop, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	if m.selAnchorLine >= 0 {
		t.Errorf("input-area click leaked into transcript selection (anchor line %d)", m.selAnchorLine)
	}
}

func TestInput_DoubleClickSelectsWord(t *testing.T) {
	m, y := selTestModel(t)
	m.ta.SetValue("fix the widget")
	m.setViewportContent()
	inputTop := y + len(m.txLinesCache)

	// Locate "widget" in the rendered first input row to get its screen col.
	rendered := strings.Split(m.ta.View(), "\n")
	col := strings.Index(strings.TrimSpace(rendered[0]), "widget")
	if col < 0 {
		t.Fatalf("rendered input row does not contain the fixture word: %q", rendered[0])
	}

	click := func() {
		m.handleMouse(mouseEvent{X: col + 1, Y: inputTop, Button: tea.MouseLeft, Action: mousePress}.msg())
		m.handleMouse(mouseEvent{X: col + 1, Y: inputTop, Button: tea.MouseLeft, Action: mouseRelease}.msg())
	}
	click()
	click()

	if got := m.taSelText(); got != "widget" {
		t.Fatalf("input double-click selection = %q, want %q", got, "widget")
	}
}

// The double-click word flash: with copy_on_select the word is copied on
// release but the selection must stay VISIBLE (the real reverse-video
// highlight) for one beat - the timer clears it, restoring the
// right-click-pastes contract afterwards.

func TestWordSelFlash_HoldsSelectionThenClears(t *testing.T) {
	m, _ := selTestModel(t)
	m.selectTranscriptWord(0, 3) // "hello"
	if m.selText != "hello" {
		t.Fatalf("selection = %q, want %q", m.selText, "hello")
	}
	if !m.transcriptSelActive() {
		t.Fatal("the real highlight needs the selection to be active")
	}
	cmd := m.armWordSelFlash() // what the copy_on_select path arms
	if cmd == nil {
		t.Fatal("armWordSelFlash must return the timer command")
	}

	res, _ := m.Update(wordSelFlashMsg{gen: m.wordSelFlashGen})
	m2 := res.(model)
	if m2.selText != "" || m2.transcriptSelActive() {
		t.Errorf("after the timer: selText=%q active=%v, want cleared",
			m2.selText, m2.transcriptSelActive())
	}
}

func TestWordSelFlash_StaleTimerKeepsNewerSelection(t *testing.T) {
	m, _ := selTestModel(t)
	m.selectTranscriptWord(0, 3) // "hello"
	m.armWordSelFlash()
	stale := m.wordSelFlashGen

	m.selectTranscriptWord(0, 6) // "world" - re-selected within the window
	m.armWordSelFlash()

	res, _ := m.Update(wordSelFlashMsg{gen: stale})
	m2 := res.(model)
	if m2.selText != "world" {
		t.Errorf("stale timer cleared the newer selection, got %q", m2.selText)
	}
}

func TestWordSelFlash_SupersededByFreshPress(t *testing.T) {
	m, y := selTestModel(t)
	m.selectTranscriptWord(0, 3)
	m.armWordSelFlash()

	// A fresh click (press) invalidates the pending timer and the held
	// selection path continues from the new anchor.
	m.handleMouse(mouseEvent{X: 1, Y: y, Button: tea.MouseLeft, Action: mousePress}.msg())
	genAfter := m.wordSelFlashGen
	if genAfter == 0 {
		t.Fatal("press must bump the flash generation")
	}
	res, _ := m.Update(wordSelFlashMsg{gen: genAfter - 1}) // stale tick
	if res.(model).selAnchorLine < 0 {
		t.Error("stale tick cleared the fresh anchor left by the press")
	}
}
