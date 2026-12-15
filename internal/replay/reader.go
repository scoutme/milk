// Package replay replays a recorded milk session with zero LLM calls.
//
// A session file (~/.milk/sessions/<id>.json) stores, per assistant turn,
// the iteration trail (text, reasoning and tool calls with their full
// recorded results) plus the final message text — everything needed to
// simulate the original exchange faithfully. Load flattens that history
// into a Script of ReplayTurns; Server (server.go) then serves the
// script's steps over milk's OpenAI-compatible chat endpoint so the real
// agent client can run its full tool loop with no model behind it.
package replay

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/scoutme/milk/internal/session"
)

// noticePrefixes mark user entries that are shell/background notifications
// rather than prompts. They never start a replay turn.
var noticePrefixes = []string{
	"[shell-finished]",
	"[background agent",
	"[direct command",
}

func isNotice(content string) bool {
	for _, p := range noticePrefixes {
		if strings.HasPrefix(content, p) {
			return true
		}
	}
	return false
}

// Call is one recorded tool call together with its full recorded result.
// Args and Result are the JSON/TEXT strings exactly as stored.
type Call struct {
	ID      string
	Name    string
	Args    string
	Result  string
	Cleared bool
}

// Step is one assistant message in the replay sequence. A trail step
// carries Calls (its assistant message streams tool_calls); the final
// step carries the turn's final text and no calls.
type Step struct {
	Reasoning string
	Text      string
	Calls     []Call
}

// ReplayTurn pairs the kept user prompt with the assistant turn that
// answered it: Prompt is the labelled copy (Turn.Content), PromptSent is
// the exact message the agent was sent (Turn.Sent, including any
// <milk-context> block).
type ReplayTurn struct {
	Prompt     string
	PromptSent string
	Timestamp  time.Time
	Steps      []Step
}

// Script is a session flattened into replay order.
type Script struct {
	ID    string
	Turns []ReplayTurn

	// calls is every TrailCall in the session, in walk order — the
	// dispatch iterator's source of recorded results.
	calls []Call

	// Per-turn offsets into the flattened steps/calls, built once:
	// the prompt-seek alignment (a clip's beats are different prompts in
	// one process) repositions both the server and the iterator to the
	// turn a request names.
	idxOnce   sync.Once
	stepStart []int
	callStart []int
}

// ensureIndex builds the per-turn offsets (once).
func (s *Script) ensureIndex() {
	s.idxOnce.Do(func() {
		s.stepStart = make([]int, len(s.Turns)+1)
		s.callStart = make([]int, len(s.Turns)+1)
		for i, rt := range s.Turns {
			s.stepStart[i+1] = s.stepStart[i] + len(rt.Steps)
			n := 0
			for _, st := range rt.Steps {
				n += len(st.Calls)
			}
			s.callStart[i+1] = s.callStart[i] + n
		}
	})
}

// turnStepStart is the flattened step index of turn j's first step.
func (s *Script) turnStepStart(j int) int {
	s.ensureIndex()
	if j < 0 || j >= len(s.Turns) {
		return 0
	}
	return s.stepStart[j]
}

// turnCallStart is the flattened call index of turn j's first call.
func (s *Script) turnCallStart(j int) int {
	s.ensureIndex()
	if j < 0 || j >= len(s.Turns) {
		return 0
	}
	return s.callStart[j]
}

// FindTurn locates the turn whose recorded prompt matches got: exact or
// trimmed-exact first (any turn), then the LONGEST recorded prompt
// contained in got. Containment must be longest-wins: the subject's
// message carries the typed prompt plus its own context block, but short
// common prompts ("go", "ok") would otherwise match inside any longer
// message and seek to the wrong turn — the exact misalignment that made
// a beat replay some earlier era's tool trail. -1 when nothing matches —
// the caller then keeps the sequential position (soft fallback).
func (s *Script) FindTurn(got string) int {
	g := strings.TrimSpace(got)
	if g == "" {
		return -1
	}
	best, bestLen := -1, 0
	for i, rt := range s.Turns {
		if rt.PromptSent != "" && (got == rt.PromptSent || g == strings.TrimSpace(rt.PromptSent)) {
			return i
		}
		if rt.Prompt == "" {
			continue
		}
		if got == rt.Prompt || g == strings.TrimSpace(rt.Prompt) {
			return i
		}
		if len(rt.Prompt) > bestLen && strings.Contains(got, rt.Prompt) {
			best, bestLen = i, len(rt.Prompt)
		}
	}
	return best
}

// Load reads a session file and builds its replay Script. The session
// file is read-only input; nothing here mutates or re-saves it.
func Load(sessionPath string) (*Script, error) {
	data, err := os.ReadFile(sessionPath)
	if err != nil {
		return nil, fmt.Errorf("replay: read session: %w", err)
	}
	var sess session.Session
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, fmt.Errorf("replay: parse session %s: %w", sessionPath, err)
	}
	return buildScript(&sess), nil
}

