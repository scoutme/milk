package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/memory"
)

var testNow = time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)

// exportToBundle exports src into a bundle at dest and returns dest.
func exportToBundle(t *testing.T, src map[string]string) string {
	t.Helper()
	root := writeStateRoot(t, src)
	dest := filepath.Join(t.TempDir(), "bundle.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: root, DestPath: dest}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	return dest
}

func TestImportNewSessionsAndRegeneratesIndex(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"memory/global.json": storeFileJSON(t, memory.StoreFile{}),
		"sessions/s1.json":   sessionJSON(t, "s1", "one", "/proj/a", testNow),
		"sessions/s2.json":   sessionJSON(t, "s2", "two", "/proj/b", testNow),
	})
	target := t.TempDir()

	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.SessionsAdded != 2 || res.SessionsSkipped != 0 {
		t.Errorf("counts = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(target, "sessions", "s1.json")); err != nil {
		t.Errorf("s1.json not written: %v", err)
	}
	idx := readIndex(t, target)
	if len(idx) != 2 {
		t.Errorf("index has %d cwd keys, want 2: %v", len(idx), idx)
	}
	if _, ok := idx["/proj/a"]; !ok {
		t.Error("index missing /proj/a")
	}
	if _, ok := idx["/proj/b"]; !ok {
		t.Error("index missing /proj/b")
	}
}

func TestImportSkipsExistingUnlessForce(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"sessions/s1.json": sessionJSON(t, "s1", "from-bundle", "/proj/a", testNow),
	})
	// Target already has s1 with a different name.
	target := writeStateRoot(t, map[string]string{
		"sessions/s1.json": sessionJSON(t, "s1", "local-copy", "/proj/a", testNow.Add(-time.Hour)),
	})

	// Without force: skipped, local copy untouched.
	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.SessionsSkipped != 1 || res.SessionsOverwrite != 0 {
		t.Errorf("counts = %+v", res)
	}
	if got := sessionName(t, target, "s1"); got != "local-copy" {
		t.Errorf("local session clobbered without --force: name = %q", got)
	}

	// With force: overwritten by the bundle version.
	res, err = Import(ImportOptions{StateRoot: target, BundlePath: bundle, Force: true})
	if err != nil {
		t.Fatalf("Import --force: %v", err)
	}
	if res.SessionsOverwrite != 1 {
		t.Errorf("overwrite count = %+v", res)
	}
	if got := sessionName(t, target, "s1"); got != "from-bundle" {
		t.Errorf("session not overwritten with --force: name = %q", got)
	}
}

func TestImportRemapCWD(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"sessions/s1.json": sessionJSON(t, "s1", "one", "/old/path", testNow),
	})
	target := t.TempDir()

	res, err := Import(ImportOptions{
		StateRoot:  target,
		BundlePath: bundle,
		RemapCWD:   map[string]string{"/old/path": "/new/path"},
	})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.SessionsAdded != 1 {
		t.Errorf("counts = %+v", res)
	}
	// The session file's cwd field is rewritten.
	if got := sessionCWD(t, target, "s1"); got != "/new/path" {
		t.Errorf("session cwd = %q, want /new/path", got)
	}
	// The index is keyed by the new cwd, not the old one.
	idx := readIndex(t, target)
	if _, ok := idx["/new/path"]; !ok {
		t.Errorf("index missing remapped /new/path: %v", idx)
	}
	if _, ok := idx["/old/path"]; ok {
		t.Error("index still keyed by old cwd")
	}
}

func TestImportRemapCWDPreservesUnknownFields(t *testing.T) {
	// A session document with a field this milk version does not know about.
	raw := `{"id":"s1","cwd":"/old/path","name":"one","future_field":{"nested":true},"history":[]}`
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	if err := os.MkdirAll(filepath.Join(src, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "sessions", "s1.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(dir, "b.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: src, DestPath: bundle}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	target := t.TempDir()
	if _, err := Import(ImportOptions{
		StateRoot:  target,
		BundlePath: bundle,
		RemapCWD:   map[string]string{"/old/path": "/new/path"},
	}); err != nil {
		t.Fatalf("Import: %v", err)
	}
	got := readFile(t, filepath.Join(target, "sessions", "s1.json"))
	if !strings.Contains(got, `"future_field"`) {
		t.Errorf("unknown field dropped during remap: %s", got)
	}
	if !strings.Contains(got, "/new/path") {
		t.Errorf("cwd not remapped: %s", got)
	}
}

func TestImportSidecars(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"sessions/s1.json":               sessionJSON(t, "s1", "one", "/proj/a", testNow),
		"sessions/s1.history":            "/ls\n",
		"sessions/s1.workflow.0.json":    `{"workflow_name":"dev"}`,
		"sessions/s1.workflow.0.plan.md": "# plan",
	})
	target := t.TempDir()
	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.SidecarsWritten != 3 {
		t.Errorf("sidecars = %d, want 3", res.SidecarsWritten)
	}
	for _, rel := range []string{
		"sessions/s1.history",
		"sessions/s1.workflow.0.json",
		"sessions/s1.workflow.0.plan.md",
	} {
		if _, err := os.Stat(filepath.Join(target, filepath.FromSlash(rel))); err != nil {
			t.Errorf("sidecar %s not written: %v", rel, err)
		}
	}
}

