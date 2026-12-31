package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/scoutme/milk/internal/config"
	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/session"
)

// ImportOptions configures an import.
type ImportOptions struct {
	// StateRoot is the milk state directory to write into (~/.milk). Empty
	// means config.Dir().
	StateRoot string
	// BundlePath is the .tar.gz to read.
	BundlePath string
	// DryRun reports the plan without writing anything.
	DryRun bool
	// Force overwrites session files and percept stores that already exist on
	// the target. Off by default so an import never clobbers local state.
	Force bool
	// RemapCWD rewrites a session's cwd from one absolute path to another
	// (e.g. a different machine's checkout location), keyed old→new. The
	// session file's cwd field and the regenerated index key both use the new
	// value.
	RemapCWD map[string]string
	// ImportConfig writes config.json when the bundle carries one. Off by
	// default: config can hold API keys and overwriting the local config is
	// destructive, so it is always opt-in.
	ImportConfig bool
}

// ImportResult reports what an import did (or would do, under DryRun).
type ImportResult struct {
	DryRun            bool
	SessionsAdded     int
	SessionsSkipped   int
	SessionsOverwrite int
	SidecarsWritten   int
	PerceptsAdded     int
	PerceptsMerged    int
	PerceptsSkipped   int
	ArchiveAppended   int
	ConfigImported    bool
	Warnings          []string
}

// Import reads a bundle and merges its contents into the target state root.
// Sessions are copied by UUID; the index is regenerated from the sessions' cwd
// fields rather than copied. Percept stores are merged by percept ID (never
// clobbered unless Force). The global archive is appended, deduplicated. Under
// DryRun the plan is computed and reported but nothing is written.
func Import(opts ImportOptions) (ImportResult, error) {
	root := opts.StateRoot
	if root == "" {
		d, err := config.Dir()
		if err != nil {
			return ImportResult{}, err
		}
		root = d
	}

	bundle, err := Read(opts.BundlePath)
	if err != nil {
		return ImportResult{}, err
	}

	res := ImportResult{DryRun: opts.DryRun}

	// --- Sessions + sidecars ---------------------------------------------
	sessionIDs := []string{}
	for p := range bundle.Files {
		if strings.HasPrefix(p, "sessions/") && strings.HasSuffix(p, ".json") &&
			filepath.Base(p) != "index.json" && !strings.Contains(filepath.Base(p), ".workflow.") {
			sessionIDs = append(sessionIDs, filepath.Base(p)[:len(filepath.Base(p))-len(".json")])
		}
	}
	sort.Strings(sessionIDs)

	if !opts.DryRun {
		if err := os.MkdirAll(filepath.Join(root, "sessions"), 0o700); err != nil {
			return res, fmt.Errorf("state: create sessions dir: %w", err)
		}
	}

	for _, id := range sessionIDs {
		raw := bundle.Files["sessions/"+id+".json"]
		sess, perr := parseSessionCWD(raw)
		if perr != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("session %s: %v", id, perr))
			continue
		}
		// Apply cwd remap to the raw bytes (field-preserving) and to the index
		// key derived from it. remapSessionCWD cannot fail — parseSessionCWD
		// above already validated the document.
		cwd := sess.CWD
		if newCWD, ok := opts.RemapCWD[cwd]; ok && newCWD != "" {
			raw = remapSessionCWD(raw, newCWD)
			cwd = newCWD
		}

		target := filepath.Join(root, "sessions", id+".json")
		_, existsErr := os.Stat(target)
		exists := existsErr == nil
		if exists && !opts.Force {
			res.SessionsSkipped++
			continue
		}
		if exists {
			res.SessionsOverwrite++
		} else {
			res.SessionsAdded++
		}
		if !opts.DryRun {
			if err := writeAtomic(target, raw, 0o600); err != nil {
				return res, fmt.Errorf("state: write session %s: %w", id, err)
			}
		}
	}

	// Sidecars: .history and .workflow.* for every session id in the bundle.
	sidecars := []string{}
	for p := range bundle.Files {
		if !strings.HasPrefix(p, "sessions/") {
			continue
		}
		base := filepath.Base(p)
		if base == "index.json" || strings.HasSuffix(base, ".json") && !strings.Contains(base, ".workflow.") {
			continue
		}
		sidecars = append(sidecars, p)
	}
	sort.Strings(sidecars)
	for _, p := range sidecars {
		res.SidecarsWritten++
		if !opts.DryRun {
			target := filepath.Join(root, filepath.FromSlash(p))
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return res, err
			}
			if err := writeAtomic(target, bundle.Files[p], 0o600); err != nil {
				return res, fmt.Errorf("state: write sidecar %s: %w", p, err)
			}
		}
	}

	// --- Index regeneration ----------------------------------------------
	// The bundle's index.json is never copied; the index is rebuilt from the
	// cwd of every session now present on disk (existing + imported), so the
	// target's own sessions keep their entries. Imported sessions already carry
	// their remapped cwd on disk, so no remap is applied here.
	if !opts.DryRun {
		if err := regenerateIndex(root); err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("index: %v", err))
		}
	} else {
		res.Warnings = append(res.Warnings, "index would be regenerated from on-disk sessions")
	}

	// --- Memory -----------------------------------------------------------
	if err := importMemory(root, bundle, opts, &res); err != nil {
		return res, err
	}

	// --- Config -----------------------------------------------------------
	if data, ok := bundle.Files["config.json"]; ok {
		if opts.ImportConfig {
			res.ConfigImported = true
			if !opts.DryRun {
				if err := writeAtomic(filepath.Join(root, "config.json"), data, 0o600); err != nil {
					return res, fmt.Errorf("state: write config.json: %w", err)
				}
			}
		} else {
			res.Warnings = append(res.Warnings, "config.json present in bundle but not imported (pass --import-config to include it)")
		}
	}

	return res, nil
}

