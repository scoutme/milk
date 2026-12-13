package board

import (
	"path/filepath"
	"sync"
	"testing"
)

// TestClaim_TwoBoardsSamePath_SeesOthersClaim: the CAS must hold across
// board INSTANCES (the two-process shape). Before the sidecar lock + reload,
// b2 claimed from its stale in-memory copy and both claimers "won".
func TestClaim_TwoBoardsSamePath_SeesOthersClaim(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wf.board.json")
	b1 := New(path)
	b1.Seed([]Item{{Index: 0, Label: "work"}})

	b2, found, err := LoadOrNew(path)
	if err != nil || !found {
		t.Fatalf("LoadOrNew: found=%v err=%v", found, err)
	}

	if _, ok := b1.Claim(0, "alice"); !ok {
		t.Fatal("first claim must win")
	}
	if it, ok := b2.Claim(0, "bob"); ok {
		t.Fatalf("second board claimed from a stale copy: %+v", it)
	}
	// The loser's next mutation reloaded it: its view now shows the winner.
	got := b2.Items()
	if len(got) != 1 || got[0].ClaimedBy != "alice" || got[0].Status != StatusClaimed {
		t.Errorf("loser's view after failed claim = %+v, want alice's claim", got)
	}
}

// TestClaim_ConcurrentBoards_ExactlyOneWinner: concurrent claims from two
// instances over one sidecar — exactly one success, no lost CAS.
func TestClaim_ConcurrentBoards_ExactlyOneWinner(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wf.board.json")
	b1 := New(path)
	b1.Seed([]Item{{Index: 0, Label: "work"}})
	b2, _, err := LoadOrNew(path)
	if err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	wins := make(chan bool, 2)
	for _, c := range []struct {
		b *Board
		w string
	}{{b1, "alice"}, {b2, "bob"}} {
		wg.Add(1)
		go func(b *Board, w string) {
			defer wg.Done()
			_, ok := b.Claim(0, w)
			wins <- ok
		}(c.b, c.w)
	}
	wg.Wait()
	close(wins)
	n := 0
	for ok := range wins {
		if ok {
			n++
		}
	}
	if n != 1 {
		t.Errorf("concurrent claims: %d winners, want exactly 1", n)
	}
}
