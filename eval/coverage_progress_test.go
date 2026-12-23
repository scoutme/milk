package eval

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// TestProgressRenderLineAndClear exercises renderLine's padding branch and
// clearLine's TTY / non-TTY branches directly (caller normally holds writeMu;
// single-threaded here).
func TestProgressRenderLineAndClear(t *testing.T) {
	var buf bytes.Buffer
	p := &progressReporter{w: &buf, isTTY: true, lastRenderLen: 12}
	p.renderLine("short") // shorter than the last render → pads over leftovers
	p.renderLine("a much longer line")
	p.clearLine() // TTY with rendered content → blanks the line
	out := buf.String()
	if !strings.Contains(out, "\rshort") {
		t.Errorf("missing padded render: %q", out)
	}
	if !strings.Contains(out, strings.Repeat(" ", 12)) {
		t.Errorf("missing clear: %q", out)
	}

	var b2 bytes.Buffer
	p2 := &progressReporter{w: &b2} // non-TTY
	p2.clearLine()                  // no-op branch
	if b2.Len() != 0 {
		t.Errorf("non-TTY clearLine wrote %q", b2.String())
	}
}

// TestProgressRunTTY drives the render loop with a TTY-flagged reporter:
// spinner lines render, Stop clears the line.
func TestProgressRunTTY(t *testing.T) {
	var buf bytes.Buffer
	p := &progressReporter{w: &buf, isTTY: true, stop: make(chan struct{}), stopped: make(chan struct{})}
	go p.run()
	p.Set("tty-phase") // TTY: no immediate print, picked up on the next tick
	time.Sleep(150 * time.Millisecond)
	p.Stop()
	out := buf.String()
	if !strings.Contains(out, "tty-phase") {
		t.Errorf("spinner never rendered: %q", out)
	}
	if !strings.Contains(out, "\r") {
		t.Errorf("no in-place redraw: %q", out)
	}
}

// TestProgressHeartbeatNonTTY forces the 15s heartbeat due on the next tick
// by backdating nextBeat, covering the non-TTY "still on" branch without
// waiting 15s.
func TestProgressHeartbeatNonTTY(t *testing.T) {
	var buf bytes.Buffer
	p := &progressReporter{w: &buf, stop: make(chan struct{}), stopped: make(chan struct{})}
	go p.run()
	p.Set("beat") // non-TTY: prints the phase transition immediately
	p.mu.Lock()
	p.nextBeat = time.Now().Add(-time.Second)
	p.mu.Unlock()
	time.Sleep(150 * time.Millisecond)
	p.Stop()
	out := buf.String()
	if !strings.Contains(out, "... beat") {
		t.Errorf("missing phase transition: %q", out)
	}
	if !strings.Contains(out, "still on: beat") {
		t.Errorf("missing heartbeat line: %q", out)
	}
}

// TestProgressNilReporter covers the nil-safe setters/loggers.
func TestProgressNilReporter(t *testing.T) {
	var p *progressReporter
	p.Set("x")
	p.Setf("y %d", 1)
	p.Log("plain line")
	p.Logf("formatted %d", 2)
	p.Stop()
}
