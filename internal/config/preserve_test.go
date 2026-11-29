package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The stability contract: keys a config file carries that THIS Config type
// does not know must survive a load/save cycle (forward compatibility for the
// hand-edited file), while known keys always come from the live config
// (deletions must persist).

func writeLocalFixture(t *testing.T, dir, content string) {
	t.Helper()
	p := filepath.Join(dir, ".milk")
	if err := os.MkdirAll(p, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "config.json"), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readLocalJSON(t *testing.T, dir string) map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, ".milk", "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	m := decodeNumberedObject(data)
	if m == nil {
		t.Fatalf("saved local config is not a JSON object:\n%s", data)
	}
	return m
}

func pvObj(t *testing.T, m map[string]any, key string) map[string]any {
	t.Helper()
	o, ok := m[key].(map[string]any)
	if !ok {
		t.Fatalf("key %q missing or not an object in %v", key, m)
	}
	return o
}

func pvArr(t *testing.T, m map[string]any, key string) []any {
	t.Helper()
	a, ok := m[key].([]any)
	if !ok {
		t.Fatalf("key %q missing or not an array in %v", key, m)
	}
	return a
}

// pvNum renders a decoded JSON value for comparison (json.Number or float64
// both print as bare digits for integer values).
func pvNum(v any) string { return fmt.Sprintf("%v", v) }

const preserveFixture = `{
  "colorization": "ansi256",
  "future_section": {"mode": "x", "nested": {"deep": true}},
  "otel": {"warn_mb": 40, "future_metric": 9},
  "agents": [
    {"name": "mimo-local", "model": "mimo-v2.6-flash", "url": "http://example.invalid", "future_agent_field": "keep"},
    {"name": "ghost", "model": "old-model"}
  ]
}`

// Unknown keys (top-level block, nested sub-key, per-agent field) are
// re-injected on save; a known change made through the typed config persists.
func TestSaveLocalIn_PreservesUnknownKeys(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	ResetLoadFailedState()
	dir := t.TempDir()
	writeLocalFixture(t, dir, preserveFixture)

	_, _, merged, hasLocal, err := LoadWithLocalIn(dir)
	if err != nil || !hasLocal {
		t.Fatalf("load: hasLocal=%v err=%v", hasLocal, err)
	}
	merged.Colorization = "mono" // a known, user-visible change

	if err := SaveLocalIn(merged, dir); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := readLocalJSON(t, dir)

	fut := pvObj(t, got, "future_section")
	if fut["mode"] != "x" {
		t.Errorf("unknown top-level block lost: future_section=%v", fut)
	}
	if nested, ok := fut["nested"].(map[string]any); !ok || nested["deep"] != true {
		t.Errorf("unknown nested object lost: %v", fut)
	}
	otel := pvObj(t, got, "otel")
	if pvNum(otel["future_metric"]) != "9" {
		t.Errorf("unknown otel sub-key lost: otel=%v", otel)
	}
	if pvNum(otel["warn_mb"]) != "40" {
		t.Errorf("known otel value should persist: otel=%v", otel)
	}
	agents := pvArr(t, got, "agents")
	if len(agents) != 2 {
		t.Fatalf("agents lost: %v", agents)
	}
	a0, _ := agents[0].(map[string]any)
	if a0["future_agent_field"] != "keep" {
		t.Errorf("unknown agent field lost: %v", a0)
	}
	if a0["model"] != "mimo-v2.6-flash" {
		t.Errorf("known agent field lost: %v", a0)
	}
	if got["colorization"] != "mono" {
		t.Errorf("known change not persisted: colorization=%v", got["colorization"])
	}
}

// Deletion of KNOWN content propagates: dropping an agent and clearing a
// field must not be resurrected by the preservation pass, while the sibling
// unknown fields of the surviving agent stay.
func TestSaveLocalIn_KnownDeletionPropagates(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	ResetLoadFailedState()
	dir := t.TempDir()
	writeLocalFixture(t, dir, preserveFixture)

	_, _, merged, hasLocal, err := LoadWithLocalIn(dir)
	if err != nil || !hasLocal {
		t.Fatalf("load: hasLocal=%v err=%v", hasLocal, err)
	}
	merged.Agents[0].URL = ""         // clear a known field
	merged.Agents = merged.Agents[:1] // remove the "ghost" agent

	if err := SaveLocalIn(merged, dir); err != nil {
		t.Fatalf("save: %v", err)
	}
	got := readLocalJSON(t, dir)

	agents := pvArr(t, got, "agents")
	if len(agents) != 1 {
		t.Fatalf("deleted agent resurrected: %v", agents)
	}
	a0, _ := agents[0].(map[string]any)
	if _, present := a0["url"]; present {
		t.Errorf("cleared url resurrected: %v", a0)
	}
	if a0["future_agent_field"] != "keep" {
		t.Errorf("surviving agent's unknown field lost: %v", a0)
	}
}

