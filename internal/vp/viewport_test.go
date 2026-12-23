package vp

import (
	"fmt"
	"regexp"
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
)

// content returns n numbered lines ("line-000" ...).
func content(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprintf("line-%03d", i)
	}
	return out
}

func newModel(w, h int, lines []string) *Model {
	m := New(WithWidth(w), WithHeight(h))
	m.SetLines(lines)
	return &m
}

func TestNewDefaults(t *testing.T) {
	m := New()
	if !m.initialized {
		t.Fatal("New should mark the model initialized")
	}
	if !m.MouseWheelEnabled || m.MouseWheelDelta != 3 {
		t.Errorf("defaults: MouseWheelEnabled=%v delta=%d", m.MouseWheelEnabled, m.MouseWheelDelta)
	}
	if m.horizontalStep != defaultHorizontalStep {
		t.Errorf("horizontalStep=%d, want %d", m.horizontalStep, defaultHorizontalStep)
	}
	if m.LeftGutterFunc == nil {
		t.Error("LeftGutterFunc must default to NoGutter")
	}
	if got := m.LeftGutterFunc(GutterContext{}); got != "" {
		t.Errorf("NoGutter renders %q, want empty", got)
	}
	if !key.Matches(tea.KeyPressMsg{Code: tea.KeyPgDown}, m.KeyMap.PageDown) {
		t.Error("default KeyMap should bind pgdown to PageDown")
	}
	if m.Init() != nil {
		t.Error("Init must be a no-op (nil cmd)")
	}
}

func TestWithWidthHeight(t *testing.T) {
	m := New(WithWidth(42), WithHeight(7))
	if m.Width() != 42 || m.Height() != 7 {
		t.Fatalf("Width=%d Height=%d, want 42x7", m.Width(), m.Height())
	}
	m.SetWidth(10)
	m.SetHeight(3)
	if m.Width() != 10 || m.Height() != 3 {
		t.Fatalf("after setters: %dx%d, want 10x3", m.Width(), m.Height())
	}
}

func TestSetContentAndGet(t *testing.T) {
	m := New(WithWidth(20), WithHeight(4))
	m.SetContent("alpha\nbeta\ngamma")
	if got := m.GetContent(); got != "alpha\nbeta\ngamma" {
		t.Errorf("GetContent=%q", got)
	}
	if m.TotalLineCount() != 3 {
		t.Errorf("TotalLineCount=%d, want 3", m.TotalLineCount())
	}

	// A single empty line collapses to no content.
	m.SetContent("")
	if m.lines != nil || m.GetContent() != "" || m.TotalLineCount() != 0 {
		t.Errorf("empty content: lines=%v content=%q total=%d", m.lines, m.GetContent(), m.TotalLineCount())
	}

	// Line endings are normalized, embedded \n splits.
	m.SetContentLines([]string{"a\r\nb", "c\nd"})
	if got, want := m.GetContent(), "a\nb\nc\nd"; got != want {
		t.Errorf("normalized content=%q, want %q", got, want)
	}
}