func TestImportMemoryMerge(t *testing.T) {
	older := testNow.Add(-48 * time.Hour)
	newer := testNow
	// Source: P1 (new) + P2 (newer than target's).
	srcStore := memory.StoreFile{Percepts: []memory.Percept{
		percept("P1", "new percept", newer),
		percept("P2", "P2 from bundle", newer),
	}}
	bundle := exportToBundle(t, map[string]string{
		"memory/global.json": storeFileJSON(t, srcStore),
	})
	// Target: P2 (older) + P3 (local-only).
	tgtStore := memory.StoreFile{Percepts: []memory.Percept{
		percept("P2", "P2 local", older),
		percept("P3", "local only", older),
	}}
	target := writeStateRoot(t, map[string]string{
		"memory/global.json": storeFileJSON(t, tgtStore),
	})

	// Without force: P1 added, P2 and P3 kept (local wins).
	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.PerceptsAdded != 1 {
		t.Errorf("added = %d, want 1", res.PerceptsAdded)
	}
	if res.PerceptsSkipped != 1 {
		t.Errorf("skipped = %d, want 1 (P2 kept local)", res.PerceptsSkipped)
	}
	got := loadStore(t, target, "global.json")
	if content := perceptContent(got, "P2"); content != "P2 local" {
		t.Errorf("P2 clobbered without --force: %q", content)
	}
	if perceptContent(got, "P1") != "new percept" {
		t.Error("P1 not added")
	}
	if perceptContent(got, "P3") != "local only" {
		t.Error("P3 lost")
	}

	// With force: P2 replaced by the newer bundle version.
	target2 := writeStateRoot(t, map[string]string{
		"memory/global.json": storeFileJSON(t, tgtStore),
	})
	res, err = Import(ImportOptions{StateRoot: target2, BundlePath: bundle, Force: true})
	if err != nil {
		t.Fatalf("Import --force: %v", err)
	}
	if res.PerceptsMerged != 1 {
		t.Errorf("merged = %d, want 1 (P2 newer)", res.PerceptsMerged)
	}
	got2 := loadStore(t, target2, "global.json")
	if content := perceptContent(got2, "P2"); content != "P2 from bundle" {
		t.Errorf("P2 not updated with --force: %q", content)
	}
}

func TestImportArchiveAppendDedup(t *testing.T) {
	lineA := `{"archived_at":"2026-01-01T00:00:00Z","percept":{"id":"A"}}`
	lineB := `{"archived_at":"2026-02-01T00:00:00Z","percept":{"id":"B"}}`
	bundle := exportToBundle(t, map[string]string{
		"memory/global-archive.jsonl": lineA + "\n" + lineB + "\n",
	})
	// Target already holds lineA.
	target := writeStateRoot(t, map[string]string{
		"memory/global-archive.jsonl": lineA + "\n",
	})

	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.ArchiveAppended != 1 {
		t.Errorf("appended = %d, want 1 (B only)", res.ArchiveAppended)
	}
	got := readFile(t, filepath.Join(target, "memory", "global-archive.jsonl"))
	if strings.Count(got, `"id":"A"`) != 1 {
		t.Errorf("A duplicated: %s", got)
	}
	if strings.Count(got, `"id":"B"`) != 1 {
		t.Errorf("B missing or duplicated: %s", got)
	}
}

func TestImportDryRunWritesNothing(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"memory/global.json": storeFileJSON(t, memory.StoreFile{
			Percepts: []memory.Percept{percept("P1", "x", testNow)},
		}),
		"sessions/s1.json": sessionJSON(t, "s1", "one", "/proj/a", testNow),
	})
	target := t.TempDir()

	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle, DryRun: true})
	if err != nil {
		t.Fatalf("Import dry-run: %v", err)
	}
	if !res.DryRun {
		t.Error("DryRun flag not set in result")
	}
	if res.SessionsAdded != 1 || res.PerceptsAdded != 1 {
		t.Errorf("dry-run should still plan: %+v", res)
	}
	// Nothing on disk.
	if _, err := os.Stat(filepath.Join(target, "sessions", "s1.json")); err == nil {
		t.Error("dry-run wrote a session file")
	}
	if _, err := os.Stat(filepath.Join(target, "memory", "global.json")); err == nil {
		t.Error("dry-run wrote a memory file")
	}
}

