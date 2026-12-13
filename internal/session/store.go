package session

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/scoutme/milk/internal/config"
)

// ErrNotFound is returned by Resolve when no stored session matches a
// reference. Callers match it with errors.Is to render their own
// "how to create one" hint on top of the generic failure.
var ErrNotFound = errors.New("session not found")

// AmbiguousError is returned by Resolve when a reference matches more than one
// session — an ID prefix shared by several sessions, or a name reused within
// one cwd. Never a guess: the caller must refine the reference (same
// convention as memory.FindByIDPrefix).
type AmbiguousError struct {
	Ref     string
	Matches int
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("session reference %q is ambiguous (%d matches) — use more characters", e.Ref, e.Matches)
}

// indexMu guards index.json's read-modify-write cycle (loadIndex→upsertIndex→
// saveIndex) in Save. Harmless with one session per process (the only case
// that existed before milk serve --acp); a real lost-update race once
// concurrent sessions in one process call Save at the end of every turn.
var indexMu sync.Mutex

// NeedExpiryDuration is the wall-clock duration after which a CurrentNeed is
// considered stale and cleared on session resume. Default: 24 hours.
// Set to 0 to disable time-based expiry. Overridable from config at startup.
var NeedExpiryDuration = 24 * time.Hour

// NeedRestartGrace is how close to the session's last activity a load must be
// to count as a RESUME rather than a fresh start: within the window the load
// never touches need state — no fulfilled-clear, no expiry-clear, no staleness
// change. Restarting a live session (rebuild+restart, crash loop, /restart)
// must not damage the work in flight; only a session that genuinely paused
// lets the housekeeping below run. The activity clock is Session.LastUsed
// (stamped per turn and per need write); for files written before that field
// existed, the session file's own mtime stands in.
var NeedRestartGrace = 10 * time.Minute

type IndexEntry struct {
	ID       string    `json:"id"`
	Name     string    `json:"name,omitempty"`
	LastUsed time.Time `json:"last_used"`
}

// index maps cwd → []IndexEntry sorted by last_used desc
type index map[string][]IndexEntry

func sessionsDir() (string, error) {
	dir, err := config.Dir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "sessions"), nil
}

// Dir returns the directory where session files are stored (~/.milk/sessions).
func Dir() (string, error) { return sessionsDir() }

func indexPath() (string, error) {
	dir, err := sessionsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "index.json"), nil
}

func sessionPath(id string) (string, error) {
	dir, err := sessionsDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, id+".json"), nil
}

func loadIndex() (index, error) {
	path, err := indexPath()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return make(index), nil
	}
	if err != nil {
		return nil, err
	}
	var idx index
	if err := json.Unmarshal(data, &idx); err != nil {
		return nil, err
	}
	return idx, nil
}

func saveIndex(idx index) error {
	dir, err := sessionsDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(idx, "", "  ")
	if err != nil {
		return err
	}
	path, err := indexPath()
	if err != nil {
		return err
	}
	// Atomic replace: a crash or a concurrent reader must never observe a
	// half-written index (the cross-process RMW cycle is serialized by
	// withIndexLock; this covers the torn-write window inside it).
	return writeFileAtomic(path, data, 0o600)
}

// writeFileAtomic replaces path with data via tmp + rename in the same
// directory (the pattern used across milk's stores — memory, config, board).
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// withIndexLock runs fn under BOTH the cross-process sidecar lock and the
// in-process indexMu — held across the whole loadIndex→mutate→saveIndex
// cycle, so two milk processes sharing a config root can't clobber each
// other's read-modify-write (the mutex alone only serializes goroutines of
// one process). Order is always flock → indexMu everywhere, so same-process
// contenders can't deadlock; LockSidecar's no-locking fallback build keeps
// the previous best-effort behavior.
func withIndexLock(fn func() error) error {
	p, err := indexPath()
	if err != nil {
		return err
	}
	// The lock sidecar lives beside the index: a fresh state root has no
	// sessions/ directory yet, and lockSidecar's O_CREATE does not mkdir.
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	release, err := config.LockSidecar(p + ".lock")
	if err != nil {
		return err
	}
	defer release()
	indexMu.Lock()
	defer indexMu.Unlock()
	return fn()
}

func repairIndex(idx index) (index, error) {
	dir, err := sessionsDir()
	if err != nil {
		return idx, err
	}
	for cwd, entries := range idx {
		valid := entries[:0]
		for _, e := range entries {
			p := filepath.Join(dir, e.ID+".json")
			if _, err := os.Stat(p); err == nil {
				valid = append(valid, e)
			}
		}
		if len(valid) == 0 {
			delete(idx, cwd)
		} else {
			idx[cwd] = valid
		}
	}
	return idx, nil
}

