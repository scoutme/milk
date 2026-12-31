package state

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestWriteReadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "bundle.tar.gz")
	files := []BundleFile{
		{Path: "memory/global.json", Data: []byte(`{"percepts":[]}`)},
		{Path: "sessions/abc.json", Data: []byte(`{"id":"abc"}`)},
		{Path: "sessions/abc.history", Data: []byte("hello\nworld\n")},
	}
	meta := Manifest{Hostname: "testhost", MilkVersion: "1.2.3", StateRoot: "/fake"}
	got, err := Write(dest, meta, files)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got.BundleVersion != BundleVersion {
		t.Errorf("version = %d, want %d", got.BundleVersion, BundleVersion)
	}
	if got.Hostname != "testhost" || got.MilkVersion != "1.2.3" {
		t.Errorf("provenance not recorded: %+v", got)
	}
	if got.Counts.Sessions != 1 || got.Counts.MemoryFiles != 1 || got.Counts.Sidecars != 1 {
		t.Errorf("counts = %+v", got.Counts)
	}
	if len(got.Files) != 3 {
		t.Errorf("file entries = %d, want 3", len(got.Files))
	}

	bundle, err := Read(dest)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if bundle.Manifest.Hostname != "testhost" {
		t.Errorf("hostname round-trip = %q", bundle.Manifest.Hostname)
	}
	if string(bundle.Files["memory/global.json"]) != `{"percepts":[]}` {
		t.Errorf("memory member = %q", bundle.Files["memory/global.json"])
	}
	if string(bundle.Files["sessions/abc.history"]) != "hello\nworld\n" {
		t.Errorf("sidecar member = %q", bundle.Files["sessions/abc.history"])
	}
}

func TestWriteRejectsReservedAndUnsafePaths(t *testing.T) {
	dir := t.TempDir()
	cases := []string{"manifest.json", "/absolute.json", "../escape.json", "a/../../b.json", ""}
	for _, p := range cases {
		_, err := Write(filepath.Join(dir, "b.tar.gz"), Manifest{}, []BundleFile{{Path: p, Data: []byte("x")}})
		if err == nil {
			t.Errorf("Write accepted unsafe member path %q", p)
		}
	}
}

func TestWriteSortsMembers(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "b.tar.gz")
	files := []BundleFile{
		{Path: "sessions/z.json", Data: []byte("z")},
		{Path: "memory/a.json", Data: []byte("a")},
	}
	got, err := Write(dest, Manifest{}, files)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got.Files[0].Path != "memory/a.json" || got.Files[1].Path != "sessions/z.json" {
		t.Errorf("members not sorted: %+v", got.Files)
	}
}

func TestReadRejectsUnknownVersion(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "b.tar.gz")
	// Write a valid bundle, then rewrite its manifest with a bogus version.
	if _, err := Write(dest, Manifest{}, []BundleFile{{Path: "memory/global.json", Data: []byte("{}")}}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	raw := rewriteManifest(t, dest, func(m map[string]any) { m["milk_state_bundle"] = 999 })
	_, err := Read(raw)
	if err == nil || !strings.Contains(err.Error(), "unsupported bundle version") {
		t.Fatalf("Read error = %v, want unsupported version", err)
	}
}

func TestReadDetectsHashMismatch(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "b.tar.gz")
	if _, err := Write(dest, Manifest{}, []BundleFile{{Path: "memory/global.json", Data: []byte("original")}}); err != nil {
		t.Fatalf("Write: %v", err)
	}
	// Corrupt the member content without touching the manifest hash.
	corrupt := filepath.Join(dir, "corrupt.tar.gz")
	copyFile(t, dest, corrupt)
	tamperMember(t, corrupt, "memory/global.json", []byte("tampered"))
	_, err := Read(corrupt)
	if err == nil || !strings.Contains(err.Error(), "failed integrity check") {
		t.Fatalf("Read error = %v, want integrity failure", err)
	}
}

func TestReadDetectsMissingAndUnlistedMembers(t *testing.T) {
	dir := t.TempDir()
	// Manifest lists a member that is absent from the tar.
	missing := filepath.Join(dir, "missing.tar.gz")
	writeRawBundle(t, missing,
		rawEntry{name: "manifest.json", manifest: []byte(`{"milk_state_bundle":1,"files":[{"path":"memory/gone.json","sha256":"x","size":1}]}`)},
	)
	if _, err := Read(missing); err == nil || !strings.Contains(err.Error(), "missing it") {
		t.Fatalf("Read error = %v, want missing member", err)
	}

	// Tar holds a member the manifest does not list.
	unlisted := filepath.Join(dir, "unlisted.tar.gz")
	manifestJSON := []byte(`{"milk_state_bundle":1,"files":[]}`)
	writeRawBundle(t, unlisted,
		rawEntry{name: "manifest.json", data: manifestJSON},
		rawEntry{name: "memory/sneaky.json", data: []byte("{}")},
	)
	if _, err := Read(unlisted); err == nil || !strings.Contains(err.Error(), "not listed in the manifest") {
		t.Fatalf("Read error = %v, want unlisted member", err)
	}
}