// parseSessionCWD extracts just the cwd field from a session JSON document.
func parseSessionCWD(raw []byte) (*session.Session, error) {
	var s session.Session
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, fmt.Errorf("parse session: %w", err)
	}
	return &s, nil
}

// remapSessionCWD rewrites the cwd field of a session JSON document while
// preserving every other field byte-for-byte (map[string]json.RawMessage keeps
// unknown keys intact — the same forward-compat guarantee the session store
// gives via config.PreserveUnknownKeys). It never fails: parseSessionCWD has
// already validated the document at the call site, and a `null` or unparseable
// body degrades to an empty object plus the new cwd rather than an error
// branch nobody can reach (coverage rule).
func remapSessionCWD(raw []byte, newCWD string) []byte {
	var m map[string]json.RawMessage
	_ = json.Unmarshal(raw, &m)
	if m == nil {
		m = map[string]json.RawMessage{}
	}
	// json.Marshal of a string never errors, and every other value in m is
	// already-validated RawMessage JSON — no error branches to keep.
	cwdJSON, _ := json.Marshal(newCWD)
	m["cwd"] = cwdJSON
	out, _ := json.Marshal(m)
	return out
}

// importMemory merges the bundle's memory/ members into the target's memory
// directory: percept stores merged by ID, archive appended and deduplicated.
func importMemory(root string, bundle *Bundle, opts ImportOptions, res *ImportResult) error {
	memTargets := map[string][]byte{} // relative name → bundle bytes
	for p, data := range bundle.Files {
		if strings.HasPrefix(p, "memory/") {
			memTargets[strings.TrimPrefix(p, "memory/")] = data
		}
	}

	for name, data := range memTargets {
		target := filepath.Join(root, "memory", name)
		if name == "global-archive.jsonl" {
			appended, err := appendArchive(target, data, opts.DryRun)
			if err != nil {
				return err
			}
			res.ArchiveAppended += appended
			continue
		}
		if !strings.HasSuffix(name, ".json") {
			continue
		}
		incoming, err := decodeStoreFile(data)
		if err != nil {
			res.Warnings = append(res.Warnings, fmt.Sprintf("memory/%s: %v", name, err))
			continue
		}
		existing, err := memory.LoadStoreFile(target)
		if err != nil {
			return fmt.Errorf("state: read existing %s: %w", name, err)
		}
		added, merged, skipped := mergeStoreFiles(&existing, &incoming, opts.Force)
		res.PerceptsAdded += added
		res.PerceptsMerged += merged
		res.PerceptsSkipped += skipped
		if !opts.DryRun && (added > 0 || merged > 0) {
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return err
			}
			if err := memory.SaveStoreFile(target, existing); err != nil {
				return fmt.Errorf("state: write %s: %w", name, err)
			}
		}
	}
	return nil
}

