package state

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
)

// I/O error coverage for the bundle writer/reader, Export and Import
// (codecov patch report on PR #612): every error return below is reachable
// with real filesystem shapes (unwritable temp names, dangling symlinks,
// files where directories are expected) or with a failing stream writer —
// no seams, no untested branches left behind.

// bundleWith writes a bundle containing exactly the given members (any
// path shape — exportToBundle/collect only produce flat store layouts).
func bundleWith(t *testing.T, files ...BundleFile) string {
	t.Helper()
	dest := filepath.Join(t.TempDir(), "b.tar.gz")
	if _, err := Write(dest, Manifest{}, files); err != nil {
		t.Fatal(err)
	}
	return dest
}

// memoryStoreWithOne renders a store file carrying a single percept.
func memoryStoreWithOne(t *testing.T) memory.StoreFile {
	t.Helper()
	return memory.StoreFile{Percepts: []memory.Percept{percept("p-new", "imported percept", testNow)}}
}

// --- writeTarGz: failing stream writer ---

type countingWriter struct{ n int }

func (w *countingWriter) Write(p []byte) (int, error) { w.n++; return len(p), nil }

// incompressible returns a deterministic pseudo-random payload: deflate
// must not shrink it, or the underlying writes all collapse into the close
// and the mid-stream error sites stay unreachable.
func incompressible(size int) []byte {
	r := rand.New(rand.NewSource(42))
	d := make([]byte, size)
	r.Read(d) //nolint:errcheck — rand.Read never errors
	return d
}

// failAfterWrites accepts the first n Write calls and fails every one after.
type failAfterWrites struct{ n, seen int }

func (w *failAfterWrites) Write(p []byte) (int, error) {
	w.seen++
	if w.seen > w.n {
		return 0, errors.New("injected write failure")
	}
	return len(p), nil
}

func TestWriteTarGz_FailingWriter(t *testing.T) {
	manifestJSON := []byte(`{"milk_state_bundle":1,"files":[]}`)
	// The gzip/flate layer batches tar calls into underlying writes
	// (incompressible data forces them out mid-stream), so which failure
	// site a given write position reaches depends on the member size.
	// Incompressible members of these sizes put writes inside the member
	// loop and inside the tar trailer close — every site (manifest entry,
	// member loop, tar trailer, gzip close) is reached by some
	// (size, position) pair.
	for _, size := range []int{1_000, 60_000, 65_000, 65_535} {
		sorted := []BundleFile{
			{Path: "memory/global.json", Data: []byte(`{"percepts":[]}`)},
			{Path: "sessions/s1.json", Data: incompressible(size)},
		}

		// Count the stream's underlying write calls on a healthy run.
		count := &countingWriter{}
		if err := writeTarGz(count, manifestJSON, sorted); err != nil {
			t.Fatal(err)
		}
		total := count.n
		if total < 2 {
			t.Fatalf("size %d: fixture produced only %d write calls, want at least 2", size, total)
		}
		// Failing at each successive write call must surface an error.
		for i := 1; i <= total; i++ {
			w := &failAfterWrites{n: i - 1}
			if err := writeTarGz(w, manifestJSON, sorted); err == nil {
				t.Errorf("size %d: failing the stream's write #%d must surface an error", size, i)
			}
		}
	}
}

// Write's own failure tails: a special file whose writes fail (the stream
// error propagates) and one whose writes succeed but Sync refuses (the
// durability check). Both device files are Unix shapes.
func TestWrite_SpecialFileFailures(t *testing.T) {
	files := []BundleFile{{Path: "sessions/s1.json", Data: []byte("{}")}}
	if _, err := os.Stat("/dev/full"); err == nil {
		if _, err := Write("/dev/full", Manifest{}, files); err == nil {
			t.Error("Write to /dev/full must surface the stream error")
		}
	}
	if _, err := os.Stat("/dev/null"); err == nil {
		if _, err := Write("/dev/null", Manifest{}, files); err == nil {
			t.Error("Write to /dev/null must surface the Sync error")
		}
	}
}

// --- Read: corrupt streams ---

func TestRead_CorruptTarStream(t *testing.T) {
	path := filepath.Join(t.TempDir(), "corrupt.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	if _, err := gz.Write([]byte("this is not a tar stream at all, only prose")); err != nil {
		t.Fatal(err)
	}
	gz.Close() //nolint:errcheck
	f.Close()  //nolint:errcheck
	if _, err := Read(path); err == nil || !strings.Contains(err.Error(), "read bundle") {
		t.Fatalf("Read error = %v, want the tar parse failure", err)
	}
}

