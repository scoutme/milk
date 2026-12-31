package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
)

// sampleLayout is a realistic state root with the members a bundle should pick
// up plus distractors it must leave alone.
func sampleLayout(t *testing.T) map[string]string {
	t.Helper()
	ts := time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)
	return map[string]string{
		"memory/global.json":                 storeFileJSON(t, emptyStore()),
		"memory/global-archive.jsonl":        "{\"archived_at\":\"2026-01-01T00:00:00Z\",\"percept\":{\"id\":\"p1\"}}\n",
		"memory/sess-mem.json":               storeFileJSON(t, emptyStore()),
		"sessions/uuid-1.json":               sessionJSON(t, "uuid-1", "first", "/proj/a", ts),
		"sessions/uuid-2.json":               sessionJSON(t, "uuid-2", "second", "/proj/b", ts),
		"sessions/uuid-1.history":            "/ls\n/go\n",
		"sessions/uuid-1.workflow.0.json":    "{\"workflow_name\":\"dev\"}",
		"sessions/uuid-1.workflow.0.plan.md": "# plan",
		"sessions/index.json":                `{"/proj/a":[{"id":"uuid-1"}]}`,
		"config.json":                        `{"agents":{}}`,
		"otel/trace.jsonl":                   `{"span":1}` + "\n",
		"dumps/dump-1.txt":                   "transcript",
		"plugins/evil.json":                  `{"should":"not be collected"}`,
		"memory/stray.txt":                   "not a store",
	}
}

func emptyStore() memory.StoreFile { return memory.StoreFile{} }

func TestExportCollectsExpectedMembers(t *testing.T) {
	root := writeStateRoot(t, sampleLayout(t))
	dest := filepath.Join(t.TempDir(), "bundle.tar.gz")

	res, err := Export(ExportOptions{StateRoot: root, DestPath: dest, Hostname: "h", MilkVersion: "v9"})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	bundle, err := Read(dest)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}

	// Sessions + sidecars + workflow artefacts present.
	for _, want := range []string{
		"sessions/uuid-1.json", "sessions/uuid-2.json",
		"sessions/uuid-1.history",
		"sessions/uuid-1.workflow.0.json", "sessions/uuid-1.workflow.0.plan.md",
		"memory/global.json", "memory/sess-mem.json", "memory/global-archive.jsonl",
	} {
		if _, ok := bundle.Files[want]; !ok {
			t.Errorf("missing expected member %q", want)
		}
	}
	// index.json and every distractor must be absent.
	for _, unwanted := range []string{
		"sessions/index.json", "otel/trace.jsonl", "dumps/dump-1.txt",
		"plugins/evil.json", "memory/stray.txt", "config.json",
	} {
		if _, ok := bundle.Files[unwanted]; ok {
			t.Errorf("unexpected member %q collected", unwanted)
		}
	}

	// Manifest provenance and counts.
	if res.Manifest.Hostname != "h" || res.Manifest.MilkVersion != "v9" {
		t.Errorf("provenance = %+v", res.Manifest)
	}
	if res.Manifest.Counts.Sessions != 2 {
		t.Errorf("session count = %d, want 2", res.Manifest.Counts.Sessions)
	}
	if res.Manifest.Counts.MemoryFiles != 2 {
		t.Errorf("memory file count = %d, want 2", res.Manifest.Counts.MemoryFiles)
	}
	if res.Manifest.Counts.Sidecars != 3 { // history + 2 workflow artefacts
		t.Errorf("sidecar count = %d, want 3", res.Manifest.Counts.Sidecars)
	}
	if res.Manifest.StateRoot != root {
		t.Errorf("state root = %q, want %q", res.Manifest.StateRoot, root)
	}
}

func TestExportIncludeConfig(t *testing.T) {
	root := writeStateRoot(t, sampleLayout(t))
	dest := filepath.Join(t.TempDir(), "bundle.tar.gz")

	res, err := Export(ExportOptions{StateRoot: root, DestPath: dest, IncludeConfig: true})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if !res.Manifest.Counts.Config {
		t.Error("config should be counted when included")
	}
	bundle, err := Read(dest)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if _, ok := bundle.Files["config.json"]; !ok {
		t.Error("config.json not collected with --include-config")
	}
}

func TestExportEmptyStateRoot(t *testing.T) {
	root := t.TempDir() // no memory/ or sessions/ dirs at all
	dest := filepath.Join(t.TempDir(), "bundle.tar.gz")
	res, err := Export(ExportOptions{StateRoot: root, DestPath: dest})
	if err != nil {
		t.Fatalf("Export on empty root: %v", err)
	}
	if len(res.Manifest.Files) != 0 {
		t.Errorf("empty root produced %d members", len(res.Manifest.Files))
	}
	// The bundle is still readable (manifest only).
	if _, err := Read(dest); err != nil {
		t.Fatalf("Read empty bundle: %v", err)
	}
}

func TestExportUsesConfigDirWhenNoRoot(t *testing.T) {
	// With no StateRoot, Export falls back to config.Dir(); point it at a temp
	// root via SetRoot so the test never touches ~/.milk.
	tmp := t.TempDir()
	prev := config.SetRoot(tmp)
	defer config.SetRoot(prev)
	if err := os.MkdirAll(filepath.Join(tmp, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "memory", "global.json"),
		[]byte(storeFileJSON(t, memory.StoreFile{})), 0o600); err != nil {
		t.Fatal(err)
	}
	dest := filepath.Join(t.TempDir(), "bundle.tar.gz")
	res, err := Export(ExportOptions{DestPath: dest})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if res.Manifest.StateRoot != tmp {
		t.Errorf("state root = %q, want %q", res.Manifest.StateRoot, tmp)
	}
	if res.Manifest.Counts.MemoryFiles != 1 {
		t.Errorf("memory files = %d, want 1", res.Manifest.Counts.MemoryFiles)
	}
}
