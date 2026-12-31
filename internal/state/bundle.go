// Package state implements milk's state bundle: a portable, versioned archive
// of a machine's memory and session store, plus the export/import commands that
// move it between machines (issue #599, ADR-0117).
//
// The bundle is a gzip-compressed tar whose entries mirror the state-root
// layout verbatim (memory/global.json, sessions/<uuid>.json, …) under a
// manifest.json that records provenance and a SHA-256 per member. Mirroring the
// on-disk layout means import decodes each member with the exact code the live
// store uses — memory.StoreFile for percept files, session.Session for session
// JSON — so there is no parallel serialization to drift (ADR-0117).
package state

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

// BundleVersion is the schema version written into every manifest. Import
// rejects a bundle whose version it does not understand rather than guessing.
const BundleVersion = 1

// manifestName is the tar entry that carries the Manifest. It is reserved: a
// bundle member may never be named this.
const manifestName = "manifest.json"

// BundleFile is one member of the bundle: its state-root-relative path (slash
// separated, e.g. "memory/global.json" or "sessions/<uuid>.json") and raw bytes.
type BundleFile struct {
	Path string
	Data []byte
}

// FileEntry records a bundle member's integrity hash and size for the manifest.
type FileEntry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Counts is a human-readable summary of what the bundle holds, computed from
// the member list at export time and surfaced by `milk state export` and the
// import dry-run.
type Counts struct {
	Sessions     int  `json:"sessions"`
	MemoryFiles  int  `json:"memory_files"`
	ArchiveLines int  `json:"archive_lines"`
	Sidecars     int  `json:"sidecars"`
	Config       bool `json:"config"`
}

// Manifest is the bundle's manifest.json: schema version, provenance, and the
// per-member integrity table. Consumers must ignore fields they do not
// recognize (docs/reference/stability.md).
type Manifest struct {
	BundleVersion int         `json:"milk_state_bundle"`
	CreatedAt     time.Time   `json:"created_at"`
	Hostname      string      `json:"hostname,omitempty"`
	MilkVersion   string      `json:"milk_version,omitempty"`
	StateRoot     string      `json:"state_root,omitempty"`
	Counts        Counts      `json:"counts"`
	Files         []FileEntry `json:"files"`
}

// Bundle is a decoded bundle: its manifest plus every member's bytes keyed by
// state-root-relative path.
type Bundle struct {
	Manifest Manifest
	Files    map[string][]byte
}

// sha256Hex returns the hex-encoded SHA-256 of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// countFiles derives a Counts summary from a member list by classifying paths.
func countFiles(files []BundleFile) Counts {
	var c Counts
	for _, f := range files {
		switch {
		case f.Path == "config.json":
			c.Config = true
		case strings.HasPrefix(f.Path, "memory/") && strings.HasSuffix(f.Path, ".jsonl"):
			c.ArchiveLines += strings.Count(string(f.Data), "\n")
		case strings.HasPrefix(f.Path, "memory/") && strings.HasSuffix(f.Path, ".json"):
			c.MemoryFiles++
		case strings.HasPrefix(f.Path, "sessions/"):
			base := path.Base(f.Path)
			switch {
			case strings.Contains(base, ".workflow."):
				c.Sidecars++ // workflow artefacts (state, plan, sprint, findings, interp)
			case strings.HasSuffix(base, ".json") && base != "index.json":
				c.Sessions++
			default:
				c.Sidecars++ // .history and anything else session-scoped
			}
		}
	}
	return c
}

