package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"

	"github.com/scoutme/milk/internal/session"
)

// The three parsers that must agree on where a fenced block starts — the
// splitTurns walker, findOpenFence, and (through it) the colorizers — plus
// the seed's fence balancer. Disagreement was the bug behind raw-markdown
// transcripts: splitTurns ignored a fence behind an agent tag's SGR reset
// ("mimo-local: ```\n…"), split mid-block, left the next segment with
// inverted fence parity, and the "incomplete block renders verbatim" rule
// then painted the rest of the transcript raw.
func TestFenceOpensAtPredicate(t *testing.T) {
	cases := []struct {
		name string
		text string
		i    int
		want bool
	}{
		{"text start", "```go", 0, true},
		{"line start", "prose\n```", 6, true},
		{"after SGR reset", "\x1b[0m```", 4, true},
		{"after full-color SGR", "\x1b[38;5;231m```", 11, true},
		{"mid-line plain", "say ``` now", 4, false},
		{"after a space", "word ```", 5, false},
		{"after a letter", "word```", 4, false},
		{"after a literal m", "am```", 2, false},
		{"literal m past the short-j guard", "abcm```", 4, false},
		// Painted fold-container rows: body content, never transcript fences
		// (the 2026-12-30 report — see fenceOpensAt's paint check).
		{"painted body fence", "\x1b[48;5;235m```go", 11, false},
		{"painted skin body fence", "\x1b[48;2;1;2;3m\x1b[3m\x1b[38;2;4;5;6m```", 30, false},
		{"painted row behind embedded reset", "\x1b[48;5;235mx:\x1b[0m```", 18, false},
		{"painted body indented fence", "\x1b[48;5;235m  ```sh", 13, false},
		// Run-walk edges: a stray 'm' before the runs, a non-CSI escape
		// before them — the walk stops and the paint above still decides.
		{"stray m before painted runs", "mm\x1b[48;5;235m```", 13, false},
		// Dim-only container bodies (persisted tool bodies — the 2026-12-30
		// dim follow-up): faint paint before the fence is body content too.
		{"dim body fence", "\x1b[2m```", 4, false},
		{"dim body fence after space", "\x1b[2m ```", 5, false},
		{"dim+fg body fence", "\x1b[2;38;5;12m```", 12, false},
		{"dim lead behind embedded reset", "\x1b[2mx:\x1b[0m```", 10, false},
		// Agent tags paint foreground/reset only — their fences still open.
		{"tag fg before fence", "\x1b[38;5;12m```", 10, true},
		{"tag reset before fence", "\x1b[0m```", 4, true},
		{"non-CSI escape before painted runs", "\x1b4m\x1b[48;5;235m```", 14, false},
		{"broken lead escape still tags", "\x1b[2x\x1b[0m```", 8, true},
	}
	for _, c := range cases {
		if got := fenceOpensAt(c.text, c.i); got != c.want {
			t.Errorf("%s: fenceOpensAt(%q, %d) = %v, want %v", c.name, c.text, c.i, got, c.want)
		}
	}
}

// TestIsClosingFence_CRLF: CRLF tool output (Windows/WSL) closes its fence
// lines with "```\r\n" — the bare CR must count as trailing whitespace or
// the pair never closes and the incomplete-block rule renders the rest of
// the transcript verbatim.
func TestIsClosingFence_CRLF(t *testing.T) {
	if !isClosingFence("\r\nrest") {
		t.Error("```\r\n must close a fenced block")
	}
	if idx := findClosingFence("code\n```\r\n"); idx < 0 {
		t.Error("findClosingFence must accept a CRLF closer")
	}
}

// TestColorizeContainerBodyFenceDoesNotPoisonLaterMessages pins the report:
// an expanded fold container whose body holds a fenced code block (a tool
// result quoting one) must not take the transcript's fence machinery
// hostage — the message after the container still styles its bold, and the
// body's fence rows stay as painted. Before the fix the painted opener
// passed the tag rule, no painted closer could close it, and every later
// message rendered with literal markdown markers.
func TestColorizeContainerBodyFenceDoesNotPoisonLaterMessages(t *testing.T) {
	ttyOn(t)
	for _, withBody := range []bool{true, false} {
		m := layoutTestModel(t, 100, 40)
		m.colorizeMode = ColorizeBalanced
		m.appendTranscriptStreamed(bold(green("mimo-local:")) + " first reply with **bold** here\n")
		anchor := m.transcript.Len()
		var args, result string
		if withBody {
			args = "path: foo.md"
			result = "```go\nfunc main() {}\n```"
		}
		m.toolBlocks = append(m.toolBlocks, toolBlock{
			anchor: anchor, seq: 1, closed: true, expanded: withBody,
			id: "t1", name: "read_file", summary: "foo.md",
			argsText: args, result: result, hasResult: withBody,
		})
		m.appendTranscriptStreamed(bold(green("mimo-local:")) + " second reply with **bold** here\n")
		m.colorizeForce = true
		got := m.wrappedTranscript()
		plain := ansi.Strip(got)
		if strings.Contains(plain, "**bold**") {
			t.Errorf("withBody=%v: literal ** markers leaked (fence poison):\n%q", withBody, plain)
		}
		if !strings.Contains(got, "\x1b[1mbold\x1b[0m") {
			t.Errorf("withBody=%v: bold not styled in render", withBody)
		}
	}
}

