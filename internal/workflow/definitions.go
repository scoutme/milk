package workflow

import (
	"encoding/json"
	"fmt"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/scoutme/milk/internal/workflow/board"
)

// Definition is a workflow described as data (YAML/JSON) rather than a
// hand-written Go type. The interpreter (internal/workflow/interp) walks a
// Definition's Stages to execute a run.
// HasParallelGroup reports whether any stage, at any nesting depth, is a
// parallel_group. Its workers run without live output (see interp's
// execParallelGroup), which the attach view tells the user about.
func (d Definition) HasParallelGroup() bool {
	return stagesHaveParallelGroup(d.Stages)
}

func stagesHaveParallelGroup(stages []Stage) bool {
	for _, s := range stages {
		if s.Kind == StageKindParallelGroup || stagesHaveParallelGroup(s.Body) {
			return true
		}
	}
	return false
}

type Definition struct {
	// Name is the identifier used by /workflow <name> and as the registry key.
	Name string `yaml:"name" json:"name"`
	// Roles lists the role names this definition expects RunConfig.Runners to
	// provide (e.g. "designer", "generator", "evaluator"). Informational —
	// resolution against actual agents happens via ResolveAgentNames before a
	// run starts; this is not itself consulted by the interpreter.
	Roles []string `yaml:"roles" json:"roles"`
	// Vars seeds the template context every stage renders its Prompt against,
	// letting a definition share fixed text (e.g. a common instructions
	// block) across multiple prompts without duplicating it. Stage outputs
	// (via SaveAs) and loop variables are layered on top at render time and
	// take precedence over a same-named entry here.
	Vars map[string]string `yaml:"vars,omitempty" json:"vars,omitempty"`
	// Stages are executed in order. See Stage.Kind for the supported shapes.
	Stages []Stage `yaml:"stages" json:"stages"`
	// Board opts the run into a shared coordination board (issue #197,
	// internal/workflow/board): roles read it as {{.board}}, local-provider
	// roles get the board_get/claim/update/post tools, and mutations are
	// written through to a "<checkpoint>.board.json" sidecar so resume
	// restores live claims. Purely declarative — any workflow can set it;
	// the interpreter never special-cases a definition by name.
	Board bool `yaml:"board,omitempty" json:"board,omitempty"`
}

