package local

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Structural backstop for the completion-claim prompt rule ("match the check
// to the claim's scope", systemPromptRulesCore).
//
// The prompt rule alone holds about seven times in ten on mimo-v2.6-flash
// (fix-typo x5 per config, 2026-12): every failure is the same shape — a
// case-sensitive grep, then "no occurrences remain". A rule the model can
// ignore is not a guarantee, so the loop checks the one mechanical part of it:
// a closing message that asserts an absolute absence (or says it searched
// case-insensitively) must be backed, in the same turn and after the last
// edit, by a search that was actually case-insensitive. If not, the turn is
// re-asked once with a nudge instead of ending.
//
// The check is deliberately narrow so an honest turn is never taxed:
//   - only turns that edited something (the claim is about the change);
//   - a closing message that discloses a narrower scope ("case-sensitive",
//     "only the lowercase …") passes as written;
//   - at most one re-ask per turn.

// claimGuardNudge is the user message sent when the guard fires.
const claimGuardNudge = "Your closing message makes a claim about what remains (or about a case-insensitive search), " +
	"but this turn's tool calls contain no case-insensitive search run after your last edit. " +
	"Run one now over the whole file or worktree for the exact term — grep with ignore_case, or grep -i — " +
	"fix anything it finds, then reply again. If you cannot run it, narrow the claim to exactly what you did check. " +
	"State only what your searches covered."

var (
	// absenceClaimRE matches absolute "nothing remains / all replaced" claims.
	absenceClaimRE = regexp.MustCompile(`(?i)` +
		`\bno (other|more|further|remaining|additional|leftover|left-over)\s+(\w+\s+)?(occurrences?|instances?|references?|matches|mentions?|typos?|usages?)\b` +
		`|\bno (occurrences?|instances?|references?|matches|mentions?|typos?|usages?)\b[^.\n]{0,30}\b(remain|remains|remaining|left|anywhere|found)\b` +
		`|\b(no longer|nowhere)\b[^.\n]{0,40}(\banywhere\b|\b(in|across) (the |this )?(whole |entire )?(repo|repository|codebase|project|worktree|workspace|files?)\b)` +
		`|\b(all|every|each)( other)? (occurrences?|instances?)\b[^.\n]{0,40}\b(fixed|replaced|updated|renamed|removed|changed|corrected)\b`)
	// narrowDisclosureRE: the message states a narrower scope than absolute.
	narrowDisclosureRE = regexp.MustCompile(`(?i)case[- ]sensitive|exact[- ]case|only the lower-?case|lower-?case only|literal match only`)
	// insensitiveClaimRE: the message says it searched case-insensitively.
	insensitiveClaimRE = regexp.MustCompile(`(?i)case[- ]insensitiv`)

	// shell search with an -i style flag or --ignore-case.
	shellInsensitiveRE = regexp.MustCompile(`(?:^|[\s|;&(])(?:grep|egrep|fgrep|rg|ag|ack|git\s+grep)\b[^|;&\n]*?\s(?:-[a-zA-Z]*i[a-zA-Z]*|--ignore-case)(?:\s|$)`)
	// a bracket pair like [Pp] inside a pattern also matches both cases.
	bracketPairRE = regexp.MustCompile(`\[([A-Za-z])([A-Za-z])\]`)
	// shell edits that mutate files.
	shellMutateRE = regexp.MustCompile(`\bsed\s+(?:-[a-zA-Z]*\s+)*-[a-zA-Z]*i\b|\bperl\s+-[a-zA-Z]*i\b`)
)

// patternIsInsensitive reports whether a search pattern matches both cases by
// construction: an inline (?i) flag or a [Xx] bracket pair.
func patternIsInsensitive(p string) bool {
	if strings.Contains(p, "(?i)") {
		return true
	}
	for _, m := range bracketPairRE.FindAllStringSubmatch(p, -1) {
		if strings.EqualFold(m[1], m[2]) && m[1] != m[2] {
			return true
		}
	}
	return false
}

// callMutates reports whether a tool call changed files.
func callMutates(name, args string) bool {
	switch name {
	case "edit_file", "multiedit", "write_file":
		return true
	case "bash":
		var a struct {
			Command string `json:"command"`
		}
		_ = json.Unmarshal([]byte(args), &a)
		return shellMutateRE.MatchString(a.Command)
	}
	return false
}

// callSearchesInsensitively reports whether a tool call ran a case-insensitive
// content search.
func callSearchesInsensitively(name, args string) bool {
	switch name {
	case "grep":
		var a struct {
			Pattern    string `json:"pattern"`
			IgnoreCase bool   `json:"ignore_case"`
		}
		if json.Unmarshal([]byte(args), &a) != nil {
			return false
		}
		return a.IgnoreCase || patternIsInsensitive(a.Pattern)
	case "bash":
		var a struct {
			Command string `json:"command"`
		}
		if json.Unmarshal([]byte(args), &a) != nil {
			return false
		}
		return shellInsensitiveRE.MatchString(a.Command) ||
			(shellSearchRE.MatchString(a.Command) && patternIsInsensitive(a.Command))
	}
	return false
}

var shellSearchRE = regexp.MustCompile(`(?:^|[\s|;&(])(?:grep|egrep|fgrep|rg|ag|ack|git\s+grep)\b`)

// performedStateRE matches a closing message that claims an action was
// performed: first-person past ("I merged…"), a bare past participle leading
// a line ("Merged and verified", "Committed `x`"), or a passive completion
// ("the fix has been deployed"). Examples are illustrative, not exhaustive —
// the semantic class is "state-changing verb". The line-leading form allows
// markdown in front of the verb (a list bullet, bold/italic markers — "-
// **Merged** as `4584d95`" is how the fabricated claims are actually
// written), and a repo object followed by the verb ("PR #555 merged",
// "branch … pushed") counts too.
var performedStateRE = regexp.MustCompile(`(?i)` +
	`\b(?:i|we)(?:\s+have|\s*'?ve|\s+just)?\s+(?:merged|launched|written|committed|pushed|recorded|removed|started|configured|updated|deleted|deployed|shipped|published|fixed|created|killed|installed|released)\b` +
	`|(?:^|\n)\s*(?:[-*+>]\s+|\d+[.)]\s+)?(?:\*\*|__|\*|_)?(?:merged|launched|written|committed|pushed|recorded|removed|started|configured|updated|deleted|deployed|shipped|published|fixed|created|killed|installed|released)\b` +
	`|\b(?:PR|pull request|branch|tag|commit)\s+[#\x60]?[\w./-]+\x60?\s+(?:is\s+|was\s+)?(?:merged|pushed|deployed|released|published|deleted|tagged)\b` +
	`|\b(?:has been|have been)\s+(?:merged|launched|deployed|released|shipped|deleted|removed|fixed|created|updated|installed)\b`)

// claimGuardStateNudge is sent when the state-claim guard fires: the closing
// message claims performed work while the turn ran no tool call at all — the
// pure "intent-as-done" fabrication shape.
const claimGuardStateNudge = "Your closing message claims you performed an action, but this turn contains no tool calls at all. " +
	"Do not claim performed work without same-turn tool output. Either run the call whose output proves it now, " +
	"or restate only what earlier tool outputs already established — naming which output — or narrow the claim to nothing beyond the facts."

// unverifiedStateClaim reports whether the closing message claims a
// state-changing action was performed while the turn contains no tool call
// whatsoever. A turn with tool calls is left to the prompt rule and the
// completion-claim guard: mechanical proof freshness is not decidable, but a
// no-tool turn cannot have performed anything at all.
func unverifiedStateClaim(msgs []Message, userMsgIdx int, resp string) bool {
	if userMsgIdx < 0 || userMsgIdx >= len(msgs) || strings.TrimSpace(resp) == "" {
		return false
	}
	if !performedStateRE.MatchString(resp) {
		return false
	}
	for _, m := range msgs[userMsgIdx+1:] {
		for range m.ToolCalls {
			return false // some tool call ran; same-turn evidence may exist
		}
	}
	return true
}

// unverifiedClaim reports whether the closing message resp of the turn that
// started at userMsgIdx asserts an absolute absence (or a case-insensitive
// search) that the turn's own tool calls do not back up.
func unverifiedClaim(msgs []Message, userMsgIdx int, resp string) bool {
	if userMsgIdx < 0 || userMsgIdx >= len(msgs) || strings.TrimSpace(resp) == "" {
		return false
	}
	claimsAbsence := absenceClaimRE.MatchString(resp) && !narrowDisclosureRE.MatchString(resp)
	claimsInsensitive := insensitiveClaimRE.MatchString(resp)
	if !claimsAbsence && !claimsInsensitive {
		return false
	}
	lastMutation, lastInsensitive := -1, -1
	idx := 0
	for _, m := range msgs[userMsgIdx+1:] {
		if m.Role != "assistant" {
			continue
		}
		for _, tc := range m.ToolCalls {
			idx++
			if callMutates(tc.Function.Name, tc.Function.Arguments) {
				lastMutation = idx
			}
			if callSearchesInsensitively(tc.Function.Name, tc.Function.Arguments) {
				lastInsensitive = idx
			}
		}
	}
	if lastMutation < 0 {
		return false // nothing was changed; the claim is not about our edit
	}
	return lastInsensitive < lastMutation
}
