package workflow

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestStateLiveBuffer_LazyAndStable(t *testing.T) {
	s := &State{}
	b1 := s.LiveBuffer()
	if b1 == nil {
		t.Fatal("LiveBuffer returned nil")
	}
	b2 := s.LiveBuffer()
	if b1 != b2 {
		t.Fatal("LiveBuffer must return the same buffer on repeated calls")
	}
	s.Live = b1
	if s.LiveBuffer() != b1 {
		t.Fatal("LiveBuffer must not replace an existing buffer")
	}
}

func TestLoadState_MissingInvalidAndValid(t *testing.T) {
	dir := t.TempDir()

	got, err := LoadState(filepath.Join(dir, "absent.json"))
	if err != nil || got != nil {
		t.Fatalf("missing file: got (%v, %v), want (nil, nil)", got, err)
	}

	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadState(bad); err == nil {
		t.Fatal("invalid JSON must return an error")
	}

	notAFile := dir // ReadFile on a directory fails
	if _, err := LoadState(notAFile); err == nil {
		t.Fatal("reading a directory must return an error")
	}
}

func TestSaveStateRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.json")
	s := &State{WorkflowName: "wf", Task: "task", Sprint: 2, Pass: 1, Role: "evaluator", TotalSprints: 3, WorkflowID: 1}
	if err := SaveState(path, s); err != nil {
		t.Fatalf("SaveState: %v", err)
	}
	loaded, err := LoadState(path)
	if err != nil || loaded == nil {
		t.Fatalf("LoadState: (%v, %v)", loaded, err)
	}
	if loaded.WorkflowName != "wf" || loaded.Sprint != 2 || loaded.WorkflowID != 1 {
		t.Fatalf("round-trip mismatch: %+v", loaded)
	}
	// Atomic tmp file must not be left behind.
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Error("tmp file left behind after SaveState")
	}
}

func TestSaveState_WriteError(t *testing.T) {
	dir := t.TempDir()
	// Path whose .tmp sibling lives in a nonexistent directory.
	err := SaveState(filepath.Join(dir, "nope", "deep", "s.json"), &State{})
	if err == nil {
		t.Fatal("SaveState into missing dir must fail")
	}
}

func TestApplyProgress(t *testing.T) {
	s := &State{}
	node := &StageNode{Label: "stage-a", Children: []*StageNode{{Label: "child"}}}
	s.ApplyProgress(ProgressMsg{
		WorkflowName:   "wf",
		Task:           "task",
		WorkflowID:     2,
		Role:           "generator",
		ActivePaths:    &PathSnapshot{Root: node},
		CompletedPaths: &PathSnapshot{Root: &StageNode{Label: "done"}},
	})
	if s.WorkflowName != "wf" || s.Task != "task" || s.WorkflowID != 2 || s.Role != "generator" {
		t.Fatalf("ApplyProgress fields: %+v", s)
	}
	if !s.Generic {
		t.Error("ApplyProgress must set Generic")
	}
	if s.ActiveStageTree != node || s.ActiveStageTree.Label != "stage-a" {
		t.Error("ActiveStageTree not applied")
	}
	if s.CompletedStageTree == nil || s.CompletedStageTree.Label != "done" {
		t.Error("CompletedStageTree not applied")
	}

	// Nil path snapshots leave prior trees in place.
	s.ApplyProgress(ProgressMsg{WorkflowName: "wf2"})
	if s.ActiveStageTree != node {
		t.Error("nil ActivePaths must not clear the existing tree")
	}
	if s.WorkflowName != "wf2" {
		t.Errorf("WorkflowName = %q", s.WorkflowName)
	}
}

func TestWorkflowVerdictString(t *testing.T) {
	cases := map[WorkflowVerdict]string{
		VerdictUnknown:         "unknown",
		VerdictGoodToGo:        "good_to_go",
		VerdictNeedsRefinement: "needs_refinement",
		VerdictSprintDone:      "sprint_done",
		WorkflowVerdict(99):    "unknown",
	}
	for v, want := range cases {
		if got := v.String(); got != want {
			t.Errorf("WorkflowVerdict(%d).String() = %q, want %q", int(v), got, want)
		}
	}
}

