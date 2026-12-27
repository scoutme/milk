package main

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// Regression tests for the fold-header click hit-test (foldHitAt /
// foldHeaderSpans) pinned the two bugs behind "clicking a tool entry
// unfolds a different one before it":
//
//   - byte-offset spans vs cell columns: the regex spans are BYTE offsets
//     but ev.X is a terminal CELL column, and every header carries
//     multi-byte glyphs (▸ 3 bytes, · 2, — 3) — spans ran 2–5+ columns
//     right of the visible text, so a click on a glued row's later entry
//     landed inside the earlier entry's span;
//   - span swallowing on mixed glue rows: the lazy tool span starts at ANY
//     [▸▾] glyph, so on "▸ thinking · 2 lines▸ bash · x — 3 lines" it
//     swallowed both headers into one tool match and every column —
//     including clicks on the thinking header — claimed the tool family.

// TestFoldSpanLess pins the comparator's total order directly: start column
// decides, and the end-column tie-break (unreachable from foldHeaderSpans
// today — headers always start at distinct columns) stays covered and
// deterministic for any future span source.
func TestFoldSpanLess(t *testing.T) {
	// distinct starts: end is irrelevant
	if !foldSpanLess(foldSpan{foldFamilyTool, 3, 20}, foldSpan{foldFamilyThink, 5, 9}) {
		t.Error("smaller start must order first regardless of end")
	}
	if foldSpanLess(foldSpan{foldFamilyThink, 5, 9}, foldSpan{foldFamilyTool, 3, 20}) {
		t.Error("larger start must not order first")
	}
	// equal starts: end decides
	if !foldSpanLess(foldSpan{foldFamilyTool, 4, 7}, foldSpan{foldFamilyThink, 4, 9}) {
		t.Error("equal starts must order by end")
	}
	if foldSpanLess(foldSpan{foldFamilyThink, 4, 9}, foldSpan{foldFamilyTool, 4, 7}) {
		t.Error("larger end must not order first on equal starts")
	}
	// identical spans: strict weak ordering — neither side is less
	if foldSpanLess(foldSpan{foldFamilyTool, 4, 7}, foldSpan{foldFamilyTool, 4, 7}) {
		t.Error("equal spans must not report less")
	}
}

// TestFoldHitAt_GluedPairGlyphClick: users click the ▸ glyph. On a glued
// tool pair the second glyph's CELL column must map to the second entry —
// with byte-offset spans it mapped to the first.
func TestFoldHitAt_GluedPairGlyphClick(t *testing.T) {
	first := "▸ bash · a — 3 lines"
	pair := first + "▸ grep · b — 2 lines"
	col := ansi.StringWidth(first) // cell column of the second ▸
	if fam, ord := foldHitAt(pair, col); fam != foldFamilyTool || ord != 1 {
		t.Errorf("glued pair glyph click = (%d,%d), want (tool,1)", fam, ord)
	}
	if fam, ord := foldHitAt(pair, col+4); fam != foldFamilyTool || ord != 1 {
		t.Errorf("glued pair later click = (%d,%d), want (tool,1)", fam, ord)
	}
	if fam, ord := foldHitAt(pair, 0); fam != foldFamilyTool || ord != 0 {
		t.Errorf("glued pair first-glyph click = (%d,%d), want (tool,0)", fam, ord)
	}
	if n := toolHeaderCount(pair); n != 2 {
		t.Errorf("glued pair count = %d, want 2", n)
	}
}

// TestFoldHitAt_ThinkToolGlueFamilies: on a row gluing one header of each
// family, each half must claim its own family — a swallowed tool span used
// to claim every column.
func TestFoldHitAt_ThinkToolGlueFamilies(t *testing.T) {
	think := "▸ thinking · 2 lines"
	tool := "▸ bash · x — 3 lines"
	mixed := think + tool
	if fam, ord := foldHitAt(mixed, 2); fam != foldFamilyThink || ord != 0 {
		t.Errorf("think-half click = (%d,%d), want (think,0)", fam, ord)
	}
	toolCol := ansi.StringWidth(think)
	if fam, ord := foldHitAt(mixed, toolCol+1); fam != foldFamilyTool || ord != 0 {
		t.Errorf("tool-half click = (%d,%d), want (tool,0)", fam, ord)
	}
	if n := thinkHeaderCount(mixed); n != 1 {
		t.Errorf("mixed glue think count = %d, want 1", n)
	}
	if n := toolHeaderCount(mixed); n != 1 {
		t.Errorf("mixed glue tool count = %d, want 1", n)
	}
}

// TestFoldHeaderCount_QuotedThinkInToolSummary: a tool summary quoting the
// think header shape is body text of the tool header — it must not count as
// a think header (it used to skew every think ordinal below it), and a
// click on the quote lands on the tool entry.
func TestFoldHeaderCount_QuotedThinkInToolSummary(t *testing.T) {
	row := "▸ bash · grep '▸ thinking · 2 lines' — 3 lines"
	if n := toolHeaderCount(row); n != 1 {
		t.Errorf("tool count = %d, want 1 (row=%q)", n, row)
	}
	if n := thinkHeaderCount(row); n != 0 {
		t.Errorf("quoted think shape counted %d think headers, want 0 (row=%q)", n, row)
	}
	qcol := ansi.StringWidth("▸ bash · grep '") // the quoted ▸'s column
	if fam, ord := foldHitAt(row, qcol); fam != foldFamilyTool || ord != 0 {
		t.Errorf("click on quoted shape = (%d,%d), want (tool,0)", fam, ord)
	}
}
