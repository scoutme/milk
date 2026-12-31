package state

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
)

func TestImportMalformedSessionWarns(t *testing.T) {
	// A session file that is not valid JSON: export copies it verbatim, import
	// must warn and skip rather than fail the whole import.
	src := writeStateRoot(t, map[string]string{
		"sessions/bad.json":  "{not valid json",
		"sessions/good.json": sessionJSON(t, "good", "ok", "/proj/a", testNow),
	})
	bundle := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: src, DestPath: bundle}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	target := t.TempDir()
	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !hasWarning(res.Warnings, "session bad") {
		t.Errorf("expected a warning for the malformed session, got %v", res.Warnings)
	}
	if res.SessionsAdded != 1 {
		t.Errorf("added = %d, want 1 (only the good session)", res.SessionsAdded)
	}
}

func TestImportMalformedMemoryWarns(t *testing.T) {
	src := writeStateRoot(t, map[string]string{
		"memory/global.json": "{not valid json",
	})
	bundle := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: src, DestPath: bundle}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	target := t.TempDir()
	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if !hasWarning(res.Warnings, "memory/global.json") {
		t.Errorf("expected a warning for the malformed store, got %v", res.Warnings)
	}
}

func TestImportEmptyMemoryFileIsNoop(t *testing.T) {
	src := writeStateRoot(t, map[string]string{
		"memory/global.json": "",
	})
	bundle := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: src, DestPath: bundle}); err != nil {
		t.Fatalf("Export: %v", err)
	}
	target := t.TempDir()
	res, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.PerceptsAdded != 0 || res.PerceptsMerged != 0 {
		t.Errorf("empty store should merge nothing: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(target, "memory", "global.json")); err == nil {
		t.Error("empty store should not produce a written file")
	}
}

func TestArchiveLineKeyMalformed(t *testing.T) {
	if k := archiveLineKey(""); k != "" {
		t.Errorf("empty line key = %q", k)
	}
	if k := archiveLineKey("   "); k != "" {
		t.Errorf("blank line key = %q", k)
	}
	if k := archiveLineKey("{not json"); k != "" {
		t.Errorf("malformed line key = %q", k)
	}
	if k := archiveLineKey(`{"archived_at":"2026-01-01T00:00:00Z","percept":{"id":"A"}}`); k == "" {
		t.Error("valid line should produce a key")
	}
}

func TestRegenerateIndexDedupsByID(t *testing.T) {
	// Two files whose id field collides under one cwd must yield a single index
	// entry (the guard against duplicate-id session files).
	root := t.TempDir()
	sessDir := filepath.Join(root, "sessions")
	if err := os.MkdirAll(sessDir, 0o700); err != nil {
		t.Fatal(err)
	}
	dup := sessionJSON(t, "same-id", "one", "/proj/a", testNow)
	if err := os.WriteFile(filepath.Join(sessDir, "x.json"), []byte(dup), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sessDir, "y.json"), []byte(dup), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := regenerateIndex(root); err != nil {
		t.Fatalf("regenerateIndex: %v", err)
	}
	idx := readIndex(t, root)
	if len(idx["/proj/a"]) != 1 {
		t.Errorf("duplicate id not deduped: %v", idx["/proj/a"])
	}
}