func TestReadRejectsUnsafeMemberPath(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "evil.tar.gz")
	writeRawBundle(t, dest,
		rawEntry{name: "manifest.json", data: []byte(`{"milk_state_bundle":1,"files":[]}`)},
		rawEntry{name: "../escape.json", data: []byte("{}")},
	)
	if _, err := Read(dest); err == nil || !strings.Contains(err.Error(), "unsafe bundle member") {
		t.Fatalf("Read error = %v, want unsafe path", err)
	}
}

func TestReadNotAGzip(t *testing.T) {
	dir := t.TempDir()
	plain := filepath.Join(dir, "plain.txt")
	if err := os.WriteFile(plain, []byte("not a bundle"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Read(plain); err == nil || !strings.Contains(err.Error(), "not a gzip bundle") {
		t.Fatalf("Read error = %v, want gzip failure", err)
	}
}

func TestReadMissingFile(t *testing.T) {
	if _, err := Read(filepath.Join(t.TempDir(), "nope.tar.gz")); err == nil {
		t.Fatal("Read of a missing file should fail")
	}
}

func TestValidMemberPath(t *testing.T) {
	good := []string{"memory/global.json", "sessions/abc.json", "a/b/c.txt"}
	for _, p := range good {
		if !validMemberPath(p) {
			t.Errorf("validMemberPath(%q) = false, want true", p)
		}
	}
	bad := []string{"", "/abs", "../up", "a/../b", "./rel", "dir/"}
	for _, p := range bad {
		if validMemberPath(p) {
			t.Errorf("validMemberPath(%q) = true, want false", p)
		}
	}
}

func TestCountFilesConfigFlag(t *testing.T) {
	c := countFiles([]BundleFile{
		{Path: "config.json", Data: []byte("{}")},
		{Path: "memory/global.json", Data: []byte("{}")},
	})
	if !c.Config || c.MemoryFiles != 1 {
		t.Errorf("counts = %+v", c)
	}
}

func TestWriteDefaultsCreatedAt(t *testing.T) {
	dir := t.TempDir()
	got, err := Write(filepath.Join(dir, "b.tar.gz"), Manifest{}, nil)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got.CreatedAt.IsZero() {
		t.Error("CreatedAt should default to now when unset")
	}
	if _, err := (Write(filepath.Join(dir, "b2.tar.gz"), Manifest{CreatedAt: time.Unix(1, 0)}, nil)); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// --- helpers for crafting bundles -----------------------------------------

type rawEntry struct {
	name     string
	data     []byte
	manifest []byte // alternate content for manifest.json
}

func writeRawBundle(t *testing.T, path string, entries ...rawEntry) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		data := e.data
		if e.manifest != nil {
			data = e.manifest
		}
		hdr := &tar.Header{Name: e.name, Mode: 0o600, Size: int64(len(data))}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	tw.Close()
	gz.Close()
}

func rewriteManifest(t *testing.T, bundlePath string, mutate func(map[string]any)) string {
	t.Helper()
	f, err := os.Open(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	type member struct {
		name string
		data []byte
	}
	var members []member
	var manifestJSON []byte
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		data := make([]byte, hdr.Size)
		tr.Read(data)
		members = append(members, member{hdr.Name, data})
		if hdr.Name == "manifest.json" {
			manifestJSON = data
		}
	}
	var m map[string]any
	if err := json.Unmarshal(manifestJSON, &m); err != nil {
		t.Fatal(err)
	}
	mutate(m)
	newManifest, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	out := bundlePath + ".mutated"
	f2, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	gz2 := gzip.NewWriter(f2)
	tw2 := tar.NewWriter(gz2)
	for _, mem := range members {
		data := mem.data
		if mem.name == "manifest.json" {
			data = newManifest
		}
		hdr := &tar.Header{Name: mem.name, Mode: 0o600, Size: int64(len(data))}
		tw2.WriteHeader(hdr)
		tw2.Write(data)
	}
	tw2.Close()
	gz2.Close()
	return out
}

func tamperMember(t *testing.T, bundlePath, target string, newData []byte) {
	t.Helper()
	f, err := os.Open(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	type memEntry struct {
		name string
		data []byte
	}
	var members []memEntry
	for {
		hdr, err := tr.Next()
		if err != nil {
			break
		}
		data := make([]byte, hdr.Size)
		tr.Read(data)
		if hdr.Name == target {
			data = newData
		}
		members = append(members, memEntry{hdr.Name, data})
	}
	f.Close()
	f2, err := os.Create(bundlePath)
	if err != nil {
		t.Fatal(err)
	}
	defer f2.Close()
	gz2 := gzip.NewWriter(f2)
	tw2 := tar.NewWriter(gz2)
	for _, mem := range members {
		hdr := &tar.Header{Name: mem.name, Mode: 0o600, Size: int64(len(mem.data))}
		tw2.WriteHeader(hdr)
		tw2.Write(mem.data)
	}
	tw2.Close()
	gz2.Close()
}

func copyFile(t *testing.T, src, dst string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
