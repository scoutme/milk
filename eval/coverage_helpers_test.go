package eval

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/transport/streamjson"
)

// --- adapter_milk pure helpers (usageToTokens/normalizeJSON/rawText were ~67%) ---

func TestUsageToTokensCoverage(t *testing.T) {
	if got := usageToTokens(nil); got != (TokenUsage{}) {
		t.Errorf("nil = %+v, want zero", got)
	}
	got := usageToTokens(&streamjson.Usage{
		InputTokens: 3, OutputTokens: 4, CacheRead: 5, CacheCreation: 6,
	})
	want := TokenUsage{InputTokens: 3, OutputTokens: 4, CacheRead: 5, CacheCreate: 6}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestNormalizeJSONCoverage(t *testing.T) {
	if got, err := normalizeJSON(nil); err != nil || got != "{}" {
		t.Errorf("empty = %q %v, want {} nil", got, err)
	}
	if got, err := normalizeJSON(json.RawMessage(`{ "a" : 1 }`)); err != nil || got != `{"a":1}` {
		t.Errorf("compact = %q %v", got, err)
	}
	if _, err := normalizeJSON(json.RawMessage(`{bad`)); err == nil || !strings.Contains(err.Error(), "not valid JSON") {
		t.Errorf("invalid = %v, want not-valid-JSON error", err)
	}
}

func TestRawTextCoverage(t *testing.T) {
	if got := rawText(nil); got != "" {
		t.Errorf("empty = %q", got)
	}
	if got := rawText(json.RawMessage(`"plain string"`)); got != "plain string" {
		t.Errorf("string = %q", got)
	}
	if got := rawText(json.RawMessage(`{"k":"v"}`)); got != `{"k":"v"}` {
		t.Errorf("structured = %q", got)
	}
}

// --- experiment resolveBinary error path ---

func TestResolveBinaryMissingPrebuilt(t *testing.T) {
	v := Version{Label: "v1", MilkBinary: filepath.Join(t.TempDir(), "no-such-milk")}
	if _, err := v.resolveBinary(); err == nil || !strings.Contains(err.Error(), "milk_binary") {
		t.Errorf("missing binary = %v, want milk_binary error", err)
	}
	if got := (Version{Label: "x"}).label(); got != "x" {
		t.Errorf("explicit label = %q", got)
	}
	if got := (Version{MilkBinary: filepath.Join("dir", "bin")}).label(); got != "bin" {
		t.Errorf("binary basename label = %q", got)
	}
}

// --- pi liveAgentDir env branch ---

func TestLiveAgentDirEnv(t *testing.T) {
	custom := t.TempDir()
	t.Setenv("PI_CODING_AGENT_DIR", custom)
	if got := liveAgentDir(); got != custom {
		t.Errorf("liveAgentDir = %q, want %q", got, custom)
	}
}

// --- judge construction error paths ---

func TestNewJudgeFromConfigErrors(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	// Active agent has no URL → judge construction fails.
	cfg := `{"agent":"nourl","agents":[{"name":"nourl"},{"name":"j","url":"http://127.0.0.1:9"}]}`
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := NewJudgeFromConfig(""); err == nil {
		t.Error("no URL configured: want error")
	}
	// Unknown agent name.
	if _, err := NewJudgeFromConfig("no-such-agent"); err == nil {
		t.Error("unknown judge agent: want error")
	}
	if j, err := NewJudgeFromConfig("j"); err != nil || j.URL == "" {
		t.Errorf("valid judge = %+v, %v", j, err)
	}
}

// --- result persistence error paths ---

func TestResultsPersistenceErrors(t *testing.T) {
	// loadResults: unparseable JSON.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "results.json"), []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadResults(dir); err == nil || !strings.Contains(err.Error(), "parsing results JSON") {
		t.Errorf("garbage results = %v, want parsing error", err)
	}
	// writeResults: output dir cannot be created (a file is in the way).
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writeResults(filepath.Join(blocker, "sub"), nil); err == nil {
		t.Error("writeResults into a file path: want error")
	}
	// loadResults: missing file.
	if _, err := loadResults(filepath.Join(t.TempDir(), "empty")); err == nil {
		t.Error("missing results.json: want error")
	}
}
