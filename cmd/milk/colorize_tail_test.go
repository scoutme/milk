package main

// Regression tests: the transcript's two raw-append paths must never leave an
// assistant reply visible as literal markdown in colorization mode `balanced`
// (and a terminal resize must not be required to repair it).
//
// Both bugs were one symptom on the user's screen — a turn's body rendered
// with raw `**`/`[link](url)` text next to a `▸ thinking · 1 line` header:
//
//  1. Fast suffix (transcript.go, wrappedTranscriptUncached): while fewer
//     than colorizeLineThresh new lines have arrived since the last full pass
//     and no colorizeForce is pending, appended text used to be emitted as
//     plain wrapRows(raw[...]) — uncolorized. A write landing after the
//     turn-end render consumed handleAgentDone's colorizeForce (the render
//     ran first) then parked on the raw suffix forever (<32 lines never
//     trigger the threshold).
//  2. Open-block clip: any fold block (think OR tool) left open whose
//     container start (transcriptDisplayAt's openAt) precedes the body forced
//     effLen=openAt, and everything after the clip used to be emitted raw —
//     RESIZE-IMMUNE, because a width change forces a full pass but the full
//     pass recomputes the same clip. A folded, still-open block renders the
//     header without the "· streaming" marker (it shows only when expanded),
//     so the observed plain header never proved the block was closed.
//
// The fix: both transient tails now run through the same colorizer the full
// pass uses for the same bytes — the clip only keeps the cache commit out of
// a live container, it never said anything about styling.

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

const rawTailBody = "Docs were **not** updated — now they are, via **[PR #503](https://github.com/scoutme/milk/pull/503)** (branch `docs/pypi-install-channel`, pushed direct):\n\n**What's in it** (2 commits):\n\n- **`999c842`** — the `packaging/` channels themselves\n"

func rawTailModel(t *testing.T) model {
	t.Helper()
	m := layoutTestModel(t, 120, 40)
	m.colorizeMode = ColorizeBalanced
	m.currentTurnThinking = &strings.Builder{}
	m.lastTurnPrompt = map[string]int64{}
	m.lastTurnCompletion = map[string]int64{}
	m.lastTurnCacheRead = map[string]int64{}
	m.lastTurnCacheCreate = map[string]int64{}
	m.lastTurnTiming = map[string]turnTiming{}
	m.seenTiming = map[string]turnTiming{}
	return m
}

func rawTailUpdate(t *testing.T, m *model, msg tea.Msg) tea.Cmd {
	t.Helper()
	nm, cmd := m.Update(msg)
	*m = nm.(model)
	return cmd
}

// assertBodyColorized fails when the reply body rendered as raw markdown.
func assertBodyColorized(t *testing.T, m *model, label string) {
	t.Helper()
	out := m.wrappedTranscript()
	if strings.Contains(out, "**not**") || strings.Contains(out, "**[PR") || strings.Contains(out, "**Docs") {
		t.Fatalf("[%s] reply body rendered as RAW markdown in balanced mode:\n%q", label, out)
	}
	if !strings.Contains(out, "\x1b[") {
		t.Fatalf("[%s] render carries no colorization at all", label)
	}
}

// The reply body lands in one batch AFTER agentDoneMsg (a straggler chunk
// delivered once the turn was already marked finished). The turn's
// colorizeForce was already consumed by the turn-end render; with <32 new
// lines the body rides the fast suffix — which must colorize it, not park it
// as raw markdown.
func TestColorize_PostDoneWriteFastSuffix(t *testing.T) {
	m := rawTailModel(t)
	m.appendTranscript(userEcho(promptLabel(m.st), "do the docs thing\n"))
	rawTailUpdate(t, &m, prefixChunkMsg{text: colorize("mimo-local:", "1;34") + " "})
	rawTailUpdate(t, &m, thinkChunkMsg{text: "PR #503 created. Report concisely:\n"})
	if nm, _ := m.handleAgentDone(agentDoneMsg{}); true {
		m = nm.(model)
	}
	// The body write arrives after the turn was marked finished.
	rawTailUpdate(t, &m, chunkMsg{text: rawTailBody})
	assertBodyColorized(t, &m, "post-done write")
}

// A fold block left open before the reply body (here: a tool block whose
// outcome never arrives with a matching id — completeToolBlock is a no-op on
// unknown ids, toolblocks.go). openAt clips effLen and the body after the
// clip must be colorized — and a terminal resize must not matter either way,
// because the full re-colorize pass recomputes the same clip.
func TestColorize_OpenBlockClippedTail_ResizeImmune(t *testing.T) {
	m := rawTailModel(t)
	m.appendTranscript(userEcho(promptLabel(m.st), "do the docs thing\n"))
	rawTailUpdate(t, &m, prefixChunkMsg{text: colorize("mimo-local:", "1;34") + " "})
	rawTailUpdate(t, &m, thinkChunkMsg{text: "one line of reasoning\n"}) // folded: header "▸ thinking · 1 line", NO "· streaming"
	rawTailUpdate(t, &m, toolCallStartMsg{id: "c1", name: "bash", summary: "push docs", argsJSON: `{"command":"git push"}`})
	rawTailUpdate(t, &m, toolCallEndMsg{id: "MISMATCHED", result: "ok"}) // never matches c1 — block stays open
	rawTailUpdate(t, &m, chunkMsg{text: rawTailBody})
	assertBodyColorized(t, &m, "open block, before resize")
	if nm, _ := m.handleResize(tea.WindowSizeMsg{Width: 150, Height: 42}); true {
		m = nm.(model)
	}
	assertBodyColorized(t, &m, "open block, after resize") // resize must not matter
}
