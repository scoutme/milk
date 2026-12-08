package local

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/session"
)

// A turn's tool trail is kept with the assistant turn so the agent's next
// turns don't start blind. Only the final text survived before, so a
// follow-up turn re-read the files the previous one had just read. Storage is
// bounded here at capture; what is replayed is decided by ReplayTrails.
//
// Prompt caching (ADR-0112): providers that cache by prefix only hit when a
// request extends an earlier one, so the replay of a turn must be byte-equal
// to what the live loop sent. The per-item caps below therefore sit above the
// live limits (the live tool-result cap is 20 KB by default) and only cut
// pathological items; the per-turn budget still bounds storage.
const (
	trailArgsMaxChars      = 32 << 10  // one call's arguments, compacted past this
	trailResultMaxBytes    = 64 << 10  // one stored tool result
	trailStoreBudget       = 256 << 10 // args+results+text kept per turn, newest first
	trailTextMaxChars      = 16 << 10  // narration written beside a call
	trailReasoningMaxChars = 128 << 10 // reasoning streamed for one step; dropped (not cut) past this (40 KB seen in practice)
	trailClearedArgs       = 200       // arguments of a call whose result was dropped

	// trailRecentTurns is the fewest of the agent's latest tool-using turns
	// that stay replayed call-by-call when older ones are compacted to a
	// one-line manifest. OpenCode and MiMo-Code protect the two most recent
	// user turns the same way.
	trailRecentTurns = 2
	// trailReplayHighBytes / trailReplayLowBytes are the compaction
	// hysteresis: expanded trails accumulate untouched until their total
	// passes High (~40K tokens, the protect window), then the oldest collapse
	// to manifests until the rest fit Low. Between compactions every new turn
	// only appends to the replayed history, so the prompt cache keeps hitting;
	// the prefix is rewritten once per ~(High−Low) of new tool output instead
	// of on every turn.
	trailReplayHighBytes = config.DefaultTrailReplayHighBytes
	trailReplayLowBytes  = config.DefaultTrailReplayLowBytes

	clearedResultPlaceholder = "[Old tool result content cleared]"
)

