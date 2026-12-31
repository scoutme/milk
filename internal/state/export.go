package state

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/config"
)

// ExportOptions configures an export.
type ExportOptions struct {
	// StateRoot is the milk state directory to read from (~/.milk). Empty
	// means config.Dir().
	StateRoot string
	// DestPath is the .tar.gz file to write.
	DestPath string
	// IncludeConfig adds config.json to the bundle. Off by default because
	// the config can hold API keys (ADR-0117); the caller opts in explicitly.
	IncludeConfig bool
	// MilkVersion and Hostname are recorded in the manifest for provenance.
	// Empty Hostname falls back to os.Hostname().
	MilkVersion string
	Hostname    string
	// Now overrides the manifest clock (tests inject a fixed time). Nil means
	// time.Now().UTC().
	Now func() time.Time
}

// ExportResult reports what an export wrote.
type ExportResult struct {
	Path     string
	Manifest Manifest
}

// Export packs the state root's memory and session store into a bundle at
// opts.DestPath. It is read-only with respect to the state root — it never
// writes, locks, or mutates anything it reads. The config file is included only
// when opts.IncludeConfig is set.
func Export(opts ExportOptions) (ExportResult, error) {
	root := opts.StateRoot
	if root == "" {
		d, err := config.Dir()
		if err != nil {
			return ExportResult{}, err
		}
		root = d
	}

	files, err := collect(root, opts.IncludeConfig)
	if err != nil {
		return ExportResult{}, err
	}

	hostname := opts.Hostname
	if hostname == "" {
		if h, herr := os.Hostname(); herr == nil {
			hostname = h
		}
	}
	now := opts.Now
	if now == nil {
		now = func() time.Time { return time.Now().UTC() }
	}
	meta := Manifest{
		CreatedAt:   now(),
		Hostname:    hostname,
		MilkVersion: opts.MilkVersion,
		StateRoot:   root,
	}
	manifest, err := Write(opts.DestPath, meta, files)
	if err != nil {
		return ExportResult{}, err
	}
	return ExportResult{Path: opts.DestPath, Manifest: manifest}, nil
}

// collect reads the state-root members destined for the bundle. Only the known
// state directories (memory/, sessions/) and the optional config.json are read;
// everything else under the root (otel/, dumps/, plugins/, …) is left alone.
func collect(root string, includeConfig bool) ([]BundleFile, error) {
	var files []BundleFile

	memDir := filepath.Join(root, "memory")
	entries, err := os.ReadDir(memDir)
	switch {
	case err == nil:
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			base := e.Name()
			if !strings.HasSuffix(base, ".json") && !strings.HasSuffix(base, ".jsonl") {
				continue
			}
			data, rerr := os.ReadFile(filepath.Join(memDir, base))
			if rerr != nil {
				return nil, fmt.Errorf("state: read memory/%s: %w", base, rerr)
			}
			files = append(files, BundleFile{Path: "memory/" + base, Data: data})
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("state: read memory dir: %w", err)
	}

	sessDir := filepath.Join(root, "sessions")
	entries, err = os.ReadDir(sessDir)
	switch {
	case err == nil:
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			base := e.Name()
			if !sessionMemberIncluded(base) {
				continue
			}
			data, rerr := os.ReadFile(filepath.Join(sessDir, base))
			if rerr != nil {
				return nil, fmt.Errorf("state: read sessions/%s: %w", base, rerr)
			}
			files = append(files, BundleFile{Path: "sessions/" + base, Data: data})
		}
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("state: read sessions dir: %w", err)
	}

	if includeConfig {
		data, err := os.ReadFile(filepath.Join(root, "config.json"))
		switch {
		case err == nil:
			files = append(files, BundleFile{Path: "config.json", Data: data})
		case !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("state: read config.json: %w", err)
		}
	}
	return files, nil
}

// sessionMemberIncluded reports whether a file in sessions/ belongs in the
// bundle: session JSON, per-session input-history sidecars, and workflow
// artefacts — but never the derived index.json (import regenerates it).
func sessionMemberIncluded(base string) bool {
	if base == "index.json" {
		return false
	}
	return strings.HasSuffix(base, ".json") ||
		strings.HasSuffix(base, ".history") ||
		strings.Contains(base, ".workflow.")
}
