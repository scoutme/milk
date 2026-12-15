// Package interp is the generic interpreter for workflow.Definition. It walks a
// Definition's Stage tree, so new workflow shapes (see workflow.Definition's
// four stage kinds) can be added as YAML/JSON rather than as Go code.
//
// Checkpoint/resume (see checkpoint.go) persists a flat, positionally-replayed
// trace of completed leaf stages — see TraceEntry's doc for why that's
// sufficient without recording loop iteration numbers. Runner.WithCheckpoint
// opts a run into it; without it, Run behaves exactly as before (nothing
// written, nothing read). cmd/milk's /workflow resume/reconfigure/clear all
// call it (see workflow.CurrentWorkflowID's WorkflowKind). A CLI-supplied
// max_iterations override (Runner.WithMaxIterationsOverride) beats a
// plan-declared value for the "continue with doubled passes?" recovery flow
// after an ExhaustedError.
// Stage.EmptyOutputFallback == "git_diff" provides a git-diff fallback
// when a turn's tool calls produce no closing text summary.
package interp

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/textbudget"
	"github.com/scoutme/milk/internal/workflow"
	"github.com/scoutme/milk/internal/workflow/board"
)

// errString renders an error for a log attribute ("" for nil).
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// ExhaustedError is returned when an iteration-bounded loop stage retries
// MaxIterations times without its body reporting "break". Mirrors dev.go's
// ErrPassesExhausted.
type ExhaustedError struct {
	StageID       string
	MaxIterations int
}

func (e *ExhaustedError) Error() string {
	return fmt.Sprintf("workflow: stage %q exceeded %d iterations without breaking", e.StageID, e.MaxIterations)
}

// ItemResult is one parallel_group body's outcome, aggregated under the
// stage's SaveAs entry.
type ItemResult struct {
	Index  int
	Label  string
	Status string // the body's loop outcome ("break"/""), or "error"
	Output string
	Err    string
}

// Runner adapts a workflow.Definition to the workflow.Workflow interface.
type Runner struct {
	Def              workflow.Definition
	Task             string
	checkpointPath   string            // "" = no checkpointing; see WithCheckpoint
	agentMap         map[string]string // see WithAgentMap
	maxIterOverrides map[string]int    // stage ID -> forced max_iterations; see WithMaxIterationsOverride
	teammateBinary   string            // detached-stage child binary; see WithTeammateBinary
}

// New constructs a Runner for def, seeded with the initial task/prompt.
func New(def workflow.Definition, task string) *Runner {
	return &Runner{Def: def, Task: task}
}

// WithCheckpoint returns a copy of r that persists a checkpoint to path as
// the run progresses (see checkpoint.go), and resumes from it instead of
// starting fresh if path already holds an unfinished, matching checkpoint
// (same definition name and task). Safe to call unconditionally — a fresh
// run with no existing file at path just starts normally and begins
// checkpointing from its first completed stage.
func (r *Runner) WithCheckpoint(path string) *Runner {
	c := *r
	c.checkpointPath = path
	return &c
}

// WithAgentMap attaches role -> resolved agent name, persisted into every
// checkpoint written from this point on so a later resume can rebuild the
// same TurnRunners without re-asking a role-selection wizard. No effect
// unless WithCheckpoint is also used.
func (r *Runner) WithAgentMap(m map[string]string) *Runner {
	c := *r
	c.agentMap = m
	return &c
}

// WithMaxIterationsOverride forces the named "loop" stage's max_iterations
// bound to n for this run, beating both its static MaxIterations and any
// MaxIterationsFrom-resolved plan value. Intended for the "continue with
// doubled passes?" recovery flow after an ExhaustedError: resuming from the
// checkpoint that produced the error, with the override raised, replays every
// already-recorded pass and then — since the loop's bound is now higher —
// proceeds to a genuinely new one instead of immediately re-exhausting.
func (r *Runner) WithMaxIterationsOverride(stageID string, n int) *Runner {
	c := *r
	c.maxIterOverrides = make(map[string]int, len(r.maxIterOverrides)+1)
	maps.Copy(c.maxIterOverrides, r.maxIterOverrides)
	c.maxIterOverrides[stageID] = n
	return &c
}

// WithTeammateBinary points detached stages' spawned milk instance at bin
// instead of resolving the parent's own executable (os.Executable). It
// exists for tests — a fake child script stands in for milk, no model calls
// — and for exotic installs where the running binary is not the one a child
// should exec. Empty (the default) means os.Executable().
func (r *Runner) WithTeammateBinary(bin string) *Runner {
	c := *r
	c.teammateBinary = bin
	return &c
}

func (r *Runner) Name() string { return r.Def.Name }

// Run executes every top-level stage in order, resuming from r.checkpointPath
// when WithCheckpoint was used and a matching unfinished checkpoint exists
// there. See the package doc for what checkpoint/resume does not yet cover.
func (r *Runner) Run(ctx context.Context, cfg workflow.RunConfig) error {
	vars := make(map[string]any, len(r.Def.Vars)+1)
	for k, v := range r.Def.Vars {
		vars[k] = v
	}
	// "task" is reserved for the workflow's overall task description — a
	// loop/parallel_group stage with over: "Task" would overwrite it for the
	// duration of that iteration (label lowercased == "task"). Definitions
	// needing a "Task N" declared-section vocabulary should pick a
	// non-colliding label, e.g. "Item".
	vars["task"] = r.Task

	var trace []TraceEntry
	if r.checkpointPath != "" {
		var err error
		trace, err = loadResumableTrace(r.checkpointPath, r.Def.Name, r.Task)
		if err != nil {
			return err
		}
	}

	var sharedBoard *board.Board
	if r.Def.Board {
		var err error
		sharedBoard, err = loadBoard(r.checkpointPath, trace, r.Def.Stages)
		if err != nil {
			return err
		}
	}
	ec := &execContext{ctx: ctx, cfg: cfg, vars: vars, replay: trace, maxIterOverrides: r.maxIterOverrides, defName: r.Def.Name, active: newActivePathTracker(snapshotRoot(r.Def.Stages)), activePathID: 0, progressSend: cfg.Send, board: sharedBoard, teammateBinary: r.teammateBinary}
	if r.checkpointPath != "" {
		liveTrace := append([]TraceEntry{}, trace...)
		ec.onLeafComplete = func(e TraceEntry) {
			liveTrace = append(liveTrace, e)
			// Best-effort: a failed write here surfaces as a lost checkpoint
			// on the next crash, not a failed turn — the run itself already
			// succeeded and should not be undone by a disk-write hiccup.
			_ = SaveCheckpoint(r.checkpointPath, &Checkpoint{
				DefinitionName: r.Def.Name, Task: r.Task, Trace: liveTrace, AgentMap: r.agentMap,
			})
		}
	}

	runStart := time.Now()
	obs.Info("workflow.run.start", ec.logAttrs("stages", len(r.Def.Stages), "resumed_entries", len(trace), "board", r.Def.Board)...)
	_, err := executeStages(ec, r.Def.Stages)
	if err != nil {
		obs.Warn("workflow.run.error", ec.logAttrs("elapsed_ms", time.Since(runStart).Milliseconds(), "err", err.Error())...)
	} else {
		obs.Info("workflow.run.done", ec.logAttrs("elapsed_ms", time.Since(runStart).Milliseconds())...)
	}
	if err == nil && r.checkpointPath != "" {
		final, loadErr := LoadCheckpoint(r.checkpointPath)
		if loadErr != nil || final == nil {
			final = &Checkpoint{DefinitionName: r.Def.Name, Task: r.Task, AgentMap: r.agentMap}
		}
		final.Done = true
		_ = SaveCheckpoint(r.checkpointPath, final)
	}
	return err
}