func upsertIndex(idx index, cwd string, s *Session) {
	entries := idx[cwd]
	for i, e := range entries {
		if e.ID == s.ID {
			entries[i].Name = s.Name
			entries[i].LastUsed = s.LastUsed
			sort.Slice(entries, func(a, b int) bool {
				return entries[a].LastUsed.After(entries[b].LastUsed)
			})
			idx[cwd] = entries
			return
		}
	}
	entries = append([]IndexEntry{{ID: s.ID, Name: s.Name, LastUsed: s.LastUsed}}, entries...)
	sort.Slice(entries, func(a, b int) bool {
		return entries[a].LastUsed.After(entries[b].LastUsed)
	})
	idx[cwd] = entries
}

// New creates a new session for the given cwd and name, persists it, and returns it.
func New(cwd, name string) (*Session, error) {
	s := &Session{
		ID:        uuid.New().String(),
		Name:      name,
		CWD:       cwd,
		CreatedAt: time.Now(),
		LastUsed:  time.Now(),
		State:     StateRouting,
		History:   []Turn{},
	}
	if err := Save(s); err != nil {
		return nil, err
	}
	return s, nil
}

// Save writes the session file and updates the index.
func Save(s *Session) error {
	dir, err := sessionsDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}

	tokensMu.RLock()
	data, err := json.MarshalIndent(s, "", "  ")
	tokensMu.RUnlock()
	if err != nil {
		return err
	}
	path := filepath.Join(dir, s.ID+".json")
	// Forward compatibility: a save re-injects session keys this version does
	// not recognize (read under this process's own write path, best-effort), so
	// a file written by a newer milk survives load/save here — see
	// config.PreserveUnknownKeys for the exact semantics.
	if prev, rerr := os.ReadFile(path); rerr == nil {
		data = config.PreserveUnknownKeys(prev, data, Session{})
	}
	if err := writeFileAtomic(path, data, 0o600); err != nil {
		return err
	}

	return withIndexLock(func() error {
		idx, err := loadIndex()
		if err != nil {
			return err
		}
		upsertIndex(idx, s.CWD, s)
		return saveIndex(idx)
	})
}

// Load reads a session file by ID.
func Load(id string) (*Session, error) {
	path, err := sessionPath(id)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, err
	}
	// Resume-vs-restart gate (see NeedRestartGrace): a load close to the
	// session's last activity is a continuation — need state loads verbatim.
	lastActive := s.LastUsed
	if lastActive.IsZero() {
		// Pre-field files: the store saves on activity, so the file's own
		// mtime is the best available activity clock.
		if fi, err := os.Stat(path); err == nil {
			lastActive = fi.ModTime()
		}
	}
	if !lastActive.IsZero() && time.Since(lastActive) <= NeedRestartGrace {
		return &s, nil
	}
	// Clear CurrentNeed if it was already fulfilled before the session ended:
	// if any escalation assistant turn occurred after CurrentNeedSetAt, the need
	// was handled and should not be shown as active on resume.
	if s.CurrentNeed != "" && EscalationEverActive(&s) && !s.NeedChangedSinceLastEscalation() {
		s.CurrentNeed = ""
		s.CurrentNeedSetAt = 0
	}
	// Time-based expiry: clear CurrentNeed if it was set more than
	// NeedExpiryDuration ago (default 24h). Prevents stale needs from
	// persisting across long-idle sessions (see #134).
	if s.CurrentNeed != "" && !s.CurrentNeedUpdatedAt.IsZero() && NeedExpiryDuration > 0 {
		if time.Since(s.CurrentNeedUpdatedAt) > NeedExpiryDuration {
			s.CurrentNeed = ""
			s.CurrentNeedSetAt = 0
		}
	}
	return &s, nil
}

// Resume returns the most recent session for cwd, or creates a new one if none exists.
// If name is non-empty, it finds or creates a session with that name.
func Resume(cwd, name string) (*Session, error) {
	idx, err := loadIndex()
	if err != nil {
		return nil, err
	}
	idx, err = repairIndex(idx)
	if err != nil {
		return nil, err
	}

	entries := idx[cwd]
	if name != "" {
		for _, e := range entries {
			if e.Name == name {
				return Load(e.ID)
			}
		}
		return New(cwd, name)
	}
	if len(entries) > 0 {
		return Load(entries[0].ID)
	}
	return New(cwd, "")
}

