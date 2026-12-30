package main

import (
	"strings"
	"testing"
)

// Regression: clicking a fold header toggled the wrong block (or none) when
// some block ITEM quoted the header format. The header patterns match the
// shape anywhere on a painted row, so a quote in a tool summary (under the
// header's own paint) or in an expanded body's inline code (the backtick
// spans add dim to the row, which satisfied the old row-level
// Contains(ansiDim) gate) counted as another header — and every click below
// that row mapped to a shifted ordinal ("the clicked block isn't
// folded/unfolded", the 2026-12-30 report). headerSpansRow now requires the
// header's paint AT the glyph AND arriving there directly.

// buildQuoteModel lays out: t1 (summary quoting both header formats), t2,
// then a think block — real containers through the same helpers the
// production path uses.
func buildQuoteModel(t *testing.T, summary, body string) (model, [3]int) {
	t.Helper()
	oldTTY := isTTY
	isTTY = true
	t.Cleanup(func() { isTTY = oldTTY })
	m := layoutTestModel(t, 120, 50)
	m.colorizeMode = ColorizeBalanced
	m.appendTranscript("reply one\n")
	a1 := m.transcript.Len()
	m.toolBlocks = append(m.toolBlocks, toolBlock{anchor: a1, seq: 1, closed: true, expanded: body != "",
		id: "t1", name: "grep", summary: summary, argsText: "pattern: x", result: body, hasResult: true})
	a2 := m.transcript.Len()
	m.toolBlocks = append(m.toolBlocks, toolBlock{anchor: a2, seq: 2, closed: true,
		id: "t2", name: "read_file", summary: "a.go", argsText: "path: a.go", result: "ok", hasResult: true})
	a3 := m.transcript.Len()
	tb := &strings.Builder{}
	tb.WriteString("thinking")
	m.thinkBlocks = append(m.thinkBlocks, thinkBlock{anchor: a3, seq: 3, closed: true, buf: tb})
	m.appendTranscript("reply two\n")
	m.colorizeForce = true

	rows := strings.Split(m.wrappedTranscript(), "\n")
	var hdr [3]int // row of t1, t2, think headers
	for i, r := range rows {
		p := strings.TrimSpace(stripANSI(r))
		if !strings.HasPrefix(p, "▸ ") && !strings.HasPrefix(p, "▾ ") {
			continue
		}
		switch {
		case strings.Contains(p, "grep ·"):
			hdr[0] = i
		case strings.Contains(p, "read_file ·"):
			hdr[1] = i
		case strings.Contains(p, "thinking ·"):
			hdr[2] = i
		}
	}
	return m, hdr
}

func TestHeaderSpansRow_QuoteInSummaryDoesNotInflateOrdinal(t *testing.T) {
	m, hdr := buildQuoteModel(t, "pattern: ▸ bash · cd x — 2 lines and ▸ thinking · 3 lines", "")
	for i, want := range hdr {
		if want == 0 {
			t.Fatalf("header %d not found in render", i)
		}
	}
	// The quoting summary's shapes must not count on their row.
	if n := toolHeaderCount(rowAt(&m, hdr[0])); n != 1 {
		t.Errorf("t1 row tool count = %d, want 1 (quoted shape counted)", n)
	}
	if n := thinkHeaderCount(rowAt(&m, hdr[0])); n != 0 {
		t.Errorf("t1 row think count = %d, want 0 (quoted shape counted)", n)
	}
	// And every real header still maps to its own block.
	assertClick(t, &m, hdr[0], true, 0)
	assertClick(t, &m, hdr[1], true, 1)
	assertClick(t, &m, hdr[2], false, 0)
}

func TestHeaderSpansRow_QuoteInBodyWithInlineCodeDoesNotCount(t *testing.T) {
	body := "the doc says `on a glued ▸ thinking · 2 lines▸ bash · x — 3 lines` row"
	m, hdr := buildQuoteModel(t, "sed -n toolblocks.go", body)
	for i, want := range hdr {
		if want == 0 {
			t.Fatalf("header %d not found in render", i)
		}
	}
	rows := strings.Split(m.wrappedTranscript(), "\n")
	// Find the body row carrying the quote and assert it counts nothing.
	quoted := -1
	for i, r := range rows {
		if strings.Contains(stripANSI(r), "the doc says") {
			quoted = i
			if n := toolHeaderCount(r); n != 0 {
				t.Errorf("quoted body row tool count = %d, want 0", n)
			}
			if n := thinkHeaderCount(r); n != 0 {
				t.Errorf("quoted body row think count = %d, want 0", n)
			}
		}
	}
	if quoted < 0 {
		t.Fatal("quoted body row not found")
	}
	// Clicking the quote toggles nothing; the real headers below still work.
	tool, idx := m.foldBlockAtClick(quoted, 0)
	if idx >= 0 {
		t.Errorf("click on quoted body row toggled (tool=%v idx=%d), want none", tool, idx)
	}
	assertClick(t, &m, hdr[2], false, 0)
}

// rowAt returns wrapped-transcript render row i.
func rowAt(m *model, i int) string {
	rows := strings.Split(m.wrappedTranscript(), "\n")
	if i < 0 || i >= len(rows) {
		return ""
	}
	return rows[i]
}

func assertClick(t *testing.T, m *model, row int, wantTool bool, wantIdx int) {
	t.Helper()
	tool, idx := m.foldBlockAtClick(row, 0)
	if tool != wantTool || idx != wantIdx {
		t.Errorf("click row %d = (tool=%v idx=%d), want (tool=%v idx=%d)",
			row, tool, idx, wantTool, wantIdx)
	}
}

// stripANSI removes SGR escapes for readable assertions.
func stripANSI(s string) string {
	var b strings.Builder
	inEsc := false
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b {
			inEsc = true
			continue
		}
		if inEsc {
			if s[i] == 'm' {
				inEsc = false
			}
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
