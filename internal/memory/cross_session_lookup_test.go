package memory

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// recordLocal records an inference-grade percept (the default producer of a
// record_memory call that omits "producer"): W 0.7, session-scoped.
func recordLocal(t *testing.T, s *Store, content string) {
	t.Helper()
	if _, err := s.Record(context.Background(), content, ProducerLocal, ConsumerAll, Roles{}, false); err != nil {
		t.Fatalf("Record: %v", err)
	}
}

// The field failure: a session-scoped percept recorded in session A (never
// promoted) was invisible to get_memory in session B, which answered "(no
// relevant memories found)" and the agent concluded nothing was ever recorded.
func TestGetMemory_ReachesPerceptsFromEarlierSessions(t *testing.T) {
	dir := t.TempDir()
	a, _ := NewStore(dir, "sess-a")
	recordLocal(t, a, "Backlog for the quarter: (1) burst limiter, (2) audit rotation, (3) cache TTL, (4) rename Kind to Type")

	b, _ := NewStore(dir, "sess-b")
	// The loaded-pool query (recall injection, unchanged) still cannot see it.
	if got := b.Query(context.Background(), "backlog audit rotation", 0.4, 5, ConsumerAll); len(got) != 0 {
		t.Fatalf("Query (loaded pool) = %v, want none: injection must stay on the loaded pool", got)
	}
	res := DispatchGetMemory(context.Background(), b, `{"query":"backlog audit rotation"}`, ConsumerAll, nil)
	if !strings.Contains(res, "audit rotation") || !strings.Contains(res, "other session") {
		t.Fatalf("get_memory across sessions = %q, want the earlier session's percept labelled 'other session'", res)
	}
}

func TestGetMemory_SiblingFilterAndOwnPerceptsUnlabelled(t *testing.T) {
	dir := t.TempDir()
	a, _ := NewStore(dir, "sess-a")
	recordLocal(t, a, "project alpha uses zither framing")
	c, _ := NewStore(dir, "sess-c")
	recordLocal(t, c, "project gamma uses zither framing too")

	b, _ := NewStore(dir, "sess-b")
	recordLocal(t, b, "this session knows zither framing as well")

	only := func(id string) bool { return id == "sess-a" }
	res := DispatchGetMemory(context.Background(), b, `{"query":"zither framing"}`, ConsumerAll, only)
	if !strings.Contains(res, "project alpha") {
		t.Errorf("accepted sibling missing: %q", res)
	}
	if strings.Contains(res, "project gamma") {
		t.Errorf("filtered-out sibling (another project) leaked: %q", res)
	}
	var wrapped struct{ Output string }
	if err := json.Unmarshal([]byte(res), &wrapped); err != nil {
		t.Fatalf("result not JSON: %v", err)
	}
	for _, line := range strings.Split(wrapped.Output, "\n") {
		if strings.Contains(line, "this session knows") && strings.Contains(line, "other session") {
			t.Errorf("own session's percept mislabelled: %q", line)
		}
	}

	// A broken sibling file must not block the lookup.
	if err := os.WriteFile(dir+"/sess-broken.json", []byte("{not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := DispatchGetMemory(context.Background(), b, `{"query":"zither framing"}`, ConsumerAll, nil); !strings.Contains(res, "project alpha") {
		t.Errorf("broken sibling blocked the lookup: %q", res)
	}
}

func TestQueryAcrossSessions_GlobalNotDuplicatedAndNoSiblingsNoHits(t *testing.T) {
	dir := t.TempDir()
	b, _ := NewStore(dir, "sess-b")
	if _, err := b.RecordGlobal(context.Background(), "global fact about quokka policy", ProducerUser, ConsumerAll, Roles{}); err != nil {
		t.Fatal(err)
	}
	hits := b.QueryAcrossSessions(context.Background(), "quokka policy", 0.4, 5, ConsumerAll, nil)
	if len(hits) != 1 || hits[0].OtherSession {
		t.Fatalf("hits = %+v, want the single global percept, not flagged", hits)
	}
	if got := b.QueryAcrossSessions(context.Background(), "unrelated words", 0.4, 5, ConsumerAll, nil); len(got) != 0 {
		t.Fatalf("hits = %+v, want none", got)
	}
}
