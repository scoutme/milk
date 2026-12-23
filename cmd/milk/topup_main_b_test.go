package main

// Coverage for the permission-denial cluster and the tool-summary helpers in
// main.go (top-up wave). Everything runs against fake inputs and a fake
// claude binary name — no subprocess ever starts, no TUI, no network.

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/agent/claude"
	"github.com/scoutme/milk/internal/claudesettings"
	"github.com/scoutme/milk/internal/oversight"
	"github.com/scoutme/milk/internal/session"
)

// --- fake input readers -----------------------------------------------------

type topupFakeInput struct {
	lines   []string
	prompts []string
}

func (f *topupFakeInput) readLine(prompt string) (string, error) {
	f.prompts = append(f.prompts, prompt)
	if len(f.lines) == 0 {
		return "", io.EOF
	}
	l := f.lines[0]
	f.lines = f.lines[1:]
	return l, nil
}

// topupLabeledInput additionally implements the labeledReader interface that
// buildAskUserQuestionAnswers prefers when present.
type topupLabeledInput struct {
	topupFakeInput
}

func (f *topupLabeledInput) readLineLabeled(prompt, label string) (string, error) {
	f.prompts = append(f.prompts, label+"|"+prompt)
	if len(f.lines) == 0 {
		return "", io.EOF
	}
	l := f.lines[0]
	f.lines = f.lines[1:]
	return l, nil
}

// topupDeadBin returns an agent whose binary does not exist: RunResume fails
// immediately, which is exactly the error path these handlers must take.
func topupDeadBin() *claude.Agent { return claude.New("milk-test-no-such-bin-xyz") }

func topupAskInput() map[string]any {
	return map[string]any{
		"questions": []any{
			map[string]any{
				"question": "Which target?",
				"header":   "Target",
				"options": []any{
					map[string]any{"label": "staging", "description": "stage env"},
					map[string]any{"label": "production"},
				},
			},
		},
	}
}

// --- small helpers ----------------------------------------------------------

func TestTopupDedupDenials(t *testing.T) {
	src := []claude.PermissionDenialRecord{
		{ToolName: "Bash", ToolUseID: "1"},
		{ToolName: "Bash", ToolUseID: "2"},
		{ToolName: "Read", ToolUseID: "3"},
	}
	got := dedupDenials(src)
	if len(got) != 2 || got[0].ToolUseID != "1" || got[1].ToolName != "Read" {
		t.Fatalf("dedupDenials = %+v", got)
	}
	if got := dedupDenials(nil); got != nil {
		t.Fatalf("nil in → nil out, got %+v", got)
	}
}

