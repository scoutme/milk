// Package tasks provides a lightweight persistent task tracker for milk sessions.
// Tasks are stored in two JSON files per session:
//
//   - ~/.milk/tasks/<session-id>.json  — session-local tasks
//   - ~/.milk/tasks/global.json        — cross-session global tasks
package tasks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/scoutme/milk/internal/config"
)

// Status values for a Task.
const (
	StatusPending    = "pending"
	StatusInProgress = "in_progress"
	StatusDone       = "done"
	StatusBlocked    = "blocked"
)

// Task is a single trackable item.
type Task struct {
	ID        string    `json:"id"`
	Title     string    `json:"title"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	SessionID string    `json:"session_id,omitempty"`
	Tags      []string  `json:"tags,omitempty"`
}

// Store manages session and global tasks backed by JSON files on disk.
type Store struct {
	mu        sync.Mutex
	dir       string
	sessionID string
	onChange  func() // called after every mutating operation; may be nil
}

// New creates or opens a task store rooted at dir for the given sessionID.
// dir is typically ~/.milk/tasks/. It is created if it does not exist.
func New(dir, sessionID string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("tasks: mkdir %s: %w", dir, err)
	}
	return &Store{dir: dir, sessionID: sessionID}, nil
}

// SetOnChange registers a callback fired after Create/Update/Complete/Delete.
func (s *Store) SetOnChange(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onChange = fn
}

// Create adds a new task to the session store and returns the new Task.
func (s *Store) Create(title string, tags []string) (Task, error) {
	t, err := s.createLocked(title, tags)
	if err != nil {
		return Task{}, err
	}
	s.notify()
	return t, nil
}

func (s *Store) createLocked(title string, tags []string) (Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Cross-process RMW span: the whole read→modify→write below runs under
	// the store-directory sidecar lock (see lockStore), so two milk
	// processes sharing this directory can't interleave a lost update.
	if release, lerr := s.lockStore(); lerr == nil {
		defer release()
	}
	t := Task{
		ID:        uuid.New().String()[:8],
		Title:     title,
		Status:    StatusPending,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
		SessionID: s.sessionID,
		Tags:      tags,
	}
	tasks, err := s.readSession()
	if err != nil {
		return Task{}, err
	}
	// An agent that lost its context re-plans the same work and re-creates
	// the same tasks; hand back the open one instead of piling up a copy.
	want := normalizeTitle(title)
	for _, e := range tasks {
		if e.Status != StatusDone && normalizeTitle(e.Title) == want {
			return e, nil
		}
	}
	tasks = append(tasks, t)
	if err := s.writeSession(tasks); err != nil {
		return Task{}, err
	}
	return t, nil
}

func normalizeTitle(t string) string {
	return strings.ToLower(strings.Join(strings.Fields(t), " "))
}

// Update sets the status (and optionally title) of a task by ID.
// It searches session tasks first, then global tasks.
func (s *Store) Update(id, status, title string) error {
	if err := s.updateLocked(id, status, title); err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *Store) updateLocked(id, status, title string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Cross-process RMW span: the whole read→modify→write below runs under
	// the store-directory sidecar lock (see lockStore), so two milk
	// processes sharing this directory can't interleave a lost update.
	if release, lerr := s.lockStore(); lerr == nil {
		defer release()
	}
	// Try session tasks first.
	tasks, err := s.readSession()
	if err != nil {
		return err
	}
	for i, t := range tasks {
		if t.ID == id || idPrefixMatch(t.ID, id) {
			tasks[i].Status = status
			if title != "" {
				tasks[i].Title = title
			}
			tasks[i].UpdatedAt = time.Now()
			return s.writeSession(tasks)
		}
	}
	// Try global tasks.
	global, err := s.readGlobal()
	if err != nil {
		return err
	}
	for i, t := range global {
		if t.ID == id || idPrefixMatch(t.ID, id) {
			global[i].Status = status
			if title != "" {
				global[i].Title = title
			}
			global[i].UpdatedAt = time.Now()
			return s.writeGlobal(global)
		}
	}
	return fmt.Errorf("task %q not found", id)
}

// Complete marks a task done. Equivalent to Update(id, StatusDone, "").
func (s *Store) Complete(id string) error {
	return s.Update(id, StatusDone, "")
}

// Delete removes a task by ID from session or global store.
func (s *Store) Delete(id string) error {
	if err := s.deleteLocked(id); err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *Store) deleteLocked(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Cross-process RMW span: the whole read→modify→write below runs under
	// the store-directory sidecar lock (see lockStore), so two milk
	// processes sharing this directory can't interleave a lost update.
	if release, lerr := s.lockStore(); lerr == nil {
		defer release()
	}
	tasks, err := s.readSession()
	if err != nil {
		return err
	}
	filtered := tasks[:0]
	deleted := false
	for _, t := range tasks {
		if t.ID == id || idPrefixMatch(t.ID, id) {
			deleted = true
			continue
		}
		filtered = append(filtered, t)
	}
	if deleted {
		return s.writeSession(filtered)
	}
	global, err := s.readGlobal()
	if err != nil {
		return err
	}
	filteredG := global[:0]
	for _, t := range global {
		if t.ID == id || idPrefixMatch(t.ID, id) {
			deleted = true
			continue
		}
		filteredG = append(filteredG, t)
	}
	if deleted {
		return s.writeGlobal(filteredG)
	}
	return fmt.Errorf("task %q not found", id)
}

// Promote moves a session task to the global store so it survives session end.
func (s *Store) Promote(id string) error {
	if err := s.promoteLocked(id); err != nil {
		return err
	}
	s.notify()
	return nil
}

func (s *Store) promoteLocked(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Cross-process RMW span: the whole read→modify→write below runs under
	// the store-directory sidecar lock (see lockStore), so two milk
	// processes sharing this directory can't interleave a lost update.
	if release, lerr := s.lockStore(); lerr == nil {
		defer release()
	}
	tasks, err := s.readSession()
	if err != nil {
		return err
	}
	var found *Task
	var remaining []Task
	for _, t := range tasks {
		tc := t
		if t.ID == id || idPrefixMatch(t.ID, id) {
			found = &tc
		} else {
			remaining = append(remaining, tc)
		}
	}
	if found == nil {
		return fmt.Errorf("task %q not found in session", id)
	}
	global, err := s.readGlobal()
	if err != nil {
		return err
	}
	global = append(global, *found)
	if err := s.writeGlobal(global); err != nil {
		return err
	}
	return s.writeSession(remaining)
}

// ListOpts controls what List returns.
type ListOpts struct {
	IncludeGlobal bool
	StatusFilter  string // empty = all statuses
}

// List returns tasks matching opts. Session tasks come first, then global.
func (s *Store) List(opts ListOpts) ([]Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, err := s.readSession()
	if err != nil {
		return nil, err
	}
	var out []Task
	for _, t := range session {
		if opts.StatusFilter != "" && t.Status != opts.StatusFilter {
			continue
		}
		out = append(out, t)
	}
	if opts.IncludeGlobal {
		global, err := s.readGlobal()
		if err != nil {
			return nil, err
		}
		for _, t := range global {
			if opts.StatusFilter != "" && t.Status != opts.StatusFilter {
				continue
			}
			out = append(out, t)
		}
	}
	return out, nil
}

// --- internal helpers ---

func (s *Store) sessionPath() string {
	return filepath.Join(s.dir, s.sessionID+".json")
}

func (s *Store) globalPath() string {
	return filepath.Join(s.dir, "global.json")
}

func (s *Store) readSession() ([]Task, error) {
	return readTasks(s.sessionPath())
}

func (s *Store) readGlobal() ([]Task, error) {
	return readTasks(s.globalPath())
}

func (s *Store) writeSession(tasks []Task) error {
	return writeTasks(s.sessionPath(), tasks)
}

func (s *Store) writeGlobal(tasks []Task) error {
	return writeTasks(s.globalPath(), tasks)
}

// notify invokes the registered onChange callback, if any. Called by the
// public Create/Update/Delete/Promote wrappers only after their *Locked
// helper has returned and s.mu has been released — onChange typically ends
// up calling tea.Program.Send, which blocks until bubbletea's event-loop
// goroutine is ready to receive it; that goroutine also calls View() (and,
// if the tasks panel is open, back into Store.List(), which needs s.mu)
// right after every Update(), so calling onChange while still holding s.mu
// deadlocks the whole program. s.onChange itself is read under a brief lock
// since it's a plain field guarded by s.mu, but the callback is invoked
// unlocked.
func (s *Store) notify() {
	s.mu.Lock()
	cb := s.onChange
	s.mu.Unlock()
	if cb != nil {
		cb()
	}
}

func readTasks(path string) ([]Task, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return []Task{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("tasks: read %s: %w", path, err)
	}
	var tasks []Task
	if err := json.Unmarshal(data, &tasks); err != nil {
		return nil, fmt.Errorf("tasks: parse %s: %w", path, err)
	}
	return tasks, nil
}

func writeTasks(path string, tasks []Task) error {
	if tasks == nil {
		tasks = []Task{}
	}
	data, err := json.MarshalIndent(tasks, "", "  ")
	if err != nil {
		return fmt.Errorf("tasks: marshal: %w", err)
	}
	// Atomic replace (tmp + rename): a crash or a concurrent reader must
	// never observe a half-written task file. Cross-process RMW cycles are
	// serialized by lockStore; this covers the torn-write window inside it.
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return fmt.Errorf("tasks: write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("tasks: rename %s: %w", path, err)
	}
	return nil
}

// lockStore takes the cross-process lock for this store's directory: ONE
// sidecar serializes every read-modify-write across milk processes (two
// terminals sharing a session's task file), covering both the session and
// the global file — task writes are rare and small, so a single coarse
// lock beats per-file ordering hazards. Order is always s.mu → flock;
// LockSidecar's no-locking fallback build keeps the previous best-effort
// behavior (callers proceed unlocked).
func (s *Store) lockStore() (release func(), err error) {
	return config.LockSidecar(filepath.Join(s.dir, ".tasks.lock"))
}

// idPrefixMatch returns true when id starts with prefix (case-sensitive).
// Allows short-prefix matching, e.g. "a1b2c3" matches "a1b2c3d4".
func idPrefixMatch(id, prefix string) bool {
	return len(prefix) >= 4 && len(id) >= len(prefix) && id[:len(prefix)] == prefix
}