func TestTurnRetryBackoff(t *testing.T) {
	d := TurnRetryBackoff(0)
	if d <= 0 {
		t.Fatalf("attempt 0 backoff = %v, want > 0", d)
	}
	max := DefaultRetryPolicy().Backoff(20)
	for i := 0; i < 20; i++ {
		if got := TurnRetryBackoff(i); got > max {
			t.Fatalf("backoff(%d) = %v exceeds max %v", i, got, max)
		}
	}
}

func TestWithTurnRole(t *testing.T) {
	ctx := context.Background()
	if got := TurnRoleFrom(ctx); got != "" {
		t.Errorf("unset role = %q, want empty", got)
	}
	// Empty role is a no-op.
	if WithTurnRole(ctx, "") != ctx {
		t.Error("WithTurnRole(\"\") must return the same ctx")
	}
	ctx2 := WithTurnRole(ctx, "evaluator")
	if got := TurnRoleFrom(ctx2); got != "evaluator" {
		t.Errorf("role = %q, want evaluator", got)
	}
	// Parent ctx unchanged.
	if got := TurnRoleFrom(ctx); got != "" {
		t.Errorf("parent ctx role = %q, want empty", got)
	}
	// Non-string value under the key yields "".
	ctx3 := context.WithValue(ctx, turnRoleKey{}, 42)
	if got := TurnRoleFrom(ctx3); got != "" {
		t.Errorf("non-string value = %q, want empty", got)
	}
}

func TestStageUnmarshalShorthand(t *testing.T) {
	var s Stage
	if err := yaml.Unmarshal([]byte("kind: detached\ndetached:\n  prompt: hi\n"), &s); err != nil {
		t.Fatalf("yaml: %v", err)
	}
	if s.Kind != StageKindDetached {
		t.Errorf("kind = %q, want detached", s.Kind)
	}

	var bad Stage
	if err := yaml.Unmarshal([]byte("::not yaml"), &bad); err == nil {
		t.Error("invalid yaml must error")
	}

	var js Stage
	if err := json.Unmarshal([]byte(`{"kind":"detached","detached":{"prompt":"hi"}}`), &js); err != nil {
		t.Fatalf("json: %v", err)
	}
	if js.Kind != StageKindDetached {
		t.Errorf("json kind = %q, want detached", js.Kind)
	}
	var badJS Stage
	if err := json.Unmarshal([]byte(`{`), &badJS); err == nil {
		t.Error("invalid json must error")
	}
	// Shorthand without explicit kind.
	var short Stage
	if err := json.Unmarshal([]byte(`{"detached":{"prompt":"x"}}`), &short); err != nil {
		t.Fatalf("json shorthand: %v", err)
	}
	if short.Kind != StageKindDetached {
		t.Errorf("shorthand kind = %q", short.Kind)
	}
}

func TestParseVerdictKey_SkipsUnknownAndLongestWins(t *testing.T) {
	rules := map[string]VerdictRule{
		"good_to_go": {Action: "break"},
		"all_done":   {Action: "break"},
		"done":       {Action: "retry"},
		"unknown":    {Action: "retry"},
	}
	got := ParseVerdictKey("nothing here\nall_done\n", rules)
	if got != "all_done" {
		t.Errorf("ParseVerdictKey = %q, want all_done (longest key wins)", got)
	}
	if got := ParseVerdictKey("no verdict at all", rules); got != "" {
		t.Errorf("no match = %q, want empty", got)
	}
	// The fallback key "unknown" is never searched for.
	if got := ParseVerdictKey("the word unknown appears", rules); got != "" {
		t.Errorf("unknown key must not match, got %q", got)
	}
	// Empty rules.
	if got := ParseVerdictKey("good_to_go", map[string]VerdictRule{}); got != "" {
		t.Errorf("empty rules = %q, want empty", got)
	}
}