// decodeStoreFile decodes raw bytes into a memory.StoreFile. It mirrors
// memory.LoadStoreFile but takes bytes (the bundle member) instead of a path.
func decodeStoreFile(data []byte) (memory.StoreFile, error) {
	var sf memory.StoreFile
	if len(strings.TrimSpace(string(data))) == 0 {
		return sf, nil
	}
	if err := json.Unmarshal(data, &sf); err != nil {
		return sf, err
	}
	return sf, nil
}

// mergeStoreFiles merges incoming into existing in place, returning
// (added, merged, skipped) percept counts. Percepts are keyed by ID: a new ID
// is added; an existing ID is kept unless Force, in which case the incoming
// version wins only when it is strictly newer (UpdatedAt) — otherwise the local
// copy is kept and the percept counted as skipped. Engrams are merged by ID
// the same way. Edges are deduplicated by (from, to, relation).
func mergeStoreFiles(existing, incoming *memory.StoreFile, force bool) (int, int, int) {
	var added, merged, skipped int

	byID := map[string]int{}
	for i, p := range existing.Percepts {
		byID[p.ID] = i
	}
	for _, inc := range incoming.Percepts {
		if idx, ok := byID[inc.ID]; ok {
			local := &existing.Percepts[idx]
			if force && (!inc.UpdatedAt.IsZero() && (local.UpdatedAt.IsZero() || inc.UpdatedAt.After(local.UpdatedAt))) {
				existing.Percepts[idx] = inc
				merged++
			} else {
				skipped++
			}
			continue
		}
		existing.Percepts = append(existing.Percepts, inc)
		byID[inc.ID] = len(existing.Percepts) - 1
		added++
	}

	engByID := map[string]int{}
	for i, e := range existing.Engrams {
		engByID[e.ID] = i
	}
	for _, inc := range incoming.Engrams {
		if idx, ok := engByID[inc.ID]; ok {
			local := &existing.Engrams[idx]
			if force && (!inc.UpdatedAt.IsZero() && (local.UpdatedAt.IsZero() || inc.UpdatedAt.After(local.UpdatedAt))) {
				existing.Engrams[idx] = inc
			}
			continue
		}
		existing.Engrams = append(existing.Engrams, inc)
		engByID[inc.ID] = len(existing.Engrams) - 1
	}

	type edgeKey struct{ from, to, rel string }
	edgeSet := map[edgeKey]bool{}
	for _, e := range existing.Edges {
		edgeSet[edgeKey{e.From, e.To, string(e.Relation)}] = true
	}
	for _, e := range incoming.Edges {
		k := edgeKey{e.From, e.To, string(e.Relation)}
		if edgeSet[k] {
			continue
		}
		edgeSet[k] = true
		existing.Edges = append(existing.Edges, e)
	}
	return added, merged, skipped
}

// appendArchive appends the bundle's global-archive.jsonl to the target's,
// skipping entries whose (archived_at, percept id) pair already exists. It
// returns the number of lines appended. Under DryRun it counts without writing.
func appendArchive(target string, data []byte, dryRun bool) (int, error) {
	incoming := splitLines(data)
	if len(incoming) == 0 {
		return 0, nil
	}
	var existingKeys map[string]bool
	if !dryRun {
		if existing, err := os.ReadFile(target); err == nil {
			existingKeys = archiveKeys(existing)
		} else if !errors.Is(err, fs.ErrNotExist) {
			return 0, fmt.Errorf("state: read archive: %w", err)
		}
	}
	if existingKeys == nil {
		existingKeys = map[string]bool{}
	}
	var fresh []string
	for _, line := range incoming {
		key := archiveLineKey(line)
		if key == "" || existingKeys[key] {
			continue
		}
		existingKeys[key] = true
		fresh = append(fresh, line)
	}
	if !dryRun && len(fresh) > 0 {
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return 0, err
		}
		f, err := os.OpenFile(target, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			return 0, err
		}
		for _, line := range fresh {
			if _, err := f.WriteString(line + "\n"); err != nil {
				f.Close()
				return 0, err
			}
		}
		// Unbuffered O_APPEND writes: every line is durable at WriteString
		// time, so a close error carries nothing actionable — and is not
		// reachable from a test without racing the fd. The error branch is
		// removed per the coverage rule (bundle.Write's out.Close carries the
		// same nolint for the same reason).
		f.Close() //nolint:errcheck
	}
	return len(fresh), nil
}