// Drop removes a session file and its index entry.
func Drop(id, cwd string) error {
	path, err := sessionPath(id)
	if err != nil {
		return err
	}
	if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
		return err
	}

	return withIndexLock(func() error {
		idx, err := loadIndex()
		if err != nil {
			return err
		}
		entries := idx[cwd]
		filtered := entries[:0]
		for _, e := range entries {
			if e.ID != id {
				filtered = append(filtered, e)
			}
		}
		if len(filtered) == 0 {
			delete(idx, cwd)
		} else {
			idx[cwd] = filtered
		}
		return saveIndex(idx)
	})
}

// List returns index entries for the given cwd (or all cwds if cwd is empty).
func List(cwd string) (map[string][]IndexEntry, error) {
	idx, err := loadIndex()
	if err != nil {
		return nil, err
	}
	idx, err = repairIndex(idx)
	if err != nil {
		return nil, err
	}
	if cwd == "" {
		return idx, nil
	}
	return map[string][]IndexEntry{cwd: idx[cwd]}, nil
}

// Lookup resolves a session by exact ID or unambiguous ID prefix across all
// cwds — the /export session <id|prefix> and session/delete paths (mirroring
// memory.FindByIDPrefix conventions: an exact ID always wins; a prefix must
// match exactly one session or it is an error, never a guess).
func Lookup(idOrPrefix string) (*Session, error) {
	if idOrPrefix == "" {
		return nil, fmt.Errorf("session: empty id")
	}
	idx, err := loadIndex()
	if err != nil {
		return nil, err
	}
	idx, err = repairIndex(idx)
	if err != nil {
		return nil, err
	}
	var matches []string
	for _, entries := range idx {
		for _, e := range entries {
			if e.ID == idOrPrefix {
				return Load(e.ID) // exact match wins outright
			}
			if strings.HasPrefix(e.ID, idOrPrefix) {
				matches = append(matches, e.ID)
			}
		}
	}
	switch len(matches) {
	case 0:
		return nil, fmt.Errorf("session %q not found", idOrPrefix)
	case 1:
		return Load(matches[0])
	default:
		return nil, fmt.Errorf("session id prefix %q is ambiguous (%d matches) — use more characters", idOrPrefix, len(matches))
	}
}

// CWDHash returns a short hash of a path, used for display/debug purposes only.
func CWDHash(cwd string) string {
	h := sha256.Sum256([]byte(cwd))
	return fmt.Sprintf("%x", h[:6])
}

// Resolve finds a stored session by reference: an exact ID always wins, then
// an unambiguous ID prefix, then an exact name within cwd (name matching is
// cwd-scoped like Resume). An empty ref means the cwd's most recent session
// (index order is LastUsed desc). Resolve never guesses — ambiguity is an
// *AmbiguousError — and never creates; the creation paths are New/Resume.
func Resolve(cwd, ref string) (*Session, error) {
	idx, err := loadIndex()
	if err != nil {
		return nil, err
	}
	idx, err = repairIndex(idx)
	if err != nil {
		return nil, err
	}
	if ref == "" {
		if entries := idx[cwd]; len(entries) > 0 {
			return Load(entries[0].ID)
		}
		return nil, fmt.Errorf("%w: no stored session for %q", ErrNotFound, cwd)
	}
	var prefixMatches, nameMatches []string
	for dir, entries := range idx {
		for _, e := range entries {
			if e.ID == ref {
				return Load(e.ID) // exact match wins outright
			}
			if strings.HasPrefix(e.ID, ref) {
				prefixMatches = append(prefixMatches, e.ID)
			}
			if dir == cwd && e.Name != "" && e.Name == ref {
				nameMatches = append(nameMatches, e.ID)
			}
		}
	}
	if len(prefixMatches) == 1 {
		return Load(prefixMatches[0])
	}
	if len(prefixMatches) > 1 {
		return nil, &AmbiguousError{Ref: ref, Matches: len(prefixMatches)}
	}
	// ID resolution exhausted — fall through to the cwd-scoped name match.
	if len(nameMatches) == 1 {
		return Load(nameMatches[0])
	}
	if len(nameMatches) > 1 {
		return nil, &AmbiguousError{Ref: ref, Matches: len(nameMatches)}
	}
	return nil, fmt.Errorf("%w: %q", ErrNotFound, ref)
}