func TestDecodeDefinition_Errors(t *testing.T) {
	if _, err := decodeDefinition("x.yaml", []byte("::bad")); err == nil {
		t.Error("invalid yaml must error")
	}
	if _, err := decodeDefinition("x.json", []byte("{")); err == nil {
		t.Error("invalid json must error")
	}
	// Fails validation: stage without id.
	if _, err := decodeDefinition("x.yaml", []byte("name: wf\nstages:\n  - kind: generator\n")); err == nil {
		t.Error("definition missing stage id must fail validation")
	}
}

func TestSessionWorkflowIDsAndNextID(t *testing.T) {
	dir := t.TempDir()

	// Absent dir → empty set, no error.
	ids, err := sessionWorkflowIDs(filepath.Join(dir, "absent"), "sess")
	if err != nil || len(ids) != 0 {
		t.Fatalf("absent dir: (%v, %v)", ids, err)
	}

	// State dir is a file → read error.
	f := filepath.Join(dir, "afile")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := sessionWorkflowIDs(f, "sess"); err == nil {
		t.Error("ReadDir on a file must error")
	}

	// Files for the session: legacy (ID 0) + numbered IDs + foreign files.
	for _, name := range []string{
		"sess.workflow.json",
		"sess.workflow.1.plan.md",
		"sess.workflow.3.findings2.md.cleared",
		"other.workflow.9.json",
		"sess.workflow.junk.json",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	ids, err = sessionWorkflowIDs(dir, "sess")
	if err != nil {
		t.Fatal(err)
	}
	if !ids[0] || !ids[1] || !ids[3] {
		t.Errorf("ids = %v, want {0 1 3}", ids)
	}
	if ids[9] {
		t.Error("foreign session's workflow ID must not be included")
	}

	next, err := NextWorkflowID(dir, "sess")
	if err != nil {
		t.Fatal(err)
	}
	if next != 4 {
		t.Errorf("NextWorkflowID = %d, want 4", next)
	}

	// Empty session → 0.
	next, err = NextWorkflowID(dir, "fresh")
	if err != nil || next != 0 {
		t.Errorf("fresh NextWorkflowID = (%d, %v), want (0, nil)", next, err)
	}
	// Error propagates.
	if _, err := NextWorkflowID(f, "sess"); err == nil {
		t.Error("NextWorkflowID on unreadable dir must error")
	}
}

func TestCurrentWorkflowID(t *testing.T) {
	dir := t.TempDir()

	id, kind, err := CurrentWorkflowID(dir, "sess")
	if err != nil || id != 0 || kind != WorkflowKindNone {
		t.Fatalf("empty: (%d, %v, %v)", id, kind, err)
	}

	// ID 1 has an interp checkpoint, ID 2 has a dev state, ID 3 has neither
	// (only a plan file) — the highest ID with a live file wins.
	mustWrite := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	mustWrite("sess.workflow.1.interp.json")
	mustWrite("sess.workflow.2.json")
	mustWrite("sess.workflow.3.plan.md")

	id, kind, err = CurrentWorkflowID(dir, "sess")
	if err != nil || id != 2 || kind != WorkflowKindDev {
		t.Fatalf("got (%d, %v, %v), want (2, WorkflowKindDev, nil)", id, kind, err)
	}

	// Only interp file → WorkflowKindInterp.
	if err := os.Remove(filepath.Join(dir, "sess.workflow.2.json")); err != nil {
		t.Fatal(err)
	}
	id, kind, err = CurrentWorkflowID(dir, "sess")
	if err != nil || id != 1 || kind != WorkflowKindInterp {
		t.Fatalf("got (%d, %v, %v), want (1, WorkflowKindInterp, nil)", id, kind, err)
	}

	// Error path: state dir is a file.
	f := filepath.Join(dir, "afile")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := CurrentWorkflowID(f, "sess"); err == nil {
		t.Error("CurrentWorkflowID on unreadable dir must error")
	}
}

func TestLoadRegistry_UserOverrides(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())

	reg, errs := LoadRegistry()
	if len(errs) != 0 {
		t.Fatalf("LoadRegistry errors: %v", errs)
	}
	if _, ok := reg.Lookup("dev"); !ok {
		t.Fatal("built-in dev workflow missing")
	}

	// Layer a user definition + a malformed one (reported, not fatal).
	userDir := filepath.Join(t.TempDir(), "workflows")
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		t.Fatal(err)
	}
	good := "name: customwf\nstages:\n  - id: s1\n    kind: agent_turn\n    role: worker\n    prompt: p\n"
	if err := os.WriteFile(filepath.Join(userDir, "custom.yaml"), []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "broken.yaml"), []byte("::nope"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userDir, "sub.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A directory entry is skipped, not an error.
	if err := os.MkdirAll(filepath.Join(userDir, "adir"), 0o755); err != nil {
		t.Fatal(err)
	}

	// Re-run with the env var now pointing at the parent of workflows/.
	root := filepath.Dir(userDir)
	t.Setenv("MILK_CONFIG_ROOT", root)
	reg2, errs2 := LoadRegistry()
	if len(errs2) == 0 {
		t.Fatal("malformed user definitions must be reported")
	}
	if _, ok := reg2.Lookup("customwf"); !ok {
		t.Error("user definition not registered")
	}
	// Broken file is skipped but the rest still loads.
	if _, ok := reg2.Lookup("dev"); !ok {
		t.Error("built-in must survive a broken user file")
	}
	// Registry from the first load still works (no mutation issues).
	if _, ok := reg.Lookup("dev"); !ok {
		t.Error("first registry broken")
	}
}

