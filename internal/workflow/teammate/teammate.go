// Package teammate spawns and supervises a detached milk instance — the
// child end of a workflow's "detached:" stage (ADR-0114). One Run is one
// child: exec'd from the parent's own executable (os.Executable) in
// single-prompt `--output-format stream-json` mode, detached from the
// parent's process group so it survives a parent crash, with stdout
// redirected to a job-scoped inbox file under the session state dir.
//
// The parent waits synchronously (the workflow step is blocking) but the
// child is an independent OS process: it reads the result back from the
// inbox file rather than from the pipe, which is what makes the seam work
// even across a parent restart mid-step. Orphan cleanup (a child outliving
// a crashed parent with nobody left to read its inbox) is out of scope —
// the PID file next to the result file is the triage handle.
package teammate

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/transport/streamjson"
)

const (
	// DirName is the inbox directory under the workflow's state dir
	// (RunConfig.StateDir): <StateDir>/teammates/<jobid>.jsonl.
	DirName = "teammates"
	// DefaultTimeout is the wall-clock budget when the caller passes none.
	// Mirrors workflow.DetachedSpec's default (10m, below the child's own
	// one-shot --turn-timeout default of 20m) — kept here so a direct
	// teammate.Run caller gets the same backstop as the stage does.
	DefaultTimeout = 10 * time.Minute
	// reapGrace bounds how long a killed child gets to be reaped before Run
	// gives up waiting on it (the process is already dead; only the zombie
	// slot is outstanding).
	reapGrace = 5 * time.Second
	// stderrTailBytes is how much of the child's stderr log an error carries.
	stderrTailBytes = 512
)

// Usage is one child run's token accounting, taken from the terminal result
// event's usage bucket (or summed from its per-model breakdown).
type Usage struct {
	InputTokens   int64
	OutputTokens  int64
	CacheRead     int64
	CacheCreation int64
}

// Total is every token the child billed across the four buckets — the number
// the "teammate cost: N tokens" honesty line reports.
func (u Usage) Total() int64 {
	return u.InputTokens + u.OutputTokens + u.CacheRead + u.CacheCreation
}

// Request describes one detached child spawn.
type Request struct {
	// Objective is the step's rendered prompt; Run wraps it in the
	// delegation contract (BuildPrompt) — pass the raw objective, not the
	// full child prompt.
	Objective string
	// Agent, when non-empty, is passed as milk --agent (the config-root
	// agent that runs the child).
	Agent string
	// BudgetTurns becomes the contract's stop-after-N instruction line.
	BudgetTurns int
	// Timeout is the step's wall-clock budget; <= 0 means DefaultTimeout.
	Timeout time.Duration
	// StateDir is the session state dir (RunConfig.StateDir); the inbox
	// lands at <StateDir>/teammates/. Required.
	StateDir string
	// JobID names this spawn's files (<JobID>.jsonl/.pid/.log). Required;
	// sanitized for the filesystem.
	JobID string
	// Binary is the milk executable; empty resolves to os.Executable().
	Binary string
	// WorkDir is the child's cwd; empty inherits the parent's (the
	// workflow's cwd — the delegation contract says "work only in this
	// directory").
	WorkDir string
	// Env is the child's environment; nil inherits os.Environ() (so
	// MILK_CONFIG_ROOT and friends pass through untouched).
	Env []string
	// OnStart, when set, fires once the child is running with its PID —
	// the interp step uses it to surface the tracked pid before waiting.
	OnStart func(pid int)
}

// Result is a completed child run. Zero Text/Usage with a non-nil error
// means the child never produced a usable result; Result is still populated
// with the paths/PID/exit code so callers can point at the artifacts.
type Result struct {
	Text       string
	Usage      Usage
	PID        int
	ResultPath string
	LogPath    string
	PIDPath    string
	ExitCode   int
	Elapsed    time.Duration
}

