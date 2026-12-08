package session

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"

	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/textbudget"
)

var ansiEscRe = regexp.MustCompile(`\x1b\[[0-9;]*[a-zA-Z]`)

type State string

const (
	StateRouting           State = "ROUTING"
	StateLocal             State = "LOCAL"
	StateEscalation        State = "ESCALATION"
	StateEscalationWaiting State = "ESCALATION_WAITING"
)

type Agent string

const (
	AgentLocal      Agent = "primary"
	AgentEscalation Agent = "escalation"
)

type Role string

const (
	RoleUser       Role = "user"
	RoleAssistant  Role = "assistant"
	RoleToolResult Role = "tool_result"
)

type ToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// TrailCall is one tool call a local-provider agent made during a turn and
// what came back. Result is already size-capped; Cleared marks one dropped to
// keep a long turn's stored trail bounded.
type TrailCall struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Args    string `json:"args,omitempty"`
	Result  string `json:"result,omitempty"`
	Cleared bool   `json:"cleared,omitempty"`
}

// TrailStep is one tool-calling iteration: the text the model wrote beside
// the calls, the reasoning it streamed for them (replayed as
// reasoning_content so the next turn's request extends the cached one), then
// the calls (issued together, results in the same order).
type TrailStep struct {
	Text      string      `json:"text,omitempty"`
	Reasoning string      `json:"reasoning,omitempty"`
	Calls     []TrailCall `json:"calls"`
}

type Turn struct {
	Role      Role       `json:"role"`
	Agent     Agent      `json:"agent,omitempty"`
	AgentName string     `json:"agent_name,omitempty"`
	Content   string     `json:"content"`
	Thinking  string     `json:"thinking,omitempty"`
	ToolCalls []ToolCall `json:"tool_calls,omitempty"`
	// Trail is the tool activity behind an assistant turn (local-provider
	// agents only). The agent's own later turns replay it, pruned by age — it
	// is never shown in transcripts or handed to other agents, which see only
	// Content.
	Trail []TrailStep `json:"trail,omitempty"`
	// Sent (user turns, local-provider agents) is the user message exactly
	// as the agent sent it: the turn's <milk-context> block, the prompt and
	// any reminders. The same agent's later turns replay it verbatim, so the
	// request that starts the next turn extends the one that ended this turn
	// and the provider's prompt cache keeps hitting (ADR-0112). Other agents
	// see the labelled Content instead.
	Sent string `json:"sent,omitempty"`
	// SentReasoning (assistant turns, local-provider agents) is the reasoning
	// the model streamed with its final message, replayed as
	// reasoning_content for the same reason. Thinking stays the display copy.
	SentReasoning string    `json:"sent_reasoning,omitempty"`
	Timestamp     time.Time `json:"timestamp"`
}