func TestImportConfigOptIn(t *testing.T) {
	src := writeStateRoot(t, map[string]string{
		"config.json":        `{"agents":{}}`,
		"memory/global.json": storeFileJSON(t, memory.StoreFile{}),
	})
	bundle := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: src, DestPath: bundle, IncludeConfig: true}); err != nil {
		t.Fatalf("Export: %v", err)
	}

	// Without --import-config: warned, not written.
	target := t.TempDir()
	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.ConfigImported {
		t.Error("config should not be imported by default")
	}
	if !hasWarning(res.Warnings, "config.json") {
		t.Errorf("expected a config warning, got %v", res.Warnings)
	}
	if _, err := os.Stat(filepath.Join(target, "config.json")); err == nil {
		t.Error("config.json written without --import-config")
	}

	// With --import-config: written.
	target2 := t.TempDir()
	res, err = Import(ImportOptions{StateRoot: target2, BundlePath: bundle, ImportConfig: true})
	if err != nil {
		t.Fatalf("Import --import-config: %v", err)
	}
	if !res.ConfigImported {
		t.Error("config not imported with flag")
	}
	if _, err := os.Stat(filepath.Join(target2, "config.json")); err != nil {
		t.Errorf("config.json not written: %v", err)
	}
}

func TestImportMissingBundle(t *testing.T) {
	_, err := Import(ImportOptions{StateRoot: t.TempDir(), BundlePath: filepath.Join(t.TempDir(), "nope.tar.gz")})
	if err == nil {
		t.Fatal("importing a missing bundle should fail")
	}
}

func TestRoundTripExportImport(t *testing.T) {
	src := writeStateRoot(t, map[string]string{
		"memory/global.json": storeFileJSON(t, memory.StoreFile{
			Percepts: []memory.Percept{percept("P1", "durable", testNow)},
			Edges:    []memory.Edge{{From: "P1", To: "P2", Relation: memory.Relation("extends")}},
		}),
		"sessions/s1.json":    sessionJSON(t, "s1", "round", "/proj/x", testNow),
		"sessions/s1.history": "/hello\n",
	})
	bundle := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: src, DestPath: bundle}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	target := t.TempDir()
	if _, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle}); err != nil {
		t.Fatalf("Import: %v", err)
	}

	// Session present with its history.
	if _, err := os.Stat(filepath.Join(target, "sessions", "s1.json")); err != nil {
		t.Errorf("session missing after round-trip: %v", err)
	}
	if got := readFile(t, filepath.Join(target, "sessions", "s1.history")); got != "/hello\n" {
		t.Errorf("history = %q", got)
	}
	// Percept and edge present.
	store := loadStore(t, target, "global.json")
	if perceptContent(store, "P1") != "durable" {
		t.Error("percept missing after round-trip")
	}
	if len(store.Edges) != 1 {
		t.Errorf("edges = %d, want 1", len(store.Edges))
	}
}

// --- test helpers ----------------------------------------------------------

func readIndex(t *testing.T, root string) map[string][]indexEntry {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(root, "sessions", "index.json"))
	if err != nil {
		t.Fatalf("read index: %v", err)
	}
	var idx map[string][]indexEntry
	if err := json.Unmarshal(data, &idx); err != nil {
		t.Fatalf("parse index: %v", err)
	}
	return idx
}

func sessionName(t *testing.T, root, id string) string {
	t.Helper()
	var s struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(root, "sessions", id+".json"))), &s); err != nil {
		t.Fatal(err)
	}
	return s.Name
}

func sessionCWD(t *testing.T, root, id string) string {
	t.Helper()
	var s struct {
		CWD string `json:"cwd"`
	}
	if err := json.Unmarshal([]byte(readFile(t, filepath.Join(root, "sessions", id+".json"))), &s); err != nil {
		t.Fatal(err)
	}
	return s.CWD
}

func loadStore(t *testing.T, root, name string) memory.StoreFile {
	t.Helper()
	sf, err := memory.LoadStoreFile(filepath.Join(root, "memory", name))
	if err != nil {
		t.Fatal(err)
	}
	return sf
}

func perceptContent(sf memory.StoreFile, id string) string {
	for _, p := range sf.Percepts {
		if p.ID == id {
			return p.Content
		}
	}
	return ""
}

func hasWarning(warnings []string, substr string) bool {
	for _, w := range warnings {
		if strings.Contains(w, substr) {
			return true
		}
	}
	return false
}
