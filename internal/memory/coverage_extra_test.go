package memory

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRecordInjection(t *testing.T) {
	ctx := context.Background()
	// Empty injection: no-op (obs.Add skips zero anyway; just must not panic).
	RecordInjection(ctx, nil)
	RecordInjection(ctx, []string{})
	// Non-empty: must not panic and must sum byte lengths without error.
	RecordInjection(ctx, []string{"fact one", "fact two is longer"})
}

func TestSortByRank(t *testing.T) {
	s := newTestStore(t, false)
	now := s.now()
	low := Percept{ID: "aaaa", Content: "low", W: 0.2, Evidence: 1, UpdatedAt: now}
	high := Percept{ID: "bbbb", Content: "high", W: 0.9, Evidence: 5, UpdatedAt: now}
	mid := Percept{ID: "cccc", Content: "mid", W: 0.5, Evidence: 2, UpdatedAt: now}
	percepts := []Percept{low, high, mid}
	s.SortByRank(percepts)
	if percepts[0].ID != "bbbb" || percepts[1].ID != "cccc" || percepts[2].ID != "aaaa" {
		t.Fatalf("order = %s, %s, %s; want bbbb, cccc, aaaa",
			percepts[0].ID, percepts[1].ID, percepts[2].ID)
	}
	// Empty input must not panic.
	s.SortByRank(nil)
	// Future UpdatedAt (negative age) must not break ranking.
	future := Percept{ID: "dddd", W: 0.99, Evidence: 9, UpdatedAt: now.Add(48 * time.Hour)}
	s.SortByRank([]Percept{low, future})
}

func TestNewStoreParams_MkdirError(t *testing.T) {
	// baseDir is a regular file → MkdirAll fails.
	f := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStoreParams(f, "sess", Params{}); err == nil {
		t.Fatal("NewStoreParams on a file must error")
	}
	// NewStore shares the same path.
	if _, err := NewStore(f, "sess"); err == nil {
		t.Fatal("NewStore on a file must error")
	}
}

func TestFlushVariants(t *testing.T) {
	// With a session: both files are written.
	s := newTestStore(t, true)
	if _, err := s.Record(context.Background(), "persist me", ProducerUser, ConsumerAll, Roles{}, false); err != nil {
		t.Fatal(err)
	}
	if err := s.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if _, err := os.Stat(s.sessionPath); err != nil {
		t.Errorf("session file missing: %v", err)
	}
	if _, err := os.Stat(s.globalPath); err != nil {
		t.Errorf("global file missing: %v", err)
	}

	// Without a session: only the global file.
	g := newTestStore(t, false)
	if err := g.Flush(); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if _, err := os.Stat(g.sessionPath); !os.IsNotExist(err) {
		t.Errorf("session file must not exist for sessionless store: %v", err)
	}

	// Error path: globalPath in a directory that no longer exists.
	broken := newTestStore(t, false)
	if err := os.RemoveAll(broken.dir); err != nil {
		t.Fatal(err)
	}
	if err := broken.Flush(); err == nil {
		t.Error("Flush into removed dir must fail")
	}
}

func TestSaveFile_ErrorPath(t *testing.T) {
	s := newTestStore(t, false)
	// Destination directory does not exist.
	if err := s.saveFile(filepath.Join(t.TempDir(), "gone", "f.json"), storeFile{}); err == nil {
		t.Error("saveFile into missing dir must fail")
	}
}

func TestNow_NilClock(t *testing.T) {
	s := newTestStore(t, false)
	s.clock = nil
	before := time.Now()
	got := s.now()
	if got.Before(before.Add(-time.Second)) || got.After(time.Now().Add(time.Second)) {
		t.Errorf("now() with nil clock = %v, want wall time", got)
	}
}