type Session struct {
	ID                  string    `json:"id"`
	Name                string    `json:"name,omitempty"`
	CWD                 string    `json:"cwd"`
	CreatedAt           time.Time `json:"created_at"`
	LastUsed            time.Time `json:"last_used"`
	State               State     `json:"state"`
	EscalationSessionID string    `json:"claude_session_id,omitempty"`
	History             []Turn    `json:"history"`

	// Summary bricks — maintained eagerly after each turn.
	// CurrentNeed tracks what the user is trying to accomplish; updated by
	// <milk:need:NONCE> tags emitted by either agent when context switches.
	// CurrentNeedSetAt is len(History)+1 at the time CurrentNeed was last written
	// (1-based: 0 is the unset sentinel, ≥1 encodes a real position).
	// Used to detect stale needs that may already have been fulfilled.

	CurrentNeed      string `json:"current_need,omitempty"`
	CurrentNeedSetAt int    `json:"current_need_set_at,omitempty"`
	// CurrentNeedUpdatedAt is the wall-clock time CurrentNeed was last written.
	// Used for time-based expiry on session resume (see #134).
	CurrentNeedUpdatedAt time.Time `json:"current_need_updated_at,omitempty"`

	// EscalationBrief is set when the local model calls escalate(reason).
	// It is tactical and ephemeral: overwritten on each agent-triggered escalation.
	EscalationBrief string `json:"escalation_brief,omitempty"`
	// LastLocalSummary is a pre-rendered, sanitized, budget-capped summary of
	// local-agent turns since the last escalation turn. Injected when escalating to Claude.
	LastLocalSummary string `json:"last_local_summary,omitempty"`
	// LastLocalSummaryInjected is the value of LastLocalSummary at the time it was last
	// sent to the escalation agent. Used to detect when re-injection is necessary.
	LastLocalSummaryInjected string `json:"-"` // transient, not persisted
	// EscalationPerceptsInjected is a snapshot of the percept content strings
	// last delivered to the escalation agent (via the static context on
	// First/Returning turns, or the dynamic context's diff on Resume/
	// Continuation turns). Used so a percept recorded mid-way through a long
	// resumed/sticky escalation session is still surfaced on the next turn,
	// instead of staying invisible until the session naturally re-enters
	// First/Returning mode. See escalation.BuildDynamicContext.
	EscalationPerceptsInjected []string `json:"-"` // transient, not persisted
	// LastEscalationSummary is a pre-rendered, sanitized, budget-capped summary of
	// Escalation turns. Reserved for future demotion back to local.
	LastEscalationSummary string `json:"last_claude_summary,omitempty"`

	// EscalationNonce is generated once at the first escalation of this session
	// and reused on every subsequent turn. Keeping it stable lets the static
	// instruction block (which embeds the nonce in tag patterns) remain
	// byte-identical across turns, preserving Claude's prompt-cache prefix.
	EscalationNonce string `json:"escalation_nonce,omitempty"`

	// PrimarySessionID is the subprocess session ID for a subprocess primary agent
	// (subprocess, aider-cli). Mirrors EscalationSessionID for the primary slot.
	PrimarySessionID string `json:"primary_session_id,omitempty"`
	// PrimaryNonce is the stable nonce for the primary subprocess agent's instruction
	// blocks. Generated once on the first primary-subprocess turn, then reused.
	PrimaryNonce string `json:"primary_nonce,omitempty"`

	// MemoryInstructionInjectedAt is the escalation turn count at which the
	// memory/need instruction block was last injected. Zero means never injected.
	// Used to skip redundant re-injection on resume turns.
	MemoryInstructionInjectedAt int `json:"memory_instruction_injected_at,omitempty"`

	// LocalMemoryInstructionInjectedAt is LocalTurnCount()+1 at the time the
	// memory/need instruction was last appended to the local agent's messages.
	// 1-based: 0 is the unset sentinel (never injected); ≥1 encodes a real position.
	// Mirrors the CurrentNeedSetAt encoding to avoid the turn-0 collision.
	LocalMemoryInstructionInjectedAt int `json:"local_memory_instruction_injected_at,omitempty"`

	// ForceFreshEscalation is a transient flag set by /escalate fresh to force
	// ContextModeFirst on the next escalation turn, bypassing the normal
	// Returning/Resume detection. Cleared immediately after use. Not persisted.
	ForceFreshEscalation bool `json:"-"`

	// PendingBangOutput holds output from `!`-prefixed direct-bash commands run
	// while an agent turn was already in progress (issue #128) — queued here
	// instead of being silently dropped or routed through an LLM background
	// agent (which has no special handling for milk's own bang-mode
	// convention). Drained and prepended to the next dispatch prompt the same
	// way drainBackgroundJobs handles ADR-0043 job results. Not persisted:
	// ephemeral within a single process run.
	PendingBangOutput []string `json:"-"`

	// PendingNotices are milk-authored events that happened outside any turn
	// (e.g. a background workflow finishing). The next user turn carries them
	// as a prefix, both in what the agent is sent and in what history stores,
	// so the trace of work an agent started stays visible to it. Persisted: a
	// notice must survive a restart before the next prompt.
	PendingNotices []string `json:"pending_notices,omitempty"`

	// SteeredPending holds input delivered into the running turn at a model
	// request boundary (issue #441, ADR-0108): the tool loop's drain shows
	// it to the agent immediately, but the conversation record is only
	// written when the turn ends — so the delivered lines wait here and
	// recordUserTurn appends them right after the prompt they rode, keeping
	// history in [prompt][steered…][assistant] order across TUI, ACP and
	// Telegram deliveries. Transient: never persisted (json:"-") — a crash
	// mid-turn loses nothing the store already held, exactly like the model
	// side of the same turn. Written and drained only by the turn's own
	// goroutine (the drain runs inside the loop; the flush at turn end
	// follows it), so no locking.
	SteeredPending []string `json:"-"`

	// RepetitionBaselineLocalTurns is the total user-turn count (all agents) at the
	// moment the user last returned to the primary agent via /primary. The
	// repeated-prompt check skips any user turns before this index so that prompts
	// issued before the /primary switch do not count toward the repetition window.
	// Transient; not persisted.
	RepetitionBaselineLocalTurns int `json:"-"`

	// Tokens holds cumulative token usage for this session, keyed by "model\x00role".
	// Persisted so /usage can show totals from prior runs of the same session.
	// Written from turn goroutines (see AddTokensFull) while the TUI's render
	// goroutine reads it via TokensSnapshot on every View() — tokensMu guards
	// every access to prevent a concurrent map iteration/write crash. Package-
	// level (not a struct field) so that Session, which is copied by value in
	// a few places (tests cloning a scenario base), stays free of go vet's
	// copylocks check.
	Tokens map[string]*TokenUsage `json:"tokens,omitempty"`
}