// Stage is one node in a Definition's stage tree. Kind selects which fields
// apply:
//
//   - "agent_turn": Role, Prompt, SaveAs, and optionally SkipUserCheckpointMarker +
//     OnAnswerPrompt (pause for user input unless the turn's output contains
//     a standalone line matching SkipUserCheckpointMarker — e.g. dev's
//     "NO_QUESTIONS"), and Verdict (parse the turn's output as a workflow
//     verdict and report "break"/"retry" to an enclosing "loop" stage).
//   - "loop": either Over (iterate a declared collection parsed out of the
//     document named by From — e.g. dev's sprint plan) or MaxIterations
//     (bounded retry loop; the last Body stage must set Verdict). Body is run
//     once per iteration.
//   - "user_checkpoint": Prompt (rendered from Vars), pauses for a user
//     answer via RunConfig.AnswersCh, stores the answer under SaveAs.
//   - "parallel_group": like "loop" with Over, but Body runs concurrently
//     per item (bounded by MaxConcurrency) instead of sequentially; per-item
//     failures do not abort siblings. Results aggregate into SaveAs.
//   - "board_seed": populate the shared board (Definition.Board) from the
//     plan document named by From — its Over sections become items
//     (label, depends_on), added idempotently so replay never resets live
//     statuses. Deterministic: no agent turn.
//   - "detached": spawn a SECOND milk instance as a tracked detached OS
//     process and wait for it (ADR-0114). The stage's Detached block carries
//     the child's prompt (rendered from the same template vars), which agent
//     runs it, an optional effort budget and a wall-clock timeout. The child
//     writes its stream-json run to the session state dir's teammates/ inbox
//     and the step's value (SaveAs) is the child's final result text — the
//     same aggregation path every other leaf stage uses. A detached block
//     with no kind also declares this stage (YAML/JSON shorthand).
type Stage struct {
	ID   string `yaml:"id" json:"id"`
	Kind string `yaml:"kind" json:"kind"`

	// agent_turn / user_checkpoint
	Role   string `yaml:"role,omitempty" json:"role,omitempty"`
	Prompt string `yaml:"prompt,omitempty" json:"prompt,omitempty"`
	SaveAs string `yaml:"save_as,omitempty" json:"save_as,omitempty"`
	// SkipUserCheckpointMarker: if set, the turn's output is scanned for a
	// standalone line equal to this marker (case-insensitive). Found → no
	// disambiguation needed, SaveAs gets everything after the marker line.
	// Not found → the whole output is treated as questions for the user:
	// paused via RunConfig.AnswersCh, then OnAnswerPrompt is rendered (with
	// the original output available as Vars["<id>_questions"] and the user's
	// reply as Vars["<id>_answer"]) and run as a second turn on the same
	// role; that turn's output becomes SaveAs.
	SkipUserCheckpointMarker string                 `yaml:"skip_user_checkpoint_marker,omitempty" json:"skip_user_checkpoint_marker,omitempty"`
	OnAnswerPrompt           string                 `yaml:"on_answer_prompt,omitempty" json:"on_answer_prompt,omitempty"`
	Verdict                  map[string]VerdictRule `yaml:"verdict,omitempty" json:"verdict,omitempty"`
	// EmptyOutputFallback substitutes a canned value for this turn's output
	// when it comes back empty/whitespace-only — e.g. a generator that
	// completed entirely via tool calls without writing a closing summary.
	// Only "git_diff" is currently supported (a `git diff --stat`/`git diff`
	// summary of uncommitted changes since HEAD).
	EmptyOutputFallback string `yaml:"empty_output_fallback,omitempty" json:"empty_output_fallback,omitempty"`
	// RunUnlessMarkerIn/RunUnlessContains: an agent_turn stage this pair is
	// set on is skipped entirely (no runner call, no SaveAs) when
	// Vars[RunUnlessMarkerIn] contains a standalone line equal to
	// RunUnlessContains. Used for an optional stage gated on a prior stage's
	// verdict-like output — e.g. swarm's final implementation pass, skipped
	// when the final evaluation reports no issues.
	RunUnlessMarkerIn string `yaml:"run_unless_marker_in,omitempty" json:"run_unless_marker_in,omitempty"`
	RunUnlessContains string `yaml:"run_unless_contains,omitempty" json:"run_unless_contains,omitempty"`
	// UseMemory opts this agent_turn stage into the same percept injection
	// primary/escalation turns get (see cmd/milk's perceptsForAgent). Default
	// false: workflow roles are isolated from memory by design (a fresh
	// scratch session per role, no session-orientation context) — this is a
	// deliberate per-stage escape hatch, not a change to that default. See
	// docs/internal/analysis/prompt-context-management-review.md §8 rec #12.
	UseMemory bool `yaml:"use_memory,omitempty" json:"use_memory,omitempty"`

	// Detached is the body of a "detached" stage (ADR-0114): a delegation
	// contract for a second milk instance spawned as a tracked, detached OS
	// process whose final result feeds this run's normal SaveAs aggregation.
	// Non-nil implies Kind == "detached" (see normalize), so YAML/JSON may
	// either set kind explicitly or just carry the block.
	Detached *DetachedSpec `yaml:"detached,omitempty" json:"detached,omitempty"`

	// loop / parallel_group
	// Over names the declared section label (e.g. "Sprint", parsed out of
	// "## Sprint N" headings) to iterate; From names the Vars entry holding
	// the source document to parse it out of (e.g. "plan"). Mutually
	// exclusive with MaxIterations/MaxIterationsFrom on "loop" — a loop is
	// either bounded by a declared collection (Over) or by an iteration cap
	// (MaxIterations*), not both.
	Over string `yaml:"over,omitempty" json:"over,omitempty"`
	From string `yaml:"from,omitempty" json:"from,omitempty"`
	// MaxIterations is a static bound for a "loop" stage's retry count.
	// MaxIterationsFrom instead names a declared scalar (e.g. "max_passes",
	// parsed out of the From document's "key: N" lines) resolved at runtime;
	// when both are unset the loop falls back to MaxIterations's zero value,
	// which Validate rejects unless Over is set.
	MaxIterations     int    `yaml:"max_iterations,omitempty" json:"max_iterations,omitempty"`
	MaxIterationsFrom string `yaml:"max_iterations_from,omitempty" json:"max_iterations_from,omitempty"`
	// IterationVar names the Vars entry a MaxIterations(From)-bounded loop
	// exposes its current 1-based iteration count as (e.g. "pass"). Unused
	// by Over-bounded loops, which instead derive both an index and a
	// "<label>_section" body var from Over itself (e.g. "sprint"/"sprint_section").
	IterationVar   string `yaml:"iteration_var,omitempty" json:"iteration_var,omitempty"`
	MaxConcurrency int    `yaml:"max_concurrency,omitempty" json:"max_concurrency,omitempty"`
	// SkipIfBoardStatus (parallel_group on a board definition): items whose
	// board status is listed here are not dispatched — they count as resolved
	// for their dependents and keep the result they last produced (the
	// group's SaveAs value from an earlier run of the group). A repeated
	// fan-out (an outer retry loop) therefore re-runs only the items that
	// were reopened, e.g. ["done"].
	SkipIfBoardStatus []string `yaml:"skip_if_board_status,omitempty" json:"skip_if_board_status,omitempty"`
	Body              []Stage  `yaml:"body,omitempty" json:"body,omitempty"`
}