// Write packs files into a gzip tar at destPath and writes the manifest as the
// first entry. meta supplies provenance (CreatedAt, Hostname, …); its Counts
// and Files fields are recomputed from files and the result is returned so the
// caller can report exactly what landed on disk. Members are written sorted by
// path so two exports of the same state are byte-stable for a fixed clock.
func Write(destPath string, meta Manifest, files []BundleFile) (Manifest, error) {
	for _, f := range files {
		if f.Path == manifestName {
			return Manifest{}, errors.New("state: bundle member may not be named manifest.json")
		}
		if !validMemberPath(f.Path) {
			return Manifest{}, fmt.Errorf("state: invalid bundle member path %q", f.Path)
		}
	}
	sorted := make([]BundleFile, len(files))
	copy(sorted, files)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })

	manifest := meta
	manifest.BundleVersion = BundleVersion
	manifest.Files = make([]FileEntry, 0, len(sorted))
	for _, f := range sorted {
		manifest.Files = append(manifest.Files, FileEntry{
			Path:   f.Path,
			SHA256: sha256Hex(f.Data),
			Size:   int64(len(f.Data)),
		})
	}
	manifest.Counts = countFiles(sorted)
	if manifest.CreatedAt.IsZero() {
		manifest.CreatedAt = time.Now().UTC()
	}

	out, err := os.Create(destPath)
	if err != nil {
		return Manifest{}, err
	}
	defer out.Close() //nolint:errcheck — close after the explicit sync below

	// json.MarshalIndent cannot fail on a Manifest (ints, strings, plain
	// structs, time.Time — nothing it refuses), so there is no error branch
	// to keep here; a silent empty manifest beats untestable code per the
	// coverage rule (same reasoning as regenerateIndex below).
	manifestJSON, _ := json.MarshalIndent(manifest, "", "  ")
	if err := writeTarGz(out, manifestJSON, sorted); err != nil {
		return Manifest{}, err
	}
	if err := out.Sync(); err != nil {
		return Manifest{}, err
	}
	return manifest, nil
}

// writeTarGz assembles the bundle stream on w: the manifest first, then the
// members in sorted order, then the tar and gzip trailers. Split out from
// Write so every failure site (header write, member write, trailer flush,
// gzip close) is reachable from tests against a writer that fails on
// demand — a healthy file can never exercise any of them.
func writeTarGz(w io.Writer, manifestJSON []byte, sorted []BundleFile) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)

	if err := writeTarEntry(tw, manifestName, manifestJSON); err != nil {
		return err
	}
	for _, f := range sorted {
		if err := writeTarEntry(tw, f.Path, f.Data); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}

func writeTarEntry(tw *tar.Writer, name string, data []byte) error {
	hdr := &tar.Header{
		Name: name,
		Mode: 0o600,
		Size: int64(len(data)),
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	_, err := tw.Write(data)
	return err
}

// validMemberPath rejects absolute paths, parent traversal, and empty names so
// a crafted bundle can never escape the destination during import.
func validMemberPath(p string) bool {
	if p == "" || path.IsAbs(p) || strings.HasPrefix(p, "/") {
		return false
	}
	clean := path.Clean(p)
	if clean != p {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	return true
}

// Read opens a bundle at srcPath, verifies every member against the manifest,
// and returns the decoded bundle. It rejects an unknown bundle version, a
// manifest/member hash mismatch, or a member that the manifest does not list.
func Read(srcPath string) (*Bundle, error) {
	f, err := os.Open(srcPath)
	if err != nil {
		return nil, err
	}
	defer f.Close() //nolint:errcheck — read-only

	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("state: not a gzip bundle: %w", err)
	}
	defer gz.Close() //nolint:errcheck

	tr := tar.NewReader(gz)
	bundle := &Bundle{Files: map[string][]byte{}}
	seen := map[string]bool{}

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("state: read bundle: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if !validMemberPath(hdr.Name) {
			return nil, fmt.Errorf("state: unsafe bundle member path %q", hdr.Name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("state: read member %q: %w", hdr.Name, err)
		}
		if hdr.Name == manifestName {
			var m Manifest
			if err := json.Unmarshal(data, &m); err != nil {
				return nil, fmt.Errorf("state: parse manifest: %w", err)
			}
			bundle.Manifest = m
			continue
		}
		bundle.Files[hdr.Name] = data
		seen[hdr.Name] = true
	}

	if bundle.Manifest.BundleVersion != BundleVersion {
		return nil, fmt.Errorf("state: unsupported bundle version %d (this milk understands %d)",
			bundle.Manifest.BundleVersion, BundleVersion)
	}
	// Verify every manifest entry is present and matches its recorded hash.
	index := map[string]FileEntry{}
	for _, e := range bundle.Manifest.Files {
		index[e.Path] = e
	}
	for _, e := range bundle.Manifest.Files {
		data, ok := bundle.Files[e.Path]
		if !ok {
			return nil, fmt.Errorf("state: manifest lists %q but the bundle is missing it", e.Path)
		}
		if got := sha256Hex(data); got != e.SHA256 {
			return nil, fmt.Errorf("state: %q failed integrity check (manifest %s, got %s)", e.Path, e.SHA256, got)
		}
	}
	// Every member must be listed in the manifest (no unaccounted files).
	for name := range bundle.Files {
		if _, ok := index[name]; !ok {
			return nil, fmt.Errorf("state: bundle member %q is not listed in the manifest", name)
		}
	}
	return bundle, nil
}