// tokensMu guards every Session's Tokens map. A single package-level lock
// rather than a per-instance field: Tokens map operations are brief, and a
// lock field would make every Session value-copy (several exist, e.g. test
// scenario cloning) trip go vet's copylocks check.
var tokensMu sync.RWMutex

// Clone returns an independent copy of s: a deep copy of History and Tokens,
// a shallow copy of every other field.
func (s *Session) Clone() *Session {
	tokensMu.RLock()
	defer tokensMu.RUnlock()
	out := *s
	out.History = append([]Turn(nil), s.History...)
	if s.Tokens != nil {
		out.Tokens = make(map[string]*TokenUsage, len(s.Tokens))
		for k, u := range s.Tokens {
			cp := *u
			out.Tokens[k] = &cp
		}
	}
	return &out
}

// TokenUsage holds cumulative token counts for one (model, agent-role) pair.
type TokenUsage struct {
	Model         string `json:"model"`
	Agent         string `json:"agent"`
	Prompt        int64  `json:"prompt"`
	Completion    int64  `json:"completion"`
	CacheRead     int64  `json:"cache_read,omitempty"`
	CacheCreation int64  `json:"cache_creation,omitempty"`
	// Throughput accounting (see AddTiming): DecodeSeconds is the summed
	// generation window (first→last output token) across measured completion
	// requests, TTFTSeconds the summed time-to-first-token, Requests the count
	// of requests that reported timing. tok/s = Completion / DecodeSeconds.
	// omitempty so pre-feature session files round-trip unchanged.
	DecodeSeconds float64 `json:"decode_seconds,omitempty"`
	TTFTSeconds   float64 `json:"ttft_seconds,omitempty"`
	Requests      int64   `json:"requests,omitempty"`
}

// AddTokens accumulates token counts for a (model, role) pair into the session.
func (s *Session) AddTokens(model, role string, prompt, completion int64) {
	s.AddTokensFull(model, role, prompt, completion, 0, 0)
}

// AddTokensFull accumulates prompt, completion, and cache token counts.
func (s *Session) AddTokensFull(model, role string, prompt, completion, cacheRead, cacheCreation int64) {
	if model == "" || role == "" || (prompt == 0 && completion == 0 && cacheRead == 0 && cacheCreation == 0) {
		return
	}
	tokensMu.Lock()
	defer tokensMu.Unlock()
	if s.Tokens == nil {
		s.Tokens = map[string]*TokenUsage{}
	}
	key := model + "\x00" + role
	e, ok := s.Tokens[key]
	if !ok {
		e = &TokenUsage{Model: model, Agent: role}
		s.Tokens[key] = e
	}
	e.Prompt += prompt
	e.Completion += completion
	e.CacheRead += cacheRead
	e.CacheCreation += cacheCreation
}

