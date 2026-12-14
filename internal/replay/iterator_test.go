package replay

import (
	"context"
	"testing"
)

func TestIteratorWalksRecordedResultsInOrder(t *testing.T) {
	s := loadFixture(t)
	it := s.Iterator()

	if got := it.Remaining(); got != 3 {
		t.Fatalf("Remaining = %d, want 3", got)
	}
	for i, want := range []string{"main.go", "package main", "1:foo()"} {
		got, ok := it.Next("any-name")
		if !ok {
			t.Fatalf("Next #%d: ok = false, want true", i)
		}
		if got != want {
			t.Errorf("Next #%d = %q, want %q", i, got, want)
		}
	}
	if _, ok := it.Next("bash"); ok {
		t.Error("Next past end: ok = true, want false (exhausted)")
	}
	if got := it.Remaining(); got != 0 {
		t.Errorf("Remaining after exhaustion = %d, want 0", got)
	}
}

func TestIteratorNameMismatchStillReturnsResult(t *testing.T) {
	s := loadFixture(t)
	it := s.Iterator()
	// Recorded call is "bash"; the live agent dispatched "read_file".
	got, ok := it.Next("read_file")
	if !ok {
		t.Fatal("ok = false, want true (mismatch still serves)")
	}
	if got != "main.go" {
		t.Errorf("result = %q, want recorded %q despite name mismatch", got, "main.go")
	}
	// Sequence continues from the mismatch position.
	got, ok = it.Next("read_file")
	if !ok || got != "package main" {
		t.Errorf("second Next = (%q, %v), want recorded sequence preserved", got, ok)
	}
}

func TestIteratorNilContextPlumbing(t *testing.T) {
	if IteratorFromContext(context.Background()) != nil {
		t.Error("bare context carries an iterator, want nil")
	}
	s := loadFixture(t)
	it := s.Iterator()
	ctx := WithIterator(context.Background(), it)
	got := IteratorFromContext(ctx)
	if got != it {
		t.Fatal("IteratorFromContext did not return the attached iterator")
	}
	if _, ok := got.Next("bash"); !ok {
		t.Error("iterator from context not usable")
	}
	// A nil iterator degrades to exhausted rather than panicking.
	var nilIt *Iterator
	if _, ok := nilIt.Next("bash"); ok {
		t.Error("nil iterator Next: ok = true, want false")
	}
}