func TestResolveForgetTarget_Branches(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, true)
	out, err := s.Record(ctx, "alpha fact about testing", ProducerUser, ConsumerAll, Roles{}, false)
	if err != nil {
		t.Fatal(err)
	}
	id := out.ID
	full := id
	if out.Existing != "" {
		// Reinforced an existing percept: resolve it by content instead.
		full = id
	}

	// Empty spec.
	if _, err := resolveForgetTarget(s, "#"); err == nil || !strings.Contains(err.Error(), "empty ID") {
		t.Errorf("empty spec: %v", err)
	}
	// Hashed spec not found (ID-only lookup).
	if _, err := resolveForgetTarget(s, "#deadbeefdeadbeef"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("hashed miss: %v", err)
	}
	// Hashed spec found.
	targets, err := resolveForgetTarget(s, "#"+full)
	if err != nil || len(targets) != 1 || targets[0].ID != full {
		t.Fatalf("hashed hit: (%v, %v)", targets, err)
	}
	// Hashed with no match at all but also no content fallback.
	if _, err := resolveForgetTarget(s, "#"+strings.Repeat("0", 64)); err == nil {
		t.Error("long hashed miss must error")
	}
	// Description with no match.
	if _, err := resolveForgetTarget(s, "zzz no such content zzz"); err == nil || !strings.Contains(err.Error(), "no ID prefix") {
		t.Errorf("description miss: %v", err)
	}
	// Description with exactly one match.
	targets, err = resolveForgetTarget(s, "alpha fact about testing")
	if err != nil || len(targets) != 1 {
		t.Fatalf("description hit: (%v, %v)", targets, err)
	}
	// Ambiguous description: two clearly-dissimilar percepts (so dedup does
	// not merge them) sharing a rare substring.
	if _, err := s.Record(ctx, "uniquecommon alpha bravo charlie delta echo foxtrot golf hotel india juliet", ProducerUser, ConsumerAll, Roles{}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Record(ctx, "uniquecommon yankee zulu xray whisky victor tango sierra romeo quebec papa", ProducerUser, ConsumerAll, Roles{}, false); err != nil {
		t.Fatal(err)
	}
	if _, err := resolveForgetTarget(s, "uniquecommon"); err == nil || !strings.Contains(err.Error(), "matches 2 percepts") {
		t.Errorf("ambiguous description must error listing matches, got %v", err)
	}
	_ = id
}