// AddTiming accumulates throughput timing for one measured completion request
// into the same (model, role) entry AddTokensFull writes. Requests that
// reported no timing (both durations zero — e.g. generic subprocess agents)
// are not counted in Requests, so a partial denominator never dilutes tok/s.
func (s *Session) AddTiming(model, role string, ttft, decode time.Duration) {
	if model == "" || role == "" || (ttft <= 0 && decode <= 0) {
		return
	}
	tokensMu.Lock()
	defer tokensMu.Unlock()
	if s.Tokens == nil {
		s.Tokens = map[string]*TokenUsage{}
	}
	key := model + "\x00" + role
	e, ok := s.Tokens[key]
	if !ok {
		e = &TokenUsage{Model: model, Agent: role}
		s.Tokens[key] = e
	}
	e.TTFTSeconds += ttft.Seconds()
	e.DecodeSeconds += decode.Seconds()
	e.Requests++
}

// TokensSnapshot returns a copy of the session's token-usage entries, safe to
// range over without racing AddTokensFull writes from another goroutine (turn
// goroutines write live during streaming; the TUI reads on its render
// goroutine every View()).
func (s *Session) TokensSnapshot() map[string]TokenUsage {
	tokensMu.RLock()
	defer tokensMu.RUnlock()
	out := make(map[string]TokenUsage, len(s.Tokens))
	for k, u := range s.Tokens {
		out[k] = *u
	}
	return out
}

// SessionTokensByRolePrefix returns the sum of prompt and completion tokens
// for all roles that start with the given prefix. For example, prefix
// "escalation" matches "escalation", "escalation:subagent", and
// "escalation:workflow". This is useful for querying all tokens related to
// an escalation agent, including its subagents and workflows.
func (s *Session) SessionTokensByRolePrefix(prefix string) (prompt, completion int64) {
	tokensMu.RLock()
	defer tokensMu.RUnlock()
	for _, u := range s.Tokens {
		if u.Agent == prefix || strings.HasPrefix(u.Agent, prefix+":") {
			prompt += u.Prompt
			completion += u.Completion
		}
	}
	return
}

// SessionCacheTokensByRolePrefix returns the sum of cache read and cache
// creation tokens for all roles that start with the given prefix. Mirrors
// SessionTokensByRolePrefix for cache metrics.
func (s *Session) SessionCacheTokensByRolePrefix(prefix string) (cacheRead, cacheCreation int64) {
	tokensMu.RLock()
	defer tokensMu.RUnlock()
	for _, u := range s.Tokens {
		if u.Agent == prefix || strings.HasPrefix(u.Agent, prefix+":") {
			cacheRead += u.CacheRead
			cacheCreation += u.CacheCreation
		}
	}
	return
}

// emptyEscalationSession returns true when a Claude session produced no real work:
// zero tool calls and response text under the character threshold.
func emptyEscalationSession(turns []Turn, charThreshold int) bool {
	var totalChars int
	for _, t := range turns {
		if t.Role == RoleAssistant && t.Agent == AgentEscalation {
			totalChars += len(t.Content)
		}
		if t.Role == RoleUser && t.Agent == AgentEscalation && len(t.ToolCalls) > 0 {
			return false // had tool calls
		}
	}
	return totalChars < charThreshold
}

// lastEscalationBoundary returns the index of the first turn after the most recent
// escalation assistant turn. Returns 0 when there are no escalation assistant turns.
// Only assistant turns are considered — user turns with Agent==AgentEscalation are
// conversation scaffolding and must not shift the boundary.
func lastEscalationBoundary(history []Turn) int {
	last := -1
	for i, t := range history {
		if t.Role == RoleAssistant && t.Agent == AgentEscalation {
			last = i
		}
	}
	if last < 0 {
		return 0
	}
	return last + 1
}