func TestTopupSuggestDir(t *testing.T) {
	cases := []struct {
		in   map[string]any
		want string
	}{
		{map[string]any{"path": "/a/b/c.txt"}, "/a/b"},
		{map[string]any{"file_path": "/x/y/z.go"}, "/x/y"},
		{map[string]any{"filepath": "/p/q/r.md"}, "/p/q"},
		{map[string]any{"command": "grep foo /abs/dir/file.txt"}, "/abs/dir"},
		{map[string]any{"command": "ls relative/path"}, ""},
		{map[string]any{"command": 42}, ""},
		{map[string]any{}, ""},
		{map[string]any{"path": ""}, ""},
	}
	for _, tc := range cases {
		if got := suggestDir(tc.in); got != tc.want {
			t.Errorf("suggestDir(%v) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestTopupAskDir(t *testing.T) {
	// explicit suggestion, user declines.
	if got := askDir(&topupFakeInput{lines: []string{"n"}}, "/sug"); got != "" {
		t.Fatalf("declined → %q", got)
	}
	// explicit suggestion, enter (or EOF defaults to not-"n").
	if got := askDir(&topupFakeInput{lines: []string{""}}, "/sug"); got != "/sug" {
		t.Fatalf("enter → %q", got)
	}
	if got := askDir(&topupFakeInput{}, "/sug"); got != "/sug" {
		t.Fatalf("EOF → %q", got)
	}
	// no suggestion → cwd fallback.
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if got := askDir(&topupFakeInput{lines: []string{""}}, ""); got != cwd {
		t.Fatalf("cwd fallback → %q, want %q", got, cwd)
	}
	if got := askDir(&topupFakeInput{lines: []string{"n"}}, ""); got != "" {
		t.Fatalf("cwd fallback declined → %q", got)
	}
}

func TestTopupDrainFuture(t *testing.T) {
	if got := drainFuture(nil, "Bash"); got != "" {
		t.Fatalf("nil map → %q", got)
	}
	if got := drainFuture(map[string]chan string{}, "Bash"); got != "" {
		t.Fatalf("missing key → %q", got)
	}
	prefill := func(v string) map[string]chan string {
		ch := make(chan string, 1)
		ch <- v
		return map[string]chan string{"Bash": ch}
	}
	if got := drainFuture(prefill("y"), "Bash"); got != "y" {
		t.Fatalf("prefilled y → %q", got)
	}
	if got := drainFuture(prefill("n"), "Bash"); got != "n" {
		t.Fatalf("prefilled n → %q", got)
	}
	// an empty future answer defaults to yes.
	if got := drainFuture(prefill(""), "Bash"); got != "y" {
		t.Fatalf("empty future → %q", got)
	}
}

func TestTopupPrintDenialHeader(t *testing.T) {
	var buf bytes.Buffer
	printDenialHeader(claude.PermissionDenialRecord{ToolName: "Bash", ToolInput: map[string]any{"command": "ls"}}, &buf)
	if !strings.Contains(buf.String(), "Bash") || !strings.Contains(buf.String(), "ls") {
		t.Fatalf("header with command: %q", buf.String())
	}
	buf.Reset()
	printDenialHeader(claude.PermissionDenialRecord{ToolName: "Read", ToolInput: map[string]any{"file_path": "/a/b"}}, &buf)
	if !strings.Contains(buf.String(), "/a/b") {
		t.Fatalf("header with file_path: %q", buf.String())
	}
	buf.Reset()
	printDenialHeader(claude.PermissionDenialRecord{ToolName: "Read"}, &buf)
	if !strings.Contains(buf.String(), "Read") {
		t.Fatalf("plain header: %q", buf.String())
	}
}

func TestTopupApplyToolGrant(t *testing.T) {
	agent := topupDeadBin()

	// pre-seeded future answers yes → granted without prompting.
	yn := make(chan string, 1)
	yn <- "y"
	pc := permContext{toolFutures: map[string]chan string{"Bash": yn}}
	if !applyToolGrant(claude.PermissionDenialRecord{ToolName: "Bash"}, &topupFakeInput{}, io.Discard, pc, &agent) {
		t.Fatal("future y must grant")
	}

	// prompt: explicit yes.
	in := &topupFakeInput{lines: []string{"y"}}
	if !applyToolGrant(claude.PermissionDenialRecord{ToolName: "Read"}, in, io.Discard, permContext{}, &agent) {
		t.Fatal("prompted y must grant")
	}
	// prompt: explicit no.
	in = &topupFakeInput{lines: []string{"n"}}
	if applyToolGrant(claude.PermissionDenialRecord{ToolName: "Write"}, in, io.Discard, permContext{}, &agent) {
		t.Fatal("prompted n must deny")
	}
	// prompt: empty answer → default yes.
	in = &topupFakeInput{lines: []string{""}}
	if !applyToolGrant(claude.PermissionDenialRecord{ToolName: "Glob"}, in, io.Discard, permContext{}, &agent) {
		t.Fatal("empty answer must default to y")
	}
	// prompt: EOF → default yes.
	if !applyToolGrant(claude.PermissionDenialRecord{ToolName: "Grep"}, &topupFakeInput{}, io.Discard, permContext{}, &agent) {
		t.Fatal("EOF must default to y")
	}
	// persisted store: grant lands in the project settings.
	home := t.TempDir()
	t.Setenv("HOME", home)
	cs, err := claudesettings.Open("/work")
	if err != nil {
		t.Fatal(err)
	}
	in = &topupFakeInput{lines: []string{"y"}}
	if !applyToolGrant(claude.PermissionDenialRecord{ToolName: "Bash"}, in, io.Discard, permContext{cs: cs}, &agent) {
		t.Fatal("store grant")
	}
	if ok, _ := cs.IsToolAllowed("Bash"); !ok {
		t.Fatal("grant not persisted to store")
	}
}

func TestTopupApplyDirGrant(t *testing.T) {
	agent := topupDeadBin()

	// suggestion from file_path + enter → granted.
	in := &topupFakeInput{lines: []string{""}}
	if !applyDirGrant(claude.PermissionDenialRecord{ToolInput: map[string]any{"file_path": "/a/b/c.go"}}, in, permContext{}, &agent) {
		t.Fatal("enter must grant suggested dir")
	}
	// explicit decline.
	in = &topupFakeInput{lines: []string{"n"}}
	if applyDirGrant(claude.PermissionDenialRecord{ToolInput: map[string]any{"file_path": "/a/b/c.go"}}, in, permContext{}, &agent) {
		t.Fatal("n must deny")
	}
	// no suggestion → cwd fallback + EOF → granted.
	if !applyDirGrant(claude.PermissionDenialRecord{}, &topupFakeInput{}, permContext{}, &agent) {
		t.Fatal("cwd fallback must grant")
	}
	// store persistence.
	home := t.TempDir()
	t.Setenv("HOME", home)
	cs, err := claudesettings.Open("/work")
	if err != nil {
		t.Fatal(err)
	}
	in = &topupFakeInput{lines: []string{""}}
	if !applyDirGrant(claude.PermissionDenialRecord{ToolInput: map[string]any{"file_path": "/add/me/file.go"}}, in, permContext{cs: cs}, &agent) {
		t.Fatal("store dir grant")
	}
	if dirs, _ := cs.AllowedDirectories(); len(dirs) == 0 {
		t.Fatal("directory grant not persisted")
	}
}

func TestTopupApplyDenials(t *testing.T) {
	agent := topupDeadBin()

	// one granted, one denied → changed.
	in := &topupFakeInput{lines: []string{"y", "n", ""}} // tool y, dir n | tool n, dir n
	denials := []claude.PermissionDenialRecord{
		{ToolName: "Bash", ToolInput: map[string]any{"command": "ls"}},
		{ToolName: "Read", ToolInput: map[string]any{"file_path": "/a/b"}},
	}
	out := &bytes.Buffer{}
	got, changed := applyDenials(agent, denials, in, out, permContext{})
	if !changed {
		t.Fatal("mixed answers must report changed")
	}
	if got == nil {
		t.Fatal("nil agent out")
	}
	if !strings.Contains(out.String(), "Bash") || !strings.Contains(out.String(), "Read") {
		t.Fatalf("headers missing: %q", out.String())
	}

	// everything denied → unchanged.
	in = &topupFakeInput{lines: []string{"n", "n", "n", "n"}}
	_, changed = applyDenials(agent, denials, in, &bytes.Buffer{}, permContext{})
	if changed {
		t.Fatal("all-denied must not report changed")
	}

	// empty list → unchanged, no output.
	in = &topupFakeInput{}
	_, changed = applyDenials(agent, nil, in, &bytes.Buffer{}, permContext{})
	if changed {
		t.Fatal("empty denials must not report changed")
	}
}

// --- AskUserQuestion answers -------------------------------------------------

func TestTopupBuildAskUserQuestionAnswers(t *testing.T) {
	denials := []claude.PermissionDenialRecord{{ToolName: "AskUserQuestion", ToolInput: topupAskInput()}}

	// plain input, answer by number.
	in := &topupFakeInput{lines: []string{"1"}}
	got := buildAskUserQuestionAnswers(denials, in, io.Discard)
	if !strings.Contains(got, "My answers to your questions:") || !strings.Contains(got, "Which target?: staging") {
		t.Fatalf("numeric answer: %q", got)
	}

	// plain input, answer by label (case-insensitive).
	in = &topupFakeInput{lines: []string{"Production"}}
	got = buildAskUserQuestionAnswers(denials, in, io.Discard)
	if !strings.Contains(got, "Which target?: production") {
		t.Fatalf("label answer: %q", got)
	}

	// labeled reader path + free text passthrough.
	lin := &topupLabeledInput{}
	lin.lines = []string{"whichever"}
	got = buildAskUserQuestionAnswers(denials, lin, io.Discard)
	if !strings.Contains(got, "Which target?: whichever") {
		t.Fatalf("free-text answer: %q", got)
	}
	if len(lin.prompts) == 0 || !strings.Contains(lin.prompts[0], "[select]") {
		t.Fatalf("labeled prompt not used: %v", lin.prompts)
	}

	// no answers (EOF) → fallback line.
	got = buildAskUserQuestionAnswers(denials, &topupFakeInput{}, io.Discard)
	if got != "Please continue." {
		t.Fatalf("EOF fallback: %q", got)
	}
	// no denials → fallback line.
	got = buildAskUserQuestionAnswers(nil, &topupFakeInput{}, io.Discard)
	if got != "Please continue." {
		t.Fatalf("empty denials: %q", got)
	}
	// a question without options still renders.
	noOpts := []claude.PermissionDenialRecord{{ToolName: "AskUserQuestion", ToolInput: map[string]any{
		"questions": []any{map[string]any{"question": "Why?"}},
	}}}
	in = &topupFakeInput{lines: []string{"reason"}}
	got = buildAskUserQuestionAnswers(noOpts, in, io.Discard)
	if !strings.Contains(got, "Why?: reason") {
		t.Fatalf("no-options question: %q", got)
	}
}

// --- denial handlers --------------------------------------------------------

func TestTopupHandleStructuredDenials(t *testing.T) {
	sess := &session.Session{}
	out := &bytes.Buffer{}
	in := &topupFakeInput{}

	// no denials at all → header printed, res returned unchanged.
	res := claude.ParseResult{}
	got := handleStructuredDenials(context.Background(), sess, topupDeadBin(), res, in, out, permContext{}, "nonce", "primary", "escalation")
	if len(got.PermissionDenials) != 0 {
		t.Fatal("expected unchanged result")
	}
	if !strings.Contains(out.String(), "was blocked from using") {
		t.Fatalf("missing block header: %q", out.String())
	}

	// regular denial declined → unchanged, no retry.
	out.Reset()
	in = &topupFakeInput{lines: []string{"n", "n"}}
	res = claude.ParseResult{PermissionDenials: []claude.PermissionDenialRecord{
		{ToolName: "Bash", ToolInput: map[string]any{"command": "ls"}},
	}}
	got = handleStructuredDenials(context.Background(), sess, topupDeadBin(), res, in, out, permContext{}, "nonce", "primary", "escalation")
	if len(got.PermissionDenials) != 1 {
		t.Fatal("declined denial must return the original result")
	}

	// regular denial approved → retry attempted, dead bin → error → original.
	out.Reset()
	in = &topupFakeInput{lines: []string{"y", ""}}
	got = handleStructuredDenials(context.Background(), sess, topupDeadBin(), res, in, out, permContext{}, "nonce", "primary", "escalation")
	if len(got.PermissionDenials) != 1 {
		t.Fatal("failed retry must return the original result")
	}

	// AskUserQuestion denial → answers collected, resume attempted, dead bin → original.
	out.Reset()
	in = &topupFakeInput{lines: []string{"1"}}
	res = claude.ParseResult{PermissionDenials: []claude.PermissionDenialRecord{
		{ToolName: "AskUserQuestion", ToolInput: topupAskInput()},
	}}
	got = handleStructuredDenials(context.Background(), sess, topupDeadBin(), res, in, out, permContext{}, "nonce", "primary", "escalation")
	if len(got.PermissionDenials) != 1 {
		t.Fatal("failed ask-resume must return the original result")
	}
	if len(in.prompts) == 0 || !strings.Contains(in.prompts[0], "Select [1-2]") {
		t.Fatalf("question prompt not shown: %v", in.prompts)
	}
}

func TestTopupHandleStreamClosedDenials(t *testing.T) {
	sess := &session.Session{}

	// empty → unchanged, no output.
	out := &bytes.Buffer{}
	res := claude.ParseResult{}
	if got := handleStreamClosedDenials(context.Background(), sess, topupDeadBin(), res, &topupFakeInput{}, out, permContext{}, "n", "p", "e"); len(got.StreamClosedDenials) != 0 {
		t.Fatal("empty must return unchanged")
	}
	if out.Len() != 0 {
		t.Fatalf("empty must print nothing: %q", out.String())
	}

	// future pre-seeded "y" for the tool, dir declined → changed → retry fails.
	out.Reset()
	yn := make(chan string, 1)
	yn <- "y"
	pc := permContext{toolFutures: map[string]chan string{"Bash": yn}}
	in := &topupFakeInput{lines: []string{"n"}} // dir ask only (tool came from future)
	res = claude.ParseResult{StreamClosedDenials: []claude.StreamClosedRecord{
		{Name: "Bash", ToolUseID: "t1", Input: map[string]any{"command": "cat /abs/file"}},
	}}
	got := handleStreamClosedDenials(context.Background(), sess, topupDeadBin(), res, in, out, pc, "n", "p", "e")
	if len(got.StreamClosedDenials) != 1 {
		t.Fatal("failed retry must return the original result")
	}
	if !strings.Contains(out.String(), "allow tool") || !strings.Contains(out.String(), "Bash") {
		t.Fatalf("future echo missing: %q", out.String())
	}

	// all denied (tool n, dir n), Name empty → ToolUseID label fallback → unchanged.
	out.Reset()
	in = &topupFakeInput{lines: []string{"n", "n"}}
	res = claude.ParseResult{StreamClosedDenials: []claude.StreamClosedRecord{
		{ToolUseID: "t2", Input: map[string]any{"file_path": "/x/y/z.go"}},
	}}
	got = handleStreamClosedDenials(context.Background(), sess, topupDeadBin(), res, in, out, permContext{}, "n", "p", "e")
	if len(got.StreamClosedDenials) != 1 {
		t.Fatal("all-denied must return the original result")
	}
	if !strings.Contains(out.String(), "t2") {
		t.Fatalf("ToolUseID fallback label missing: %q", out.String())
	}

	// tool granted via prompt + dir granted via prompt → changed → retry fails.
	out.Reset()
	in = &topupFakeInput{lines: []string{"y", ""}}
	res = claude.ParseResult{StreamClosedDenials: []claude.StreamClosedRecord{
		{Name: "Read", Input: map[string]any{"file_path": "/x/y/z.go"}},
	}}
	got = handleStreamClosedDenials(context.Background(), sess, topupDeadBin(), res, in, out, permContext{}, "n", "p", "e")
	if len(got.StreamClosedDenials) != 1 {
		t.Fatal("failed retry must return the original result")
	}
	if !strings.Contains(out.String(), "/x/y") {
		t.Fatalf("path echo missing: %q", out.String())
	}
}

// --- single-shot permission handler -----------------------------------------

func TestTopupMakePermissionHandler(t *testing.T) {
	// allow path, with store + blocked path → both grants persisted.
	home := t.TempDir()
	t.Setenv("HOME", home)
	cs, err := claudesettings.Open("/work")
	if err != nil {
		t.Fatal(err)
	}
	var stdinW bytes.Buffer
	var out bytes.Buffer
	in := &topupFakeInput{lines: []string{"y", "y"}} // allow tool, allow directory
	h := makePermissionHandler(in, &out, cs)
	req := claude.ControlRequest{RequestID: "req-1"}
	req.Body.ToolName = "Bash"
	req.Body.BlockedPath = "/a/b/c.txt"
	h(req, &stdinW)
	if !strings.Contains(stdinW.String(), "allow") {
		t.Fatalf("allow response missing: %q", stdinW.String())
	}
	if ok, _ := cs.IsToolAllowed("Bash"); !ok {
		t.Fatal("tool grant not persisted")
	}
	if dirs, _ := cs.AllowedDirectories(); len(dirs) == 0 || dirs[0] != "/a/b" {
		t.Fatalf("dir grant not persisted: %v", dirs)
	}

	// allow path without store and without blocked path.
	stdinW.Reset()
	out.Reset()
	in = &topupFakeInput{lines: []string{"y"}}
	h = makePermissionHandler(in, &out, nil)
	req = claude.ControlRequest{RequestID: "req-2"}
	h(req, &stdinW)
	if !strings.Contains(stdinW.String(), "allow") {
		t.Fatalf("allow without store: %q", stdinW.String())
	}

	// deny path.
	stdinW.Reset()
	out.Reset()
	in = &topupFakeInput{lines: []string{"n"}}
	h = makePermissionHandler(in, &out, nil)
	req = claude.ControlRequest{RequestID: "req-3"}
	req.Body.ToolName = "Read"
	h(req, &stdinW)
	if !strings.Contains(stdinW.String(), "deny") {
		t.Fatalf("deny response missing: %q", stdinW.String())
	}

	// allow tool but decline the directory ask.
	home = t.TempDir()
	t.Setenv("HOME", home)
	cs, err = claudesettings.Open("/work")
	if err != nil {
		t.Fatal(err)
	}
	stdinW.Reset()
	in = &topupFakeInput{lines: []string{"y", "n"}}
	h = makePermissionHandler(in, io.Discard, cs)
	req = claude.ControlRequest{RequestID: "req-4"}
	req.Body.ToolName = "Bash"
	req.Body.BlockedPath = "/a/b/c.txt"
	h(req, &stdinW)
	if dirs, _ := cs.AllowedDirectories(); len(dirs) != 0 {
		t.Fatalf("declined dir must not persist: %v", dirs)
	}
}

// --- TUI permission handler --------------------------------------------------

func TestTopupMakeTUIPermissionHandler(t *testing.T) {
	// allow with every prompt field populated + store.
	home := t.TempDir()
	t.Setenv("HOME", home)
	cs, err := claudesettings.Open("/work")
	if err != nil {
		t.Fatal(err)
	}
	var stdinW bytes.Buffer
	in := &topupFakeInput{lines: []string{"y"}}
	h := makeTUIPermissionHandler(in, cs, nil) // nil notifier → Noop
	req := claude.ControlRequest{RequestID: "tui-1"}
	req.Body.ToolName = "Edit"
	req.Body.BlockedPath = "/a/b/c.txt"
	req.Body.DecisionReasonType = "permission"
	req.Body.Description = "edit a file"
	req.Body.Input = map[string]any{"command": "make test"}
	h(req, &stdinW)
	if !strings.Contains(stdinW.String(), "allow") {
		t.Fatalf("allow response missing: %q", stdinW.String())
	}
	if ok, _ := cs.IsToolAllowed("Edit"); !ok {
		t.Fatal("tool grant not persisted")
	}
	if dirs, _ := cs.AllowedDirectories(); len(dirs) == 0 {
		t.Fatal("dir grant not persisted")
	}

	// deny via EOF (no lines) + no store, no extras.
	stdinW.Reset()
	in = &topupFakeInput{}
	h = makeTUIPermissionHandler(in, nil, oversight.Noop{})
	req = claude.ControlRequest{RequestID: "tui-2"}
	h(req, &stdinW)
	if !strings.Contains(stdinW.String(), "deny") {
		t.Fatalf("deny response missing: %q", stdinW.String())
	}

	// empty answer defaults to yes; no ToolName/BlockedPath → no persistence calls.
	stdinW.Reset()
	in = &topupFakeInput{lines: []string{""}}
	h = makeTUIPermissionHandler(in, nil, nil)
	req = claude.ControlRequest{RequestID: "tui-3"}
	h(req, &stdinW)
	if !strings.Contains(stdinW.String(), "allow") {
		t.Fatalf("empty answer must default to allow: %q", stdinW.String())
	}
}

func TestTopupPrintPermissionRequest(t *testing.T) {
	var out bytes.Buffer
	req := claude.ControlRequest{RequestID: "p-1"}
	req.Body.ToolName = "Bash"
	req.Body.BlockedPath = "/a/b/c.txt"
	req.Body.DecisionReasonType = "permission"
	req.Body.Description = "runs commands"
	req.Body.Input = map[string]any{"command": "ls -la"}
	printPermissionRequest(req, &out)
	s := out.String()
	for _, want := range []string{"Bash", "/a/b/c.txt", "permission", "runs commands", "ls -la"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in %q", want, s)
		}
	}

	// minimal request → no optional sections.
	out.Reset()
	printPermissionRequest(claude.ControlRequest{RequestID: "p-2"}, &out)
	if !strings.Contains(out.String(), "permission request") {
		t.Fatalf("minimal request: %q", out.String())
	}
}

// --- tool summary helpers ----------------------------------------------------

func TestTopupDimWrap(t *testing.T) {
	if got := dimWrap("one line"); !strings.Contains(got, "\033[2m") {
		t.Fatalf("single line: %q", got)
	}
	got := dimWrap("a\nb")
	if strings.Count(got, "\033[2m") != 2 || strings.Count(got, "\033[0m") != 2 {
		t.Fatalf("multi line must re-open dim per line: %q", got)
	}
}

func TestTopupCliToolArgSummary(t *testing.T) {
	if got := cliToolArgSummary(map[string]any{"command": "ls"}); got != "ls" {
		t.Fatalf("command: %q", got)
	}
	// non-string first key falls through to the next candidate.
	if got := cliToolArgSummary(map[string]any{"command": 7, "path": "/p"}); got != "/p" {
		t.Fatalf("fallthrough: %q", got)
	}
	if got := cliToolArgSummary(map[string]any{"nothing": true}); got != "" {
		t.Fatalf("no candidate: %q", got)
	}
	// newline flattening rides along.
	if got := cliToolArgSummary(map[string]any{"command": "a\nb\r\nc\rd"}); got != "a b c d" {
		t.Fatalf("flattened: %q", got)
	}
	if got := flattenSummary("x"); got != "x" {
		t.Fatalf("flatten plain: %q", got)
	}
}

func TestTopupTruncateToolSummary(t *testing.T) {
	if got := truncateToolSummary("Bash", "summary", 0); got != "summary" {
		t.Fatalf("zero width: %q", got)
	}
	if got := truncateToolSummary("Bash", "", 40); got != "" {
		t.Fatalf("empty summary: %q", got)
	}
	long := strings.Repeat("x", 200)
	got := truncateToolSummary("Bash", long, 30)
	if len([]rune(got)) > 30 || !strings.HasSuffix(got, "…") {
		t.Fatalf("truncated: %q (len %d)", got, len([]rune(got)))
	}
	// tiny width clamps maxSummary to 10 rather than going negative.
	got = truncateToolSummary("Bash", long, 5)
	if len([]rune(got)) != 10 { // 9 runes + ellipsis
		t.Fatalf("clamped: %q (len %d)", got, len([]rune(got)))
	}
	// fits → unchanged.
	if got := truncateToolSummary("Bash", "short", 80); got != "short" {
		t.Fatalf("fits: %q", got)
	}
}

func TestTopupCLIToolDiff(t *testing.T) {
	// ForEdit reads the current file from disk — it must exist.
	target := filepath.Join(t.TempDir(), "b.go")
	if err := os.WriteFile(target, []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	edit := cliToolDiff("Edit", map[string]any{"file_path": target, "old_string": "old", "new_string": "new"})
	if edit == "" {
		t.Fatal("Edit diff must render")
	}
	if got := cliToolDiff("Edit", map[string]any{"file_path": target}); got != "" {
		t.Fatalf("Edit without old_string: %q", got)
	}
	if got := cliToolDiff("Edit", map[string]any{"old_string": "x"}); got != "" {
		t.Fatalf("Edit without path: %q", got)
	}
	write := cliToolDiff("Write", map[string]any{"file_path": "/a/b.go", "content": "hello"})
	if write == "" {
		t.Fatal("Write diff must render")
	}
	if got := cliToolDiff("Write", map[string]any{"content": "x"}); got != "" {
		t.Fatalf("Write without path: %q", got)
	}
	if got := cliToolDiff("Bash", map[string]any{"command": "ls"}); got != "" {
		t.Fatalf("unknown tool: %q", got)
	}
}
