package main

import (
	"strings"

	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/sgr"
)

// wrapRows word-wraps styled text to width and returns it as self-contained
// rows: a style that the wrap splits across rows is re-opened on each
// continuation row and closed at each row's end (sgr.SelfContain). Everything
// that later treats rows individually — the viewport window starting on a
// continuation row, per-row background tints, selection, truncation — can
// then rely on each row carrying its own styling, with no state tracking of
// its own. Every wrap of styled transcript content goes through here.
func wrapRows(s string, width int) string {
	return sgr.SelfContain(ansi.Wrap(expandTabsForWrap(s), width, ""))
}

// hardJoints returns n-1 "\n" joints — the fallback where every row boundary
// is treated as a hard line break (the historical copy behaviour).
func hardJoints(n int) []string {
	if n < 2 {
		return nil
	}
	j := make([]string, n-1)
	for i := range j {
		j[i] = "\n"
	}
	return j
}

// rowsJoints derives the join string between each consecutive pair of
// display rows in rowsText (a wrapRows render), given plain — the unwrapped
// plain source those rows were wrapped from. Rejoining the rows with these
// joints reproduces plain exactly: soft word-wrap breaks rejoin with the gap
// the wrap consumed (" ", "" — the break space lives in the gap, not in a
// row), hard line breaks rejoin with their newlines. This is what copying a
// selection must do: a display wrap is an adaptation to the view, not
// content. Falls back to all-"\n" joints (historical behaviour) when any
// row cannot be located in plain in order.
func rowsJoints(rowsText, plain string) []string {
	rows := strings.Split(rowsText, "\n")
	if len(rows) < 2 {
		return nil
	}
	// Locate every row's span in the plain source, in order: rows are
	// contiguous substrings of plain (verified against ansi.Wrap — the wrap
	// drops only the break gap, which is exactly what we recover here).
	// Whitespace-only gaps cannot contain a later row's text, so a plain
	// Index from the running cursor is unambiguous; empty rows land at the
	// cursor and reassemble to nothing, keeping the invariant exact.
	pos := make([]int, len(rows))
	cur := 0
	for i, r := range rows {
		pr := ansi.Strip(r)
		idx := strings.Index(plain[cur:], pr)
		if idx < 0 {
			return hardJoints(len(rows))
		}
		pos[i] = cur + idx
		cur += idx + len(pr)
	}
	joints := make([]string, len(rows)-1)
	for i := range joints {
		joints[i] = plain[pos[i]+len(ansi.Strip(rows[i])) : pos[i+1]]
	}
	return joints
}

// wrapRowsJoints is wrapRows plus rowsJoints in one call, so a render and
// its copy-join map always come from the same wrap of the same input.
func wrapRowsJoints(s string, width int) (string, []string) {
	wrapped := wrapRows(s, width)
	return wrapped, rowsJoints(wrapped, ansi.Strip(expandTabsForWrap(s)))
}