// lastLocalBoundary returns the index of the first turn after the most recent
// local assistant turn. Returns 0 when there are no local assistant turns.
// Only assistant turns are considered — user turns with Agent==AgentLocal are
// conversation scaffolding and must not shift the boundary.
func lastLocalBoundary(history []Turn) int {
	last := -1
	for i, t := range history {
		if t.Role == RoleAssistant && t.Agent == AgentLocal {
			last = i
		}
	}
	if last < 0 {
		return 0
	}
	return last + 1
}

// brickResultMaxChars is the per-tool-result cap inside a summary brick.
// It used to be a silent 500 chars — enough to keep a claim and lose the
// evidence behind it; truncation now carries an explicit pointer to the full
// result, so the brick can quote more without pretending to be complete.
const brickResultMaxChars = 1500

// renderTurns serialises a slice of turns to text, collapsing consecutive
// identical tool calls and truncating long tool results (with an explicit
// pointer — never a silent cut). Tool activity is rendered from both storage
// shapes: legacy per-call turns (ToolCalls + RoleToolResult) and the trail
// kept on the assistant turn.
func renderTurns(turns []Turn) string {
	var b strings.Builder
	prevToolName := ""
	prevToolCount := 0

	flushTool := func() {
		if prevToolCount > 1 {
			fmt.Fprintf(&b, "  [%d more %s calls collapsed]\n", prevToolCount-1, prevToolName)
		}
		prevToolName = ""
		prevToolCount = 0
	}

	result := func(content string) string {
		if len(content) > brickResultMaxChars {
			return content[:brickResultMaxChars] + "\n... (truncated — full result in the session history)"
		}
		return content
	}

	for _, t := range turns {
		switch t.Role {
		case RoleUser:
			flushTool()
			fmt.Fprintf(&b, "User: %s\n", t.Content)
		case RoleAssistant:
			if len(t.ToolCalls) > 0 {
				// Each Turn contains exactly one tool call in practice.
				tc := t.ToolCalls[0]
				if prevToolName == tc.Name {
					prevToolCount++
				} else {
					flushTool()
					fmt.Fprintf(&b, "[Tool: %s] %s\n", tc.Name, tc.Arguments)
					prevToolName = tc.Name
					prevToolCount = 1
				}
				// Additional tool calls within the same turn (rare).
				for _, tc2 := range t.ToolCalls[1:] {
					if prevToolName == tc2.Name {
						prevToolCount++
					} else {
						flushTool()
						fmt.Fprintf(&b, "[Tool: %s] %s\n", tc2.Name, tc2.Arguments)
						prevToolName = tc2.Name
						prevToolCount = 1
					}
				}
			} else if len(t.Trail) > 0 {
				// Trail-era turn: tool calls and results live on the turn.
				for _, step := range t.Trail {
					for _, c := range step.Calls {
						if prevToolName == c.Name {
							prevToolCount++
						} else {
							flushTool()
							fmt.Fprintf(&b, "[Tool: %s] %s\n", c.Name, c.Args)
							prevToolName = c.Name
							prevToolCount = 1
						}
						if c.Cleared {
							fmt.Fprintf(&b, "[Tool result] (cleared — full result in the session history)\n")
						} else {
							fmt.Fprintf(&b, "[Tool result] %s\n", result(c.Result))
						}
					}
				}
				flushTool()
				if t.Content != "" {
					fmt.Fprintf(&b, "Assistant (%s): %s\n", t.Agent, ansiEscRe.ReplaceAllString(t.Content, ""))
				}
			} else {
				flushTool()
				fmt.Fprintf(&b, "Assistant (%s): %s\n", t.Agent, ansiEscRe.ReplaceAllString(t.Content, ""))
			}
		case RoleToolResult:
			// Don't flush on tool results — they belong to the preceding tool call run.
			fmt.Fprintf(&b, "[Tool result] %s\n", result(t.Content))
		}
	}
	flushTool()
	return b.String()
}