func TestNormalizeLines(t *testing.T) {
	cases := []struct {
		name string
		in   []string
		want []string
	}{
		{"plain", []string{"a", "b"}, []string{"a", "b"}},
		{"crlf", []string{"a\r\nb"}, []string{"a", "b"}},
		{"embedded newline", []string{"a\nb"}, []string{"a", "b"}},
		{"mixed", []string{"a\r\nb\nc", "d"}, []string{"a", "b", "c", "d"}},
		{"no trailing newline", []string{"last"}, []string{"last"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := append([]string(nil), tc.in...)
			got := NormalizeLines(in)
			if strings.Join(got, "|") != strings.Join(tc.want, "|") {
				t.Errorf("NormalizeLines(%q)=%q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestSetLinesMirrorsSetContentLines(t *testing.T) {
	m := New(WithWidth(20), WithHeight(3))
	m.SetHighlights([][]int{{0, 4}}) // any highlights must be cleared by SetLines
	m.SetLines([]string{""})
	if m.lines != nil {
		t.Errorf("single empty line should collapse to nil, got %v", m.lines)
	}
	if m.highlights != nil || m.hiIdx != -1 {
		t.Error("SetLines must clear highlights")
	}
	m.SetLines(content(5))
	if m.TotalLineCount() != 5 {
		t.Errorf("TotalLineCount=%d, want 5", m.TotalLineCount())
	}
}

func TestScrollBasics(t *testing.T) {
	m := newModel(20, 5, content(20)) // maxYOffset = 15

	if !m.AtTop() || m.AtBottom() || m.PastBottom() {
		t.Fatal("fresh viewport should be at top, not bottom")
	}
	if p := m.ScrollPercent(); p != 0 {
		t.Errorf("ScrollPercent at top=%v, want 0", p)
	}

	m.ScrollDown(3)
	if m.YOffset() != 3 {
		t.Errorf("ScrollDown(3) → %d", m.YOffset())
	}
	m.PageDown() // +height
	if m.YOffset() != 8 {
		t.Errorf("PageDown → %d, want 8", m.YOffset())
	}
	m.HalfPageDown() // +height/2
	if m.YOffset() != 10 {
		t.Errorf("HalfPageDown → %d, want 10", m.YOffset())
	}

	m.ScrollDown(1000) // clamps to bottom
	if !m.AtBottom() || m.PastBottom() {
		t.Fatalf("after overscroll: yOffset=%d maxYOffset=%d", m.YOffset(), m.maxYOffset())
	}
	if p := m.ScrollPercent(); p != 1 {
		t.Errorf("ScrollPercent at bottom=%v, want 1", p)
	}

	// Bottom guards: no-ops.
	before := m.YOffset()
	m.PageDown()
	m.HalfPageDown()
	m.ScrollDown(1)
	if m.YOffset() != before {
		t.Errorf("bottom guards moved offset %d → %d", before, m.YOffset())
	}

	m.ScrollUp(4)
	if m.YOffset() != 11 {
		t.Errorf("ScrollUp(4) → %d, want 11", m.YOffset())
	}
	m.PageUp()
	if m.YOffset() != 6 {
		t.Errorf("PageUp → %d, want 6", m.YOffset())
	}
	m.HalfPageUp()
	if m.YOffset() != 4 {
		t.Errorf("HalfPageUp → %d, want 4", m.YOffset())
	}
	m.ScrollUp(1000)
	if !m.AtTop() {
		t.Errorf("overscroll-up should clamp to 0, got %d", m.YOffset())
	}

	// Top guards: no-ops.
	m.PageUp()
	m.HalfPageUp()
	m.ScrollUp(1)
	m.ScrollDown(0)
	m.ScrollUp(0)
	if !m.AtTop() {
		t.Errorf("top guards moved offset to %d", m.YOffset())
	}
}

func TestScrollEmptyContent(t *testing.T) {
	m := New(WithWidth(10), WithHeight(3))
	m.SetContent("")
	m.ScrollDown(2)
	m.ScrollUp(2)
	if m.YOffset() != 0 {
		t.Errorf("empty content must not scroll, offset=%d", m.YOffset())
	}
	// Empty content is at both top and bottom simultaneously.
	if !m.AtTop() || !m.AtBottom() {
		t.Error("empty viewport should read AtTop && AtBottom")
	}
	m.PageDown() // guarded by AtBottom
	if m.YOffset() != 0 {
		t.Errorf("PageDown on empty content moved to %d", m.YOffset())
	}
}

func TestScrollPercentFitsHeight(t *testing.T) {
	m := newModel(20, 10, content(3))
	if p := m.ScrollPercent(); p != 1 {
		t.Errorf("content shorter than height: ScrollPercent=%v, want 1", p)
	}
	if m.maxYOffset() != 0 {
		t.Errorf("maxYOffset=%d, want 0", m.maxYOffset())
	}
}

func TestSetYOffsetClamps(t *testing.T) {
	m := newModel(20, 5, content(20))
	m.SetYOffset(-4)
	if m.YOffset() != 0 {
		t.Errorf("negative offset clamped to %d", m.YOffset())
	}
	m.SetYOffset(999)
	if m.YOffset() != m.maxYOffset() {
		t.Errorf("overshoot clamped to %d, got %d", m.maxYOffset(), m.YOffset())
	}
}

func TestGotoTopBottom(t *testing.T) {
	m := newModel(20, 5, content(20))
	if lines := m.GotoBottom(); len(lines) != 5 {
		t.Errorf("GotoBottom returned %d lines, want height 5", len(lines))
	}
	if !m.AtBottom() {
		t.Error("GotoBottom should land at bottom")
	}
	m.GotoTop()
	if !m.AtTop() {
		t.Error("GotoTop should land at top")
	}
	if lines := m.GotoTop(); lines != nil {
		t.Errorf("GotoTop at top should return nil, got %v", lines)
	}
}

func TestContentShrinkClampsToBottom(t *testing.T) {
	m := newModel(20, 5, content(30))
	m.GotoBottom() // offset 25
	if m.YOffset() != 25 {
		t.Fatalf("offset=%d, want 25", m.YOffset())
	}
	// Shrinking the height below the current offset leaves a past-bottom
	// offset; the next content set must clamp it back.
	m.SetHeight(10) // maxYOffset becomes 20 < 25
	if !m.PastBottom() {
		t.Fatal("expected PastBottom after height shrink")
	}
	m.SetContentLines(content(30))
	if m.YOffset() != m.maxYOffset() || m.PastBottom() {
		t.Errorf("content set should clamp to bottom: offset=%d maxY=%d", m.YOffset(), m.maxYOffset())
	}
}

func TestHorizontalScroll(t *testing.T) {
	long := strings.Repeat("x", 40)
	m := newModel(10, 3, []string{long, long, long})

	m.SetXOffset(100)
	if m.XOffset() != 30 { // 40 - 10
		t.Errorf("SetXOffset overshoot clamped to %d, got 30", m.XOffset())
	}
	if p := m.HorizontalScrollPercent(); p != 1 {
		t.Errorf("at far right: percent=%v, want 1", p)
	}
	m.SetXOffset(-5)
	if m.XOffset() != 0 {
		t.Errorf("negative clamped to %d", m.XOffset())
	}
	if p := m.HorizontalScrollPercent(); p != 0 {
		t.Errorf("at left edge: percent=%v, want 0", p)
	}

	m.ScrollRight(5)
	if m.XOffset() != 5 {
		t.Errorf("ScrollRight(5) → %d", m.XOffset())
	}
	m.ScrollLeft(2)
	if m.XOffset() != 3 {
		t.Errorf("ScrollLeft(2) → %d", m.XOffset())
	}

	// Visible window cuts from the x offset.
	visible := m.visibleLines()
	if len(visible) != 3 || strings.Contains(visible[0], "xxxx") && visible[0] != strings.Repeat("x", 10) {
		t.Errorf("unexpected visible window: %q", visible)
	}

	m.SetHorizontalStep(3)
	if m.horizontalStep != 3 {
		t.Errorf("SetHorizontalStep(3) → %d", m.horizontalStep)
	}
	m.SetHorizontalStep(-7) // disabled: clamps to 0
	if m.horizontalStep != 0 {
		t.Errorf("negative step clamped to %d", m.horizontalStep)
	}

	// SoftWrap makes SetXOffset a no-op (the offset stays where it was).
	m.SoftWrap = true
	m.SetXOffset(7)
	if m.XOffset() != 3 {
		t.Errorf("SetXOffset must no-op under SoftWrap, got %d, want 3", m.XOffset())
	}
}

func TestLongestLineLazyMeasurement(t *testing.T) {
	m := newModel(10, 3, []string{"abc", strings.Repeat("y", 25)})
	if !m.widthsDirty {
		t.Fatal("content set must leave widthsDirty (ADR-0088)")
	}
	if got := m.longestLine(); got != 25 {
		t.Errorf("longestLine (dirty)=%d, want 25", got)
	}
	// widthsDirty stays set until a caller clears it — longestLine itself just
	// recomputes while dirty (ADR-0088 defers the scan, it doesn't cache it).
	if got := m.longestLine(); got != 25 {
		t.Errorf("longestLine (recompute)=%d, want 25", got)
	}
}

func TestSoftWrapCountsWrappedLines(t *testing.T) {
	m := newModel(10, 3, []string{strings.Repeat("z", 25), "short"})
	m.SoftWrap = true
	// ceil(25/10) = 3 virtual lines for the long row, 1 for the short one.
	if got := m.TotalLineCount(); got != 4 {
		t.Errorf("TotalLineCount(soft)=%d, want 4", got)
	}
	m.SoftWrap = false
	if got := m.TotalLineCount(); got != 2 {
		t.Errorf("TotalLineCount(hard)=%d, want 2", got)
	}
}

func TestSoftWrapVisibleWindow(t *testing.T) {
	// At rest (xOffset==0) visibleLines cuts wide rows to maxWidth before the
	// wrap branch — the wrapped-chunk window only runs with a frozen xOffset.
	m := newModel(10, 3, []string{strings.Repeat("z", 25)})
	m.SoftWrap = true
	visible := m.visibleLines()
	if len(visible) != 1 {
		t.Fatalf("rest window=%d lines, want 1 (cut to width)", len(visible))
	}
	if len(visible[0]) > 10 {
		t.Errorf("visible[0] width %d exceeds maxWidth 10: %q", len(visible[0]), visible[0])
	}

	// Freeze an xOffset first (SetXOffset no-ops under SoftWrap), then the
	// wrap branch windows the wrapped chunks.
	m.SoftWrap = false
	m.SetXOffset(1)
	m.SoftWrap = true
	visible = m.visibleLines()
	if len(visible) != 3 {
		t.Fatalf("wrapped window=%d lines, want 3 chunks", len(visible))
	}
	for i, line := range visible {
		if len(line) > 10 {
			t.Errorf("wrapped[%d] width %d exceeds maxWidth 10: %q", i, len(line), line)
		}
	}
}

func TestSoftWrapGutterContexts(t *testing.T) {
	var got []GutterContext
	m := newModel(10, 5, []string{strings.Repeat("z", 25)})
	m.SetXOffset(1) // freeze an offset first: the chunked path needs xOffset != 0
	m.SoftWrap = true
	m.LeftGutterFunc = func(c GutterContext) string {
		got = append(got, c)
		return "|"
	}
	_ = m.visibleLines()
	// got[0] is maxWidth's gutter measurement (zero GutterContext); the render
	// calls follow: first chunk Soft=false, wrapped continuations Soft=true.
	var render []GutterContext
	for _, c := range got {
		if c.TotalLines > 0 {
			render = append(render, c)
		}
	}
	if len(render) < 3 {
		t.Fatalf("render gutter calls=%d, want the wrapped chunks (%+v)", len(render), got)
	}
	if render[0].Soft {
		t.Error("first chunk must not be flagged Soft")
	}
	for _, c := range render[1:] {
		if !c.Soft {
			t.Errorf("continuation chunk must be flagged Soft: %+v", c)
		}
	}
	if render[0].TotalLines != m.TotalLineCount() {
		t.Errorf("TotalLines=%d, want %d", render[0].TotalLines, m.TotalLineCount())
	}
}

func TestVisibleWindowAndFillHeight(t *testing.T) {
	m := newModel(20, 5, content(10))
	visible := m.visibleLines()
	if len(visible) != 5 || visible[0] != "line-000" {
		t.Fatalf("initial window=%v", visible)
	}
	m.SetYOffset(4)
	visible = m.visibleLines()
	if visible[0] != "line-004" {
		t.Errorf("window after scroll starts at %q, want line-004", visible[0])
	}
	if got := m.VisibleLineCount(); got != 5 {
		t.Errorf("VisibleLineCount=%d, want 5", got)
	}

	// FillHeight pads the window with empty lines.
	m.FillHeight = true
	m.SetLines(content(2))
	visible = m.visibleLines()
	if len(visible) != 5 {
		t.Fatalf("filled window=%d lines, want 5", len(visible))
	}
	if visible[2] != "" || visible[4] != "" {
		t.Errorf("fill lines not empty: %q", visible[2:])
	}

	// Zero geometry renders nothing.
	m.SetWidth(0)
	if v := m.visibleLines(); v != nil {
		t.Errorf("zero width should render nil, got %v", v)
	}
	m.SetWidth(20)
	m.SetHeight(0)
	if v := m.visibleLines(); v != nil {
		t.Errorf("zero height should render nil, got %v", v)
	}
}

func TestGutterAppliedToVisibleLines(t *testing.T) {
	m := newModel(20, 3, content(6))
	m.LeftGutterFunc = func(c GutterContext) string {
		return ">>"
	}
	visible := m.visibleLines()
	for i, line := range visible {
		if !strings.HasPrefix(line, ">>") {
			t.Errorf("visible[%d]=%q missing gutter", i, line)
		}
	}
	// Horizontal cutting happens before the gutter is prepended.
	m.SetXOffset(3)
	visible = m.visibleLines()
	if !strings.HasPrefix(visible[0], ">>") {
		t.Errorf("gutter lost after horizontal scroll: %q", visible[0])
	}
}

func TestStyleLineFunc(t *testing.T) {
	m := newModel(20, 2, content(3))
	var calls []int
	m.StyleLineFunc = func(i int) lipgloss.Style {
		calls = append(calls, i)
		return lipgloss.NewStyle().Bold(true)
	}
	visible := m.visibleLines()
	want := lipgloss.NewStyle().Bold(true).Render("line-000")
	if visible[0] != want {
		t.Errorf("styled line=%q, want %q", visible[0], want)
	}
	if len(calls) != 2 || calls[0] != 0 || calls[1] != 1 {
		t.Errorf("StyleLineFunc calls=%v, want [0 1] (absolute line indexes)", calls)
	}
}

func TestEnsureVisible(t *testing.T) {
	m := newModel(20, 5, content(20))

	// Line below the window scrolls down to it.
	m.EnsureVisible(12, 0, 0)
	if m.YOffset() != 12 {
		t.Errorf("line below: offset=%d, want 12", m.YOffset())
	}
	// Line above the window scrolls up to it.
	m.EnsureVisible(3, 0, 0)
	if m.YOffset() != 3 {
		t.Errorf("line above: offset=%d, want 3", m.YOffset())
	}
	// Line already visible: no vertical move, horizontal resets.
	m.EnsureVisible(4, 1, 2)
	if m.YOffset() != 3 {
		t.Errorf("visible line moved offset to %d", m.YOffset())
	}
	if m.XOffset() != 0 {
		t.Errorf("colend within width should reset x to 0, got %d", m.XOffset())
	}
	// Column past the width: park one horizontal step left of the start.
	// (Needs content wide enough to allow a horizontal offset at all, and
	// tall enough for the vertical move to not clamp.)
	wideLines := make([]string, 10)
	for i := range wideLines {
		wideLines[i] = strings.Repeat("w", 40)
	}
	wide := newModel(10, 3, wideLines) // height 3: line 4 is below the window
	wide.EnsureVisible(4, 30, 45)
	if wide.XOffset() != 30-wide.horizontalStep {
		t.Errorf("col past width: x=%d, want %d", wide.XOffset(), 30-wide.horizontalStep)
	}
	if wide.YOffset() != 4 {
		t.Errorf("vertical move on wide model: offset=%d, want 4", wide.YOffset())
	}
}

func TestHighlightsLifecycle(t *testing.T) {
	lines := []string{"alpha here", "beta", "alpha again", "gamma"}
	m := newModel(20, 2, lines)

	re := regexp.MustCompile("alpha")
	matches := re.FindAllStringIndex(strings.Join(lines, "\n"), 2)
	if len(matches) != 2 {
		t.Fatalf("test setup: got %d matches", len(matches))
	}

	m.SetHighlights(matches)
	if len(m.highlights) != 2 {
		t.Fatalf("highlights=%d, want 2", len(m.highlights))
	}
	// The match on line 0 is at or below the top → nearest is index 0.
	if m.hiIdx != 0 {
		t.Errorf("hiIdx=%d, want 0", m.hiIdx)
	}

	m.HighlightNext() // → 1
	if m.hiIdx != 1 {
		t.Errorf("HighlightNext → %d", m.hiIdx)
	}
	m.HighlightNext() // wraps to 0
	if m.hiIdx != 0 {
		t.Errorf("HighlightNext wrap → %d", m.hiIdx)
	}
	m.HighlightPrevious() // wraps back to 1
	if m.hiIdx != 1 {
		t.Errorf("HighlightPrevious wrap → %d", m.hiIdx)
	}

	// Navigating to the match on line 2 scrolls it into view (height 2).
	if m.YOffset() < 2 {
		t.Errorf("selected match not scrolled into view: offset=%d", m.YOffset())
	}

	m.ClearHighlights()
	if m.highlights != nil || m.hiIdx != -1 {
		t.Error("ClearHighlights must reset state")
	}
	m.HighlightNext() // nil guard
	m.HighlightPrevious()
	if m.hiIdx != -1 {
		t.Error("navigation must no-op without highlights")
	}

	// Empty matches / empty content are no-ops.
	m.SetHighlights(nil)
	if m.highlights != nil {
		t.Error("empty matches must not install highlights")
	}
	empty := New(WithWidth(10), WithHeight(3))
	empty.SetHighlights([][]int{{0, 1}})
	if empty.highlights != nil {
		t.Error("highlights on empty content must be ignored")
	}
}

func TestHighlightAboveViewportSkipsScroll(t *testing.T) {
	m := newModel(20, 3, content(20))
	m.SetYOffset(10)
	re := regexp.MustCompile("line-001")
	m.SetHighlights(re.FindAllStringIndex(m.GetContent(), 1))
	// The only match sits above the window: nearest match is none.
	if m.hiIdx != -1 {
		t.Errorf("hiIdx=%d, want -1 for matches above the window", m.hiIdx)
	}
	// Wrapping navigation lands on it and scrolls back up.
	m.HighlightNext()
	if m.hiIdx != 0 || m.YOffset() != 1 {
		t.Errorf("after wrap: hiIdx=%d offset=%d, want 0/1", m.hiIdx, m.YOffset())
	}
}

func TestHighlightRenderingUsesStyles(t *testing.T) {
	m := newModel(20, 2, []string{"alpha beta", "gamma"})
	m.HighlightStyle = lipgloss.NewStyle().Bold(true)
	m.SelectedHighlightStyle = lipgloss.NewStyle().Underline(true)
	m.SetHighlights([][]int{{0, 5}})

	visible := m.visibleLines()
	wantPlain := "alpha beta"
	// Mirror the two-step application: base ranges first, then the selected
	// range stacked on top of the already-styled string.
	want := lipgloss.StyleRanges(wantPlain, lipgloss.NewRange(0, 5, m.HighlightStyle))
	if m.hiIdx >= 0 {
		if hi, ok := m.highlights[m.hiIdx].lines[0]; ok {
			want = lipgloss.StyleRanges(want,
				lipgloss.NewRange(hi[0], hi[1], m.SelectedHighlightStyle))
		}
	}
	if visible[0] != want {
		t.Errorf("highlighted line=%q, want %q", visible[0], want)
	}
	// A line without matches renders untouched by makeHighlightRanges.
	if len(visible) < 2 {
		t.Fatalf("expected two visible lines, got %v", visible)
	}
}

func TestParseMatchesSingleLine(t *testing.T) {
	content := "one\ntwo one\nthree"
	matches := regexp.MustCompile("one").FindAllStringIndex(content, -1)
	if len(matches) != 2 {
		t.Fatalf("setup: %d matches", len(matches))
	}
	his := parseMatches(content, matches)
	if len(his) != 2 {
		t.Fatalf("parseMatches → %d highlights", len(his))
	}
	line, start, end := his[0].coords()
	if line != 0 || start != 0 || end != 3 {
		t.Errorf("first match coords=(%d,%d,%d), want (0,0,3)", line, start, end)
	}
	line, start, end = his[1].coords()
	if line != 1 || start != 4 || end != 7 {
		t.Errorf("second match coords=(%d,%d,%d), want (1,4,7)", line, start, end)
	}
	if his[0].lineStart != 0 || his[0].lineEnd != 0 {
		t.Errorf("first highlight spans lines %d..%d, want 0..0", his[0].lineStart, his[0].lineEnd)
	}
}

func TestParseMatchesMultiLine(t *testing.T) {
	content := "ab\ncd"
	matches := [][]int{{1, 5}} // "b\nc"
	his := parseMatches(content, matches)
	if len(his) != 1 {
		t.Fatalf("parseMatches → %d highlights", len(his))
	}
	hi := his[0]
	if hi.lineStart != 0 || hi.lineEnd != 1 {
		t.Errorf("multi-line highlight spans %d..%d, want 0..1", hi.lineStart, hi.lineEnd)
	}
	if _, ok := hi.lines[0]; !ok {
		t.Errorf("missing line-0 range: %v", hi.lines)
	}
	if _, ok := hi.lines[1]; !ok {
		t.Errorf("missing line-1 range: %v", hi.lines)
	}
}

func TestParseMatchesEdgeCases(t *testing.T) {
	if got := parseMatches("abc", nil); got != nil {
		t.Errorf("nil matches → %v, want nil", got)
	}
	// Zero-width match contributes no visible range.
	his := parseMatches("abc", [][]int{{1, 1}})
	if len(his) != 1 {
		t.Fatalf("want 1 highlight, got %d", len(his))
	}
	line, start, end := his[0].coords()
	if line != 0 || start != 0 || end != 0 {
		t.Errorf("zero-width coords=(%d,%d,%d), want (0,0,0)", line, start, end)
	}
	// coords falls back to lineStart when no line ranges exist.
	fallback := highlightInfo{lineStart: 4, lineEnd: 6, lines: map[int][2]int{}}
	if l, s, e := fallback.coords(); l != 4 || s != 0 || e != 0 {
		t.Errorf("fallback coords=(%d,%d,%d), want (4,0,0)", l, s, e)
	}
}

func TestMakeHighlightRanges(t *testing.T) {
	style := lipgloss.NewStyle().Bold(true)
	his := []highlightInfo{
		{lineStart: 0, lineEnd: 1, lines: map[int][2]int{0: {2, 5}, 1: {0, 3}}},
		{lineStart: 1, lineEnd: 1, lines: map[int][2]int{1: {}}},
	}
	got := makeHighlightRanges(his, 0, style)
	if len(got) != 1 {
		t.Fatalf("line 0 ranges=%d, want 1", len(got))
	}
	got = makeHighlightRanges(his, 1, style)
	if len(got) != 1 { // the zero-range entry is skipped
		t.Errorf("line 1 ranges=%d, want 1 (zero range skipped)", len(got))
	}
	if got := makeHighlightRanges(his, 5, style); len(got) != 0 {
		t.Errorf("unmatched line ranges=%d, want 0", len(got))
	}
}

func TestUpdateKeyMessages(t *testing.T) {
	// A raw zero-value Model must lazily initialize itself on first Update.
	raw := Model{}
	raw.SetLines(content(30))
	raw.SetWidth(40)
	raw.SetHeight(4)
	if raw.initialized {
		t.Fatal("raw Model must start uninitialized")
	}
	raw, _ = raw.Update(tea.KeyPressMsg{Code: 'j'}) // Down
	if !raw.initialized {
		t.Error("Update must lazily initialize a zero-value model")
	}
	if raw.YOffset() != 1 {
		t.Errorf("j (down) → offset %d, want 1", raw.YOffset())
	}

	steps := []struct {
		name string
		msg  tea.KeyPressMsg
		want int
	}{
		{"pgdown", tea.KeyPressMsg{Code: tea.KeyPgDown}, 5},
		{"f (page down)", tea.KeyPressMsg{Code: 'f'}, 9},
		{"u (half up)", tea.KeyPressMsg{Code: 'u'}, 7},
		{"d (half down)", tea.KeyPressMsg{Code: 'd'}, 9},
		{"up key", tea.KeyPressMsg{Code: tea.KeyUp}, 8},
		{"k (up)", tea.KeyPressMsg{Code: 'k'}, 7},
		{"unrelated key", tea.KeyPressMsg{Code: 'z'}, 7},
	}
	cur := raw
	for _, s := range steps {
		cur, _ = cur.Update(s.msg)
		if cur.YOffset() != s.want {
			t.Errorf("%s: offset=%d, want %d", s.name, cur.YOffset(), s.want)
		}
	}

	// Horizontal keys move by the horizontal step (model has no width here:
	// maxXOffset clamps to 0, so assert the no-crash path only).
	cur.SetWidth(100)
	cur.SetLines([]string{strings.Repeat("w", 200)})
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'l'}) // Right
	if cur.XOffset() != defaultHorizontalStep {
		t.Errorf("l (right) → x=%d, want %d", cur.XOffset(), defaultHorizontalStep)
	}
	cur, _ = cur.Update(tea.KeyPressMsg{Code: 'h'}) // Left
	if cur.XOffset() != 0 {
		t.Errorf("h (left) → x=%d, want 0", cur.XOffset())
	}
}

func TestUpdateMouseWheel(t *testing.T) {
	m := *newModel(100, 4, content(30)) // Update takes a value receiver

	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.YOffset() != 3 { // MouseWheelDelta
		t.Errorf("wheel down → %d, want 3", m.YOffset())
	}
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp})
	if m.YOffset() != 0 {
		t.Errorf("wheel up → %d, want 0", m.YOffset())
	}

	// Shift + wheel scrolls horizontally.
	m.SetLines([]string{strings.Repeat("x", 200)})
	m.SetWidth(50)
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown, Mod: tea.ModShift})
	if m.XOffset() != defaultHorizontalStep {
		t.Errorf("shift+wheel down → x=%d, want %d", m.XOffset(), defaultHorizontalStep)
	}
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelUp, Mod: tea.ModShift})
	if m.XOffset() != 0 {
		t.Errorf("shift+wheel up → x=%d, want 0", m.XOffset())
	}
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelRight})
	if m.XOffset() != defaultHorizontalStep {
		t.Errorf("wheel right → x=%d, want %d", m.XOffset(), defaultHorizontalStep)
	}
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelLeft})
	if m.XOffset() != 0 {
		t.Errorf("wheel left → x=%d, want 0", m.XOffset())
	}

	// Disabled wheel: every message is a no-op.
	m.MouseWheelEnabled = false
	before := m.YOffset()
	m, _ = m.Update(tea.MouseWheelMsg{Button: tea.MouseWheelDown})
	if m.YOffset() != before {
		t.Errorf("disabled wheel scrolled to %d", m.YOffset())
	}

	// Unrelated messages pass through untouched (no scroll, no flag flips).
	beforeFlags := m.MouseWheelEnabled
	beforeOffset := m.YOffset()
	m, _ = m.Update(tea.KeyPressMsg{Code: 'q'})
	if m.YOffset() != beforeOffset || m.MouseWheelEnabled != beforeFlags {
		t.Errorf("unrelated message mutated model: offset %d→%d enabled %v→%v",
			beforeOffset, m.YOffset(), beforeFlags, m.MouseWheelEnabled)
	}
}