// execContext carries the state threaded through one stage-tree walk. vars
// is mutated in place by sequential stages; a parallel_group stage instead
// gives each concurrent body its own copy (see execParallelGroup) since
// concurrent writers to a shared map would race.
type execContext struct {
	ctx  context.Context
	cfg  workflow.RunConfig
	vars map[string]any

	// replay holds trace entries loaded from an existing checkpoint, still
	// to be consumed positionally (see TraceEntry's doc); nil/exhausted once
	// live execution takes over. onLeafComplete, when checkpointing is
	// enabled, is called after each newly-completed leaf stage (not each
	// replayed one — those are already on disk).
	replay         []TraceEntry
	replayIdx      int
	onLeafComplete func(TraceEntry)

	// maxIterOverrides forces a named "loop" stage's max_iterations bound;
	// see Runner.WithMaxIterationsOverride.
	maxIterOverrides map[string]int

	// defName and active back workflow.ProgressMsg reporting (see
	// reportProgress): defName is the Definition's own name (set once in Run),
	// while active stores every currently-active branch. Parallel-group items
	// fork their own branch IDs so a progress snapshot can show multiple workers
	// in flight at once instead of whichever goroutine reported last.
	defName      string
	active       *activePathTracker
	activePathID int

	// board is the run's shared coordination board (Definition.Board);
	// nil for ordinary workflows. Parallel-group items inherit it — it is
	// the one thing fan-out goroutines deliberately SHARE (mutex-protected,
	// internal/workflow/board).
	board *board.Board
	// itemToken names the current parallel_group item ("Item-2") when this
	// context belongs to one; execAgentTurn folds it into the board
	// identity ("worker·Item-2") so claims and findings are attributable.
	itemToken string
	// itemIndex is the current parallel_group item's number (the board item
	// with the same index), 0 outside one.
	itemIndex int

	// progressSend is the Send func used for ProgressMsg reporting. It is
	// always the parent's Send (never nil when the caller supplied one),
	// even for parallel workers whose cfg.Send is nil (streaming suppressed).
	// This decouples progress/role reporting from output streaming so the
	// workflow panel can show which role is active during parallel execution.
	progressSend func(tea.Msg)

	// teammateBinary is the executable detached stages spawn as their child
	// ("" = os.Executable()); see Runner.WithTeammateBinary. Copied onto each
	// parallel_group item's forked execContext so a detached stage inside a
	// fan-out spawns the same binary.
	teammateBinary string
}

type activePathTracker struct {
	// root, when set, prefixes every reported path so the active and
	// completed snapshots share the static stage tree's root (see
	// snapshotRoot).
	root      string
	mu        sync.Mutex
	nextID    int
	paths     map[int][]string
	completed [][]string
}

func newActivePathTracker(root string) *activePathTracker {
	return &activePathTracker{root: root, paths: map[int][]string{0: {}}}
}

// snapshotRootLabel is the synthetic root label the panel's static stage tree
// gives a definition with several top-level stages.
const snapshotRootLabel = "workflow"

// snapshotRoot returns the label every path snapshot of a run over stages is
// rooted at: the synthetic "workflow" container when there are several
// top-level stages (matching the static tree a host builds from the
// definition), none when a single stage is its own root. Without it the
// snapshots took whatever shape their own paths implied — a completed tree
// holding both the designer and the pass loop was rooted "workflow" while the
// active tree, holding only the pass loop, was rooted at the loop — so hosts
// matching by path from the root lost the active branch entirely.
func snapshotRoot(stages []workflow.Stage) string {
	if len(stages) == 1 {
		return ""
	}
	return snapshotRootLabel
}

// pushPath appends a segment to the shared activePaths list.
func (ec *execContext) pushPath(seg string) {
	ec.active.mu.Lock()
	defer ec.active.mu.Unlock()
	ec.active.paths[ec.activePathID] = append(ec.active.paths[ec.activePathID], seg)
}

// popPath removes the last segment from the shared activePaths list.
func (ec *execContext) popPath() {
	ec.active.mu.Lock()
	defer ec.active.mu.Unlock()
	path := ec.active.paths[ec.activePathID]
	if len(path) == 0 {
		return
	}
	ec.active.paths[ec.activePathID] = path[:len(path)-1]
}

func (ec *execContext) forkActivePath() int {
	ec.active.mu.Lock()
	defer ec.active.mu.Unlock()
	ec.active.nextID++
	id := ec.active.nextID
	parent := ec.active.paths[ec.activePathID]
	ec.active.paths[id] = append([]string{}, parent...)
	return id
}

func (ec *execContext) removeActivePath() {
	ec.active.mu.Lock()
	delete(ec.active.paths, ec.activePathID)
	ec.active.mu.Unlock()
}

func (ec *execContext) completeActivePath() {
	ec.active.mu.Lock()
	defer ec.active.mu.Unlock()
	path := ec.active.paths[ec.activePathID]
	if len(path) == 0 {
		return
	}
	// Store the full path so pathSnapshotFromPaths builds a completed tree
	// that mirrors the static StageTree structure, enabling correct ✓ overlay
	// at each depth level during rendering.
	ec.active.completed = append(ec.active.completed, append([]string{}, path...))
}