// buildBrick selects turns belonging to agent, applies sanitization, then
// trims from the oldest end until the rendered output is within budgetChars.
func buildBrick(history []Turn, agent Agent, budgetChars int) string {
	// Collect turns for this agent. User turns are shared context, but only
	// include a user turn if it belongs to this agent or has no agent tag (legacy).
	var turns []Turn
	for _, t := range history {
		switch t.Role {
		case RoleUser:
			if t.Agent == "" || t.Agent == agent {
				turns = append(turns, t)
			}
		case RoleAssistant:
			if t.Agent == agent {
				turns = append(turns, t)
			}
		case RoleToolResult:
			// Include tool results only when the preceding assistant turn belongs to this agent.
			if len(turns) > 0 {
				last := turns[len(turns)-1]
				if last.Role == RoleAssistant && last.Agent == agent {
					turns = append(turns, t)
				}
			}
		}
	}
	if len(turns) == 0 {
		return ""
	}
	if budgetChars <= 0 {
		return renderTurns(turns) // no limit
	}
	// Trim from the oldest end until within budget — and say so when it
	// happens: a summary must never silently look complete.
	dropped := 0
	plural := func(n int) string {
		if n == 1 {
			return ""
		}
		return "s"
	}
	for {
		rendered := renderTurns(turns)
		if dropped > 0 {
			rendered = fmt.Sprintf("(earlier activity omitted — %d turn%s)\n", dropped, plural(dropped)) + rendered
		}
		if len(rendered) <= budgetChars {
			return rendered
		}
		if len(turns) <= 1 {
			// Even the newest turn alone is over budget: keep a head+tail of
			// it rather than dropping the turn entirely.
			return textbudget.SummarizeLong(rendered, budgetChars)
		}
		turns = turns[1:]
		dropped++
	}
}

// RebuildSummaryBricks recomputes LastLocalSummary and LastEscalationSummary from
// History. Call after every turn completes. budgetChars is the per-brick limit.
// LastLocalSummary covers local turns since the last escalation turn (+ budget cap).
// LastEscalationSummary covers escalation turns since the last local turn (+ budget cap).
// An empty escalation session (0 tool calls, < 200 chars) does not update LastEscalationSummary.
func (s *Session) RebuildSummaryBricks(budgetChars int) {
	// Local brick: only turns since the last escalation boundary.
	escBoundary := lastEscalationBoundary(s.History)
	s.LastLocalSummary = buildBrick(s.History[escBoundary:], AgentLocal, budgetChars)

	// Escalation brick: only turns since the last local boundary (symmetric with local brick).
	localBoundary := lastLocalBoundary(s.History)
	escalationTurns := s.History[localBoundary:]
	if !emptyEscalationSession(escalationTurns, 200) {
		s.LastEscalationSummary = buildBrick(escalationTurns, AgentEscalation, budgetChars)
	}
}

// EscalationTurnCount returns the number of assistant turns produced by the
// escalation agent in the session history.
func (s *Session) EscalationTurnCount() int {
	count := 0
	for _, t := range s.History {
		if t.Role == RoleAssistant && t.Agent == AgentEscalation {
			count++
		}
	}
	return count
}

// LocalTurnCount returns the number of assistant turns produced by the local
// agent in the session history.
func (s *Session) LocalTurnCount() int {
	count := 0
	for _, t := range s.History {
		if t.Role == RoleAssistant && t.Agent == AgentLocal {
			count++
		}
	}
	return count
}

// LocalUserTurnCount returns the number of user turns attributed to the local
// agent in the session history.
func (s *Session) LocalUserTurnCount() int {
	count := 0
	for _, t := range s.History {
		if t.Role == RoleUser && t.Agent == AgentLocal {
			count++
		}
	}
	return count
}

// UserTurnCount returns the total number of user turns in the session history,
// regardless of which agent handled them. Used to set the repetition baseline
// when the user switches back to the primary agent: sessionToUnifiedMessages
// includes all user turns, so the skip index must match that count.
func (s *Session) UserTurnCount() int {
	count := 0
	for _, t := range s.History {
		if t.Role == RoleUser {
			count++
		}
	}
	return count
}

