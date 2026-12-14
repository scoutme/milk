package session

import (
	"sync"
	"testing"
	"time"
)

// TestWithIndexLock_SerializesRMW proves the lock actually serializes: a
// second withIndexLock call must block while the first holds it (flock on a
// second descriptor blocks — the guarantee behind two milk processes sharing
// a config root not interleaving their index read-modify-write).
func TestWithIndexLock_SerializesRMW(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	firstDone := make(chan struct{})
	firstErr := make(chan error, 1)
	go func() {
		firstErr <- withIndexLock(func() error {
			close(entered)
			<-release
			return nil
		})
		close(firstDone)
	}()
	select {
	case <-entered:
	case err := <-firstErr:
		t.Fatalf("first withIndexLock failed before entering: %v", err)
	}

	secondEntered := make(chan struct{})
	secondErr := make(chan error, 1)
	go func() {
		secondErr <- withIndexLock(func() error {
			close(secondEntered)
			return nil
		})
	}()
	select {
	case <-secondEntered:
		t.Fatal("second withIndexLock entered while the first still held the lock")
	case err := <-secondErr:
		t.Fatalf("second withIndexLock failed before entering: %v", err)
	case <-time.After(150 * time.Millisecond):
		// still blocked — correct
	}
	close(release)
	<-firstDone
	select {
	case <-secondEntered:
	case err := <-secondErr:
		// Only a real error fails here. The closure closes secondEntered
		// BEFORE this send, so by the time a nil arrives both cases are
		// ready and select picks randomly — treating nil as failure made
		// this test flake (macOS CI: "second withIndexLock failed: <nil>").
		if err != nil {
			t.Fatalf("second withIndexLock failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("second withIndexLock never entered after the first released")
	}
}

// TestIndexRMW_ConcurrentSavesKeepBothEntries: two sessions saved from
// concurrent goroutines (the two-process shape) must both survive in the
// shared index — the lost update the cross-process lock closes.
func TestIndexRMW_ConcurrentSavesKeepBothEntries(t *testing.T) {
	cwds := []string{"/tmp/store-hardening-a", "/tmp/store-hardening-b"}
	var wg sync.WaitGroup
	for _, cwd := range cwds {
		wg.Add(1)
		go func(cwd string) {
			defer wg.Done()
			s, err := New(cwd, "")
			if err != nil {
				t.Error(err)
				return
			}
			if err := Save(s); err != nil {
				t.Error(err)
			}
		}(cwd)
	}
	wg.Wait()

	idx, err := loadIndex()
	if err != nil {
		t.Fatal(err)
	}
	for _, cwd := range cwds {
		if len(idx[cwd]) == 0 {
			t.Errorf("index lost %q after concurrent saves: %v", cwd, idx)
		}
	}
}