func TestRead_SkipsNonRegularMembers(t *testing.T) {
	// A directory entry is not a bundle member: Read ignores it and the
	// manifest accounting stays exact.
	path := filepath.Join(t.TempDir(), "dir-entry.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	mj := []byte(`{"milk_state_bundle":1,"files":[]}`)
	if err := tw.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(mj))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(mj); err != nil {
		t.Fatal(err)
	}
	if err := tw.WriteHeader(&tar.Header{Name: "subdir/", Typeflag: tar.TypeDir, Mode: 0o700}); err != nil {
		t.Fatal(err)
	}
	tw.Close() //nolint:errcheck
	gz.Close() //nolint:errcheck
	f.Close()  //nolint:errcheck

	b, err := Read(path)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if len(b.Files) != 0 {
		t.Errorf("directory entries must not become members, got %v", b.Files)
	}
}

func TestRead_TruncatedMemberFails(t *testing.T) {
	// A header declaring more bytes than the stream carries: the member
	// read hits unexpected EOF instead of trusting the size.
	path := filepath.Join(t.TempDir(), "trunc.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	if err := tw.WriteHeader(&tar.Header{Name: "sessions/s1.json", Mode: 0o600, Size: 100}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte("0123456789")); err != nil {
		t.Fatal(err)
	}
	tw.Close() //nolint:errcheck — the truncation IS the fixture
	gz.Close() //nolint:errcheck
	f.Close()  //nolint:errcheck

	if _, err := Read(path); err == nil || !strings.Contains(err.Error(), "read member") {
		t.Fatalf("Read error = %v, want the truncated member failure", err)
	}
}

func TestRead_ManifestNotJSON(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "bad-manifest.tar.gz")
	writeRawBundle(t, dest,
		rawEntry{name: manifestName, data: []byte("{{{")},
		rawEntry{name: "sessions/s1.json", data: []byte("{}")},
	)
	if _, err := Read(dest); err == nil || !strings.Contains(err.Error(), "parse manifest") {
		t.Fatalf("Read error = %v, want the manifest parse failure", err)
	}
}

// --- Export: read failures ---

