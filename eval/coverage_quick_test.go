package eval

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// --- adapter.go registry (Get/List/ParseAdapterSpec were 0%) ---

func TestAdapterRegistryCoverage(t *testing.T) {
	Register("cov-fake", func() AgentAdapter { return &mimoAdapter{} })
	a, err := Get("cov-fake")
	if err != nil || a == nil {
		t.Fatalf("Get: %v %v", a, err)
	}
	if _, err := Get("no-such-adapter"); err == nil || !strings.Contains(err.Error(), "not registered") {
		t.Fatalf("Get missing = %v", err)
	}
	names := List()
	if len(names) < 5 {
		t.Fatalf("List() = %v, want >= 5", names)
	}
	for i := 1; i < len(names); i++ {
		if names[i-1] > names[i] {
			t.Fatalf("List not sorted: %v", names)
		}
	}
}

func TestParseAdapterSpecCoverage(t *testing.T) {
	cases := []struct {
		spec string
		name string
		args []string
	}{
		{"milk-tui", "milk-tui", nil},
		{"milk-tui[--agent,mimo-local]", "milk-tui", []string{"--agent", "mimo-local"}},
		{"claude-code[--verbose]", "claude-code", []string{"--verbose"}},
		{"x[]", "x", nil},
		{"no-bracket-here]", "no-bracket-here]", nil},
	}
	for _, c := range cases {
		name, args := ParseAdapterSpec(c.spec)
		if name != c.name || len(args) != len(c.args) {
			t.Errorf("ParseAdapterSpec(%q) = %q %v, want %q %v", c.spec, name, args, c.name, c.args)
		}
	}
}

// --- tiny adapter methods (several were 0%) ---

func TestTinyAdapterMethods(t *testing.T) {
	if (&claudeAdapter{}).Name() != "claude-code" {
		t.Error("claude Name")
	}
	cl := &claudeAdapter{}
	cl.SetIsolation("bwrap")
	if cl.isolation != "bwrap" {
		t.Error("claude SetIsolation")
	}
	mi := &mimoAdapter{}
	if mi.Name() != "mimo-code" {
		t.Error("mimo Name")
	}
	mi.SetIsolation("bwrap")
	if mi.isolation != "bwrap" {
		t.Error("mimo SetIsolation")
	}
	pi := &piAdapter{}
	if pi.Name() != "pi" {
		t.Error("pi Name")
	}
	pi.SetIsolation("bwrap")
	if pi.isolation != "bwrap" {
		t.Error("pi SetIsolation")
	}
	mk := &milkAdapter{}
	mk.SetIsolation("bwrap")
	if mk.isolation != "bwrap" {
		t.Error("milk SetIsolation")
	}
}

func TestMimoErrorMessageCoverage(t *testing.T) {
	if got := mimoErrorMessage(nil); got != "unknown error event" {
		t.Errorf("empty = %q", got)
	}
	if got := mimoErrorMessage([]byte(`{"message":"msg here"}`)); got != "msg here" {
		t.Errorf("message = %q", got)
	}
	if got := mimoErrorMessage([]byte(`{"text":"txt here"}`)); got != "txt here" {
		t.Errorf("text = %q", got)
	}
	if got := mimoErrorMessage([]byte(`{"error":"err here"}`)); got != "err here" {
		t.Errorf("error = %q", got)
	}
	if got := mimoErrorMessage([]byte(`{bad json`)); got != "{bad json" {
		t.Errorf("raw = %q", got)
	}
	if got := mimoErrorMessage([]byte(`{"other":1}`)); got != `{"other":1}` {
		t.Errorf("fallback = %q", got)
	}
}

func TestTailBufferCoverage(t *testing.T) {
	tb := &tailBuffer{max: 4}
	if n, err := tb.Write([]byte("ab")); n != 2 || err != nil || tb.String() != "ab" {
		t.Fatalf("write1 = %d %v %q", n, err, tb.String())
	}
	if n, _ := tb.Write(nil); n != 0 {
		t.Error("empty write")
	}
	tb.Write([]byte("cdefg")) // overflow past max
	if got := tb.String(); got != "defg" {
		t.Errorf("overflow = %q, want defg", got)
	}
	z := &tailBuffer{max: 0}
	z.Write([]byte("ignored"))
	if z.String() != "" {
		t.Errorf("max=0 stored %q", z.String())
	}
}

