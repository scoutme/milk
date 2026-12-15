package showcase

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/scoutme/milk/internal/session"
)

// DeriveOpts are the knobs for DeriveSession — the clip-from-a-real-session
// converter (the option-A design from the session-clip analysis): turn a
// recorded session into a manifest the existing calibrate → verify → vhs
// pipeline consumes unchanged. Everything has a sensible default; the CLI
// exposes the terminal/launch ones.
type DeriveOpts struct {
	// Launch is the TUI command-line args for the replay run ("--new": a
	// fresh session; the prompts are re-typed, not resumed).
	Launch string
	// Output / Tape are the artifact paths (relative, like the hand-written
	// manifests'). Defaults: derived.gif / derived.tape beside the manifest.
	Output string
	Tape   string
	// Cols/Rows are the tmux cell size; Width/Height/FontSize the vhs
	// header — defaults match the community demo's recording box.
	Cols, Rows    int
	Width, Height int
	FontSize      int
	Theme         string
	TypingSpeed   string
	PlaybackSpeed float64
	// MinGapMS/MaxGapMS clamp each derived inter-turn pause: a floor keeps
	// beat boundaries visible, a cap keeps a long human idle (overnight
	// sessions) from becoming dead air in the clip.
	MinGapMS, MaxGapMS int
	// SessionPath, when set, is the source session's absolute path and is
	// stamped as replay_session instead of the bare id: the subject runs
	// under the showcase's config root, where an id from another root does
	// not resolve (replay.LoadID's path reference).
	SessionPath string
}

func (o DeriveOpts) withDefaults() DeriveOpts {
	if o.Launch == "" {
		o.Launch = "--new"
	}
	if o.Output == "" {
		o.Output = "derived.gif"
	}
	if o.Tape == "" {
		o.Tape = "derived.tape"
	}
	if o.Cols <= 0 {
		o.Cols = 226
	}
	if o.Rows <= 0 {
		o.Rows = 66
	}
	if o.Width <= 0 {
		o.Width = 1900
	}
	if o.Height <= 0 {
		o.Height = 1120
	}
	if o.FontSize <= 0 {
		o.FontSize = 14
	}
	if o.TypingSpeed == "" {
		o.TypingSpeed = "60ms"
	}
	if o.PlaybackSpeed == 0 {
		o.PlaybackSpeed = 1
	}
	if o.MinGapMS <= 0 {
		o.MinGapMS = 600
	}
	if o.MaxGapMS <= 0 {
		o.MaxGapMS = 8000
	}
	return o
}

// milkContextBlock is the injected <milk-context> wrapper (percepts, goal,
// project orientation). It lives in Turn.Sent, not Content, but strip it
// defensively so a re-derivation never types it.
var milkContextBlock = regexp.MustCompile(`(?s)<milk-context>.*?</milk-context>\s*`)

// cleanPrompt reduces a recorded user turn to what a human would type:
// context blocks stripped, all whitespace runs collapsed (multi-line prompts
// type as one line — a re-enactment types the prompt, not its formatting).
func cleanPrompt(s string) string {
	s = milkContextBlock.ReplaceAllString(s, "")
	return strings.Join(strings.Fields(s), " ")
}