// compactArgs keeps JSON arguments valid while shrinking them: any string
// value longer than the share of limit each field can claim is cut to its
// head with an omission note. Non-JSON input is cut as plain text.
func compactArgs(args string, limit int) string {
	if len(args) <= limit {
		return args
	}
	var m map[string]any
	if json.Unmarshal([]byte(args), &m) != nil {
		return runeSafeHead(args, limit)
	}
	per := max(limit/max(len(m), 1), 40)
	for k, v := range m {
		if s, ok := v.(string); ok && len(s) > per {
			m[k] = runeSafeHead(s, per) + fmt.Sprintf("…[%d more chars]", len(s)-per)
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func capTrailResult(r string) string {
	r = capToolResult(r, trailResultMaxBytes)
	if len(r) > trailResultMaxBytes*2 {
		r = truncateHeadAndTail(r, trailResultMaxBytes)
	}
	return r
}

// TrailFromMessages extracts the tool activity of the turn that started at
// userMsgIdx: every tool-calling iteration with its results matched by call
// id. Nudges, summaries and the final answer are not part of the trail.
func TrailFromMessages(msgs []Message, userMsgIdx int) []session.TrailStep {
	if userMsgIdx < 0 || userMsgIdx >= len(msgs) {
		return nil
	}
	tail := msgs[userMsgIdx+1:]
	results := map[string]string{}
	for _, m := range tail {
		if m.Role == "tool" && m.ToolCallID != "" {
			results[m.ToolCallID] = m.Content
		}
	}
	var steps []session.TrailStep
	for _, m := range tail {
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		step := session.TrailStep{Text: runeSafeHead(m.Content, trailTextMaxChars)}
		if len(m.ReasoningContent) <= trailReasoningMaxChars {
			step.Reasoning = m.ReasoningContent
		}
		for _, tc := range m.ToolCalls {
			step.Calls = append(step.Calls, session.TrailCall{
				ID:     tc.ID,
				Name:   tc.Function.Name,
				Args:   compactArgs(tc.Function.Arguments, trailArgsMaxChars),
				Result: capTrailResult(results[tc.ID]),
			})
		}
		steps = append(steps, step)
	}
	// Keep the stored trail bounded: newest calls keep their results, older
	// ones are cleared and their arguments shrunk (a cleared step's
	// reasoning goes with them).
	cum := 0
	for si := len(steps) - 1; si >= 0; si-- {
		if cum+len(steps[si].Text)+len(steps[si].Reasoning) > trailStoreBudget {
			steps[si].Reasoning = ""
		}
		cum += len(steps[si].Text) + len(steps[si].Reasoning)
		for ci := len(steps[si].Calls) - 1; ci >= 0; ci-- {
			c := &steps[si].Calls[ci]
			if cum+len(c.Args)+len(c.Result) > trailStoreBudget {
				c.Result, c.Cleared = "", true
				c.Args = compactArgs(c.Args, trailClearedArgs)
			}
			cum += len(c.Args) + len(c.Result)
		}
	}
	return steps
}

// TurnTrail returns the tool trail of the most recent Run on this agent.
func (a *Agent) TurnTrail() []session.TrailStep { return a.turnTrail }

// TurnSent returns the user message the most recent Run sent, exactly as sent
// (context block, prompt, reminders), or "" when it cannot be replayed
// verbatim (multipart content). Stored as session.Turn.Sent.
func (a *Agent) TurnSent() string { return a.turnSent }

// TurnFinalReasoning returns the reasoning streamed with the most recent
// Run's final assistant message. Stored as session.Turn.SentReasoning.
func (a *Agent) TurnFinalReasoning() string { return a.turnFinalReasoning }

// sentFromMessages reads what a turn sent and ended with, for verbatim replay:
// the user message that started it and the reasoning of its final assistant
// message (the last message, when it is a plain assistant reply).
func sentFromMessages(msgs []Message, userMsgIdx int) (sent, finalReasoning string) {
	if userMsgIdx < 0 || userMsgIdx >= len(msgs) {
		return "", ""
	}
	if u := msgs[userMsgIdx]; u.Role == "user" && len(u.ContentParts) == 0 {
		sent = u.Content
	}
	if last := msgs[len(msgs)-1]; len(msgs)-1 > userMsgIdx && last.Role == "assistant" && len(last.ToolCalls) == 0 &&
		len(last.ReasoningContent) <= trailReasoningMaxChars {
		finalReasoning = last.ReasoningContent
	}
	return sent, finalReasoning
}

// TrailReplay is how one earlier turn's trail is shown to the agent that made
// it: Messages go before the turn's final assistant message; Note is appended
// to that message's text when only a manifest of the activity is kept.
type TrailReplay struct {
	Messages []Message
	Note     string
}

// trailPlan is the retention decision for one trail: manifest-only for old
// turns; keep[][] marks which calls keep their result verbatim in expanded
// turns.
type trailPlan struct {
	manifest bool
	keep     [][]bool
}

// trailBytes is what one trail costs in replayed history.
func trailBytes(steps []session.TrailStep) int {
	n := 0
	for _, st := range steps {
		n += len(st.Text) + len(st.Reasoning)
		for _, c := range st.Calls {
			n += len(c.Args) + len(c.Result)
		}
	}
	return n
}

// TrailRetention is the replay hysteresis (ADR-0112): expanded trails
// accumulate until High bytes, then the oldest compact until the rest fit
// Low. config.AgentTrailReplayBytes scales it to the agent's window
// (ADR-0113); DefaultTrailRetention is the window-independent default.
type TrailRetention struct{ High, Low int }

// DefaultTrailRetention is the 160 KB / 64 KB hysteresis.
var DefaultTrailRetention = TrailRetention{High: trailReplayHighBytes, Low: trailReplayLowBytes}

func (r TrailRetention) orDefault() TrailRetention {
	if r.High <= 0 {
		return DefaultTrailRetention
	}
	if r.Low <= 0 || r.Low > r.High {
		r.Low = r.High * 2 / 5
	}
	return r
}

// planTrails applies the shared retention policy to an index-aligned trail
// slice (nil for turns without one). Trails are taken oldest first and stay
// expanded until their total passes trailReplayHighBytes; then the oldest
// collapse to a one-line manifest until the rest fit trailReplayLowBytes,
// always keeping the newest trailRecentTurns expanded. The decision for a turn
// depends only on the trails up to the latest compaction, so appending a turn
// leaves every earlier turn's replay byte-identical unless it trips the
// threshold (ADR-0112). Within an expanded trail, tool output is kept
// newest-first up to trailReplayHighBytes (older results become a
// placeholder) — a property of that trail alone, so it is stable too.
//
// Both first-person replay (ReplayTrails) and cross-agent narration
// (NarrateTrails) consume it, so an agent's tool evidence is retained
// identically whether it is shown to the agent that ran it or narrated to
// another agent: retention parity, symmetric cost.
func planTrails(trails [][]session.TrailStep, r TrailRetention) []trailPlan {
	r = r.orDefault()
	out := make([]trailPlan, len(trails))
	var expanded []int
	total := 0
	for i, t := range trails {
		if len(t) == 0 {
			continue
		}
		expanded = append(expanded, i)
		total += trailBytes(t)
		if total <= r.High {
			continue
		}
		for len(expanded) > trailRecentTurns && total > r.Low {
			j := expanded[0]
			expanded = expanded[1:]
			total -= trailBytes(trails[j])
			out[j].manifest = true
		}
	}
	for _, i := range expanded {
		keep := make([][]bool, len(trails[i]))
		cum := 0
		for si := len(trails[i]) - 1; si >= 0; si-- {
			keep[si] = make([]bool, len(trails[i][si].Calls))
			for ci := len(trails[i][si].Calls) - 1; ci >= 0; ci-- {
				c := trails[i][si].Calls[ci]
				if !c.Cleared && cum+len(c.Result) <= r.High {
					keep[si][ci] = true
					cum += len(c.Result)
				}
			}
		}
		out[i].keep = keep
	}
	return out
}

// ReplayTrails decides, for index-aligned per-turn trails (nil for turns
// without one), what to replay (policy: planTrails). Expanded trails become
// the assistant tool-call / tool-result messages the loop sent, reasoning
// included; a result dropped by the plan becomes a placeholder (the call and
// its short arguments stay, so the agent still knows what it ran). Compacted
// turns shrink to a one-line manifest.
func ReplayTrails(trails [][]session.TrailStep) []TrailReplay {
	return ReplayTrailsWith(trails, DefaultTrailRetention)
}

// ReplayTrailsWith is ReplayTrails under retention r.
func ReplayTrailsWith(trails [][]session.TrailStep, r TrailRetention) []TrailReplay {
	out := make([]TrailReplay, len(trails))
	plans := planTrails(trails, r)
	for i, t := range trails {
		if len(t) == 0 {
			continue
		}
		if plans[i].manifest {
			out[i].Note = TrailManifest(t)
			continue
		}
		out[i].Messages = trailMessages(t, plans[i].keep)
	}
	return out
}

// NarrateTrails is ReplayTrails' cross-agent counterpart: the same retention
// plan (planTrails), rendered as third-person narration instead of
// first-person tool-call messages. The receiving agent sees the same tool
// evidence the originating agent replays for itself — calls, arguments and
// (bounded) results — but narrated as system-role text, never as tool calls it
// never issued. agentName labels the narration.
func NarrateTrails(trails [][]session.TrailStep, agentName string) []TrailReplay {
	return NarrateTrailsWith(trails, agentName, DefaultTrailRetention)
}

// NarrateTrailsWith is NarrateTrails under retention r.
func NarrateTrailsWith(trails [][]session.TrailStep, agentName string, r TrailRetention) []TrailReplay {
	out := make([]TrailReplay, len(trails))
	plans := planTrails(trails, r)
	for i, t := range trails {
		if len(t) == 0 {
			continue
		}
		if plans[i].manifest {
			out[i].Note = TrailManifest(t)
			continue
		}
		out[i].Messages = narrateTrail(t, plans[i].keep, agentName)
	}
	return out
}

// narrateTrail renders one turn's trail as third-person narration: one system
// message per step carrying the agent's working-note text (when any) followed
// by one "[<agent> called <tool>(<args>)] / [result: …]" block per call. Tool
// output retention matches trailMessages exactly (same keep plan).
func narrateTrail(steps []session.TrailStep, keep [][]bool, agentName string) []Message {
	var msgs []Message
	for si, step := range steps {
		var b strings.Builder
		if step.Text != "" {
			fmt.Fprintf(&b, "[%s]: %s\n", agentName, step.Text)
		}
		for ci, c := range step.Calls {
			args, result := c.Args, c.Result
			if !keep[si][ci] || result == "" {
				args, result = compactArgs(args, trailClearedArgs), clearedResultPlaceholder
			}
			fmt.Fprintf(&b, "[%s called %s(%s)]\n[result: %s]\n", agentName, c.Name, args, result)
		}
		if s := strings.TrimSuffix(b.String(), "\n"); s != "" {
			msgs = append(msgs, Message{Role: "system", Speaker: agentName, Content: s})
		}
	}
	return msgs
}

func trailMessages(steps []session.TrailStep, keep [][]bool) []Message {
	var msgs []Message
	for si, step := range steps {
		am := Message{Role: "assistant", Content: step.Text, ReasoningContent: step.Reasoning}
		var tools []Message
		for ci, c := range step.Calls {
			id := c.ID
			if id == "" {
				id = fmt.Sprintf("trail_%d_%d", si, ci)
			}
			args, result := c.Args, c.Result
			if !keep[si][ci] || result == "" {
				args, result = compactArgs(args, trailClearedArgs), clearedResultPlaceholder
			}
			if args == "" {
				args = "{}"
			}
			am.ToolCalls = append(am.ToolCalls, toolCall{ID: id, Type: "function", Function: toolCallFunction{Name: c.Name, Arguments: args}})
			tools = append(tools, Message{Role: "tool", ToolCallID: id, Content: result})
		}
		msgs = append(msgs, am)
		msgs = append(msgs, tools...)
	}
	return msgs
}

// TrailManifest is the one-line stand-in for an old turn's tool activity:
// call counts per tool and the files it read or changed. Tagged "[milk] "
// per the platform-annotation standard.
func TrailManifest(steps []session.TrailStep) string {
	counts := map[string]int{}
	var calls []namedArgs
	for _, s := range steps {
		for _, c := range s.Calls {
			counts[c.Name]++
			calls = append(calls, namedArgs{c.Name, c.Args})
		}
	}
	if len(counts) == 0 {
		return ""
	}
	names := make([]string, 0, len(counts))
	for n := range counts {
		names = append(names, n)
	}
	sort.Slice(names, func(i, j int) bool {
		if counts[names[i]] != counts[names[j]] {
			return counts[names[i]] > counts[names[j]]
		}
		return names[i] < names[j]
	})
	parts := make([]string, len(names))
	for i, n := range names {
		parts[i] = fmt.Sprintf("%s ×%d", n, counts[n])
	}
	// The note follows milk's "[milk] " annotation standard (same tag as
	// the transcript's milk lines and prompt-side notices), so anything
	// reading turn content can tell platform annotations from speech. No
	// demonstrative ("that turn"): the note travels inside the message it
	// describes, and in the transcript "that" has no visible antecedent.
	note := "\n\n[milk] tool activity: " + strings.Join(parts, ", ")
	if files := touchedFiles(calls, 12); len(files) > 0 {
		var fs []string
		for _, f := range files {
			fs = append(fs, f.path+" ("+f.action+")")
		}
		note += "; files: " + strings.Join(fs, ", ")
	}
	return note
}