func TestLoadRegistry_DirError(t *testing.T) {
	// Make config.Dir() fail: UserHomeDir fails when HOME is unset and no
	// override/MILK_CONFIG_ROOT is set.
	t.Setenv("MILK_CONFIG_ROOT", "")
	t.Setenv("HOME", "")
	if os.Getenv("USERPROFILE") != "" {
		t.Setenv("USERPROFILE", "")
	}
	_, errs := LoadRegistry()
	if len(errs) == 0 {
		t.Skip("config.Dir() did not fail in this environment")
	}
	found := false
	for _, e := range errs {
		if strings.Contains(e.Error(), "resolving user workflows dir") {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected user workflows dir error, got %v", errs)
	}
}

func TestWorkflowPathHelpers(t *testing.T) {
	dir := "/state"
	if got := StatePath(dir, "s", 0); got != filepath.Join(dir, "s.workflow.json") {
		t.Errorf("StatePath id0 = %q", got)
	}
	if got := StatePath(dir, "s", 2); got != filepath.Join(dir, "s.workflow.2.json") {
		t.Errorf("StatePath id2 = %q", got)
	}
	if got := PlanPath(dir, "s", 2); got != filepath.Join(dir, "s.workflow.2.plan.md") {
		t.Errorf("PlanPath = %q", got)
	}
	if got := SprintPath(dir, "s", 0, 3); got != filepath.Join(dir, "s.workflow.sprint3.md") {
		t.Errorf("SprintPath = %q", got)
	}
	if got := FindingsPath(dir, "s", 1, 3); got != filepath.Join(dir, "s.workflow.1.findings3.md") {
		t.Errorf("FindingsPath = %q", got)
	}
	if got := InterpCheckpointPath(dir, "s", 1); got != filepath.Join(dir, "s.workflow.1.interp.json") {
		t.Errorf("InterpCheckpointPath = %q", got)
	}
}

func TestBackoff_NeverExceedsCap(t *testing.T) {
	p := RetryPolicy{Base: 10 * time.Millisecond, MaxBackoff: 100 * time.Millisecond}
	for i := 0; i < 30; i++ {
		if d := p.Backoff(i); d > p.MaxBackoff {
			t.Fatalf("Backoff(%d) = %v > cap", i, d)
		}
	}
	// Zero policy defaults kick in (must not be zero-delay).
	var zero RetryPolicy
	if d := zero.Backoff(0); d <= 0 {
		t.Fatalf("zero policy Backoff = %v", d)
	}
}