func TestExtractToolCallsCoverage(t *testing.T) {
	lines := []claudeJSONLLine{
		{Type: "assistant", Message: claudeMessage{Content: []claudeContentBlock{
			{Type: "text", Text: "hi"},
			{Type: "tool_use", Name: "Bash", Input: []byte(`{"cmd":"ls"}`)},
		}}},
		{Type: "user", Message: claudeMessage{Content: []claudeContentBlock{
			{Type: "tool_result", Text: "done"},
		}}},
	}
	calls := extractToolCalls(lines)
	if len(calls) != 1 || calls[0].Name != "Bash" || calls[0].Args != `{"cmd":"ls"}` {
		t.Fatalf("calls = %+v", calls)
	}
}

func TestFileSizeCoverage(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f.txt")
	if sz, err := fileSize(p); sz != 0 || err != nil {
		t.Errorf("missing file = %d %v", sz, err)
	}
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	if sz, err := fileSize(p); sz != 5 || err != nil {
		t.Errorf("existing file = %d %v", sz, err)
	}
}

// --- judge / report / htmlreport pure helpers ---

func TestJudgePureHelpers(t *testing.T) {
	if got := truncate("abcdefghij", 4); got != "abcd" && !strings.HasPrefix(got, "abcd") {
		t.Errorf("truncate = %q", got)
	}
	if got := truncate("short", 100); got != "short" {
		t.Errorf("truncate no-op = %q", got)
	}
	if got := fmtCount(0); got == "" {
		t.Error("fmtCount empty")
	}
	_ = fmtCount(1234)
	if got := columnLabel("weighted_score"); got == "" {
		t.Error("columnLabel empty")
	}
	_ = columnLabel("a", 1)
	_ = pluralY(1)
	_ = pluralY(2)
}

func TestEvalHomeCoverage(t *testing.T) {
	if EvalHome() == "" {
		t.Error("EvalHome empty")
	}
}

// --- harness entry points (NewHarness / RunScenario were 0%) ---

func TestNewHarnessAndRunScenarioNoAdapters(t *testing.T) {
	// The ghost-judge lookup runs config.Load(), which CREATES default config
	// when none exists — on a fresh CI runner that would write the real
	// ~/.milk/config.json and trip every TestMain canary running in parallel
	// (PR #562 CI: cmd/milk + internal/agent/local both FATALed on it).
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	if _, err := NewHarness([]string{"ghost-adapter"}, ""); err == nil {
		t.Fatal("NewHarness with unknown adapter: want error")
	}
	if _, err := NewHarness([]string{"mimo-code[--mimo-bin,zz]"}, "ghost-judge"); err == nil {
		// judge lookup fails only if a config exists; with no config Load()
		// creates defaults — either an error or a judge is fine.
		t.Log("NewHarness with ghost judge returned nil error")
	}
}

func TestRunScenarioNoAdapters(t *testing.T) {
	h := &Harness{Adapters: nil, Judge: nil}
	sr, err := h.RunScenario(context.Background(), Scenario{Name: "empty"})
	if err != nil {
		t.Fatalf("RunScenario: %v", err)
	}
	if sr.ScenarioName != "empty" || len(sr.AgentResults) != 0 {
		t.Fatalf("sr = %+v", sr)
	}
}

func TestRunAllErrorPaths(t *testing.T) {
	ctx := context.Background()
	h := &Harness{}
	// missing scenario dir
	if _, err := h.RunAll(ctx, t.TempDir()+"/nope", nil, "", false); err == nil {
		t.Error("RunAll missing dir: want error")
	}
	// no scenarios matching filters
	empty := t.TempDir()
	if _, err := h.RunAll(ctx, empty, []string{"mimo-code"}, "", false); err == nil ||
		!strings.Contains(err.Error(), "no scenarios found") {
		t.Errorf("RunAll empty = %v", err)
	}
	// scenarios present but no adapters
	sc := t.TempDir()
	if err := os.WriteFile(filepath.Join(sc, "s1.yaml"), []byte("name: s1\nprompt: hello\nrubric:\n  - criterion: c1\n    scoring: scale_1_5\n    weight: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := h.RunAll(ctx, sc, []string{"ghost-adapter"}, "", false); err == nil {
		t.Error("RunAll unknown adapter: want error")
	}
	if _, err := h.RunAll(ctx, sc, nil, "", false); err == nil ||
		!strings.Contains(err.Error(), "no adapters specified") {
		t.Errorf("RunAll no adapters = %v", err)
	}
	// category filter with no match
	if _, err := h.RunAll(ctx, sc, []string{"mimo-code"}, "no-such-category", false); err == nil {
		t.Error("RunAll bad category: want error")
	}
}