func (ec *execContext) activePathSnapshot() [][]string {
	ec.active.mu.Lock()
	defer ec.active.mu.Unlock()
	ids := make([]int, 0, len(ec.active.paths))
	for id := range ec.active.paths {
		ids = append(ids, id)
	}
	sort.Ints(ids)
	paths := make([][]string, 0, len(ids))
	for _, id := range ids {
		path := ec.active.paths[id]
		if len(path) == 0 {
			continue
		}
		paths = append(paths, append([]string{}, path...))
	}
	return paths
}

func (ec *execContext) completedPathSnapshot() [][]string {
	ec.active.mu.Lock()
	defer ec.active.mu.Unlock()
	paths := make([][]string, 0, len(ec.active.completed))
	for _, path := range ec.active.completed {
		if len(path) == 0 {
			continue
		}
		paths = append(paths, append([]string{}, path...))
	}
	return paths
}

// buildPathTree constructs a PathSnapshot from the current activePaths.
// Concurrent siblings under a parallel group each form their own branch.
func (ec *execContext) buildPathTree() *workflow.PathSnapshot {
	return pathSnapshotFromPaths(ec.active.root, ec.activePathSnapshot())
}

func (ec *execContext) buildCompletedPathTree() *workflow.PathSnapshot {
	return pathSnapshotFromPaths(ec.active.root, ec.completedPathSnapshot())
}

func pathSnapshotFromPaths(rootLabel string, paths [][]string) *workflow.PathSnapshot {
	if len(paths) == 0 {
		return nil
	}
	var root *workflow.StageNode
	for _, path := range paths {
		if rootLabel != "" {
			path = append([]string{rootLabel}, path...)
		}
		root = insertPath(root, path)
	}
	return &workflow.PathSnapshot{Root: root}
}

func insertPath(root *workflow.StageNode, path []string) *workflow.StageNode {
	if len(path) == 0 {
		return root
	}
	if root == nil {
		root = &workflow.StageNode{Label: path[0]}
		path = path[1:]
	} else if root.Label != path[0] {
		// Only wrap when the root is a real stage (not the synthetic
		// "workflow" container) AND no existing child matches path[0].
		// Without this check, merging paths that share a common prefix
		// (e.g. sprint_loop[1]/pass_loop[1]/generator followed by
		// sprint_loop[1]/pass_loop[1]) would nest redundant "workflow"
		// wrapper nodes, producing wrong depths and duplicated entries.
		needsWrap := root.Label != "workflow"
		if needsWrap {
			for _, child := range root.Children {
				if child.Label == path[0] {
					needsWrap = false
					break
				}
			}
		}
		if needsWrap {
			root = &workflow.StageNode{Label: "workflow", Children: []*workflow.StageNode{root}}
		}
	} else {
		path = path[1:]
	}
	cur := root
	for _, seg := range path {
		var child *workflow.StageNode
		for _, existing := range cur.Children {
			if existing.Label == seg {
				child = existing
				break
			}
		}
		if child == nil {
			child = &workflow.StageNode{Label: seg}
			cur.Children = append(cur.Children, child)
		}
		cur = child
	}
	return root
}

// logAttrs are the attributes every workflow log line carries: the
// definition, the parallel_group item this context belongs to (if any) and any
// extra key/values.
func (ec *execContext) logAttrs(kv ...any) []any {
	attrs := []any{"workflow", ec.defName}
	if ec.itemToken != "" {
		attrs = append(attrs, "item", ec.itemToken)
	}
	return append(attrs, kv...)
}

// reportProgress sends a workflow.ProgressMsg reflecting the current
// activePaths tree and the role about to run (or "" if none — e.g. a
// user_checkpoint pause, or a parallel_group announcing its own start).
// No-op if the caller supplied no Send func. Uses progressSend (not
// cfg.Send) so parallel workers — whose cfg.Send is nil to suppress
// streaming — can still report their role to the workflow panel.
func (ec *execContext) reportProgress(role string) {
	if ec.progressSend == nil {
		return
	}
	task, _ := ec.vars["task"].(string)
	obs.Debug("workflow.progress", ec.logAttrs("role", role, "active_paths", len(ec.activePathSnapshot()), "completed_paths", len(ec.completedPathSnapshot()))...)
	ec.progressSend(workflow.ProgressMsg{
		WorkflowName:   ec.defName,
		Task:           task,
		WorkflowID:     ec.cfg.WorkflowID,
		ActivePaths:    ec.buildPathTree(),
		CompletedPaths: ec.buildCompletedPathTree(),
		Role:           role,
	})
}

// nextReplay returns the next unconsumed trace entry, if any.
func (ec *execContext) nextReplay() (TraceEntry, bool) {
	if ec.replayIdx >= len(ec.replay) {
		return TraceEntry{}, false
	}
	e := ec.replay[ec.replayIdx]
	ec.replayIdx++
	return e, true
}

// tryReplay checks whether the next unconsumed trace entry belongs to s. If
// so, it restores the value it recorded (SaveAs) and returns (outcome, true,
// nil) without any live work. ok is false when there is nothing left to
// replay — the caller should proceed with live execution. A non-nil err
// means the next entry exists but names a different stage: the Definition
// was very likely edited since this checkpoint was written, so resuming
// positionally is no longer trustworthy.
func tryReplay(ec *execContext, s workflow.Stage) (outcome string, ok bool, err error) {
	entry, has := ec.nextReplay()
	if !has {
		return "", false, nil
	}
	if entry.StageID != s.ID {
		return "", true, fmt.Errorf(
			"workflow: checkpoint mismatch: expected stage %q to complete next, found %q — was the workflow definition edited since this checkpoint was saved?",
			entry.StageID, s.ID)
	}
	if entry.SaveAs != "" {
		ec.vars[entry.SaveAs] = entry.Value
	}
	return entry.Outcome, true, nil
}

// recordLeaf reports a newly (live-)completed leaf stage to the checkpoint,
// if one is configured. No-op when checkpointing is disabled.
func (ec *execContext) recordLeaf(e TraceEntry) {
	if ec.onLeafComplete != nil {
		ec.onLeafComplete(e)
	}
}