// LoadID resolves a session ID (or unique ID prefix) against the session
// store directory (session.Dir()) and loads it.
func LoadID(idOrPrefix string) (*Script, error) {
	// A path reference (absolute, ./relative, or *.json) loads directly:
	// the showcase launches the subject under its own config root, where a
	// bare id from the source root would not resolve.
	if strings.ContainsRune(idOrPrefix, os.PathSeparator) || strings.HasSuffix(idOrPrefix, ".json") {
		p := idOrPrefix
		if strings.HasPrefix(p, "~"+string(os.PathSeparator)) {
			if home, err := os.UserHomeDir(); err == nil {
				p = filepath.Join(home, strings.TrimPrefix(p, "~"+string(os.PathSeparator)))
			}
		}
		if _, err := os.Stat(p); err != nil {
			return nil, fmt.Errorf("replay: session path %s: %w", p, err)
		}
		return Load(p)
	}
	dir, err := session.Dir()
	if err != nil {
		return nil, fmt.Errorf("replay: session dir: %w", err)
	}
	exact := filepath.Join(dir, idOrPrefix+".json")
	if _, err := os.Stat(exact); err == nil {
		return Load(exact)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("replay: read session dir: %w", err)
	}
	var matches []string
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".json") {
			continue
		}
		if strings.HasPrefix(name, idOrPrefix) {
			matches = append(matches, filepath.Join(dir, name))
		}
	}
	switch len(matches) {
	case 1:
		return Load(matches[0])
	case 0:
		return nil, fmt.Errorf("replay: no session matching %q in %s", idOrPrefix, dir)
	default:
		return nil, fmt.Errorf("replay: ambiguous session prefix %q (%d matches in %s)", idOrPrefix, len(matches), dir)
	}
}

// Calls returns the flattened ordered call-result list (every TrailCall
// in the session, in walk order). Read-only: callers must not mutate it.
func (s *Script) Calls() []Call { return s.calls }

// Iterator returns a fresh cursor walking the flattened call list.
func (s *Script) Iterator() *Iterator {
	return s.IteratorWith(nil)
}

// IteratorWith returns the dispatch iterator sharing al with the server:
// when the server seeks to a prompted turn, the iterator repositions to
// that turn's first recorded call, so responses and dispatched results
// stay aligned across beats. nil al keeps the plain sequential iterator.
func (s *Script) IteratorWith(al *align) *Iterator {
	return &Iterator{calls: s.calls, script: s, al: al, turn: -1}
}

// buildScript walks the session history: each kept user turn becomes the
// prompt of every assistant turn that follows it until the next kept
// user turn.
func buildScript(sess *session.Session) *Script {
	sc := &Script{ID: sess.ID}

	type prompt struct {
		content string
		sent    string
		ts      time.Time
	}
	var last *prompt

	for _, t := range sess.History {
		switch t.Role {
		case session.RoleUser:
			if isNotice(t.Content) {
				continue // notification, not a prompt
			}
			last = &prompt{content: t.Content, sent: t.Sent, ts: t.Timestamp}
		case session.RoleAssistant:
			rt := ReplayTurn{Steps: stepsFor(t), Timestamp: t.Timestamp}
			if last != nil {
				rt.Prompt = last.content
				rt.PromptSent = last.sent
				if !last.ts.IsZero() {
					rt.Timestamp = last.ts
				}
			}
			sc.Turns = append(sc.Turns, rt)
		default:
			// tool_result or anything else: its payload already lives
			// inside the preceding assistant turn's trail.
		}
	}

	for _, rt := range sc.Turns {
		for _, st := range rt.Steps {
			sc.calls = append(sc.calls, st.Calls...)
		}
	}
	return sc
}

// stepsFor turns one assistant turn into its step sequence: one step per
// TrailStep, then the final text (reasoning from SentReasoning, falling
// back to the display Thinking copy) as the last step with no calls. A
// turn with no trail is a single step holding only the final text.
func stepsFor(t session.Turn) []Step {
	steps := make([]Step, 0, len(t.Trail)+1)
	for _, ts := range t.Trail {
		steps = append(steps, Step{
			Reasoning: ts.Reasoning,
			Text:      ts.Text,
			Calls:     callsOf(ts.Calls),
		})
	}
	reasoning := t.SentReasoning
	if reasoning == "" {
		reasoning = t.Thinking
	}
	return append(steps, Step{Reasoning: reasoning, Text: t.Content})
}

func callsOf(tc []session.TrailCall) []Call {
	if len(tc) == 0 {
		return nil
	}
	out := make([]Call, 0, len(tc))
	for _, c := range tc {
		out = append(out, Call{
			ID:      c.ID,
			Name:    c.Name,
			Args:    c.Args,
			Result:  c.Result,
			Cleared: c.Cleared,
		})
	}
	return out
}