// Run spawns the child, waits for it (bounded by req.Timeout), and returns
// the parsed result. Errors are deliberate and named:
//
//   - child exited non-zero  → "exited with code N" plus the stderr tail;
//   - exit 0, no result line → "no result event in <path>";
//   - result line is_error    → the result subtype and its text;
//   - timeout                → "timed out after … killed process group".
func Run(ctx context.Context, req Request) (Result, error) {
	if strings.TrimSpace(req.StateDir) == "" {
		return Result{}, errors.New("teammate: state dir is required")
	}
	if strings.TrimSpace(req.JobID) == "" {
		return Result{}, errors.New("teammate: job id is required")
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}

	inboxDir := filepath.Join(req.StateDir, DirName)
	if err := os.MkdirAll(inboxDir, 0o700); err != nil {
		return Result{}, fmt.Errorf("teammate: creating inbox dir %s: %w", inboxDir, err)
	}
	job := sanitizeJobID(req.JobID)
	res := Result{
		ResultPath: filepath.Join(inboxDir, job+".jsonl"),
		LogPath:    filepath.Join(inboxDir, job+".log"),
		PIDPath:    filepath.Join(inboxDir, job+".pid"),
	}

	binary := req.Binary
	if binary == "" {
		exe, err := os.Executable()
		if err != nil {
			return res, fmt.Errorf("teammate: resolving milk binary: %w", err)
		}
		binary = exe
	}

	outFile, err := os.OpenFile(res.ResultPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return res, fmt.Errorf("teammate: opening result file %s: %w", res.ResultPath, err)
	}
	defer outFile.Close()
	logFile, err := os.OpenFile(res.LogPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return res, fmt.Errorf("teammate: opening log file %s: %w", res.LogPath, err)
	}
	defer logFile.Close()

	// Single-prompt mode: the delegation contract rides argv[1] (well under
	// argv limits — rendered prompts are capped at 30K chars by interp).
	// --turn-timeout mirrors the step budget so the child fails with its own
	// named "turn budget exceeded" error instead of a bare SIGKILL when it
	// runs long; the parent's kill remains the backstop.
	args := []string{BuildPrompt(req.Objective, req.BudgetTurns), "--output-format", "stream-json"}
	if req.Agent != "" {
		args = append(args, "--agent", req.Agent)
	}
	args = append(args, "--turn-timeout", timeout.String())

	cmd := exec.Command(binary, args...)
	cmd.Stdout = outFile
	cmd.Stderr = logFile
	cmd.Stdin = nil // one-shot prompt takes no stdin
	if req.WorkDir != "" {
		cmd.Dir = req.WorkDir
	}
	if req.Env != nil {
		cmd.Env = req.Env
	}
	// Detached: new process group/session so a parent crash (or an
	// interactive Ctrl+C group-kill) does not take the child with it —
	// mirrors cmd/milk/serverproc.go's ensureServerRunning pattern.
	cmd.SysProcAttr = detachedSysProcAttr()
	if err := cmd.Start(); err != nil {
		return res, fmt.Errorf("teammate: spawning %s: %w", binary, err)
	}
	// Close our fd copies — the child holds its own.
	_ = outFile.Close()
	_ = logFile.Close()

	res.PID = cmd.Process.Pid
	_ = os.WriteFile(res.PIDPath, []byte(strconv.Itoa(res.PID)+"\n"), 0o600)
	if req.OnStart != nil {
		req.OnStart(res.PID)
	}
	start := time.Now()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()

	tctx, tcancel := context.WithTimeout(ctx, timeout)
	defer tcancel()
	var waitErr error
	select {
	case waitErr = <-waitCh:
	case <-tctx.Done():
		killGroup(res.PID)
		select {
		case waitErr = <-waitCh:
		case <-time.After(reapGrace):
		}
		res.Elapsed = time.Since(start)
		if ctx.Err() != nil {
			return res, fmt.Errorf("teammate %q (pid %d) cancelled: %w", job, res.PID, ctx.Err())
		}
		return res, fmt.Errorf("teammate %q (pid %d) timed out after %s — killed its process group (inbox: %s)", job, res.PID, timeout, res.ResultPath)
	}

	res.ExitCode = exitCodeOf(waitErr)
	res.Elapsed = time.Since(start)
	if waitErr != nil {
		return res, fmt.Errorf("teammate %q (pid %d) exited with code %d: %s", job, res.PID, res.ExitCode, stderrTail(res.LogPath))
	}
	ev, ok, err := parseResultEvent(res.ResultPath)
	if err != nil {
		return res, fmt.Errorf("teammate %q: reading inbox %s: %w", job, res.ResultPath, err)
	}
	if !ok {
		return res, fmt.Errorf("teammate %q (pid %d) exited 0 but %s has no result event", job, res.PID, res.ResultPath)
	}
	if ev.IsError != nil && *ev.IsError {
		return res, fmt.Errorf("teammate %q failed (result subtype %q): %s", job, ev.Subtype, ev.Result)
	}
	res.Text = ev.Result
	res.Usage = usageOf(ev)
	return res, nil
}

