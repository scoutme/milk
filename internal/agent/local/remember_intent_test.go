package local

import (
	"context"
	"strings"
	"testing"

	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/session"
)

// runRecordMemory drives one agent turn whose model issues a record_memory
// call WITHOUT a producer, and returns the percept it created.
func runRecordMemory(t *testing.T, userPrompt string) memory.Percept {
	t.Helper()
	srv, _ := scriptedBatchServer([][]scriptedCall{{{name: "record_memory", args: `{"content":"Backlog: burst limiter, rotation, TTL, rename"}`}}})
	defer srv.Close()

	dir := t.TempDir()
	mem, err := memory.NewStore(dir, "sess-a")
	if err != nil {
		t.Fatal(err)
	}
	agent := New(srv.URL, "test-model").WithMemConfig(MemConfig{MaxToolIterations: 5})
	var out strings.Builder
	if _, err := agent.Run(context.Background(), nil, userPrompt, &out, &session.Session{ID: "sess-a"}, mem); err != nil {
		t.Fatalf("Run: %v", err)
	}
	all := mem.List(memory.ListOpts{})
	if len(all) != 1 {
		t.Fatalf("percepts = %d, want 1 (output: %s)", len(all), out.String())
	}
	return all[0]
}

// The field failure: the user asked to keep a backlog, the model recorded it
// without producer:"user", and the next session could not see it. An explicit
// remember request now forces the producer, whatever the model passed.
func TestRecordMemory_ExplicitRememberRequestForcesUserProducer(t *testing.T) {
	p := runRecordMemory(t, "Keep track of this backlog so we can resume tomorrow: burst limiter, rotation, TTL, rename.")
	if p.Producer != memory.ProducerUser || p.W < 0.9 {
		t.Errorf("percept producer=%s W=%.2f, want user at W>=0.9 (fast-path promotion)", p.Producer, p.W)
	}
}

func TestRecordMemory_NoRememberRequestKeepsModelsProducer(t *testing.T) {
	p := runRecordMemory(t, "Implement backlog item 1 and tell me when CI is green.")
	if p.Producer == memory.ProducerUser {
		t.Errorf("percept producer=user without any remember request (W=%.2f): an inference must stay an inference", p.W)
	}
}

// get_memory's cross-session lookup only spans sessions of the same project:
// other projects' session files share the store directory.
func TestSiblingSessionFilter_SameProjectOnly(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())
	cwdA, cwdB := t.TempDir(), t.TempDir()
	a1, err := session.New(cwdA, "")
	if err != nil {
		t.Fatal(err)
	}
	a2, err := session.New(cwdA, "")
	if err != nil {
		t.Fatal(err)
	}
	b1, err := session.New(cwdB, "")
	if err != nil {
		t.Fatal(err)
	}
	f := siblingSessionFilter(a2)
	if !f(a1.ID) {
		t.Errorf("earlier session of the same project must qualify")
	}
	if f(b1.ID) {
		t.Errorf("session of another project must not qualify")
	}
	if siblingSessionFilter(nil)(a1.ID) {
		t.Errorf("no session (no cwd) must accept no sibling")
	}
}
