package interp

import (
	"fmt"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/obs"
	"github.com/scoutme/milk/internal/workflow"
	"github.com/scoutme/milk/internal/workflow/teammate"
)

// execDetached runs a "detached" stage (ADR-0114): spawn a second milk
// instance as a tracked, detached OS process, WAIT for it (v1 is
// synchronous within the workflow — see ADR-0114's sync-vs-async note), and
// take the child's final result as the step's value.
//
// The child is not given a raw string: its objective is rendered from the
// same template vars as an agent_turn, then wrapped in
// teammate.BuildPrompt's delegation contract (objective + output format +
// boundaries + budget). Its stream-json run lands in the session state
// dir's teammates/ inbox (<jobid>.jsonl, PID file alongside); this step
// parses the terminal result event + usage back out of that file, so the
// result survives the child being detached from our pipes.
//
// Failure modes are all named: a non-zero exit reports the exit code plus
// the child's stderr tail, an exit 0 without a result event says so, and a
// wall-clock timeout (spec.timeout, default 10m) kills the child's process
// group. The step's transcript line always carries the child's token cost
// ("teammate cost: N tokens") so a detached teammate is never invisible
// spend.
func execDetached(ec *execContext, s workflow.Stage) (string, error) {
	if outcome, ok, err := tryReplay(ec, s); ok {
		return outcome, err
	}
	spec := s.Detached
	if spec == nil {
		return "", fmt.Errorf("workflow: stage %q (detached): missing detached block", s.ID)
	}
	if strings.TrimSpace(ec.cfg.StateDir) == "" {
		return "", fmt.Errorf("workflow: stage %q (detached): run has no state dir (RunConfig.StateDir) for the teammate inbox", s.ID)
	}
	timeout, err := spec.TimeoutDuration()
	if err != nil {
		return "", fmt.Errorf("workflow: stage %q (detached): %w", s.ID, err)
	}

	// Same context-growth treatment as an agent_turn: bound each template
	// var before rendering the objective, keep the live board visible.
	truncatedVars := truncateLargeVarsWithBudget(ec.vars)
	if ec.board != nil {
		truncatedVars["board"] = ec.board.Render()
	} else {
		truncatedVars["board"] = ""
	}
	objective, err := renderTemplate(s.ID+".prompt", spec.Prompt, truncatedVars)
	if err != nil {
		return "", fmt.Errorf("workflow: stage %q (detached): %w", s.ID, err)
	}
	if len(objective) > maxRenderedPromptChars {
		objective = truncatePromptSections(objective, maxRenderedPromptChars)
	}

	ec.pushPath(s.ID)
	defer ec.popPath()
	ec.reportProgress("teammate")

	// Job id: stage + workflow run + nanosecond clock — unique per spawn,
	// even when a resumed run re-executes the same stage.
	jobID := fmt.Sprintf("%s-w%d-%d", s.ID, ec.cfg.WorkflowID, time.Now().UnixNano())
	req := teammate.Request{
		Objective:   objective,
		Agent:       spec.Agent,
		BudgetTurns: spec.BudgetTurns,
		Timeout:     timeout,
		StateDir:    ec.cfg.StateDir,
		JobID:       jobID,
		Binary:      ec.teammateBinary,
	}
	// One whole-line note at spawn (never interleaved mid-line) and the
	// completion cost line below — the workflow's live buffer is the step's
	// transcript.
	note := func(format string, args ...any) {
		if ec.cfg.Send != nil {
			ec.cfg.Send(workflow.WorkflowChunkMsg{Text: fmt.Sprintf(format, args...)})
		}
	}
	req.OnStart = func(pid int) {
		note("\n[stage %q: spawning detached teammate (milk pid %d, budget %s)]\n", s.ID, pid, timeout)
		obs.Info("workflow.teammate.start", ec.logAttrs("stage", s.ID, "pid", pid, "job", jobID, "budget_turns", spec.BudgetTurns, "timeout", timeout.String())...)
	}

	turnStart := time.Now()
	res, err := teammate.Run(ec.ctx, req)
	if err != nil {
		obs.Warn("workflow.teammate.error", ec.logAttrs("stage", s.ID, "job", jobID, "elapsed_ms", time.Since(turnStart).Milliseconds(), "err", err.Error())...)
		return "", fmt.Errorf("workflow: stage %q: %w", s.ID, err)
	}
	note("\n[stage %q: detached teammate done — teammate cost: %d tokens (input %d, output %d, cache_read %d, cache_creation %d) in %s]\n",
		s.ID, res.Usage.Total(), res.Usage.InputTokens, res.Usage.OutputTokens, res.Usage.CacheRead, res.Usage.CacheCreation, res.Elapsed.Round(time.Millisecond))
	obs.Info("workflow.teammate.done",
		ec.logAttrs("stage", s.ID, "job", jobID, "elapsed_ms", res.Elapsed.Milliseconds(),
			"teammate_tokens_total", res.Usage.Total(),
			"teammate_input_tokens", res.Usage.InputTokens,
			"teammate_output_tokens", res.Usage.OutputTokens,
			"teammate_cache_read", res.Usage.CacheRead,
			"teammate_cache_creation", res.Usage.CacheCreation,
			"inbox", res.ResultPath)...)

	if s.SaveAs != "" {
		ec.vars[s.SaveAs] = res.Text
	}
	ec.completeActivePath()
	ec.reportProgress("")
	ec.recordLeaf(TraceEntry{StageID: s.ID, SaveAs: s.SaveAs, Value: res.Text})
	return "", nil
}