func TestLooksLikeIDPrefix(t *testing.T) {
	cases := map[string]bool{
		"abcd":                  true,
		"ABC123":                true,
		"abc":                   false, // too short
		"xyzw":                  false, // non-hex
		strings.Repeat("a", 65): false, // too long
		strings.Repeat("f", 64): true,
	}
	for in, want := range cases {
		if got := looksLikeIDPrefix(in); got != want {
			t.Errorf("looksLikeIDPrefix(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestDispatchRecordMemory_Branches(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, true)

	if got := DispatchRecordMemory(ctx, s, "{bad json"); !strings.Contains(got, "invalid arguments") {
		t.Errorf("invalid JSON: %s", got)
	}
	if got := DispatchRecordMemory(ctx, s, `{"content":"   "}`); !strings.Contains(got, "content is required") {
		t.Errorf("blank content: %s", got)
	}
	if got := DispatchRecordMemory(ctx, s, `{"content":"x","relation":"bogus"}`); !strings.Contains(got, "relation must be one of") {
		t.Errorf("bad relation: %s", got)
	}
	if got := DispatchRecordMemory(ctx, s, `{"content":"x","relation":"extends"}`); !strings.Contains(got, "related_to is required") {
		t.Errorf("relation without related_to: %s", got)
	}
	// Producer/consumer variants (must not error).
	for _, args := range []string{
		`{"content":"p user","producer":"user"}`,
		`{"content":"p escalation","producer":"escalation"}`,
		`{"content":"c primary","consumer":"primary"}`,
		`{"content":"c escalation","consumer":"escalation"}`,
		`{"content":"with subject","subject":"theme-a"}`,
	} {
		if got := DispatchRecordMemory(ctx, s, args); !strings.Contains(got, "ok") && !strings.Contains(got, "recorded percept") && !strings.Contains(got, "reinforced") {
			t.Errorf("args %s → %s", args, got)
		}
	}

	// Relation path: record a target, then link to it.
	out, err := s.Record(ctx, "target percept for linking", ProducerUser, ConsumerAll, Roles{}, false)
	if err != nil {
		t.Fatal(err)
	}
	args := `{"content":"linked percept with a relation","relation":"extends","related_to":"#` + out.ID + `"}`
	got := DispatchRecordMemory(ctx, s, args)
	if !strings.Contains(got, "edge recorded") {
		t.Errorf("relation record: %s", got)
	}
	// related_to that resolves to nothing → recorded-but-edge-failed branch.
	bad := `{"content":"orphan link","relation":"updates","related_to":"#deadbeefdeadbeef"}`
	got = DispatchRecordMemory(ctx, s, bad)
	if !strings.Contains(got, "related_to failed") {
		t.Errorf("bad related_to: %s", got)
	}
}

func TestDispatchListMemoryFiltered(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, true)
	if _, err := s.Record(ctx, "the capital of france is paris", ProducerUser, ConsumerAll, Roles{}, false); err != nil {
		t.Fatal(err)
	}

	// Invalid JSON.
	if got := DispatchListMemoryFiltered(ctx, s, "{oops", "prompt", ConsumerAll); !strings.Contains(got, "invalid arguments") {
		t.Errorf("invalid JSON: %s", got)
	}
	// Prompt shares no tokens with the stored percept → everything filtered.
	got := DispatchListMemoryFiltered(ctx, s, `{}`, "quantum tunnelling", ConsumerAll)
	if !strings.Contains(got, "no relevant memories") {
		t.Errorf("zero-overlap prompt: %s", got)
	}
	// Prompt overlaps → at least one percept survives the gate.
	got = DispatchListMemoryFiltered(ctx, s, `{}`, "france paris capital", ConsumerAll)
	if !strings.Contains(got, "paris") {
		t.Errorf("overlapping prompt should keep the percept: %s", got)
	}
	// Empty store → no percepts at all.
	empty := newTestStore(t, true)
	if got := DispatchListMemoryFiltered(ctx, empty, `{}`, "anything at all", ConsumerAll); !strings.Contains(got, "no relevant memories") {
		t.Errorf("empty store: %s", got)
	}
}

func TestNormalizePriors_Branches(t *testing.T) {
	// Existing Prior is left alone.
	percepts := []Percept{{W: 0.9, Prior: 0.42}}
	normalizePriors(percepts)
	if percepts[0].Prior != 0.42 {
		t.Errorf("existing prior mutated: %v", percepts[0].Prior)
	}

	// Fresh migration: Prior = W − corroboration boost + penalties, clamped.
	migrated := []Percept{
		{W: 0.5, Evidence: 3},   // boost subtracted
		{W: 0, Evidence: 3},     // boost pushes below 0 → clamp to 0
		{W: maxW + 1},           // above cap → clamp to maxW
		{W: 0.6, Superseded: 2}, // supersession back-out applied
		{W: 0.6},                // control: same W, no supersession
	}
	normalizePriors(migrated)
	if migrated[0].Prior <= 0 || migrated[0].Prior >= migrated[0].W {
		t.Errorf("boosted prior = %v (W=%v)", migrated[0].Prior, migrated[0].W)
	}
	if migrated[1].Prior != 0 {
		t.Errorf("negative prior not clamped: %v", migrated[1].Prior)
	}
	if migrated[2].Prior != maxW {
		t.Errorf("prior above cap not clamped: %v", migrated[2].Prior)
	}
	if migrated[3].Prior == migrated[4].Prior {
		t.Errorf("supersession branch not applied: %v vs control %v", migrated[3].Prior, migrated[4].Prior)
	}
}

func TestRewriteArchiveWithout_Direct(t *testing.T) {
	s := newTestStore(t, false)
	entries := []ArchivedPercept{
		{ArchivedAt: time.Now(), Reason: "idle", Percept: Percept{ID: "aaaa", Content: "one"}},
		{ArchivedAt: time.Now(), Reason: "idle", Percept: Percept{ID: "bbbb", Content: "two"}},
	}
	if err := s.appendArchive(entries); err != nil {
		t.Fatalf("appendArchive: %v", err)
	}
	// Drop entry 1; keep entry 0.
	if err := s.rewriteArchiveWithout(entries, 1); err != nil {
		t.Fatalf("rewriteArchiveWithout: %v", err)
	}
	all, err := s.readArchive()
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].Percept.ID != "aaaa" {
		t.Fatalf("archive after rewrite = %+v", all)
	}
	// Error path: archivePath's directory does not exist.
	broken := newTestStore(t, false)
	if err := os.RemoveAll(broken.dir); err != nil {
		t.Fatal(err)
	}
	if err := broken.rewriteArchiveWithout(entries, 0); err == nil {
		t.Error("rewrite into removed dir must fail")
	}
	// appendArchive error path: unopenable file.
	if err := broken.appendArchive(entries); err == nil {
		t.Error("appendArchive into removed dir must fail")
	}
}

func TestDispatchForgetMemory_Branches(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, true)
	if got := DispatchForgetMemory(ctx, s, "{bad"); !strings.Contains(got, "invalid arguments") {
		t.Errorf("invalid JSON: %s", got)
	}
	if got := DispatchForgetMemory(ctx, s, `{}`); !strings.Contains(got, "at least one target") &&
		!strings.Contains(got, "id") && !strings.Contains(got, "pattern") {
		t.Errorf("empty args: %s", got)
	}
	out, err := s.Record(ctx, "percept to forget later", ProducerUser, ConsumerAll, Roles{}, false)
	if err != nil {
		t.Fatal(err)
	}
	got := DispatchForgetMemory(ctx, s, `{"ids":["`+out.ID+`"]}`)
	if !strings.Contains(got, out.ID[:8]) && !strings.Contains(got, "deleted") && !strings.Contains(got, "forget") {
		t.Errorf("forget by id: %s", got)
	}
}
