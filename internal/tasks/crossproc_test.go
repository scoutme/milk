package tasks

import (
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// TestCreate_TwoStoresNoLostUpdate: two Store instances over the same
// directory (the two-process shape — milk running in another terminal) must
// not lose each other's writes. lockStore serializes the read-modify-write;
// writeTasks' tmp+rename keeps readers from ever seeing a torn file.
func TestCreate_TwoStoresNoLostUpdate(t *testing.T) {
	dir := t.TempDir()
	a, err := New(dir, "sess-shared")
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(dir, "sess-shared")
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	for i, s := range []*Store{a, b} {
		wg.Add(1)
		go func(i int, s *Store) {
			defer wg.Done()
			// Distinct titles: Create dedupes identical normalized titles
			// (deliberately — re-planning agents), which would mask a lost
			// update as an intentional dedupe.
			if _, err := s.Create("distinct task "+string(rune('a'+i)), nil); err != nil {
				t.Error(err)
			}
		}(i, s)
	}
	wg.Wait()

	got, err := a.List(ListOpts{})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Errorf("two concurrent creates left %d tasks, want 2 (lost update): %+v", len(got), got)
	}

	// Atomic write: no tmp litter behind the rename.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Errorf("tmp file left behind: %s", e.Name())
		}
		if e.Name() == ".tasks.lock" {
			continue // the sidecar itself is expected
		}
		if filepath.Ext(e.Name()) != ".json" {
			t.Errorf("unexpected file in store dir: %s", e.Name())
		}
	}
}
