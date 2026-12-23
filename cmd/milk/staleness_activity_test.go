package main

import (
	"bytes"
	"regexp"
	"strings"
	"testing"
	"time"
)

// sgrRE strips SGR escape sequences so assertions can work on the rendered
// text regardless of TTY state.
var sgrRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

// The staleness gradient derives from the classic chrome ramp
// (theme.go: classicStaleFresh #dcdad7 → classicStaleMid #c38237 →
// classicStaleWarm #af4128), so the expected codes below are computed from
// those hexes — if the ramp changes, these tell you exactly where.
func TestStaleContentColor(t *testing.T) {
	oldIsTTY := isTTY
	t.Cleanup(func() { isTTY = oldIsTTY })

	isTTY = false
	if got := staleContentColor(0.5); got != ansiDim {
		t.Errorf("non-TTY staleContentColor(%v) = %q, want ansiDim", 0.5, got)
	}

	isTTY = true
	cases := []struct {
		ratio float64
		want  string
	}{
		{-5, "\033[0;38;2;220;218;215m"}, // clamps to fresh
		{0, "\033[0;38;2;220;218;215m"},
		{0.25, "\033[0;38;2;208;174;135m"},
		{0.5, "\033[0;38;2;195;130;55m"}, // mid anchor
		{0.75, "\033[0;38;2;185;98;48m"},
		{1, "\033[0;38;2;175;65;40m"}, // warm anchor
		{9, "\033[0;38;2;175;65;40m"}, // clamps to warm
	}
	for _, tc := range cases {
		if got := staleContentColor(tc.ratio); got != tc.want {
			t.Errorf("staleContentColor(%v) = %q, want %q", tc.ratio, got, tc.want)
		}
	}

	// Skin (light-ground) themes grade grey → dark grey instead of the
	// warm ramp: 150 → 58 across the ratio. `th` is shared behind a
	// pointer — restore through setTheme (the carousel tests' pattern),
	// not by copying the struct back.
	oldName := th.name
	t.Cleanup(func() { setTheme(oldName) })
	th.skin = true
	skinCases := []struct {
		ratio float64
		want  string
	}{
		{0, "\033[0;38;2;150;148;144m"},
		{0.5, "\033[0;38;2;104;102;98m"},
		{1, "\033[0;38;2;58;56;52m"},
	}
	for _, tc := range skinCases {
		if got := staleContentColor(tc.ratio); got != tc.want {
			t.Errorf("skin staleContentColor(%v) = %q, want %q", tc.ratio, got, tc.want)
		}
	}
}

func TestStalenessLegend(t *testing.T) {
	oldIsTTY := isTTY
	t.Cleanup(func() { isTTY = oldIsTTY })

	isTTY = false
	if got := stalenessLegend(20); got != "" {
		t.Errorf("non-TTY legend = %q, want empty", got)
	}

	isTTY = true
	for _, inner := range []int{0, -3} {
		if got := stalenessLegend(inner); got != "" {
			t.Errorf("legend(%d) = %q, want empty", inner, got)
		}
	}

	// Exactly inner columns of plain text: "fresh" · pad · "stale".
	plain := sgrRE.ReplaceAllString(stalenessLegend(20), "")
	if want := "fresh" + strings.Repeat("·", 10) + "stale"; plain != want {
		t.Errorf("legend(20) = %q, want %q", plain, want)
	}
	// Narrower than the label pair: trimmed to exactly inner columns.
	plain = sgrRE.ReplaceAllString(stalenessLegend(7), "")
	if len([]rune(plain)) != 7 || !strings.HasPrefix(plain, "fresh") {
		t.Errorf("legend(7) = %q, want 7 columns starting with fresh", plain)
	}
	// Every character carries a truecolor code while the TTY is on.
	if raw := stalenessLegend(20); !strings.Contains(raw, "\033[0;38;2;") {
		t.Errorf("legend(20) has no gradient codes: %q", raw)
	}
}

func TestPulse(t *testing.T) {
	oldIsTTY := isTTY
	t.Cleanup(func() { isTTY = oldIsTTY })

	isTTY = false
	if got := pulse("x", 3); got != "x" {
		t.Errorf("non-TTY pulse = %q, want x unchanged", got)
	}

	isTTY = true
	if got, want := pulse("x", 3), pulseColors[3]+"x"+ansiReset; got != want {
		t.Errorf("pulse(frame 3) = %q, want %q", got, want)
	}
	if got, want := pulse("x", len(pulseColors)), pulse("x", 0); got != want {
		t.Errorf("frame must wrap modulo len(pulseColors): %q != %q", got, want)
	}
}

func TestActivityWriterNonTerminalPassthrough(t *testing.T) {
	var buf bytes.Buffer
	a := newActivityWriter(&buf) // not an *os.File → no spinner goroutine

	select {
	case <-a.stopped:
	default:
		t.Fatal("non-file writers must close stopped immediately")
	}
	n, err := a.Write([]byte("hello"))
	if n != len("hello") || err != nil {
		t.Fatalf("Write = (%d, %v), want (5, nil)", n, err)
	}
	if got := buf.String(); got != "hello" {
		t.Errorf("underlying writer got %q, want hello", got)
	}
	if a.spinning {
		t.Error("spinner flag set without a run() goroutine")
	}
	a.Done() // must return: stopped is already closed
}

func TestActivityWriterErasesSpinnerBeforeOutput(t *testing.T) {
	var buf bytes.Buffer
	a := newActivityWriter(&buf)
	a.spinning = true // a frame run() would have drawn

	if _, err := a.Write([]byte("data")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if a.spinning {
		t.Error("Write must clear the spinner flag")
	}
	out := buf.String()
	if !strings.Contains(out, ansiSpinnerErase) {
		t.Errorf("spinner not erased before output: %q", out)
	}
	if !strings.Contains(out, "data") {
		t.Errorf("output bytes missing: %q", out)
	}
}

func TestActivityWriterRunSpinsWhenIdle(t *testing.T) {
	var buf bytes.Buffer
	// lastWrite is the zero time → the first tick reads as idle and starts
	// the spinner immediately.
	a := &activityWriter{w: &buf, done: make(chan struct{}), stopped: make(chan struct{})}
	go a.run()
	time.Sleep(350 * time.Millisecond) // >4 ticks at 80ms
	a.Done()                           // closes done and waits for stopped

	out := buf.String()
	if !strings.Contains(out, "\033[s") {
		t.Errorf("idle writer never saved the cursor (spinner never started): %q", out)
	}
	if !strings.Contains(out, "\033[u") {
		t.Errorf("no restore-cursor spinner frame: %q", out)
	}
}

func TestActivityWriterRunStaysQuietWhileOutputIsFresh(t *testing.T) {
	var buf bytes.Buffer
	// A future lastWrite makes "idle" impossible regardless of scheduler
	// stalls — the spinner must never start.
	a := &activityWriter{
		w: &buf, done: make(chan struct{}), stopped: make(chan struct{}),
		lastWrite: time.Now().Add(time.Hour),
	}
	go a.run()
	time.Sleep(250 * time.Millisecond) // ≥3 ticks, all non-idle
	a.Done()

	if out := buf.String(); strings.Contains(out, "\033[s") {
		t.Errorf("spinner started while output was fresh: %q", out)
	}
}
