package main

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Word selection for double-click: both the transcript and the input area
// select the word under the pointer with the same definition of "word"
// (letters, digits, and the identifier/path runes `_ . / -`). A click on a
// non-word rune selects just that rune — editor behaviour.

// isWordRune reports whether r belongs to a selectable word. Path- and
// identifier-friendly (`.`, `/`, `-` included) since the transcript is full of
// tokens like `cmd/milk` or `nil-pointer`; sentence punctuation (`!`, `:`)
// stays outside and selects as a single rune.
func isWordRune(r rune) bool {
	return r == '_' || r == '.' || r == '/' || r == '-' ||
		(r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9')
}

// wordBoundsAt expands a rune-space position to the word covering it:
// [lo, hi) over runes. col is clamped into range; a non-word rune at col
// yields the single-rune span (col, col+1).
func wordBoundsAt(runes []rune, col int) (int, int) {
	if len(runes) == 0 {
		return 0, 0
	}
	if col < 0 {
		col = 0
	}
	if col >= len(runes) {
		col = len(runes) - 1
	}
	if !isWordRune(runes[col]) {
		return col, col + 1
	}
	lo := col
	for lo > 0 && isWordRune(runes[lo-1]) {
		lo--
	}
	hi := col + 1
	for hi < len(runes) && isWordRune(runes[hi]) {
		hi++
	}
	return lo, hi
}

// selectTranscriptWord expands the transcript selection to the word at
// (line, col) — the double-click gesture. col is in the same rune-index space
// the click anchor uses. Returns the flash command that keeps the word
// visible for a beat after copy_on_select clears the selection.
func (m *model) selectTranscriptWord(line, col int) tea.Cmd {
	lines := m.transcriptPlainLines()
	if line < 0 || line >= len(lines) {
		return nil
	}
	runes := []rune(ansi.Strip(lines[line]))
	lo, hi := wordBoundsAt(runes, col)
	m.selAnchorLine, m.selAnchorCol = line, lo
	m.selEndLine, m.selEndCol = line, hi
	m.selDragging = false
	m.selKbdExtend = false
	m.selText = m.selectionText()
	return m.armWordSelFlash(m.selText)
}

// wordSelFlashDur is how long the double-click word echo stays visible:
// long enough to read one word, short enough not to linger.
const wordSelFlashDur = 1100 * time.Millisecond

// armWordSelFlash captures the selected word for the transient echo and
// returns the one-shot timer that clears it. The text is captured here so
// the echo survives clearSelection (copy_on_select clears immediately).
func (m *model) armWordSelFlash(text string) tea.Cmd {
	m.wordSelFlashGen++
	m.wordSelFlashUntil = time.Now().Add(wordSelFlashDur)
	m.wordSelFlashText = text
	gen := m.wordSelFlashGen
	return tea.Tick(wordSelFlashDur, func(time.Time) tea.Msg {
		return wordSelFlashMsg{gen: gen}
	})
}

// clearWordSelFlash drops the echo state and invalidates any in-flight
// timer (its gen no longer matches, so it becomes a no-op).
func (m *model) clearWordSelFlash() {
	m.wordSelFlashGen++
	m.wordSelFlashUntil = time.Time{}
	m.wordSelFlashText = ""
}

// wordSelEcho renders the transient "selected: …" line for the viewport,
// or "" when no flash is live. Truncated to one short line; the captured
// text may span several lines (multi-line selections).
func (m *model) wordSelEcho() string {
	if m.wordSelFlashText == "" || !time.Now().Before(m.wordSelFlashUntil) {
		return ""
	}
	t := strings.ReplaceAll(m.wordSelFlashText, "\n", " ")
	if r := []rune(t); len(r) > 48 {
		t = string(r[:48]) + "…"
	}
	return dim("selected: " + t)
}

// handleInputMouse enforces input-area mouse behaviour: clicks land on the
// textarea (cursor placement), double-clicks select the word, and nothing
// ever leaks into transcript selection. inRow is the textarea-relative
// display row the click hit (from inputRowAt).
func (m *model) handleInputMouse(ev mouseEvent, inRow int) (tea.Model, tea.Cmd) {
	switch ev.Action {
	case mousePress:
		m.clearPanelSelection()
		m.clearSelection()
		m.clearWordSelFlash() // a fresh press supersedes any word echo
		now := time.Now()
		dx := ev.X - m.lastTaClickCol
		if dx < 0 {
			dx = -dx
		}
		m.taClickDouble = !ev.Ctrl && now.Sub(m.lastTaClickAt) <= panelDoubleClickWindow &&
			inRow == m.lastTaClickRow && dx <= 2
		m.lastTaClickAt, m.lastTaClickRow, m.lastTaClickCol = now, inRow, ev.X
		if !m.taClickDouble {
			m.taClickAt(ev.X, inRow)
		}
	case mouseMotion:
		m.taClickDouble = false
	case mouseRelease:
		if m.taClickDouble {
			m.taClickDouble = false
			m.taWordSelectAt(ev.X, inRow)
			m.setViewportContent()
		}
	}
	return m, nil
}