// The state-root save path (Save) gets the same treatment.
func TestSaveGlobal_PreservesUnknownKeys(t *testing.T) {
	root := t.TempDir()
	t.Setenv("MILK_CONFIG_ROOT", root)
	ResetLoadFailedState()
	fixture := `{"future_section": {"mode": "g"}, "agents": [{"name": "a", "future_agent_field": "keep"}]}`
	if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg, err := Load()
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if err := Save(cfg); err != nil {
		t.Fatalf("save: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		t.Fatal(err)
	}
	got := decodeNumberedObject(data)
	if got == nil {
		t.Fatalf("saved global config is not an object:\n%s", data)
	}
	fut := pvObj(t, got, "future_section")
	if fut["mode"] != "g" {
		t.Errorf("unknown top-level block lost: %v", fut)
	}
	agents := pvArr(t, got, "agents")
	if len(agents) != 1 {
		t.Fatalf("agents lost: %v", agents)
	}
	a0, _ := agents[0].(map[string]any)
	if a0["future_agent_field"] != "keep" {
		t.Errorf("unknown agent field lost: %v", a0)
	}
}

// Unit: fast path returns typed byte-for-byte; broken/foreign prev is ignored;
// numbers round-trip exactly; only same-name array entries receive unknown
// fields and unmatched prev entries never resurrect.
func TestPreserveUnknownKeys(t *testing.T) {
	typed := []byte("{\n  \"colorization\": \"mono\"\n}")

	t.Run("fast path is byte-identical", func(t *testing.T) {
		prev := []byte(`{"colorization": "ansi256"}`)
		if got := string(PreserveUnknownKeys(prev, typed, Config{})); got != string(typed) {
			t.Errorf("known-only prev must return typed unchanged, got:\n%s", got)
		}
	})

	t.Run("broken prev is ignored", func(t *testing.T) {
		for _, prev := range [][]byte{nil, []byte("{"), []byte("[]"), []byte(`"str"`)} {
			if got := string(PreserveUnknownKeys(prev, typed, Config{})); got != string(typed) {
				t.Errorf("prev=%q must return typed unchanged, got:\n%s", prev, got)
			}
		}
	})

	t.Run("unknown keys added, numbers exact", func(t *testing.T) {
		prev := []byte(`{"future_big": 9007199254740993, "otel": {"future_metric": 9}}`)
		// typed includes the otel object a real Config marshal always emits
		// (no omitempty), so the nested unknown key has somewhere to land.
		typedOtel := []byte(`{"colorization": "mono", "otel": {}}`)
		out := string(PreserveUnknownKeys(prev, typedOtel, Config{}))
		for _, want := range []string{"9007199254740993", "future_metric", "colorization"} {
			if !strings.Contains(out, want) {
				t.Errorf("missing %q in:\n%s", want, out)
			}
		}
	})

	t.Run("array entries match by name", func(t *testing.T) {
		// typed carries one agent; prev carries it (with an unknown field) plus
		// a "ghost" entry this version does not have.
		typedArr := []byte(`{"agents": [{"name": "mimo-local"}]}`)
		prev := []byte(`{"agents": [{"name": "mimo-local", "future_agent_field": "keep"}, {"name": "ghost", "future_agent_field": "nope"}]}`)
		out := string(PreserveUnknownKeys(prev, typedArr, Config{}))
		if !strings.Contains(out, "future_agent_field") || !strings.Contains(out, "keep") {
			t.Errorf("matched entry's unknown field lost:\n%s", out)
		}
		if strings.Contains(out, "ghost") || strings.Contains(out, "nope") {
			t.Errorf("unmatched prev entry must not resurrect:\n%s", out)
		}
	})
}