// DeriveSession builds a showcase manifest from a recorded session — one
// beat per human-typed turn:
//
//	sleep_ms (idle since the previous turn, clamped) → type prompt → Enter,
//	wait "role:PRIMARY" (turn started) → wait_absent "role:PRIMARY" (ended).
//
// The waits are the proven turn pair from the hand-written manifests and
// ride only milk's chrome — never model wording — so the replay films
// whatever the live model actually does that run (the re-run is a fresh
// model execution, not a playback of the recorded replies).
//
// Pacing source: Turn.Timestamp. Real session files stamp BOTH turns of a
// pair at pair-flush time (verified against live sessions), so the delta
// between consecutive pairs is exactly the idle gap — no milk.log join
// needed at turn granularity. Tool-level timing (a future --replay-model
// beat per tool call) is where the log's per-call_id clock comes in.
func DeriveSession(sess *session.Session, opts DeriveOpts) (*Manifest, error) {
	if sess == nil {
		return nil, fmt.Errorf("showcase: derive: nil session")
	}
	o := opts.withDefaults()
	// replay_session: the absolute source path when known (ids do not cross
	// config roots), else the bare id for same-root re-records.
	replayRef := sess.ID
	if o.SessionPath != "" {
		replayRef = o.SessionPath
	}

	m := &Manifest{
		Name:            "derived-" + sess.ID,
		Output:          o.Output,
		Tape:            o.Tape,
		Launch:          o.Launch,
		ReplaySession:   replayRef, // re-records replay the source session (zero LLM)
		Workdir:         sess.CWD,
		Margin:          DefaultMargin,
		Base:            DefaultBase,
		Between:         "1.5s",
		Timeout:         120 * time.Second, // headroom for live model turns
		AllowTools:      true,              // re-typed prompts use tools for real
		StripConfigKeys: []string{"remote_oversight"},
		Terminal: Terminal{
			Width: o.Width, Height: o.Height,
			Cols: o.Cols, Rows: o.Rows,
			FontSize: o.FontSize, Theme: o.Theme,
			TypingSpeed: o.TypingSpeed, PlaybackSpeed: o.PlaybackSpeed,
		},
	}

	var prevPairAt time.Time
	turn := 0
	for _, t := range sess.History {
		if t.Role != session.RoleUser || t.Agent != session.AgentLocal {
			continue // escalation injections and tool-result turns aren't typed
		}
		prompt := cleanPrompt(t.Content)
		if prompt == "" {
			continue
		}
		turn++

		var steps []Step
		if !prevPairAt.IsZero() {
			gap := int(t.Timestamp.Sub(prevPairAt).Milliseconds())
			if gap < o.MinGapMS {
				gap = o.MinGapMS
			}
			if gap > o.MaxGapMS {
				gap = o.MaxGapMS
			}
			steps = append(steps, Step{SleepMS: gap})
		}
		steps = append(steps,
			Step{Type: prompt},
			// The proven turn pair from the hand-written manifests (the
			// workspace demo's ask beat, verified green): role:PRIMARY is the
			// session-state marker, and the busy turn's status render drops it —
			// so Enter→wait→wait_absent brackets one real turn on chrome only.
			// StatusWaitText ("role:") would match the idle bar too.
			Step{Key: "Enter", Wait: "role:PRIMARY"},
			Step{WaitAbsent: "role:PRIMARY"},
		)
		m.Beats = append(m.Beats, Beat{
			ID:    fmt.Sprintf("turn-%d", turn),
			Note:  beatNote(prompt),
			Steps: steps,
		})

		// Pair-flush stamp: advance to this turn's own timestamp only after
		// using the PREVIOUS pair's idle (both turns of a pair share it).
		prevPairAt = t.Timestamp
		// Include the assistant reply that follows (same flush stamp in
		// practice) so a trailing user turn can't double-count.
		if i := indexOfTurn(sess.History, t); i+1 < len(sess.History) {
			if next := sess.History[i+1]; next.Role == session.RoleAssistant && !next.Timestamp.Before(prevPairAt) {
				prevPairAt = next.Timestamp
			}
		}
	}

	if len(m.Beats) == 0 {
		return nil, fmt.Errorf("showcase: derive: session %s has no human-typed turns to replay", sess.ID)
	}
	return m, nil
}

// indexOfTurn returns the index of t in history (values are large structs;
// matching on timestamp+content is exact enough for adjacent lookup).
func indexOfTurn(history []session.Turn, t session.Turn) int {
	for i := range history {
		if history[i].Timestamp.Equal(t.Timestamp) && history[i].Content == t.Content && history[i].Role == t.Role {
			return i
		}
	}
	return -1
}

// beatNote is the tape comment: the prompt, kept short enough to read in a
// generated-tape header.
func beatNote(prompt string) string {
	const max = 80
	r := []rune(prompt)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return prompt
}

// MarshalDerive renders the manifest as YAML the Load() path accepts —
// plain yaml.Marshal: time.Duration already marshals as its string form
// ("2m0s"), which Load parses back, so no transform is needed beyond the
// marshal itself. Kept as a named entry point so the CLI and tests share
// one rendering path.
func MarshalDerive(m *Manifest) ([]byte, error) {
	return yaml.Marshal(m)
}