// executeStages runs stages in order, returning the last verdict-bearing
// stage's outcome ("break"/"retry"/"") — a loop stage above consumes that to
// decide whether to continue or stop; a non-loop caller ignores it.
func executeStages(ec *execContext, stages []workflow.Stage) (string, error) {
	outcome := ""
	for _, s := range stages {
		o, err := executeStage(ec, s)
		if err != nil {
			return "", err
		}
		if o != "" {
			outcome = o
		}
	}
	return outcome, nil
}

func executeStage(ec *execContext, s workflow.Stage) (string, error) {
	switch s.Kind {
	case workflow.StageKindAgentTurn:
		return execAgentTurn(ec, s)
	case workflow.StageKindLoop:
		return execLoop(ec, s)
	case workflow.StageKindUserCheckpoint:
		return "", execUserCheckpoint(ec, s)
	case workflow.StageKindParallelGroup:
		return "", execParallelGroup(ec, s)
	case workflow.StageKindBoardSeed:
		return "", execBoardSeed(ec, s)
	case workflow.StageKindDetached:
		return execDetached(ec, s)
	default:
		return "", fmt.Errorf("workflow: stage %q: unknown kind %q", s.ID, s.Kind)
	}
}

var markerLineRE = func(marker string) *regexp.Regexp {
	return regexp.MustCompile(`(?mi)^[ \t]*` + regexp.QuoteMeta(marker) + `[ \t]*$`)
}

// isTerminatedTurn reports whether the agent's output indicates a turn that
// was forcibly terminated by the agent's loop detection (empty completions,
// duplicate tool calls, reasoning n-gram repetition). These turns produce
// bracketed diagnostic messages instead of a normal response with a verdict
// keyword, causing ParseVerdict to return "unknown" and the workflow to retry
// blindly — often hitting the same loop again.
func isTerminatedTurn(out string) bool {
	s := strings.ToLower(out)
	return strings.Contains(s, "[turn terminated") ||
		strings.Contains(s, "turn ended without a final summary")
}

// isBudgetExhaustedTurn reports whether the agent's output indicates the
// turn ran out of tool-call iteration budget without producing a final
// response — distinct from isTerminatedTurn's loop-detector-kill signal
// (internal/agent/local's iterationBudgetExhaustedMarker). A budget-
// exhausted step may simply have needed more iterations; it is not
// necessarily evidence of a stuck loop, so it's given its own outcome
// instead of being silently lumped in with a genuine loop-detector kill —
// see docs/internal/analysis/prompt-context-management-review.md §8 rec #10. Checked before
// isTerminatedTurn, since the budget-exhausted fallback text also happens
// to contain "turn ended without a final summary" and would otherwise match
// the generic check too.
func isBudgetExhaustedTurn(out string) bool {
	return strings.Contains(out, "[budget exhausted:")
}

// maxRenderedPromptChars is the hard cap for a fully rendered prompt after
// template expansion. Prompts exceeding this are truncated head+tail. This
// catches cases where multiple moderate-sized template variables combine into
// an oversized prompt. The value is chosen to fit comfortably within a 128K
// token context window (~30K chars ≈ ~15K tokens), leaving ample room for
// the agent's tool-call loop.
const maxRenderedPromptChars = 30000

// turnRecoveryPrompt is prepended to the original prompt when retrying a
// terminated turn. It tells the agent that its previous attempt was killed
// for looping and instructs it to take a different, more concise approach.
const turnRecoveryPrompt = `<system-reminder>
CRITICAL: Your previous attempt at this task was terminated because you got stuck
in a repetition loop (reading the same files or repeating the same reasoning).
You MUST NOT repeat the same approach. Instead:
1. Do NOT re-read files you already examined — work from what you know.
2. Be concise. Write code directly instead of analyzing at length.
3. If you are unsure what to do, state your blocker briefly and stop.
4. End your response with a verdict line (good_to_go, needs_refinement, or sprint_done).
</system-reminder>

`