func TestView(t *testing.T) {
	m := newModel(12, 4, content(10))
	v := m.View()
	if v == "" || !strings.Contains(v, "line-000") {
		t.Errorf("View()=%q, want rendered content", v)
	}
	if got := strings.Count(v, "\n"); got != 3 {
		t.Errorf("View has %d newlines, want height-1=3 (padded)", got)
	}

	// Zero geometry renders nothing.
	m.SetWidth(0)
	if v := m.View(); v != "" {
		t.Errorf("zero width View=%q, want empty", v)
	}
	m.SetWidth(12)
	m.SetHeight(0)
	if v := m.View(); v != "" {
		t.Errorf("zero height View=%q, want empty", v)
	}
}

func TestVisibleLineCountMatchesWindow(t *testing.T) {
	m := newModel(20, 4, content(10))
	if got, want := m.VisibleLineCount(), len(m.visibleLines()); got != want {
		t.Errorf("VisibleLineCount=%d, want %d", got, want)
	}
}

func TestDefaultKeyMapBindings(t *testing.T) {
	km := DefaultKeyMap()
	cases := []struct {
		name string
		b    key.Binding
		keys []string
	}{
		{"PageDown", km.PageDown, []string{"pgdown", "space", "f"}},
		{"PageUp", km.PageUp, []string{"pgup", "b"}},
		{"HalfPageUp", km.HalfPageUp, []string{"u", "ctrl+u"}},
		{"HalfPageDown", km.HalfPageDown, []string{"d", "ctrl+d"}},
		{"Down", km.Down, []string{"down", "j"}},
		{"Up", km.Up, []string{"up", "k"}},
		{"Left", km.Left, []string{"left", "h"}},
		{"Right", km.Right, []string{"right", "l"}},
	}
	for _, tc := range cases {
		got := tc.b.Keys()
		if strings.Join(got, ",") != strings.Join(tc.keys, ",") {
			t.Errorf("%s keys=%v, want %v", tc.name, got, tc.keys)
		}
		if tc.b.Help().Key == "" || tc.b.Help().Desc == "" {
			t.Errorf("%s help=%q, want key+description", tc.name, tc.b.Help())
		}
	}
}

func TestClamp(t *testing.T) {
	cases := []struct {
		v, low, high, want int
	}{
		{5, 0, 10, 5},
		{-1, 0, 10, 0},
		{99, 0, 10, 10},
		{5, 10, 0, 5}, // swapped bounds still clamp correctly
		{-3, -10, -1, -3},
	}
	for _, tc := range cases {
		if got := clamp(tc.v, tc.low, tc.high); got != tc.want {
			t.Errorf("clamp(%d,%d,%d)=%d, want %d", tc.v, tc.low, tc.high, got, tc.want)
		}
	}
}

func TestMaxLineWidth(t *testing.T) {
	cases := []struct {
		lines []string
		want  int
	}{
		{nil, 0},
		{[]string{"a", "abc", "ab"}, 3},
		{[]string{"\x1b[31mred\x1b[0m"}, 3}, // ANSI escapes don't count
		{[]string{"", ""}, 0},
	}
	for _, tc := range cases {
		if got := maxLineWidth(tc.lines); got != tc.want {
			t.Errorf("maxLineWidth(%q)=%d, want %d", tc.lines, got, tc.want)
		}
	}
}
