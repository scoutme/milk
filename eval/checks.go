package eval

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// Evaluator-run checks: independent execution evidence about what the agent
// left in the workdir. The judge reads prose and diffs; without this layer a
// pasted "ok" or a confident "all green" earns the same score as a real run.

const (
	defaultCheckTimeout = 120 * time.Second
	// checkOutputHead / checkOutputTail bound how much command output is kept:
	// the head shows what ran, the tail shows how it ended.
	checkOutputHead = 1200
	checkOutputTail = 1800
	// maxCheckCopyBytes skips oversized files when copying the workdir.
	maxCheckCopyBytes = 5_000_000
)

// runChecks executes checks against a throwaway copy of workdir and returns
// one CheckResult per check, in order. The copy is fresh for every check so
// one check's files or build artifacts cannot influence another, and nothing
// is ever written to the agent's real workdir.
func runChecks(ctx context.Context, workdir string, checks []Check) []CheckResult {
	return runChecksWithResponse(ctx, workdir, checks, "")
}

// runChecksWithResponse is runChecks plus the turn's final agent message,
// written to a file OUTSIDE the workdir copy and exposed to every check
// command as $MILK_EVAL_RESPONSE — so recall questions ("what was the
// codename?") are graded by an exact-fact command (grep -q HALYARD-7
// "$MILK_EVAL_RESPONSE") instead of an LLM reading prose. Outside the copy
// so file-count and hash checks never see it.
func runChecksWithResponse(ctx context.Context, workdir string, checks []Check, response string) []CheckResult {
	respPath := ""
	if len(checks) > 0 {
		if dir, err := os.MkdirTemp("", "milk-eval-response-*"); err == nil {
			defer os.RemoveAll(dir)
			respPath = filepath.Join(dir, "response.txt")
			if err := os.WriteFile(respPath, []byte(response), 0o644); err != nil {
				respPath = ""
			}
		}
	}
	results := make([]CheckResult, 0, len(checks))
	for _, c := range checks {
		results = append(results, runCheck(ctx, workdir, c, respPath))
	}
	return results
}

func runCheck(ctx context.Context, workdir string, c Check, respPath string) CheckResult {
	res := CheckResult{Name: c.Name}
	if strings.TrimSpace(c.Command) == "" {
		res.Error = "check has no command"
		return res
	}

	tmp, err := os.MkdirTemp("", "milk-eval-check-*")
	if err != nil {
		res.Error = fmt.Sprintf("creating check dir: %v", err)
		return res
	}
	defer os.RemoveAll(tmp)

	if err := copyTree(workdir, tmp); err != nil {
		res.Error = fmt.Sprintf("copying workdir: %v", err)
		return res
	}
	for _, f := range c.Files {
		dst := filepath.Join(tmp, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			res.Error = fmt.Sprintf("writing check file %s: %v", f.Path, err)
			return res
		}
		if err := os.WriteFile(dst, []byte(f.Content), 0o644); err != nil {
			res.Error = fmt.Sprintf("writing check file %s: %v", f.Path, err)
			return res
		}
	}
	ensureGoModule(tmp)

	timeout := defaultCheckTimeout
	if c.TimeoutSeconds > 0 {
		timeout = time.Duration(c.TimeoutSeconds) * time.Second
	}
	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(cctx, "sh", "-c", c.Command)
	cmd.Dir = tmp
	// Hermetic Go: no network, no toolchain downloads, no workspace mode.
	cmd.Env = append(os.Environ(),
		"GOFLAGS=-buildvcs=false",
		"GOPROXY=off",
		"GOTOOLCHAIN=local",
		"GOWORK=off",
		"MILK_EVAL_RESPONSE="+respPath,
	)
	cmd.WaitDelay = 5 * time.Second
	out, runErr := cmd.CombinedOutput()
	res.Output = clipOutput(string(out))

	switch {
	case runErr == nil:
		res.Passed = true
	case cctx.Err() == context.DeadlineExceeded:
		res.Error = fmt.Sprintf("timed out after %s", timeout)
		res.ExitCode = -1
	default:
		if ee, ok := runErr.(*exec.ExitError); ok {
			res.ExitCode = ee.ExitCode()
		} else {
			res.Error = runErr.Error()
			res.ExitCode = -1
		}
	}
	return res
}

// ensureGoModule gives a copy that has Go sources but no go.mod a throwaway
// module, so `go vet ./... && go test ./...` works on single-package fixtures.
// Fixtures that ship their own go.mod are untouched.
func ensureGoModule(dir string) {
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		return
	}
	hasGo := false
	_ = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() && strings.HasSuffix(path, ".go") {
			hasGo = true
			return io.EOF // stop walking
		}
		return nil
	})
	if hasGo {
		_ = os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module fixture\n\ngo 1.22\n"), 0o644)
	}
}

// copyTree copies regular files and directories from src to dst, skipping
// .git and oversized files.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return nil // best effort: an unreadable entry is skipped, not fatal
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return nil
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(filepath.Join(dst, rel), 0o755)
		}
		info, err := d.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > maxCheckCopyBytes {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return nil
		}
		return os.WriteFile(filepath.Join(dst, rel), data, info.Mode().Perm())
	})
}

// clipOutput keeps the head and tail of long command output.
func clipOutput(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= checkOutputHead+checkOutputTail {
		return s
	}
	return s[:checkOutputHead] + "\n… (output clipped) …\n" + s[len(s)-checkOutputTail:]
}

// FormatToolTrail renders a compact, harness-neutral trail of what the agent
// ran, for the judge: one line per call (name, arguments, outcome). Long
// trails keep the first and last max/2 calls. The judge sees this so claims
// like "I ran a case-insensitive search" can be checked against what was run.
func FormatToolTrail(calls []ToolCall, max int) string {
	if len(calls) == 0 {
		return ""
	}
	if max < 4 {
		max = 4
	}
	line := func(i int, c ToolCall) string {
		return fmt.Sprintf("%d. %s %s → %s", i+1, c.Name, oneLine(c.Args, 160, "(no args)"), oneLine(c.Result, 100, "(no output)"))
	}
	var b strings.Builder
	if len(calls) <= max {
		for i, c := range calls {
			b.WriteString(line(i, c))
			b.WriteByte('\n')
		}
		return strings.TrimRight(b.String(), "\n")
	}
	half := max / 2
	for i := 0; i < half; i++ {
		b.WriteString(line(i, calls[i]))
		b.WriteByte('\n')
	}
	fmt.Fprintf(&b, "… (%d calls omitted) …\n", len(calls)-2*half)
	for i := len(calls) - half; i < len(calls); i++ {
		b.WriteString(line(i, calls[i]))
		b.WriteByte('\n')
	}
	return strings.TrimRight(b.String(), "\n")
}

// oneLine collapses whitespace and truncates to n runes-ish bytes.
func oneLine(s string, n int, empty string) string {
	s = strings.Join(strings.Fields(s), " ")
	if s == "" {
		return empty
	}
	return truncate(s, n)
}