func execAgentTurn(ec *execContext, s workflow.Stage) (string, error) {
	if outcome, ok, err := tryReplay(ec, s); ok {
		return outcome, err
	}

	if s.RunUnlessContains != "" {
		gate, _ := ec.vars[s.RunUnlessMarkerIn].(string)
		if markerLineRE(s.RunUnlessContains).FindStringIndex(gate) != nil {
			ec.recordLeaf(TraceEntry{StageID: s.ID})
			return "", nil
		}
	}

	runner, ok := ec.cfg.Runners[s.Role]
	if !ok {
		return "", fmt.Errorf("workflow: no runner for role %q (stage %q)", s.Role, s.ID)
	}
	ec.pushPath(s.ID)
	defer ec.popPath()
	ec.reportProgress(s.Role)

	// Context growth management: truncate large template variables before
	// rendering the prompt. This prevents massive spec documents (e.g. a
	// 2000-line plan) from filling the agent's context window and causing
	// repetition loops. Each variable is capped at sectionCharBudget
	// (~12K chars); the tail is preserved since verdict instructions
	// typically live at the end of the document.
	truncatedVars := truncateLargeVarsWithBudget(ec.vars)
	// Fresh per stage (fresh map from the truncator — the key never leaks
	// into ec.vars): {{.board}} always shows the LIVE board at this stage's
	// start (findings posted mid-fan-out reach the next stage's prompt),
	// and board-less runs still bind the key to "" instead of the template
	// engine's "<no value>".
	if ec.board != nil {
		truncatedVars["board"] = ec.board.Render()
	} else {
		truncatedVars["board"] = ""
	}
	prompt, err := renderTemplate(s.ID+".prompt", s.Prompt, truncatedVars)
	if err != nil {
		return "", fmt.Errorf("workflow: stage %q: %w", s.ID, err)
	}
	// Also cap the total rendered prompt to prevent combinatorial bloat
	// from multiple moderate-sized variables.
	prompt = truncatePromptSections(prompt, maxRenderedPromptChars)
	if mar, ok := runner.(workflow.MemoryAwareTurnRunner); ok {
		mar.SetUseMemoryForNextCall(s.UseMemory)
	}
	// Board runs carry the shared board (and who is acting) on the turn's
	// ctx: local-agent schemas gate board_* tool registration on it and the
	// handlers read it back — context values flow through the runner and
	// the tool loop's derived contexts untouched.
	turnCtx := workflow.WithTurnRole(ec.ctx, s.Role)
	if ec.board != nil {
		identity := s.Role
		if ec.itemToken != "" {
			identity = s.Role + "\u00b7" + ec.itemToken
		}
		turnCtx = board.WithIdentity(board.With(turnCtx, ec.board), identity)
	}
	turnStart := time.Now()
	obs.Debug("workflow.stage.start", ec.logAttrs("stage", s.ID, "role", s.Role, "runner", runner.Name(), "prompt_chars", len(prompt))...)
	out, err := workflow.TurnWithPolicy(turnCtx, runner, prompt, ec.cfg.Send, ec.cfg.PolicyFor(runner.Name()))
	if err != nil {
		obs.Warn("workflow.stage.error", ec.logAttrs("stage", s.ID, "role", s.Role, "elapsed_ms", time.Since(turnStart).Milliseconds(), "err", err.Error())...)
		return "", fmt.Errorf("workflow: stage %q: %w", s.ID, err)
	}
	obs.Debug("workflow.stage.done", ec.logAttrs("stage", s.ID, "role", s.Role, "elapsed_ms", time.Since(turnStart).Milliseconds(), "output_chars", len(out))...)

	// Budget exhaustion (checked first — see isBudgetExhaustedTurn's doc
	// comment for why it must precede isTerminatedTurn): the step simply
	// ran out of tool-call iterations, which is not necessarily a stuck
	// loop. Still advances the workflow with the partial output (an actual
	// retry-with-larger-budget is a natural follow-up, not implemented
	// here), but with its own distinct log message and trace outcome so it
	// isn't reported to the user as "terminated by loop detection."
	if isBudgetExhaustedTurn(out) {
		if ec.cfg.Send != nil {
			ec.cfg.Send(workflow.WorkflowChunkMsg{Text: fmt.Sprintf(
				"\n[stage %q ran out of tool-call iteration budget (not flagged as a loop) — advancing workflow with partial output]\n", s.ID)})
		}
		if s.SaveAs != "" {
			ec.vars[s.SaveAs] = out
		}
		ec.completeActivePath()
		ec.reportProgress("")
		ec.recordLeaf(TraceEntry{StageID: s.ID, SaveAs: s.SaveAs, Value: out, Outcome: "break_budget_exhausted"})
		return "break", nil
	}

	// Automatic recovery for terminated turns: when the agent's loop
	// detection kills a turn (empty completions, duplicate tool calls,
	// reasoning n-gram repetition), the output is a bracketed diagnostic
	// message with no verdict keyword. Instead of letting ParseVerdict
	// return "unknown" and retrying blindly (which hits the same loop),
	// treat the terminated turn as a "break" — the workflow moves on
	// with whatever partial output exists. This prevents the workflow
	// from getting stuck in a cycle of terminated turns.
	if isTerminatedTurn(out) {
		if ec.cfg.Send != nil {
			ec.cfg.Send(workflow.WorkflowChunkMsg{Text: fmt.Sprintf(
				"\n[turn at stage %q was terminated by loop detection — advancing workflow with partial output]\n", s.ID)})
		}
		// Save the partial output so downstream stages can work with it.
		if s.SaveAs != "" {
			ec.vars[s.SaveAs] = out
		}
		ec.completeActivePath()
		ec.reportProgress("")
		ec.recordLeaf(TraceEntry{StageID: s.ID, SaveAs: s.SaveAs, Value: out, Outcome: "break"})
		return "break", nil
	}

	if s.EmptyOutputFallback == "git_diff" && strings.TrimSpace(out) == "" {
		out = gitDiffSummary()
	}

	if s.SkipUserCheckpointMarker != "" {
		out, err = resolveUserCheckpointDance(ec, s, runner, out)
		if err != nil {
			return "", err
		}
	}

	if s.SaveAs != "" {
		// Saved whole: a later stage may parse it structurally (parallel_group
		// splits a plan into "## Item N" sections), and head+tail truncation
		// would drop whole sections from the middle. Prompt injection stays
		// bounded because execAgentTurn truncates each variable at render time.
		ec.vars[s.SaveAs] = out
	}

	if len(s.Verdict) == 0 {
		ec.completeActivePath()
		ec.reportProgress("")
		ec.recordLeaf(TraceEntry{StageID: s.ID, SaveAs: s.SaveAs, Value: out})
		return "", nil
	}
	// The stage's own declared keys win (custom verdict words — team's
	// all_done / more_work, issue #197); the three historical keywords stay
	// a fallback so a stage that never declared what it saw still fails the
	// way it always did ("no verdict rule for good_to_go").
	key := workflow.ParseVerdictKey(out, s.Verdict)
	if key == "" {
		if v := workflow.ParseVerdict(out); v.String() != "unknown" {
			key = v.String()
		} else {
			key = "unknown"
		}
	}
	rule, ok := s.Verdict[key]
	if !ok {
		return "", fmt.Errorf("workflow: stage %q: no verdict rule for %q", s.ID, key)
	}
	if rule.Warn && ec.cfg.Send != nil {
		ec.cfg.Send(workflow.WorkflowChunkMsg{Text: fmt.Sprintf(
			"\n[warning: unexpected verdict %q at stage %q, treating as %q]\n", key, s.ID, rule.Action)})
	}
	reopenBoardItem(ec, s, key, rule)
	ec.completeActivePath()
	ec.reportProgress("")
	ec.recordLeaf(TraceEntry{StageID: s.ID, SaveAs: s.SaveAs, Value: out, Outcome: rule.Action})
	return rule.Action, nil
}

// reopenBoardItem applies a verdict rule's BoardStatus to the current
// parallel_group item's board entry (Definition validation guarantees the
// rule only sits inside such a body of a board definition). Writing "todo"
// releases the claim, which is what lets a retried worker claim its own
// item again after marking it done before evaluation.
func reopenBoardItem(ec *execContext, s workflow.Stage, key string, rule workflow.VerdictRule) {
	if rule.BoardStatus == "" || ec.board == nil || ec.itemIndex == 0 {
		return
	}
	if _, err := ec.board.Update(ec.itemIndex, rule.BoardStatus, ""); err != nil {
		obs.Warn("workflow.board.update_failed", ec.logAttrs("stage", s.ID, "verdict", key, "status", rule.BoardStatus, "err", err.Error())...)
		return
	}
	obs.Info("workflow.board.item_status", ec.logAttrs("stage", s.ID, "verdict", key, "item_index", ec.itemIndex, "status", rule.BoardStatus)...)
}