// BuildPrompt wraps the step's objective in the delegation contract: the
// child is a caller-facing teammate, not a free agent. Order is fixed —
// objective, who it is, how to hand the result back, boundaries, budget —
// and the whole thing stays ~6 lines so it never crowds the child's context.
func BuildPrompt(objective string, budgetTurns int) string {
	var b strings.Builder
	b.WriteString(strings.TrimSpace(objective))
	b.WriteString("\n\n")
	b.WriteString("You are a detached teammate invoked by a milk workflow.\n")
	b.WriteString("End your reply with the result in one paragraph the caller can paste.\n")
	b.WriteString("Work only in this directory; do not commit; stop when done or when the budget is reached.\n")
	if budgetTurns > 0 {
		fmt.Fprintf(&b, "Budget: at most %d turns — stop after %d turns even if unfinished, and report what you have.\n", budgetTurns, budgetTurns)
	}
	return b.String()
}

// parseResultEvent reads a stream-json inbox file and returns its LAST
// terminal result event (the contract guarantees exactly one, last; taking
// the last keeps a torn/rewritten file honest). Lines that are not valid
// JSON objects are skipped — the file may hold partial writes from a killed
// child. ok=false means no result event exists at all.
func parseResultEvent(path string) (*streamjson.Event, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	var last *streamjson.Event
	sc := bufio.NewScanner(f)
	// Result lines are small, but a paranoid ceiling beats a scanner abort
	// on an unexpectedly large event line.
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var ev streamjson.Event
		if err := json.Unmarshal(line, &ev); err != nil {
			continue
		}
		if ev.Type == streamjson.TypeResult {
			e := ev
			last = &e
		}
	}
	if err := sc.Err(); err != nil {
		return nil, false, err
	}
	return last, last != nil, nil
}

// usageOf prefers the result's aggregate usage bucket and falls back to
// summing the per-model breakdown (§6.4) — the same precedence eval's
// parseMilkStream uses, so the teammate cost line and eval reports agree.
func usageOf(ev *streamjson.Event) Usage {
	if ev.Usage != nil {
		return Usage{
			InputTokens:   ev.Usage.InputTokens,
			OutputTokens:  ev.Usage.OutputTokens,
			CacheRead:     ev.Usage.CacheRead,
			CacheCreation: ev.Usage.CacheCreation,
		}
	}
	var u Usage
	for _, m := range ev.ModelUsage {
		if m == nil {
			continue
		}
		u.InputTokens += m.InputTokens
		u.OutputTokens += m.OutputTokens
		u.CacheRead += m.CacheRead
		u.CacheCreation += m.CacheCreation
	}
	return u
}

// exitCodeOf maps a cmd.Wait error to a process exit code (-1 when the
// process died some other way, e.g. a signal).
func exitCodeOf(waitErr error) int {
	if waitErr == nil {
		return 0
	}
	var ee *exec.ExitError
	if errors.As(waitErr, &ee) {
		return ee.ExitCode()
	}
	return -1
}

// stderrTail returns the last stderrTailBytes of the child's stderr log,
// whitespace-trimmed, for crash errors ("… exited with code N: <tail>").
func stderrTail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil || len(data) == 0 {
		return "(no stderr captured)"
	}
	if len(data) > stderrTailBytes {
		data = data[len(data)-stderrTailBytes:]
	}
	s := strings.TrimSpace(string(data))
	if s == "" {
		return "(no stderr captured)"
	}
	return s
}

// sanitizeJobID keeps the job id filename-safe: [A-Za-z0-9._-] only, no
// leading dot (a hidden or "."/".." id would be a path trick), bounded in
// length so an exotic stage id can't blow past filename limits.
func sanitizeJobID(id string) string {
	var b strings.Builder
	for _, r := range id {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	s := strings.TrimLeft(b.String(), ".")
	if s == "" {
		s = "job"
	}
	if len(s) > 96 {
		s = s[:96]
	}
	return s
}