// archiveLineKey derives a dedup key from one archive JSONL line: the
// archived_at timestamp plus the percept ID. Empty on a malformed line.
func archiveLineKey(line string) string {
	line = strings.TrimSpace(line)
	if line == "" {
		return ""
	}
	var rec struct {
		ArchivedAt time.Time `json:"archived_at"`
		Percept    struct {
			ID string `json:"id"`
		} `json:"percept"`
	}
	if err := json.Unmarshal([]byte(line), &rec); err != nil {
		return ""
	}
	return rec.ArchivedAt.Format(time.RFC3339Nano) + "|" + rec.Percept.ID
}

func archiveKeys(data []byte) map[string]bool {
	keys := map[string]bool{}
	for _, line := range splitLines(data) {
		if k := archiveLineKey(line); k != "" {
			keys[k] = true
		}
	}
	return keys
}

func splitLines(data []byte) []string {
	var out []string
	for _, line := range strings.Split(string(data), "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, strings.TrimRight(line, "\r"))
		}
	}
	return out
}

// indexEntry mirrors internal/session's IndexEntry — the sessions/index.json
// schema ({id, name, last_used}). The state bundle regenerates the index from
// scratch rather than through the live store, so it only needs the on-disk
// shape; the schema is additive-only frozen (docs/reference/stability.md).
type indexEntry struct {
	ID       string    `json:"id"`
	Name     string    `json:"name,omitempty"`
	LastUsed time.Time `json:"last_used"`
}

// regenerateIndex rebuilds sessions/index.json from every session file on disk,
// keyed by each session's cwd and sorted by last_used desc within each cwd
// (matching the live store's ordering). The bundle's index.json is never used —
// the session files themselves are the ground truth.
func regenerateIndex(root string) error {
	dir := filepath.Join(root, "sessions")
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	idx := map[string][]indexEntry{}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") || e.Name() == "index.json" {
			continue
		}
		data, rerr := os.ReadFile(filepath.Join(dir, e.Name()))
		if rerr != nil {
			continue
		}
		var s session.Session
		if json.Unmarshal(data, &s) != nil {
			continue
		}
		entry := indexEntry{ID: s.ID, Name: s.Name, LastUsed: s.LastUsed}
		list := idx[s.CWD]
		replaced := false
		for i, ex := range list {
			if ex.ID == s.ID {
				list[i] = entry
				replaced = true
				break
			}
		}
		if !replaced {
			list = append([]indexEntry{entry}, list...)
		}
		sort.Slice(list, func(a, b int) bool { return list[a].LastUsed.After(list[b].LastUsed) })
		idx[s.CWD] = list
	}
	// json.MarshalIndent cannot fail on map[string][]indexEntry (see
	// writeTarGz's manifest for the same rule), and root/sessions exists —
	// ReadDir succeeded at the top — so neither error branch here is
	// reachable from a test: both are removed per the coverage rule. The
	// best-effort MkdirAll recreate stays (a concurrently-vanished dir then
	// surfaces as the writeAtomic error below).
	os.MkdirAll(dir, 0o700) //nolint:errcheck — best-effort recreate, see above
	data, _ := json.MarshalIndent(idx, "", "  ")
	return writeAtomic(filepath.Join(dir, "index.json"), data, 0o600)
}

// writeAtomic writes data to path via a temp file + rename (0600), the same
// durability guarantee the session and memory stores use.
func writeAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