// resolveUserCheckpointDance implements the SkipUserCheckpointMarker /
// OnAnswerPrompt behavior documented on workflow.Stage: if out contains a
// standalone marker line, everything after it is the final output; otherwise
// out is treated as disambiguating questions, paused for a user answer via
// cfg.AnswersCh, then re-run as a second turn on the same role.
func resolveUserCheckpointDance(ec *execContext, s workflow.Stage, runner workflow.TurnRunner, out string) (string, error) {
	re := markerLineRE(s.SkipUserCheckpointMarker)
	if loc := re.FindStringIndex(out); loc != nil {
		return strings.TrimSpace(out[loc[1]:]), nil
	}

	if ec.cfg.Send == nil || ec.cfg.AnswersCh == nil {
		return "", fmt.Errorf("workflow: stage %q: produced disambiguation questions but no interactive channel is available to answer them", s.ID)
	}

	ec.vars[s.ID+"_questions"] = out
	ec.cfg.Send(workflow.WorkflowQuestionsMsg{Questions: out, AnswersCh: ec.cfg.AnswersCh})
	select {
	case answer := <-ec.cfg.AnswersCh:
		ec.vars[s.ID+"_answer"] = answer
	case <-ec.ctx.Done():
		return "", ec.ctx.Err()
	}

	finalPrompt, err := renderTemplate(s.ID+".on_answer_prompt", s.OnAnswerPrompt, ec.vars)
	if err != nil {
		return "", fmt.Errorf("workflow: stage %q: %w", s.ID, err)
	}
	if mar, ok := runner.(workflow.MemoryAwareTurnRunner); ok {
		mar.SetUseMemoryForNextCall(s.UseMemory)
	}
	final, err := workflow.TurnWithPolicy(ec.ctx, runner, finalPrompt, ec.cfg.Send, ec.cfg.PolicyFor(runner.Name()))
	if err != nil {
		return "", fmt.Errorf("workflow: stage %q (finalize): %w", s.ID, err)
	}
	return final, nil
}

func execUserCheckpoint(ec *execContext, s workflow.Stage) error {
	if _, ok, err := tryReplay(ec, s); ok {
		return err
	}

	if ec.cfg.Send == nil || ec.cfg.AnswersCh == nil {
		return fmt.Errorf("workflow: stage %q (user_checkpoint): no interactive channel available", s.ID)
	}
	ec.reportProgress("") // WorkflowQuestionsMsg's handler sets its own "waiting" role text
	prompt, err := renderTemplate(s.ID+".prompt", s.Prompt, ec.vars)
	if err != nil {
		return fmt.Errorf("workflow: stage %q: %w", s.ID, err)
	}
	ec.cfg.Send(workflow.WorkflowQuestionsMsg{Questions: prompt, AnswersCh: ec.cfg.AnswersCh})
	select {
	case answer := <-ec.cfg.AnswersCh:
		if s.SaveAs != "" {
			ec.vars[s.SaveAs] = answer
		}
		ec.recordLeaf(TraceEntry{StageID: s.ID, SaveAs: s.SaveAs, Value: answer})
		return nil
	case <-ec.ctx.Done():
		return ec.ctx.Err()
	}
}

// execLoop runs s (either an Over-bounded or iteration-bounded loop) and
// returns the outcome of the last stage executed in its final iteration/
// section (e.g. "break", "retry", or "" for a body with no verdict-bearing
// stage) — the same outcome executeStages already returns for a plain
// sequence, so a loop-kind stage composes into a parent sequence or
// parallel_group item exactly like any other stage, rather than always
// reporting "" regardless of what actually happened inside it.
func execLoop(ec *execContext, s workflow.Stage) (string, error) {
	if s.Over != "" {
		return execOverLoop(ec, s)
	}
	return execBoundedLoop(ec, s)
}

// execOverLoop runs Body once per declared section named by Over (parsed out
// of Vars[From]), exposing the current section as "<label>" (its 1-based
// declared index) and "<label>_section" (its body text). Falls back to a
// single empty-body iteration when no matching sections are found, mirroring
// dev.go's "assume one sprint" fallback when the designer's plan doesn't
// declare any.
func execOverLoop(ec *execContext, s workflow.Stage) (string, error) {
	doc, _ := ec.vars[s.From].(string)
	decls := ParseDeclarations(doc)
	sections := decls.SectionsFor(s.Over)
	if len(sections) == 0 {
		sections = []Section{{Label: s.Over, Index: 1}}
	}
	label := strings.ToLower(s.Over)
	// Push a parent path segment so that individual iterations appear as
	// dynamic children in the progress tree (sprint_loop[1], sprint_loop[2],
	// … under sprint_loop). Without this, the panel's matchingActiveNode
	// collapses all iterations into the single static sprint_loop node and
	// only the current/last sprint is visible.
	ec.pushPath(s.ID)
	ec.reportProgress("")
	defer ec.popPath()
	outcome := ""
	for _, sec := range sections {
		ec.vars[label] = sec.Index
		ec.vars[label+"_section"] = sec.Body
		ec.pushPath(fmt.Sprintf("%s[%d]", s.ID, sec.Index))
		var err error
		outcome, err = executeStages(ec, s.Body)
		ec.completeActivePath()
		ec.reportProgress("")
		ec.popPath()
		if err != nil {
			return "", err
		}
	}
	return outcome, nil
}

