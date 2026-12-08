package memory

import (
	"encoding/json"
	"regexp"
)

// rememberIntent matches an explicit request to retain information in the
// user's own words — "remember …", "keep these notes in mind", "keep track of
// …", "don't forget …", "from now on …", "for later", "update to the notes".
// English first, plus a few Italian forms. It is a heuristic on wording, not
// understanding: a miss only means the model's own producer choice stands, a
// false positive stores one extra percept as user-stated (W 0.9).
//
// "remember" only counts as an imperative (start of a clause, or after
// please/also/and/just/now), so "do you remember …?" — a question about the
// past — does not.
var rememberIntent = regexp.MustCompile(`(?i)` +
	`(?:^|[.!?;:\n]\s*|\b(?:please|also|and|just|now)\s+)remember\b` +
	`|\bkeep\b[^.\n]{0,40}\bin mind\b|\bbear in mind\b|\bkeep (?:track|a note|notes)\b` +
	`|\b(?:make|take) (?:a )?note\b|\bnote (?:that|this|down)\b` +
	`|\b(?:don'?t|do not) forget\b|\bwrite (?:this|that|it|these) down\b` +
	`|\bsave (?:this|that|these|it) (?:for later|to memory)\b|\bmemori[sz]e\b` +
	`|\bfor later\b|\bfrom now on\b|\bgoing forward\b|\badd (?:this )?to (?:the |your )?(?:notes|memory)\b` +
	`|\b(?:update|change|correction|amend\w*)\b[^.\n]{0,30}\bnotes?\b` +
	`|\bricorda(?:ti)?\b|\btieni a mente\b|\btieni traccia\b|\bnon dimenticare\b|\bda ora in poi\b|\bprendi nota\b|\bmemorizza\b`)

// UserAskedToRemember reports whether the user's prompt explicitly asks the
// agent to retain something (see rememberIntent).
func UserAskedToRemember(prompt string) bool {
	return rememberIntent.MatchString(prompt)
}

// ForceUserProducer returns the record_memory arguments with producer set to
// "user", whatever the model passed (omitted, "primary", …). It is applied
// when the turn's prompt is an explicit remember request: a fact the user
// asked to be kept is user-stated by definition, and filing it as the model's
// inference (W 0.7, session-scoped) is what made it unreachable from the next
// session. Unparseable arguments are returned unchanged so the normal
// invalid-arguments error still reaches the model.
func ForceUserProducer(argsJSON string) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(argsJSON), &args); err != nil || args == nil {
		return argsJSON
	}
	args["producer"] = string(ProducerUser)
	out, err := json.Marshal(args)
	if err != nil {
		return argsJSON
	}
	return string(out)
}