// TestColorizePersistedDimFenceDoesNotPoison pins the dim follow-up to the
// 2026-12-30 report: a persisted tool-body row ("\x1b[2m ```" — faint paint,
// no background) sat right after the SGR tag rule's 'm' and opened a
// transcript fence whose painted closer never matched, so every later
// message in that turn rendered with literal markdown. fg/reset paints
// (agent tags) must keep opening fences — see the predicate table.
func TestColorizePersistedDimFenceDoesNotPoison(t *testing.T) {
	ttyOn(t)
	m := layoutTestModel(t, 100, 40)
	m.colorizeMode = ColorizeBalanced
	m.appendTranscriptStreamed(bold(green("mimo-local:")) + " first reply with **bold** here\n")
	m.appendTranscript("\x1b[2m ```\n\x1b[0m\n") // persisted tool-body row
	m.appendTranscriptStreamed(bold(green("mimo-local:")) + " second reply with **bold** here\n")
	m.colorizeForce = true
	plain := ansi.Strip(m.wrappedTranscript())
	if strings.Contains(plain, "**bold**") {
		t.Errorf("dim body fence poisoned later messages: %q", plain)
	}
	if !strings.Contains(m.wrappedTranscript(), "\x1b[1mbold\x1b[0m") {
		t.Error("bold must stay styled after a persisted dim fence row")
	}
}

// seedWithFencedReply is the exact shape that broke: a reply whose first
// content is a quoted shell block behind the agent tag, containing a blank
// line inside the block, followed by prose markdown.
func seedWithFencedReply() string {
	var b strings.Builder
	st := &interactiveState{}
	writeSeedTurn(&b, st, session.Turn{
		Role:      session.RoleAssistant,
		AgentName: "mimo-local",
		Content:   "```\nOn branch feat/acp-steer\n\nnothing to commit, working tree clean\n```\n\nEverything is committed and pushed: **PR #446** is green.",
	})
	return b.String()
}

func TestSplitTurnsKeepsTagFenceBlockWhole(t *testing.T) {
	oldTTY := isTTY
	isTTY = true // the agent tag only carries its SGR on a TTY (paintLines)
	t.Cleanup(func() { isTTY = oldTTY })
	seed := seedWithFencedReply()
	segs := splitTurns(seed)
	if len(segs) != 2 {
		t.Fatalf("want 2 segments (tag+block, prose tail), got %d: %q", len(segs), segs)
	}
	if !strings.Contains(segs[0], "nothing to commit, working tree clean\n```") {
		t.Errorf("first segment must hold the whole fenced block, got %q", segs[0])
	}
	if !strings.Contains(segs[1], "Everything is committed") {
		t.Errorf("second segment must be the prose tail, got %q", segs[1])
	}
}

// TestColorizeTagFenceReplyEndToEnd pins the user-visible contract: the seed
// renders the block verbatim (syntax-highlight path) and the prose after it
// with balanced-mode styling — no raw ** left anywhere outside the block.
func TestColorizeTagFenceReplyEndToEnd(t *testing.T) {
	oldTTY := isTTY
	isTTY = true // production renders the tag with SGR; match that shape
	t.Cleanup(func() { isTTY = oldTTY })
	seed := seedWithFencedReply()
	var out strings.Builder
	for _, seg := range splitTurns(seed) {
		out.WriteString(colorizeSingleWidth(seg, ColorizeBalanced, 120))
	}
	got := out.String()
	if !strings.Contains(got, "On branch feat/acp-steer") {
		t.Errorf("fenced block body must survive verbatim, got %q", got)
	}
	if strings.Contains(got, "**PR #446**") {
		t.Errorf("prose after the block rendered raw — the incomplete-block regression is back: %q", got)
	}
	if !strings.Contains(got, "\x1b[1mPR #446\x1b[0m") {
		t.Errorf("prose must carry the balanced bold style, got %q", got)
	}
	// The bold pair must actually be styled (markers consumed).
	for _, l := range strings.Split(got, "\n") {
		if strings.Contains(l, "Everything is committed") && strings.Contains(l, "**") {
			t.Errorf("prose line still carries raw markers: %q", l)
		}
	}
}

// TestSeedTurnBalanceFences: the replay cap can end a message mid-block; the
// seed must close what the cap left open so the turn (and every turn after
// it through splitTurns parity) still colorizes.
func TestSeedTurnBalanceFences(t *testing.T) {
	got := balanceFences("```go\nfmt.Println(1)")
	if strings.Count(got, "```")%2 != 0 {
		t.Errorf("odd fence count after balancing: %q", got)
	}
	if !strings.HasSuffix(got, "```\n") {
		t.Errorf("balancer must append a closing fence, got %q", got)
	}
	if balanceFences("no fences here **bold**") != "no fences here **bold**" {
		t.Errorf("balanced input must pass through unchanged")
	}
	if balanceFences("prose with ``` fence word") != "prose with ``` fence word" {
		t.Errorf("mid-line non-opener fences must not count (they never open a block)")
	}
}

