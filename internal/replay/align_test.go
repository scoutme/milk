package replay

import "testing"

// Prompt-seek alignment: a request naming a recorded turn must reposition
// BOTH walkers (server steps + iterator calls) to that turn — the clip's
// beats are different prompts in one process, and without the seek both
// walkers drift from the session start, serving some other turn's trail.
func TestPromptSeek_AlignsServerAndIterator(t *testing.T) {
	mk := func() *Script {
		return &Script{
			Turns: []ReplayTurn{
				{Prompt: "P-one", Steps: []Step{
					{Calls: []Call{{Name: "alpha", Result: "alpha-res"}}},
					{Text: "answer one"},
				}},
				{Prompt: "P-two", Steps: []Step{
					{Calls: []Call{{Name: "beta", Result: "beta-res"}}},
					{Text: "answer two"},
				}},
				{Prompt: "P-three", Steps: []Step{
					{Calls: []Call{{Name: "gamma", Result: "gamma-res"}}},
					{Text: "answer three"},
				}},
			},
			calls: []Call{
				{Name: "alpha", Result: "alpha-res"},
				{Name: "beta", Result: "beta-res"},
				{Name: "gamma", Result: "gamma-res"},
			},
		}
	}

	// Beat 3 first (the clip starts mid-session): the third prompt — even
	// with the subject's own context block appended — seeks to turn 3.
	sc := mk()
	srv := NewServer(sc, Pace{Mode: PaceInstant})
	defer srv.Close()
	it := srv.NewIterator()

	step, end := srv.take("P-three\n<milk-context>subject block</milk-context>")
	if end || len(step.Calls) != 1 || step.Calls[0].Name != "gamma" {
		t.Fatalf("seek: got end=%v step=%+v, want turn-3's calls step (gamma)", end, step)
	}
	if r, ok := it.Next("gamma"); !ok || r != "gamma-res" {
		t.Fatalf("iterator after seek: got %q ok=%v, want gamma-res (turn 3's call, not alpha)", r, ok)
	}
	// Second take = turn 3's final text (same turn, no re-seek).
	if step, end := srv.take("P-three"); end || step.Text != "answer three" {
		t.Fatalf("follow-up: got end=%v text=%q, want turn-3 final text", end, step.Text)
	}

	// An unmatched prompt keeps the current position (soft fallback).
	sc2 := mk()
	srv2 := NewServer(sc2, Pace{Mode: PaceInstant})
	defer srv2.Close()
	if step, _ := srv2.take("no such prompt"); len(step.Calls) != 1 || step.Calls[0].Name != "alpha" {
		t.Fatalf("unmatched prompt should walk the sequence from the start, got %+v", step)
	}
	// A later named prompt seeks (sequence is now outside turn 2).
	step, _ = srv2.take("P-two")
	if len(step.Calls) != 1 || step.Calls[0].Name != "beta" {
		t.Fatalf("seek to P-two: got %+v, want its calls step (beta)", step)
	}
	// …and the same prompt's follow-up continues into the final text.
	if step, _ := srv2.take("P-two"); step.Text != "answer two" {
		t.Fatalf("follow-up after seek: got %q, want answer two", step.Text)
	}
}

// The short-prompt trap: a recorded "go" must NOT win containment inside
// a longer message — longest-wins keeps the beat on its own turn (the
// misalignment that once replayed an earlier era's tool trail).
func TestFindTurn_ShortPromptDoesNotStealLongerMessage(t *testing.T) {
	sc := &Script{Turns: []ReplayTurn{
		{Prompt: "go"},
		{Prompt: "so?"},
		{Prompt: "also, the homepage clip should be the new clip, not the older one"},
	}}
	if got := sc.FindTurn("also, the homepage clip should be the new clip, not the older one"); got != 2 {
		t.Fatalf("FindTurn = %d, want 2 (the long exact prompt, not \"go\"/\"so?\")", got)
	}
	if got := sc.FindTurn("go on with the other thing"); got != 0 {
		t.Fatalf("FindTurn = %d, want 0 (only \"go\" is contained)", got)
	}
}

// The iterator alone (no server) keeps its legacy sequential behaviour.
func TestIterator_NilAlignIsSequential(t *testing.T) {
	sc := &Script{
		Turns: []ReplayTurn{{Prompt: "P", Steps: []Step{{Calls: []Call{{Name: "a", Result: "r-a"}}}}}},
		calls: []Call{{Name: "a", Result: "r-a"}},
	}
	it := sc.Iterator()
	if r, ok := it.Next("a"); !ok || r != "r-a" {
		t.Fatalf("sequential iterator: got %q ok=%v", r, ok)
	}
	if _, ok := it.Next("a"); ok {
		t.Fatal("exhausted iterator must return ok=false")
	}
}