// normalize derives Kind from a present detached block when no kind was
// written, so both spellings reach the same interpreter path:
//
//   - id: teammate
//     detached: {prompt: …}
//
// and the explicit `kind: detached` form behave identically.
func (s *Stage) normalize() {
	if s.Detached != nil && s.Kind == "" {
		s.Kind = StageKindDetached
	}
}

// UnmarshalYAML keeps the detached shorthand working through the registry's
// yaml.Unmarshal: a stage may omit `kind:` when it carries a `detached:`
// block. Decodes into a shadow type to avoid recursing into this method.
func (s *Stage) UnmarshalYAML(value *yaml.Node) error {
	type plain Stage
	var p plain
	if err := value.Decode(&p); err != nil {
		return err
	}
	*s = Stage(p)
	s.normalize()
	return nil
}

// UnmarshalJSON is the JSON twin of UnmarshalYAML (definitions may be .json
// files) — same detached shorthand, same shadow-type trick.
func (s *Stage) UnmarshalJSON(data []byte) error {
	type plain Stage
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	*s = Stage(p)
	s.normalize()
	return nil
}

// VerdictRule maps one ParseVerdict outcome (its map key: "good_to_go",
// "sprint_done", "needs_refinement", or "unknown") to an action.
type VerdictRule struct {
	// Action is "break" (exit the enclosing loop successfully) or "retry"
	// (run the loop body again, subject to the loop's MaxIterations).
	Action string `yaml:"action" json:"action"`
	// Warn marks this outcome as unexpected — the interpreter surfaces a
	// warning to the transcript (mirrors dev.go's VerdictUnknown handling)
	// but still applies Action.
	Warn bool `yaml:"warn,omitempty" json:"warn,omitempty"`
	// BoardStatus, on a stage inside a board definition's parallel_group,
	// sets the current item's board status when this outcome fires (e.g.
	// "todo" on a retry: the item is reopened and its claim released so the
	// retried worker can claim it again — a worker that marked its item done
	// before evaluation would otherwise be refused by its own claim).
	BoardStatus string `yaml:"board_status,omitempty" json:"board_status,omitempty"`
}

const (
	StageKindAgentTurn      = "agent_turn"
	StageKindLoop           = "loop"
	StageKindUserCheckpoint = "user_checkpoint"
	StageKindParallelGroup  = "parallel_group"
	StageKindBoardSeed      = "board_seed"
	StageKindDetached       = "detached"
)