// LocalOutputBytesSince returns the total byte length of local agent assistant
// turns that occurred after the given turn index (exclusive).
func (s *Session) LocalOutputBytesSince(afterTurnIndex int) int {
	total := 0
	count := 0
	for _, t := range s.History {
		if t.Role == RoleAssistant && t.Agent == AgentLocal {
			if count >= afterTurnIndex {
				total += len(t.Content)
			}
			count++
		}
	}
	return total
}

// EscalationOutputBytesSince returns the total byte length of escalation agent
// assistant turns that occurred after the given turn index (exclusive). Used to
// measure output volume since the last memory instruction injection.
func (s *Session) EscalationOutputBytesSince(afterTurnIndex int) int {
	total := 0
	count := 0
	for _, t := range s.History {
		if t.Role == RoleAssistant && t.Agent == AgentEscalation {
			if count >= afterTurnIndex {
				total += len(t.Content)
			}
			count++
		}
	}
	return total
}

// LocalTurnsSinceLastEscalation returns the number of local-agent assistant turns
// that have occurred after the most recent escalation assistant turn.
// Returns 0 when there is no prior escalation history (ContextModeFirst case).
func (s *Session) LocalTurnsSinceLastEscalation() int {
	// lastEscalationBoundary returns 0 when there are no escalation turns,
	// which would count all turns from the start — guard that case explicitly.
	hasEscalation := false
	for _, t := range s.History {
		if t.Agent == AgentEscalation {
			hasEscalation = true
			break
		}
	}
	if !hasEscalation {
		return 0
	}
	boundary := lastEscalationBoundary(s.History)
	count := 0
	for _, t := range s.History[boundary:] {
		if t.Role == RoleAssistant && t.Agent == AgentLocal {
			count++
		}
	}
	return count
}

// NeedChangedSinceLastEscalation reports whether CurrentNeed was updated after
// the most recent escalation assistant turn. Returns false when no need has been
// set or there is no prior escalation history.
func (s *Session) NeedChangedSinceLastEscalation() bool {
	if s.CurrentNeedSetAt == 0 || !EscalationEverActive(s) {
		return false
	}
	// CurrentNeedSetAt is 1-based (len(History)+1 at write time).
	// Count escalation assistant turns up to that point — if fewer turns had
	// occurred than now, the need was set after the last escalation turn.
	needHistoryPos := s.CurrentNeedSetAt - 1 // convert to 0-based history index
	for i := needHistoryPos; i < len(s.History); i++ {
		if s.History[i].Role == RoleAssistant && s.History[i].Agent == AgentEscalation {
			return false // an escalation turn happened after the need was set
		}
	}
	return true
}

// NeedSupersedesEarlier reports whether CurrentNeed was recorded on a turn that
// had earlier user requests before it — i.e. the goal was (re)declared
// mid-conversation, so those earlier asks are no longer the live one. Unlike
// NeedChangedSinceLastEscalation it needs no escalation history, so it also
// covers primary-only sessions. False for a need declared on the very first
// turn (nothing precedes it) or when no need is set.
func (s *Session) NeedSupersedesEarlier() bool {
	if s.CurrentNeed == "" || s.CurrentNeedSetAt <= 1 {
		return false
	}
	pos := min(s.CurrentNeedSetAt-1, len(s.History)) // CurrentNeedSetAt is 1-based
	for i := 0; i < pos; i++ {
		if s.History[i].Role == RoleUser {
			return true
		}
	}
	return false
}