func TestRegenerateIndexSkipsNonSessionFiles(t *testing.T) {
	root := t.TempDir()
	sessDir := filepath.Join(root, "sessions")
	if err := os.MkdirAll(filepath.Join(sessDir, "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(sessDir, "notes.txt"), []byte("ignore me"), 0o600)
	os.WriteFile(filepath.Join(sessDir, "bad.json"), []byte("{bad"), 0o600)
	os.WriteFile(filepath.Join(sessDir, "real.json"), []byte(sessionJSON(t, "real", "ok", "/proj/a", testNow)), 0o600)

	if err := regenerateIndex(root); err != nil {
		t.Fatalf("regenerateIndex: %v", err)
	}
	idx := readIndex(t, root)
	if len(idx) != 1 || len(idx["/proj/a"]) != 1 {
		t.Errorf("index = %v, want only the real session", idx)
	}
}

func TestRegenerateIndexMissingDir(t *testing.T) {
	// No sessions/ dir at all: regenerateIndex is a no-op, not an error.
	if err := regenerateIndex(t.TempDir()); err != nil {
		t.Errorf("regenerateIndex on missing dir: %v", err)
	}
}

func TestMergeStoreFilesEngrams(t *testing.T) {
	existing := &memory.StoreFile{Engrams: []memory.Engram{{ID: "E1", SubjectLabel: "a"}}}
	incoming := &memory.StoreFile{Engrams: []memory.Engram{
		{ID: "E1", SubjectLabel: "a-updated", UpdatedAt: testNow},
		{ID: "E2", SubjectLabel: "b"},
	}}

	// Without force: E1 kept, E2 added.
	mergeStoreFiles(existing, incoming, false)
	if len(existing.Engrams) != 2 {
		t.Fatalf("engrams = %d, want 2", len(existing.Engrams))
	}
	if engramLabel(existing.Engrams, "E1") != "a" {
		t.Errorf("E1 updated without force: %q", engramLabel(existing.Engrams, "E1"))
	}

	// With force and a newer incoming: E1 replaced.
	existing2 := &memory.StoreFile{Engrams: []memory.Engram{{ID: "E1", SubjectLabel: "a"}}}
	incoming2 := &memory.StoreFile{Engrams: []memory.Engram{
		{ID: "E1", SubjectLabel: "a-updated", UpdatedAt: testNow},
	}}
	mergeStoreFiles(existing2, incoming2, true)
	if engramLabel(existing2.Engrams, "E1") != "a-updated" {
		t.Errorf("E1 not updated with force: %q", engramLabel(existing2.Engrams, "E1"))
	}
}

func TestMergeStoreFilesForceOlderSkipped(t *testing.T) {
	older := testNow.Add(-48 * time.Hour)
	existing := &memory.StoreFile{Percepts: []memory.Percept{
		{ID: "P1", Content: "local-newer", UpdatedAt: testNow},
	}}
	incoming := &memory.StoreFile{Percepts: []memory.Percept{
		{ID: "P1", Content: "bundle-older", UpdatedAt: older},
	}}
	_, merged, skipped := mergeStoreFiles(existing, incoming, true)
	if merged != 0 || skipped != 1 {
		t.Errorf("merged=%d skipped=%d, want 0/1 (older incoming not taken even with force)", merged, skipped)
	}
	if existing.Percepts[0].Content != "local-newer" {
		t.Error("local percept replaced by older incoming")
	}
}

func TestMergeStoreFilesEdgesDedup(t *testing.T) {
	existing := &memory.StoreFile{Edges: []memory.Edge{{From: "A", To: "B", Relation: "extends"}}}
	incoming := &memory.StoreFile{Edges: []memory.Edge{
		{From: "A", To: "B", Relation: "extends"}, // duplicate
		{From: "C", To: "D", Relation: "derives"}, // new
	}}
	mergeStoreFiles(existing, incoming, false)
	if len(existing.Edges) != 2 {
		t.Errorf("edges = %d, want 2 (dedup + new)", len(existing.Edges))
	}
}

func TestDecodeStoreFileEmptyAndMalformed(t *testing.T) {
	sf, err := decodeStoreFile([]byte(""))
	if err != nil || len(sf.Percepts) != 0 {
		t.Errorf("empty decode = %+v, %v", sf, err)
	}
	sf, err = decodeStoreFile([]byte("   \n "))
	if err != nil {
		t.Errorf("whitespace decode: %v", err)
	}
	if _, err := decodeStoreFile([]byte("{bad")); err == nil {
		t.Error("malformed decode should fail")
	}
	sf, err = decodeStoreFile([]byte(`{"percepts":[{"id":"X"}]}`))
	if err != nil || len(sf.Percepts) != 1 || sf.Percepts[0].ID != "X" {
		t.Errorf("valid decode = %+v, %v", sf, err)
	}
}

func TestWriteDestInMissingDirFails(t *testing.T) {
	_, err := Write(filepath.Join(t.TempDir(), "no-such-dir", "b.tar.gz"), Manifest{}, nil)
	if err == nil {
		t.Fatal("Write into a missing directory should fail")
	}
}

func TestExportBadDestFails(t *testing.T) {
	src := writeStateRoot(t, map[string]string{"memory/global.json": storeFileJSON(t, memory.StoreFile{})})
	_, err := Export(ExportOptions{StateRoot: src, DestPath: filepath.Join(t.TempDir(), "missing", "b.tar.gz")})
	if err == nil {
		t.Fatal("Export into a missing directory should fail")
	}
}

func engramLabel(engrams []memory.Engram, id string) string {
	for _, e := range engrams {
		if e.ID == id {
			return e.SubjectLabel
		}
	}
	return ""
}

func TestImportUsesConfigDirWhenNoRoot(t *testing.T) {
	// Mirror of the export fallback test: with no StateRoot, Import resolves
	// config.Dir() — pointed at a temp root via SetRoot so ~/.milk is untouched.
	tmp := t.TempDir()
	prev := config.SetRoot(tmp)
	defer config.SetRoot(prev)

	bundle := exportToBundle(t, map[string]string{
		"sessions/s1.json": sessionJSON(t, "s1", "one", "/proj/a", testNow),
	})
	res, err := Import(ImportOptions{BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.SessionsAdded != 1 {
		t.Errorf("counts = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(tmp, "sessions", "s1.json")); err != nil {
		t.Errorf("session not written under config dir: %v", err)
	}
}

func TestImportSessionsPathIsFileFails(t *testing.T) {
	// A regular file where sessions/ must be: MkdirAll fails and Import
	// reports the error instead of silently continuing.
	target := t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "sessions"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	bundle := exportToBundle(t, map[string]string{
		"sessions/s1.json": sessionJSON(t, "s1", "one", "/proj/a", testNow),
	})
	if _, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle}); err == nil {
		t.Fatal("Import over a file-at-sessions should fail")
	}
}

func TestRemapSessionCWDegradesGracefully(t *testing.T) {
	// remapSessionCWD never errors: an unparseable body (which cannot reach
	// it through Import — parseSessionCWD validates first) degrades to a
	// fresh object carrying only the new cwd.
	got := remapSessionCWD([]byte("{bad"), "/new")
	if !strings.Contains(string(got), `"/new"`) {
		t.Errorf("degraded remap lost the new cwd: %s", got)
	}
	got = remapSessionCWD([]byte("null"), "/new")
	if !strings.Contains(string(got), `"/new"`) {
		t.Errorf("null-document remap lost the new cwd: %s", got)
	}
	got = remapSessionCWD([]byte(`{"cwd":"/old","x":1}`), "/new")
	if !strings.Contains(string(got), `"/new"`) || !strings.Contains(string(got), `"x":1`) {
		t.Errorf("remapped doc lost fields: %s", got)
	}
}

func TestAppendArchiveEmptyAndUnreadableTarget(t *testing.T) {
	// Empty incoming data is a no-op, not an error.
	n, err := appendArchive(filepath.Join(t.TempDir(), "a.jsonl"), nil, false)
	if err != nil || n != 0 {
		t.Errorf("empty append = %d, %v", n, err)
	}
	// A directory where the archive file must be: the read error is not
	// ErrNotExist, so appendArchive must surface it.
	dir := t.TempDir()
	archDir := filepath.Join(dir, "global-archive.jsonl")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := appendArchive(archDir, []byte(`{"archived_at":"2026-01-01T00:00:00Z","percept":{"id":"A"}}`+"\n"), false); err == nil {
		t.Error("appendArchive onto a directory should fail")
	}
}

func TestArchiveWriteFailsWhenTargetIsDirectory(t *testing.T) {
	// Bundle carries an archive member; the target path is a directory, so
	// the append open fails and Import reports it.
	src := writeStateRoot(t, map[string]string{
		"memory/global-archive.jsonl": `{"archived_at":"2026-01-01T00:00:00Z","percept":{"id":"A"}}` + "\n",
	})
	bundle := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Export(ExportOptions{StateRoot: src, DestPath: bundle}); err != nil {
		t.Fatal(err)
	}
	target := t.TempDir()
	archDir := filepath.Join(target, "memory", "global-archive.jsonl")
	if err := os.MkdirAll(archDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ImportOptions{StateRoot: target, BundlePath: bundle}); err == nil {
		t.Error("Import with archive target as directory should fail")
	}
}

func TestExportMemoryDirIsFileFails(t *testing.T) {
	// memory/ exists but as a regular file: ReadDir returns a non-NotExist
	// error and Export must surface it.
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "memory"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Export(ExportOptions{StateRoot: root, DestPath: filepath.Join(t.TempDir(), "b.tar.gz")}); err == nil {
		t.Fatal("Export with memory-as-file should fail")
	}
}

func TestExportSkipsDirectoriesInsideStoreDirs(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "memory", "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "sessions", "subdir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "memory", "global.json"),
		[]byte(storeFileJSON(t, memory.StoreFile{})), 0o600); err != nil {
		t.Fatal(err)
	}
	res, err := Export(ExportOptions{StateRoot: root, DestPath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Manifest.Files) != 1 {
		t.Errorf("members = %d, want 1 (subdirs skipped): %+v", len(res.Manifest.Files), res.Manifest.Files)
	}
}