// DetachedSpec is the body of a "detached" stage: the delegation contract
// handed to a second milk instance spawned as a tracked, detached OS process
// (ADR-0114). The child is NOT given a raw string — interp wraps Prompt in
// teammate.BuildPrompt's objective + output-format + boundaries + budget
// contract before exec'ing the child.
type DetachedSpec struct {
	// Prompt is the step's objective, rendered from the workflow's template
	// vars exactly like an agent_turn prompt ({{.task}}, {{.plan}}, …).
	Prompt string `yaml:"prompt" json:"prompt"`
	// Agent optionally names the config-root agent the child runs (passed
	// through as milk --agent). Empty = the child's own configured default.
	Agent string `yaml:"agent,omitempty" json:"agent,omitempty"`
	// BudgetTurns is the child's effort budget: appended to the delegation
	// contract as an explicit stop-after-N instruction (milk's one-shot CLI
	// has no turn-limit flag; the child also inherits the config's existing
	// limits, e.g. max_tool_iterations, and gets --turn-timeout = Timeout).
	BudgetTurns int `yaml:"budget_turns,omitempty" json:"budget_turns,omitempty"`
	// Timeout is the step's wall-clock budget as a Go duration string
	// ("10m", "45s"); empty means DefaultDetachedTimeout. On expiry the
	// parent kills the child's process group and the step fails.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// DefaultDetachedTimeout is the wall-clock budget for a detached stage whose
// spec sets no timeout. Chosen below the one-shot default (--turn-timeout
// 20m) so the step's own kill, not the child's budget, is the backstop.
const DefaultDetachedTimeout = 10 * time.Minute

// TimeoutDuration resolves the stage's wall-clock budget: the declared
// timeout, or DefaultDetachedTimeout when unset. An unparsable value is an
// error — Validate reports it at load time so a live run never dies mid-step
// on a typo.
func (d DetachedSpec) TimeoutDuration() (time.Duration, error) {
	if d.Timeout == "" {
		return DefaultDetachedTimeout, nil
	}
	v, err := time.ParseDuration(d.Timeout)
	if err != nil {
		return 0, fmt.Errorf("invalid detached timeout %q (want a Go duration like \"10m\", \"45s\"): %w", d.Timeout, err)
	}
	if v <= 0 {
		return 0, fmt.Errorf("invalid detached timeout %q: must be > 0", d.Timeout)
	}
	return v, nil
}

// Validate reports structural problems that would otherwise surface as a
// confusing runtime error partway through a live run (e.g. an unknown Kind,
// or a bounded loop whose body never declares a Verdict to break/retry on).
func (d Definition) Validate() error {
	if d.Name == "" {
		return fmt.Errorf("workflow definition: name is required")
	}
	if len(d.Stages) == 0 {
		return fmt.Errorf("workflow definition %q: at least one stage is required", d.Name)
	}
	if err := validateStages(d.Name, d.Stages, validateCtx{board: d.Board}); err != nil {
		return err
	}
	if !d.Board && stagesHaveBoardSeed(d.Stages) {
		return fmt.Errorf("workflow definition %q: board_seed stage requires \"board: true\" on the definition", d.Name)
	}
	return nil
}

// stagesHaveBoardSeed reports whether any stage (or nested body) is a
// board_seed stage.
func stagesHaveBoardSeed(stages []Stage) bool {
	for _, s := range stages {
		if s.Kind == StageKindBoardSeed {
			return true
		}
		if stagesHaveBoardSeed(s.Body) {
			return true
		}
	}
	return false
}

// validateCtx is what a stage's validation needs to know about where it sits.
type validateCtx struct {
	board  bool // the definition has a shared board
	inItem bool // inside a parallel_group body (a current item exists)
}

func validateStages(defName string, stages []Stage, vc validateCtx) error {
	for _, s := range stages {
		if err := s.validate(defName, vc); err != nil {
			return err
		}
	}
	return nil
}

func (s Stage) validate(defName string, vc validateCtx) error {
	if s.ID == "" {
		return fmt.Errorf("workflow definition %q: stage with kind %q missing id", defName, s.Kind)
	}
	for key, rule := range s.Verdict {
		if rule.BoardStatus == "" {
			continue
		}
		switch {
		case !vc.board:
			return fmt.Errorf("workflow definition %q: stage %q verdict %q: board_status requires \"board: true\" on the definition", defName, s.ID, key)
		case !vc.inItem:
			return fmt.Errorf("workflow definition %q: stage %q verdict %q: board_status needs a current item, so the stage must sit inside a parallel_group", defName, s.ID, key)
		case !board.SettableStatus(rule.BoardStatus):
			return fmt.Errorf("workflow definition %q: stage %q verdict %q: board_status %q is not settable (want todo|in_progress|blocked|done)", defName, s.ID, key, rule.BoardStatus)
		}
	}
	if s.Detached != nil && s.Kind != StageKindDetached {
		return fmt.Errorf("workflow definition %q: stage %q: detached block requires kind %q (or no kind at all)", defName, s.ID, StageKindDetached)
	}
	switch s.Kind {
	case StageKindAgentTurn:
		if s.Role == "" {
			return fmt.Errorf("workflow definition %q: stage %q (agent_turn) missing role", defName, s.ID)
		}
		if s.Prompt == "" {
			return fmt.Errorf("workflow definition %q: stage %q (agent_turn) missing prompt", defName, s.ID)
		}
		if (s.RunUnlessMarkerIn == "") != (s.RunUnlessContains == "") {
			return fmt.Errorf("workflow definition %q: stage %q (agent_turn): run_unless_marker_in and run_unless_contains must be set together", defName, s.ID)
		}
		if s.EmptyOutputFallback != "" && s.EmptyOutputFallback != "git_diff" {
			return fmt.Errorf("workflow definition %q: stage %q (agent_turn): unknown empty_output_fallback %q (only \"git_diff\" is supported)", defName, s.ID, s.EmptyOutputFallback)
		}
	case StageKindDetached:
		if s.Detached == nil {
			return fmt.Errorf("workflow definition %q: stage %q (detached) missing detached block", defName, s.ID)
		}
		if s.Detached.Prompt == "" {
			return fmt.Errorf("workflow definition %q: stage %q (detached) missing detached.prompt", defName, s.ID)
		}
		if s.Role != "" {
			return fmt.Errorf("workflow definition %q: stage %q (detached): role is not used — set detached.agent to name the child's agent", defName, s.ID)
		}
		if len(s.Verdict) > 0 {
			return fmt.Errorf("workflow definition %q: stage %q (detached): verdict is not supported on detached stages", defName, s.ID)
		}
		if s.Detached.BudgetTurns < 0 {
			return fmt.Errorf("workflow definition %q: stage %q (detached): budget_turns must be >= 0", defName, s.ID)
		}
		if _, err := s.Detached.TimeoutDuration(); err != nil {
			return fmt.Errorf("workflow definition %q: stage %q (detached): %w", defName, s.ID, err)
		}
	case StageKindUserCheckpoint:
		if s.Prompt == "" {
			return fmt.Errorf("workflow definition %q: stage %q (user_checkpoint) missing prompt", defName, s.ID)
		}
	case StageKindLoop:
		if len(s.Body) == 0 {
			return fmt.Errorf("workflow definition %q: stage %q (loop) has no body", defName, s.ID)
		}
		bounded := s.MaxIterations > 0 || s.MaxIterationsFrom != ""
		if s.Over == "" && !bounded {
			return fmt.Errorf("workflow definition %q: stage %q (loop) needs either over or max_iterations/max_iterations_from", defName, s.ID)
		}
		if s.Over == "" && bounded {
			last := s.Body[len(s.Body)-1]
			if len(last.Verdict) == 0 {
				return fmt.Errorf("workflow definition %q: stage %q (loop, iteration-bounded) requires its last body stage to declare verdict rules", defName, s.ID)
			}
		}
		if err := validateStages(defName, s.Body, vc); err != nil {
			return err
		}
	case StageKindBoardSeed:
		if s.Over == "" || s.From == "" {
			return fmt.Errorf("workflow definition %q: stage %q (board_seed) needs both over and from", defName, s.ID)
		}
	case StageKindParallelGroup:
		if len(s.Body) == 0 {
			return fmt.Errorf("workflow definition %q: stage %q (parallel_group) has no body", defName, s.ID)
		}
		if s.Over == "" {
			return fmt.Errorf("workflow definition %q: stage %q (parallel_group) missing over", defName, s.ID)
		}
		if len(s.SkipIfBoardStatus) > 0 && !vc.board {
			return fmt.Errorf("workflow definition %q: stage %q (parallel_group): skip_if_board_status requires \"board: true\" on the definition", defName, s.ID)
		}
		for _, st := range s.SkipIfBoardStatus {
			if !board.ValidStatus(st) {
				return fmt.Errorf("workflow definition %q: stage %q (parallel_group): unknown board status %q in skip_if_board_status", defName, s.ID, st)
			}
		}
		itemVC := vc
		itemVC.inItem = true
		if err := validateStages(defName, s.Body, itemVC); err != nil {
			return err
		}
	default:
		return fmt.Errorf("workflow definition %q: stage %q has unknown kind %q", defName, s.ID, s.Kind)
	}
	return nil
}
