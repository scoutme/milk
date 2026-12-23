package tasks

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/scoutme/milk/internal/agent/local"
)

func TestAdapter_CRUD(t *testing.T) {
	s, err := New(t.TempDir(), "sess-a")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	a := NewAdapter(s)

	entry, err := a.Create("ship it", []string{"release"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if entry.ID == "" || entry.Title != "ship it" || entry.Status != StatusPending {
		t.Errorf("entry = %+v", entry)
	}
	if len(entry.Tags) != 1 || entry.Tags[0] != "release" {
		t.Errorf("tags = %v", entry.Tags)
	}

	// Duplicate title returns the open task instead of a copy.
	dupe, err := a.Create("ship it", nil)
	if err != nil {
		t.Fatalf("Create dupe: %v", err)
	}
	if dupe.ID != entry.ID {
		t.Errorf("dupe ID = %s, want existing %s", dupe.ID, entry.ID)
	}

	// Update (status + title).
	if err := a.Update(entry.ID, StatusInProgress, "shipped it"); err != nil {
		t.Fatalf("Update: %v", err)
	}
	list, err := a.List(false)
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", list, err)
	}
	if list[0].Status != StatusInProgress || list[0].Title != "shipped it" {
		t.Errorf("after update = %+v", list[0])
	}

	// Prefix match on update (idPrefixMatch path).
	if err := a.Update(entry.ID[:4], StatusDone, ""); err != nil {
		t.Fatalf("Update(prefix): %v", err)
	}
	if list, _ := a.List(false); list[0].Status != StatusDone {
		t.Errorf("after prefix update = %+v", list[0])
	}

	// Unknown id → error.
	if err := a.Update("deadbeef", StatusDone, ""); err == nil {
		t.Errorf("Update(unknown) should error")
	}
	if err := a.Complete("deadbeef"); err == nil {
		t.Errorf("Complete(unknown) should error")
	}
	if _, err := a.List(false); err != nil {
		t.Errorf("List: %v", err)
	}
}

func TestAdapter_Complete(t *testing.T) {
	s, _ := New(t.TempDir(), "sess-b")
	a := NewAdapter(s)
	e, err := a.Create("finish", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Complete(e.ID); err != nil {
		t.Fatalf("Complete: %v", err)
	}
	list, _ := a.List(false)
	if len(list) != 1 || list[0].Status != StatusDone {
		t.Errorf("after Complete = %+v", list)
	}
}

func TestAdapter_CreateErrorPath(t *testing.T) {
	dir := t.TempDir()
	// Make the session file unreadable as JSON: a directory in its place.
	if err := os.MkdirAll(filepath.Join(dir, "sess-c.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	s, err := New(dir, "sess-c")
	if err != nil {
		t.Fatal(err)
	}
	a := NewAdapter(s)
	if _, err := a.Create("t", nil); err == nil {
		t.Errorf("Create should fail when the session store is unreadable")
	}
	if _, err := a.List(false); err == nil {
		t.Errorf("List should fail when the session store is unreadable")
	}
	if err := a.Update("x", StatusDone, ""); err == nil {
		t.Errorf("Update should fail when the session store is unreadable")
	}
}

func TestAdapter_PromoteGlobalRoundTrip(t *testing.T) {
	s, _ := New(t.TempDir(), "sess-d")
	a := NewAdapter(s)
	e, err := a.Create("keep forever", nil)
	if err != nil {
		t.Fatal(err)
	}

	// Not global yet.
	if list, _ := a.List(false); len(list) != 1 {
		t.Fatalf("session list = %v", list)
	}

	if err := s.Promote(e.ID); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	// Gone from the session, visible with IncludeGlobal.
	if list, _ := a.List(false); len(list) != 0 {
		t.Errorf("session list after promote = %v, want empty", list)
	}
	globals, err := a.List(true)
	if err != nil || len(globals) != 1 || globals[0].Title != "keep forever" {
		t.Fatalf("global list = %v, %v", globals, err)
	}

	// Update a global task through the adapter (global branch of updateLocked).
	if err := a.Update(globals[0].ID, StatusInProgress, ""); err != nil {
		t.Fatalf("Update(global): %v", err)
	}
	globals, _ = a.List(true)
	if globals[0].Status != StatusInProgress {
		t.Errorf("global after update = %+v", globals[0])
	}

	// Promote an unknown id → error.
	if err := s.Promote("nope1234"); err == nil {
		t.Errorf("Promote(unknown) should error")
	}
}

func TestAdapter_DeletePaths(t *testing.T) {
	s, _ := New(t.TempDir(), "sess-e")
	a := NewAdapter(s)

	sess, _ := a.Create("delete me", nil)
	glob, _ := a.Create("delete global", nil)
	if err := s.Promote(glob.ID); err != nil {
		t.Fatal(err)
	}

	// Session delete.
	if err := s.Delete(sess.ID); err != nil {
		t.Fatalf("Delete(session): %v", err)
	}
	// Global delete (deleteLocked global branch).
	if err := s.Delete(glob.ID); err != nil {
		t.Fatalf("Delete(global): %v", err)
	}
	// Unknown delete.
	if err := s.Delete("nope1234"); err == nil {
		t.Errorf("Delete(unknown) should error")
	}
	if list, _ := a.List(true); len(list) != 0 {
		t.Errorf("lists should be empty, got %v", list)
	}
}

func TestAdapter_StatusFilterAndOnChange(t *testing.T) {
	s, _ := New(t.TempDir(), "sess-f")
	fired := 0
	s.SetOnChange(func() { fired++ })
	a := NewAdapter(s)

	open, _ := a.Create("open task", nil)
	done, _ := a.Create("done task", nil)
	if err := a.Complete(done.ID); err != nil {
		t.Fatal(err)
	}
	if fired != 3 {
		t.Errorf("onChange fired %d times, want 3 (Create, Create, Complete)", fired)
	}

	pending, err := s.List(ListOpts{StatusFilter: StatusPending})
	if err != nil || len(pending) != 1 || pending[0].ID != open.ID {
		t.Errorf("pending filter = %v, %v", pending, err)
	}
	all, _ := s.List(ListOpts{StatusFilter: ""})
	if len(all) != 2 {
		t.Errorf("all = %d tasks, want 2", len(all))
	}
}

func TestStore_PromoteAndListOrder(t *testing.T) {
	s, _ := New(t.TempDir(), "sess-g")
	a := NewAdapter(s)
	first, _ := a.Create("session first", nil)
	promoted, _ := a.Create("promoted", nil)
	if err := s.Promote(promoted.ID); err != nil {
		t.Fatalf("Promote: %v", err)
	}
	// Session tasks come first, then global.
	list, err := s.List(ListOpts{IncludeGlobal: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("list = %v", list)
	}
	if list[0].ID != first.ID || list[1].ID != promoted.ID {
		t.Errorf("order = [%s %s], want session then global", list[0].ID, list[1].ID)
	}
}

func TestStore_NewBadDir(t *testing.T) {
	// A file where the directory should be → mkdir fails.
	f := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(f, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(f, "s"); err == nil {
		t.Errorf("New(file-as-dir) should error")
	}
}

// Ensure local.TaskEntry stays the adapter's contract (compile-time check).
var _ local.TaskStore = (*Adapter)(nil)

func TestAdapter_TaskEntryMapping(t *testing.T) {
	s, _ := New(t.TempDir(), "sess-h")
	a := NewAdapter(s)
	e, err := a.Create("mapped", []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	want := local.TaskEntry{ID: e.ID, Title: "mapped", Status: StatusPending, Tags: []string{"a", "b"}}
	if e.ID != want.ID || e.Title != want.Title || e.Status != want.Status || len(e.Tags) != 2 || e.Tags[0] != "a" || e.Tags[1] != "b" {
		t.Errorf("entry = %+v, want %+v", e, want)
	}
}