// RecordNeed sets CurrentNeed. Idempotent: calling with the same text as the current need is a no-op.
//
// CurrentNeedSetAt is stored 1-based as len(History)+1: the need is recorded
// while a turn executes, before that turn's user message reaches History
// (ADR-0038), so len(History) is the 0-based index the switch turn will
// occupy and readers recover it as CurrentNeedSetAt-1. Storing len(History)
// instead read one turn too early — a first-turn need collided with the
// 0 = unset sentinel, and a need recorded right after an escalation answer
// scanned that answer as "after the need".
func (s *Session) RecordNeed(body string) {
	if body == "" || body == s.CurrentNeed {
		return
	}
	s.CurrentNeed = body
	s.CurrentNeedSetAt = len(s.History) + 1
	s.CurrentNeedUpdatedAt = time.Now()
	// The need write is session activity: it refreshes the LastUsed clock the
	// Load gate reads (see store.NeedRestartGrace) — /need and the <milk:need>
	// tags keep "recently used" fresh even between turns.
	s.LastUsed = s.CurrentNeedUpdatedAt
}

// EscalationEverActive reports whether the escalation agent has ever produced a
// turn in this session. Used by non-CLI escalation paths that do not persist an
// EscalationSessionID to distinguish first escalation from a return.
func EscalationEverActive(s *Session) bool {
	for _, t := range s.History {
		if t.Agent == AgentEscalation {
			return true
		}
	}
	return false
}

// PrimaryEverActive reports whether the primary (local) agent has ever
// produced or received a turn in this session — the mirror of
// EscalationEverActive. A session where it returns false is one that started
// pinned to the escalation agent: the conversation is entirely the escalation
// agent's own work, and hand-off framing ("the primary agent has handed off
// this task") must not be asserted over it.
func PrimaryEverActive(s *Session) bool {
	for _, t := range s.History {
		if t.Agent == AgentLocal {
			return true
		}
	}
	return false
}

// LastEscalationBoundary returns the history index of the first turn after the
// most recent escalation assistant turn. Returns 0 when there are no escalation
// turns. Exported for use by non-CLI escalation paths that need to scope history
// to turns since the last escalation boundary.
func LastEscalationBoundary(s *Session) int {
	return lastEscalationBoundary(s.History)
}

// EscalationMostRecent reports whether the escalation agent was the most recently
// active agent — i.e. there is at least one escalation assistant turn after the
// last local assistant turn. Used to decide whether to inject LastEscalationSummary
// into local context (only relevant immediately after returning from escalation).
func EscalationMostRecent(s *Session) bool {
	lastLocal := -1
	lastEsc := -1
	for i, t := range s.History {
		if t.Role != RoleAssistant {
			continue
		}
		if t.Agent == AgentLocal {
			lastLocal = i
		} else if t.Agent == AgentEscalation {
			lastEsc = i
		}
	}
	return lastEsc > lastLocal
}

// AddNotice queues a milk-authored event for the next user turn (see PendingNotices).
func (s *Session) AddNotice(n string) {
	s.PendingNotices = append(s.PendingNotices, n)
}

// AddSteeredInput queues one delivered steering line for the turn-end
// history record (see SteeredPending). Called from the tool-loop drain —
// the running turn's own goroutine, before recordUserTurn runs.
func (s *Session) AddSteeredInput(text string) {
	s.SteeredPending = append(s.SteeredPending, text)
}

func (s *Session) AddTurn(t Turn) {
	t.Timestamp = time.Now()
	s.History = append(s.History, t)
	s.LastUsed = t.Timestamp
	obs.Inc(context.Background(), "github.com/scoutme/milk", "milk.session.turns",
		attribute.String("role", string(t.Role)),
		attribute.String("agent", string(t.Agent)),
	)
	obs.Debug("session turn", "role", t.Role, "agent", t.Agent, "tool_calls", len(t.ToolCalls))
}

// Transition applies a state transition, returning false if the transition is not valid.
func (s *Session) Transition(next State) bool {
	switch s.State {
	case StateRouting:
		return next == StateLocal || next == StateEscalation
	case StateLocal:
		return next == StateEscalation || next == StateRouting
	case StateEscalation:
		return next == StateEscalationWaiting || next == StateRouting
	case StateEscalationWaiting:
		return next == StateEscalation || next == StateRouting
	}
	return false
}

func (s *Session) ForceState(st State) {
	s.State = st
}