// execBoundedLoop runs Body up to MaxIterations times (or the value named by
// MaxIterationsFrom, resolved from Vars[From]), exposing the current 1-based
// iteration as IterationVar. Body's reported outcome after each iteration —
// "break" (or no verdict-bearing stage at all) stops the loop successfully;
// "retry" runs it again, subject to the bound.
func execBoundedLoop(ec *execContext, s workflow.Stage) (string, error) {
	maxIter := s.MaxIterations
	if s.MaxIterationsFrom != "" {
		doc, _ := ec.vars[s.From].(string)
		decls := ParseDeclarations(doc)
		if n, ok := decls.Scalars[strings.ToLower(s.MaxIterationsFrom)]; ok && n > 0 {
			maxIter = n
		}
	}
	if override, ok := ec.maxIterOverrides[s.ID]; ok && override > 0 {
		maxIter = override
	}
	if maxIter <= 0 {
		maxIter = 1
	}
	if s.MaxIterationsFrom != "" {
		ec.vars[strings.ToLower(s.MaxIterationsFrom)] = maxIter
	}
	for iter := 1; iter <= maxIter; iter++ {
		if s.IterationVar != "" {
			ec.vars[s.IterationVar] = iter
		}
		ec.pushPath(fmt.Sprintf("%s[%d]", s.ID, iter))
		obs.Debug("workflow.loop.iteration", ec.logAttrs("stage", s.ID, "iteration", iter, "of", maxIter)...)
		outcome, err := executeStages(ec, s.Body)
		ec.completeActivePath()
		ec.reportProgress("")
		ec.popPath()
		obs.Debug("workflow.loop.outcome", ec.logAttrs("stage", s.ID, "iteration", iter, "of", maxIter, "outcome", outcome, "err", errString(err))...)
		if err != nil {
			return "", err
		}
		switch outcome {
		case "break", "":
			return outcome, nil
		case "retry":
			if iter == maxIter {
				return "", &ExhaustedError{StageID: s.ID, MaxIterations: maxIter}
			}
		default:
			return "", fmt.Errorf("workflow: stage %q: unknown loop outcome %q", s.ID, outcome)
		}
	}
	return "", nil
}

// execParallelGroup runs Body once per declared section named by Over,
// concurrently (bounded by MaxConcurrency) and giving each a private copy of
// Vars — concurrent writers to a shared map would race, and each item's
// intermediate SaveAs values (e.g. a per-item "worker_output") are
// meaningless to its siblings.
//
// Scheduling is dependency-driven per item: an item with a DependsOn
// declaration starts the moment every item it depends on has finished (not
// when a whole "wave" has), so a slow sibling never holds back an unrelated
// dependent. A dependency cycle or a reference to a missing item is reported
// as an error up front (computeWaves) rather than deadlocking. One item's
// error does not cancel the others or stop its dependents from starting.
//
// SkipIfBoardStatus (board definitions) leaves out the items whose board
// status is listed: they are not dispatched, count as finished for their
// dependents, and keep the result a previous run of this group stored under
// SaveAs — so a repeated fan-out (an outer retry loop) re-runs only the
// reopened items yet the aggregate still describes every item. Results
// aggregate into Vars[SaveAs] as []ItemResult in declaration order.
func execParallelGroup(ec *execContext, s workflow.Stage) error {
	if _, ok, err := tryReplay(ec, s); ok {
		return err
	}

	doc, _ := ec.vars[s.From].(string)
	decls := ParseDeclarations(doc)
	sections := decls.SectionsFor(s.Over)
	if len(sections) == 0 {
		if ec.cfg.Send != nil {
			ec.cfg.Send(workflow.WorkflowChunkMsg{Text: fmt.Sprintf(
				"\n[warning: parallel_group %q found no %q sections in the source document — skipping fanout]\n", s.ID, s.Over)})
		}
		ec.recordLeaf(TraceEntry{StageID: s.ID})
		return nil
	}
	if _, err := computeWaves(sections); err != nil {
		return fmt.Errorf("workflow: stage %q: %w", s.ID, err)
	}
	ec.pushPath(fmt.Sprintf("%s (%d items)", s.ID, len(sections)))
	ec.reportProgress("")
	defer ec.popPath()
	maxConcurrency := s.MaxConcurrency
	if maxConcurrency <= 0 {
		maxConcurrency = 1
	}
	label := strings.ToLower(s.Over)
	results := make([]ItemResult, len(sections))
	posByIndex := make(map[int]int, len(sections))
	for i, sec := range sections {
		posByIndex[sec.Index] = i
	}

	// Workers run without live output (below), so say so, and report each
	// item's start and finish as whole lines (never interleaved mid-line).
	note := func(format string, args ...any) {
		if ec.cfg.Send != nil {
			ec.cfg.Send(workflow.WorkflowChunkMsg{Text: fmt.Sprintf(format, args...)})
		}
	}

	finished := make(map[int]bool, len(sections)) // items resolved for their dependents
	var pending []Section
	var skipped []int
	prev := previousItemResults(ec.vars[s.SaveAs])
	for i, sec := range sections {
		if status, skip := skipForBoardStatus(ec, s, sec.Index); skip {
			finished[sec.Index] = true
			skipped = append(skipped, sec.Index)
			r, ok := prev[sec.Index]
			if !ok {
				r = ItemResult{Index: sec.Index, Label: sec.Label, Status: "skipped (board: " + status + ")"}
			}
			results[i] = r
			continue
		}
		pending = append(pending, sec)
	}
	note("\n[%s: %d %ss, up to %d at a time — workers run without live output]\n", s.ID, len(pending), label, maxConcurrency)
	if len(skipped) > 0 {
		note("[%s: skipping %s %v — already settled on the board]\n", s.ID, label, skipped)
	}
	obs.Info("workflow.fanout.start", ec.logAttrs("stage", s.ID, "items", len(sections), "dispatch", len(pending), "skipped", fmt.Sprint(skipped), "max_concurrency", maxConcurrency)...)

	runItem := func(sec Section) {
		itemVars := make(map[string]any, len(ec.vars)+2)
		maps.Copy(itemVars, ec.vars)
		itemVars[label] = sec.Index
		itemVars[label+"_section"] = sec.Body

		// Suppress live streaming for parallel workers: concurrent
		// WorkflowChunkMsg writes interleave in the workflow's live
		// buffer, producing garbled output. Each worker runs silently;
		// the workflow panel still tracks progress via activePathTracker.
		workerCfg := ec.cfg
		workerCfg.Send = nil
		// Issue #297: items run as concurrent goroutines over a
		// map-cloned RunConfig — the SAME runner values. Give each
		// item its own adapter where the runner supports cloning,
		// so per-call/session state (session ID, nonce, one-shot
		// flags) is never shared between goroutines. Non-cloneable
		// runners keep the previous shared-instance behavior.
		itemRunners := make(map[string]workflow.TurnRunner, len(ec.cfg.Runners))
		for role, rn := range ec.cfg.Runners {
			if c, ok := rn.(workflow.CloneableTurnRunner); ok {
				itemRunners[role] = c.CloneTurnRunner()
			} else {
				itemRunners[role] = rn
			}
		}
		workerCfg.Runners = itemRunners
		itemEC := &execContext{
			ctx: ec.ctx, cfg: workerCfg, vars: itemVars, defName: ec.defName,
			active: ec.active, activePathID: ec.forkActivePath(),
			progressSend: ec.progressSend, teammateBinary: ec.teammateBinary,
			board: ec.board, itemToken: fmt.Sprintf("%s-%d", s.Over, sec.Index), itemIndex: sec.Index,
		}
		defer itemEC.removeActivePath()
		itemEC.pushPath(fmt.Sprintf("%s %s[%d]", s.ID, label, sec.Index))
		note("[%s %d] started\n", label, sec.Index)
		itemStart := time.Now()
		obs.Info("workflow.item.start", itemEC.logAttrs("stage", s.ID)...)
		outcome, err := executeStages(itemEC, s.Body)
		r := ItemResult{Index: sec.Index, Label: sec.Label, Status: outcome}
		if lastSaveAs := lastSaveAsOf(s.Body); lastSaveAs != "" {
			if out, ok := itemVars[lastSaveAs].(string); ok {
				r.Output = out
			}
		}
		if err != nil {
			r.Status = "error"
			r.Err = err.Error()
			note("[%s %d] failed: %s\n", label, sec.Index, textbudget.SummarizeLong(r.Err, 200))
			obs.Warn("workflow.item.failed", itemEC.logAttrs("stage", s.ID, "elapsed_ms", time.Since(itemStart).Milliseconds(), "err", r.Err)...)
		} else {
			note("[%s %d] done\n", label, sec.Index)
			obs.Info("workflow.item.done", itemEC.logAttrs("stage", s.ID, "outcome", outcome, "elapsed_ms", time.Since(itemStart).Milliseconds())...)
		}
		itemEC.completeActivePath()
		itemEC.reportProgress("")
		results[posByIndex[sec.Index]] = r
	}

	ready := func(sec Section) bool {
		for _, dep := range sec.DependsOn {
			if !finished[dep] {
				return false
			}
		}
		return true
	}
	doneCh := make(chan int)
	running := 0
	for len(pending) > 0 || running > 0 {
		for i := 0; i < len(pending) && running < maxConcurrency; {
			if ec.ctx.Err() != nil || !ready(pending[i]) {
				i++
				continue
			}
			sec := pending[i]
			pending = append(pending[:i], pending[i+1:]...)
			running++
			go func() {
				defer func() { doneCh <- sec.Index }()
				runItem(sec)
			}()
		}
		if running == 0 {
			// Nothing running and nothing startable: the context ended (or,
			// defensively, a dependency can never resolve). Record what never
			// ran instead of hanging.
			reason := "cancelled before start"
			if ec.ctx.Err() == nil {
				reason = "dependencies never resolved"
			}
			for _, sec := range pending {
				results[posByIndex[sec.Index]] = ItemResult{Index: sec.Index, Label: sec.Label, Status: "error", Err: reason}
			}
			break
		}
		finished[<-doneCh] = true
		running--
	}
	if s.SaveAs != "" {
		ec.vars[s.SaveAs] = results
	}
	ec.recordLeaf(TraceEntry{StageID: s.ID, SaveAs: s.SaveAs, Value: results})
	return nil
}

