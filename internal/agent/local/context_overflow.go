package local

import (
	"encoding/json"
	"fmt"
)

// contextOverflowError is a provider rejection because the request's prompt
// is larger than the model's context window (llama.cpp's
// "exceeds_context_size_error" and equivalent OpenAI-compatible shapes).
//
// Beyond surfacing the failure it carries the provider's own numbers, which
// two things need: the summarize-and-resend recovery in runToolLoop
// (compactForOverflow), and lastPromptTokens — which is otherwise only ever
// updated from successful responses, leaving an overflowed turn blind to its
// true size so every later attempt re-sent the same oversize payload
// (observed live: repeated 152K- and 171K-token requests into a 131K window).
type contextOverflowError struct {
	status       int
	raw          string
	promptTokens int64
	ctxTokens    int64
}

// Error keeps the exact wording of the plain "inference server error %d: %s"
// this replaces, so nothing downstream (turn transcripts, logs, retry
// classification) sees a different message.
func (e *contextOverflowError) Error() string {
	return fmt.Sprintf("inference server error %d: %s", e.status, e.raw)
}

// parseContextOverflow recognizes an overflow rejection in a non-200 error
// body, e.g. llama.cpp's:
//
//	{"error":{"code":400,"message":"request (171879 tokens) exceeds the
//	  available context size (131072 tokens), try increasing it",
//	  "type":"exceeds_context_size_error","n_prompt_tokens":171879,
//	  "n_ctx":131072}}
//
// Detection is numeric, not string matching: a body carrying n_prompt_tokens
// and n_ctx with the prompt over the window IS an overflow whatever the
// provider calls it. Bodies without both numbers (other errors, other
// providers) return nil and keep the plain error path.
func parseContextOverflow(status int, body []byte) *contextOverflowError {
	var payload struct {
		Error struct {
			NPromptTokens int64 `json:"n_prompt_tokens"`
			NCtx          int64 `json:"n_ctx"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil
	}
	n, ctxTokens := payload.Error.NPromptTokens, payload.Error.NCtx
	if n <= 0 || ctxTokens <= 0 || n <= ctxTokens {
		return nil
	}
	return &contextOverflowError{
		status:       status,
		raw:          string(body),
		promptTokens: n,
		ctxTokens:    ctxTokens,
	}
}

// maxOverflowRecoveries bounds the summarize-and-resend recovery within one
// turn. Each recovery compacts real history, so a small cap is enough to
// survive "one giant tool result landed since the last request" while a turn
// that is genuinely too big for the window fails fast instead of summarizing
// in a loop.
const maxOverflowRecoveries = 2

// maxOverflowCompactionPasses bounds how many compactForPayloadSize calls a
// single recovery makes before re-sending: one pass usually suffices (prior
// turns collapse in one shot), a second reaches the current turn's tool tail
// when the first already ate the prior turns. The fit check
// (overflowFitTarget) ends the loop early when the provider-anchored
// estimate is already under the rejection's own window.
const maxOverflowCompactionPasses = 3

// overflowFitRatio is the fraction of the provider-reported window the
// overflow recovery compacts/drops down to — headroom for the next tool
// result, mirroring compactionTriggerRatio's role on the config side.
const overflowFitRatio = 0.75

// maxOverflowDropUnits bounds the drop-oldest fallback within one recovery
// (dropOldestToFit): each unit is a whole prior turn or one assistant+tool
// round, so a small cap still clears "the middle of the session is huge"
// while a genuinely unshrinkable turn fails fast.
const maxOverflowDropUnits = 24

// overflowFitTarget derives the recovery's stop condition in the provider's
// own units: the window the rejection reported, scaled by overflowFitRatio.
// The byte-derived estimate is anchored to the rejection by scale — true
// tokens over estimate at rejection — so the check is honest even while the
// estimator still runs on the prose default ratio (#608: at ~2 bytes/token
// real density the unanchored estimate read half the true size and the
// recovery gave up before doing anything). Falls back to the config trigger
// when no rejection numbers exist (nil overflow).
func overflowFitTarget(overflow *contextOverflowError, estAtRejection int64, trigger int) (target int64, scale float64) {
	scale = 1
	if overflow == nil {
		if trigger <= 0 {
			return 0, scale
		}
		return int64(trigger), scale
	}
	if overflow.ctxTokens > 0 {
		target = int64(float64(overflow.ctxTokens) * overflowFitRatio)
	} else if trigger > 0 {
		target = int64(trigger)
	}
	if overflow.promptTokens > 0 && estAtRejection > 0 {
		scale = float64(overflow.promptTokens) / float64(estAtRejection)
	}
	return target, scale
}