func TestExport_ConfigDirError(t *testing.T) {
	prev := config.SetRoot("")
	defer config.SetRoot(prev)
	t.Setenv("MILK_CONFIG_ROOT", "")
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	_, err := Export(ExportOptions{DestPath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err == nil {
		t.Fatal("Export with no resolvable state root must fail")
	}
}

func TestExport_UnreadableMemoryMember(t *testing.T) {
	root := writeStateRoot(t, map[string]string{"memory/global.json": "{}"})
	if err := os.Symlink("/nonexistent/milk-ghost", filepath.Join(root, "memory", "ghost.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := Export(ExportOptions{StateRoot: root, DestPath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err == nil || !strings.Contains(err.Error(), "read memory/ghost.json") {
		t.Fatalf("Export error = %v, want the member read failure", err)
	}
}

func TestExport_UnreadableSessionMember(t *testing.T) {
	root := writeStateRoot(t, map[string]string{"memory/global.json": "{}"})
	if err := os.MkdirAll(filepath.Join(root, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/nonexistent/milk-ghost", filepath.Join(root, "sessions", "ghost.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	_, err := Export(ExportOptions{StateRoot: root, DestPath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err == nil || !strings.Contains(err.Error(), "read sessions/ghost.json") {
		t.Fatalf("Export error = %v, want the member read failure", err)
	}
}

func TestExport_SessionsPathIsFile(t *testing.T) {
	root := writeStateRoot(t, map[string]string{
		"memory/global.json": "{}",
		"sessions":           "not a directory",
	})
	_, err := Export(ExportOptions{StateRoot: root, DestPath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err == nil || !strings.Contains(err.Error(), "read sessions dir") {
		t.Fatalf("Export error = %v, want the sessions dir failure", err)
	}
}

func TestExport_ConfigIsDirectory(t *testing.T) {
	root := writeStateRoot(t, map[string]string{"memory/global.json": "{}"})
	if err := os.MkdirAll(filepath.Join(root, "config.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Export(ExportOptions{StateRoot: root, IncludeConfig: true, DestPath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err == nil || !strings.Contains(err.Error(), "read config.json") {
		t.Fatalf("Export error = %v, want the config read failure", err)
	}
}

// --- Import: write failures ---

func TestImport_ConfigDirError(t *testing.T) {
	prev := config.SetRoot("")
	defer config.SetRoot(prev)
	t.Setenv("MILK_CONFIG_ROOT", "")
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	_, err := Import(ImportOptions{BundlePath: filepath.Join(t.TempDir(), "b.tar.gz")})
	if err == nil {
		t.Fatal("Import with no resolvable state root must fail")
	}
}

func TestImport_SessionWriteFails(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"memory/global.json": "{}",
		"sessions/s1.json":   sessionJSON(t, "s1", "one", "/w", testNow),
	})
	root := t.TempDir()
	// The write goes through sessions/s1.json.tmp: a directory squatting on
	// that name makes the atomic write fail.
	if err := os.MkdirAll(filepath.Join(root, "sessions", "s1.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle})
	if err == nil || !strings.Contains(err.Error(), "write session s1") {
		t.Fatalf("Import error = %v, want the session write failure", err)
	}
}

func TestImport_SidecarMkdirFails(t *testing.T) {
	bundle := bundleWith(t, BundleFile{Path: "sessions/sub/x.hist", Data: []byte("line\n")})
	root := t.TempDir()
	// sessions/sub is a regular file: creating the sidecar's directory fails.
	if err := os.MkdirAll(filepath.Join(root, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sessions", "sub"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle}); err == nil {
		t.Fatal("Import must surface the sidecar directory failure")
	}
}

func TestImport_SidecarWriteFails(t *testing.T) {
	bundle := bundleWith(t, BundleFile{Path: "sessions/x.hist", Data: []byte("line\n")})
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sessions", "x.hist.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle})
	if err == nil || !strings.Contains(err.Error(), "write sidecar") {
		t.Fatalf("Import error = %v, want the sidecar write failure", err)
	}
}

func TestImport_IndexRegenWarns(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"memory/global.json": "{}",
		"sessions/s1.json":   sessionJSON(t, "s1", "one", "/w", testNow),
	})
	root := t.TempDir()
	// index.json.tmp squatted by a directory: the session writes fine, the
	// index regeneration fails into the warnings.
	if err := os.MkdirAll(filepath.Join(root, "sessions", "index.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	found := false
	for _, w := range res.Warnings {
		if strings.HasPrefix(w, "index: ") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected an index warning, got %v", res.Warnings)
	}
}

func TestImport_ConfigWriteFails(t *testing.T) {
	bundle := bundleWith(t, BundleFile{Path: "config.json", Data: []byte(`{"agent":"a"}`)})
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "config.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle, ImportConfig: true})
	if err == nil || !strings.Contains(err.Error(), "write config.json") {
		t.Fatalf("Import error = %v, want the config write failure", err)
	}
}

// --- Import: memory merge failures ---

func TestImport_NonJSONMemorySkipped(t *testing.T) {
	bundle := bundleWith(t, BundleFile{Path: "memory/notes.txt", Data: []byte("not a store file")})
	root := t.TempDir()
	res, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.PerceptsAdded != 0 || res.PerceptsMerged != 0 {
		t.Errorf("a non-json memory member must be skipped, got %+v", res)
	}
	if _, err := os.Stat(filepath.Join(root, "memory", "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("notes.txt must not be written, stat err = %v", err)
	}
}

func TestImport_MemoryLoadError(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"memory/g.json": storeFileJSON(t, memoryStoreWithOne(t)),
	})
	root := t.TempDir()
	// A directory squatting on the store path: loading the existing store
	// fails (it is neither a file nor absent).
	if err := os.MkdirAll(filepath.Join(root, "memory", "g.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle})
	if err == nil || !strings.Contains(err.Error(), "read existing g.json") {
		t.Fatalf("Import error = %v, want the store load failure", err)
	}
}

func TestImport_MemoryMkdirFails(t *testing.T) {
	bundle := bundleWith(t, BundleFile{Path: "memory/sub/g.json", Data: []byte(storeFileJSON(t, memoryStoreWithOne(t)))})
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "memory"), 0o700); err != nil {
		t.Fatal(err)
	}
	// A dangling symlink at the store's directory: the store file reads as
	// absent, then creating the directory fails instead of silently
	// writing through the link.
	if err := os.Symlink("/nonexistent/milk-ghost-dir", filepath.Join(root, "memory", "sub")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle}); err == nil {
		t.Fatal("Import must surface the store directory failure")
	}
}

func TestImport_MemorySaveFails(t *testing.T) {
	bundle := exportToBundle(t, map[string]string{
		"memory/g.json": storeFileJSON(t, memoryStoreWithOne(t)),
	})
	root := t.TempDir()
	// SaveStoreFile writes through g.json.tmp — squat it with a directory.
	if err := os.MkdirAll(filepath.Join(root, "memory", "g.json.tmp"), 0o700); err != nil {
		t.Fatal(err)
	}
	_, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle})
	if err == nil || !strings.Contains(err.Error(), "write g.json") {
		t.Fatalf("Import error = %v, want the store write failure", err)
	}
}

// --- appendArchive ---

func TestImport_ArchiveDryRunDedup(t *testing.T) {
	line := `{"percept":{"id":"p1"},"archived_at":"2026-01-01T00:00:00Z"}`
	bundle := exportToBundle(t, map[string]string{
		"memory/global-archive.jsonl": line + "\n",
	})
	root := t.TempDir()
	res, err := Import(ImportOptions{StateRoot: root, BundlePath: bundle, DryRun: true})
	if err != nil {
		t.Fatalf("Import: %v", err)
	}
	if res.ArchiveAppended != 1 {
		t.Errorf("dry run must still plan the append, got %d", res.ArchiveAppended)
	}
	if _, err := os.Stat(filepath.Join(root, "memory", "global-archive.jsonl")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("dry run must not write the archive, stat err = %v", err)
	}
}

func TestAppendArchive_MkdirFails(t *testing.T) {
	dir := t.TempDir()
	// The archive's directory is a dangling symlink: the pre-read sees the
	// target as absent, then MkdirAll refuses to create over the link.
	if err := os.Symlink("/nonexistent/milk-ghost-dir", filepath.Join(dir, "mem")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	target := filepath.Join(dir, "mem", "global-archive.jsonl")
	if _, err := appendArchive(target, []byte(`{"percept":{"id":"p1"},"archived_at":"2026-01-01T00:00:00Z"}`+"\n"), false); err == nil {
		t.Fatal("appendArchive must surface the directory failure")
	}
}

func TestAppendArchive_OpenFails(t *testing.T) {
	dir := t.TempDir()
	// The target itself is a dangling link into a missing parent: the
	// pre-read sees it as absent (ENOENT), the O_CREATE open cannot create
	// the referent.
	if err := os.Symlink(filepath.Join(dir, "no-such-dir", "f"), filepath.Join(dir, "archive.jsonl")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	target := filepath.Join(dir, "archive.jsonl")
	if _, err := appendArchive(target, []byte(`{"percept":{"id":"p1"},"archived_at":"2026-01-01T00:00:00Z"}`+"\n"), false); err == nil {
		t.Fatal("appendArchive must surface the open failure")
	}
}

// --- regenerateIndex + writeAtomic ---

func TestRegenerateIndex_ReadDirError(t *testing.T) {
	root := writeStateRoot(t, map[string]string{"sessions": "not a directory"})
	if err := regenerateIndex(root); err == nil {
		t.Fatal("regenerateIndex must surface the ReadDir failure")
	}
}

func TestRegenerateIndex_SkipsUnreadableEntry(t *testing.T) {
	root := writeStateRoot(t, map[string]string{
		"sessions/s1.json": sessionJSON(t, "s1", "one", "/w", testNow),
	})
	if err := os.Symlink("/nonexistent/milk-ghost", filepath.Join(root, "sessions", "ghost.json")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if err := regenerateIndex(root); err != nil {
		t.Fatalf("regenerateIndex: %v", err)
	}
	idx := readFile(t, filepath.Join(root, "sessions", "index.json"))
	if strings.Contains(idx, "ghost") {
		t.Errorf("unreadable entries must be skipped, index: %s", idx)
	}
}

func TestRegenerateIndex_SortsByLastUsed(t *testing.T) {
	older := testNow.Add(-time.Hour)
	root := writeStateRoot(t, map[string]string{
		"sessions/a.json": sessionJSON(t, "a", "older", "/w", older),
		"sessions/b.json": sessionJSON(t, "b", "newer", "/w", testNow),
	})
	if err := regenerateIndex(root); err != nil {
		t.Fatalf("regenerateIndex: %v", err)
	}
	idx := readFile(t, filepath.Join(root, "sessions", "index.json"))
	if strings.Index(idx, "newer") > strings.Index(idx, "older") {
		t.Errorf("same-cwd entries must sort newest first, index: %s", idx)
	}
}

func TestWriteAtomic_TmpPathIsDir(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "x.json")
	if err := os.MkdirAll(target+".tmp", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeAtomic(target, []byte("{}"), 0o600); err == nil {
		t.Fatal("writeAtomic must surface the temp-path failure")
	}
}