// The turn label sits in front of the response's FIRST line, so every block
// rule (heading, bullet, quote) must run on the content after it — otherwise
// a message opening with "## Title" renders as common text (the user's
// "titles are white" report).
func TestCutTurnLabelPredicate(t *testing.T) {
	tag := "\x1b[0;1m\x1b[38;2;168;181;143mmimo-local:\x1b[0m ## Open issues"
	if label, body, ok := cutTurnLabel(tag); !ok || label == "" || body != " ## Open issues" {
		t.Errorf("classic tag row: ok=%v label=%q body=%q", ok, label, body)
	}
	for _, plain := range []string{
		"plain prose, no SGR",
		"## Heading without a label",
		"\x1b[2mNote: carried dim without its own reset",
		"mimo-local: heading without SGR (off-mode row)",
	} {
		if _, _, ok := cutTurnLabel(plain); ok {
			t.Errorf("must not match %q", plain)
		}
	}
	// A tag name with a space is prose, not a turn label.
	if _, _, ok := cutTurnLabel("\x1b[1mmy note:\x1b[0m ## x"); ok {
		t.Error("space in the name must not match")
	}
}

// End-to-end through the seed writer: a message whose FIRST line is a
// heading gets the heading style right after the tag, markers preserved —
// the same styling the heading gets on any later line.
func TestTagLineHeadingStyles(t *testing.T) {
	oldTTY := isTTY
	isTTY = true
	t.Cleanup(func() { isTTY = oldTTY })

	var b strings.Builder
	writeSeedTurn(&b, &interactiveState{sess: &session.Session{}}, session.Turn{
		Role:      session.RoleAssistant,
		AgentName: "mimo-local",
		Content:   "## Open issues on scoutme/milk\n\nrest **bold**",
	})
	first := strings.Split(colorizeSingleWidth(b.String(), ColorizeBalanced, 120), "\n")[0]
	want := "\x1b[1m\x1b[36m ## Open issues on scoutme/milk\x1b[0m"
	if !strings.Contains(first, want) {
		t.Errorf("tag-line heading must carry the heading style after the label:\n%s", first)
	}
	if !strings.Contains(first, "mimo-local:") {
		t.Errorf("label lost: %q", first)
	}
}

// A fence indented inside a list item (CommonMark allows up to three spaces)
// must CLOSE — fenceOpensAt grants openers that indent, so closers have to
// grant it too. Before the fix the opener was seen and the closer was not
// (closers required column 0), with cascading effects: splitTurns stopped
// splitting at blank lines (gluing every later message into the same
// segment) and both colorizers hit "incomplete block → emit verbatim" —
// one list-nested fence painted the rest of the transcript as raw
// **markdown** and | pipes |. Live TUI report, 2026-12-19.
func TestIndentedListFenceKeepsLaterMessagesStyled(t *testing.T) {
	oldTTY := isTTY
	isTTY = true // the agent tag only carries its SGR on a TTY (paintLines)
	t.Cleanup(func() { isTTY = oldTTY })

	listTurn := "2. Then pick one:\n\n   **A. You run it**:\n   ```sh\n   echo hi\n   ```\n\n   **B. I run it**."
	laterTurn := "it has a **pressure ladder**:\n\n| a | b |\n|---|---|\n| 1 | 2 |"

	var b strings.Builder
	st := &interactiveState{}
	writeSeedTurn(&b, st, session.Turn{Role: session.RoleAssistant, AgentName: "mimo-local", Content: listTurn})
	writeSeedTurn(&b, st, session.Turn{Role: session.RoleAssistant, AgentName: "mimo-local", Content: laterTurn})
	seed := b.String()

	// The indented fence must not glue the two turns into one segment.
	segs := splitTurns(seed)
	fenceSeg, laterSeg := -1, -1
	for i, seg := range segs {
		if fenceSeg == -1 && strings.Contains(seg, "```sh") {
			fenceSeg = i
		}
		if strings.Contains(seg, "**pressure ladder**") {
			laterSeg = i
		}
	}
	if fenceSeg == -1 || laterSeg == -1 {
		t.Fatalf("segments missing (fence %d, later %d):\n%q", fenceSeg, laterSeg, seed)
	}
	if fenceSeg == laterSeg {
		t.Errorf("indented fence glued the later message into its segment — the rest renders raw:\n%q", segs[laterSeg])
	}

	out := colorizeTranscriptWrapped(seed, ColorizeBalanced)
	for _, raw := range []string{"**A. You run it**", "**B. I run it**", "**pressure ladder**"} {
		if strings.Contains(out, raw) {
			t.Errorf("%q rendered RAW markdown (verbatim path):\n%.400q", raw, out)
		}
	}
}