// skipForBoardStatus reports whether item index must not be dispatched
// because its board status is one of the group's SkipIfBoardStatus, and which
// status that was.
func skipForBoardStatus(ec *execContext, s workflow.Stage, index int) (status string, skip bool) {
	if ec.board == nil || len(s.SkipIfBoardStatus) == 0 {
		return "", false
	}
	for _, it := range ec.board.Items() {
		if it.Index != index {
			continue
		}
		for _, st := range s.SkipIfBoardStatus {
			if it.Status == st {
				return st, true
			}
		}
	}
	return "", false
}

// previousItemResults reads an earlier run of the group's aggregate back as
// results by item index. The stored value is []ItemResult within a run and a
// JSON-decoded []any after a checkpoint replay, so both go through JSON.
func previousItemResults(v any) map[int]ItemResult {
	if v == nil {
		return nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var rs []ItemResult
	if json.Unmarshal(raw, &rs) != nil {
		return nil
	}
	out := make(map[int]ItemResult, len(rs))
	for _, r := range rs {
		out[r.Index] = r
	}
	return out
}

// computeWaves groups sections into dependency waves: wave 0 holds every
// section with no DependsOn, wave 1 holds sections whose dependencies are
// all satisfied by wave 0, and so on. Returns an error if a dependency cycle
// (or a reference to a nonexistent index) prevents any section from ever
// becoming ready. execParallelGroup schedules per item rather than per wave;
// it calls this to reject unresolvable dependencies before running anything.
func computeWaves(sections []Section) ([][]Section, error) {
	resolved := make(map[int]bool, len(sections))
	remaining := make([]Section, len(sections))
	copy(remaining, sections)

	var waves [][]Section
	for len(remaining) > 0 {
		var wave, next []Section
		for _, sec := range remaining {
			ready := true
			for _, dep := range sec.DependsOn {
				if !resolved[dep] {
					ready = false
					break
				}
			}
			if ready {
				wave = append(wave, sec)
			} else {
				next = append(next, sec)
			}
		}
		if len(wave) == 0 {
			stuck := make([]int, len(next))
			for i, sec := range next {
				stuck[i] = sec.Index
			}
			return nil, fmt.Errorf("unresolvable dependency cycle (or reference to a missing item) among items: %v", stuck)
		}
		for _, sec := range wave {
			resolved[sec.Index] = true
		}
		waves = append(waves, wave)
		remaining = next
	}
	return waves, nil
}

// lastSaveAsOf returns the SaveAs of the last stage in body whose output
// lands in ec.vars, walking backwards. Recurses into a loop stage's own Body
// (e.g. a parallel_group item's body is often just [worker_pass_loop], whose
// real content — the last agent_turn's SaveAs — is nested one level down;
// without recursing here, ItemResult.Output in execParallelGroup would stay
// empty for every fanned-out item shaped like that). Does not recurse into a
// parallel_group's own Body: each of its items runs against a private copy
// of ec.vars, so nothing an item's own body saves is ever visible in the
// parent context that lastSaveAsOf is resolving for.
func lastSaveAsOf(body []workflow.Stage) string {
	for i := len(body) - 1; i >= 0; i-- {
		if body[i].SaveAs != "" {
			return body[i].SaveAs
		}
		if body[i].Kind == workflow.StageKindLoop {
			if inner := lastSaveAsOf(body[i].Body); inner != "" {
				return inner
			}
		}
	}
	return ""
}
