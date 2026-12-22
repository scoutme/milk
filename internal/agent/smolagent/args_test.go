package smolagent

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/config"
)

func requireSh(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("sh"); err != nil {
		t.Skip("sh not available for fake binary tests")
	}
}

func TestNewArgBuilderDefaults(t *testing.T) {
	b := newArgBuilder(config.AgentConfig{})
	if b.bin != "milk-smolagent" {
		t.Errorf("default bin = %q", b.bin)
	}
	if b.modelType != "OpenAIModel" {
		t.Errorf("default modelType = %q", b.modelType)
	}
	if b.actionType != "code" {
		t.Errorf("default actionType = %q", b.actionType)
	}
	if b.maxSteps != 15 {
		t.Errorf("default maxSteps = %d, want 15", b.maxSteps)
	}

	b = newArgBuilder(config.AgentConfig{
		Bin: "/opt/sa", ModelType: "ChatAnthropic", Model: "m", URL: "http://u",
		APIKey: "k", ActionType: "tool", MaxSteps: 3,
		SmolagentTools: []string{"python_executor"}, AuthorizedImports: []string{"pandas"},
	})
	if b.bin != "/opt/sa" || b.modelType != "ChatAnthropic" || b.actionType != "tool" || b.maxSteps != 3 {
		t.Errorf("builder = %+v", b)
	}
}

func TestBaseArgs(t *testing.T) {
	// Fully populated.
	b := &argBuilder{
		bin: "milk-smolagent", modelType: "OpenAIModel", modelID: "gpt-4",
		apiBase: "http://v1", apiKey: "sk", actionType: "code",
		tools: []string{"python_executor", "terminal"}, authorizedImports: []string{"numpy"},
		maxSteps: 7,
	}
	got := strings.Join(b.BaseArgs(), " ")
	for _, want := range []string{
		"--model-type OpenAIModel", "--model-id gpt-4", "--api-base http://v1",
		"--api-key sk", "--action-type code",
		"--tools python_executor terminal",
		"--authorized-imports numpy", "--max-steps 7",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("BaseArgs missing %q in %q", want, got)
		}
	}
	// Order: --tools must precede its values, --max-steps last.
	if !strings.HasSuffix(got, "--max-steps 7") {
		t.Errorf("max-steps not last: %q", got)
	}
	if strings.Index(got, "--tools") > strings.Index(got, "python_executor") {
		t.Errorf("--tools flag after its values: %q", got)
	}

	// Sparse: optional flags omitted, defaults still applied.
	s := (&argBuilder{modelType: "T", actionType: "a", maxSteps: 1}).BaseArgs()
	sj := strings.Join(s, " ")
	for _, absent := range []string{"--model-id", "--api-base", "--api-key", "--tools", "--authorized-imports"} {
		if strings.Contains(sj, absent) {
			t.Errorf("sparse BaseArgs contains %q: %q", absent, sj)
		}
	}
	if !strings.Contains(sj, "--max-steps 1") {
		t.Errorf("sparse BaseArgs missing max-steps: %q", sj)
	}
}

func TestFirstAndResumeArgs(t *testing.T) {
	b := &argBuilder{}
	args := b.FirstArgs("sid-1", "do the thing", []string{"f1.txt", "f2.txt"})
	want := []string{"--session-id", "sid-1", "--append-system-prompt-file", "f1.txt",
		"--append-system-prompt-file", "f2.txt", "--", "do the thing"}
	if strings.Join(args, "|") != strings.Join(want, "|") {
		t.Errorf("FirstArgs = %v, want %v", args, want)
	}
	res := b.ResumeArgs("sid-1", "do the thing", nil)
	if strings.Join(res, "|") != "--session-id|sid-1|--|do the thing" {
		t.Errorf("ResumeArgs = %v", res)
	}
}

func TestEnvStrip(t *testing.T) {
	if got := (&argBuilder{}).EnvStrip(); got != nil {
		t.Errorf("EnvStrip = %v, want nil", got)
	}
}

func TestPing(t *testing.T) {
	requireSh(t)
	dir := t.TempDir()
	good := filepath.Join(dir, "milk-smolagent")
	if err := os.WriteFile(good, []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := (&argBuilder{bin: good}).Ping(); err != nil {
		t.Errorf("Ping(fake) = %v, want nil", err)
	}
	err := (&argBuilder{bin: filepath.Join(dir, "nope")}).Ping()
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Errorf("Ping(missing) = %v, want 'not available'", err)
	}
}

func TestNew(t *testing.T) {
	a := New(config.AgentConfig{Bin: "/opt/sa", Model: "m"})
	if a == nil {
		t.Fatal("New returned nil")
	}
	if !a.SupportsNativeMCP() {
		t.Errorf("milk-smolagent must report native MCP support")
	}
}
