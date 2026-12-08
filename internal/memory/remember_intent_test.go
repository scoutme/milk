package memory

import (
	"encoding/json"
	"testing"
)

func TestUserAskedToRemember(t *testing.T) {
	yes := []string{
		"Keep these project notes in mind for later, I will not repeat them: the codename is X.",
		"This quarter's backlog, four items. We will work through them over several days, so keep track of it and we can resume later.",
		"Change to the notes: the cache TTL default is now 113 seconds, not 47. Acknowledge only.",
		"Update to the notes: the TTL is 113.",
		"Remember that we use errors.Is.",
		"Please remember the release codename is HALYARD-7",
		"ok. remember: no new deps",
		"Don't forget that the CI takes 90 seconds",
		"From now on, answer in Italian",
		"note that the deploy key rotates monthly",
		"make a note of this",
		"Ricorda che il database è Postgres",
		"tieni a mente la convenzione degli errori",
	}
	for _, p := range yes {
		if !UserAskedToRemember(p) {
			t.Errorf("UserAskedToRemember(%q) = false, want true", p)
		}
	}
	no := []string{
		"Do you remember what the codename was?",
		"What is the release codename?",
		"Fix the off-by-one in Limiter.Allow",
		"Add func (l *Limiter) Reserve(key string, n int) error to beta",
		"Do backlog item 3.",
		"Where are the release notes kept?",
		"",
	}
	for _, p := range no {
		if UserAskedToRemember(p) {
			t.Errorf("UserAskedToRemember(%q) = true, want false", p)
		}
	}
}

func TestForceUserProducer(t *testing.T) {
	for _, in := range []string{
		`{"content":"x"}`,
		`{"content":"x","producer":"primary"}`,
		`{"content":"x","producer":"escalation","related_to":"abc","relation":"updates"}`,
	} {
		var out map[string]any
		if err := json.Unmarshal([]byte(ForceUserProducer(in)), &out); err != nil {
			t.Fatalf("not JSON for %s: %v", in, err)
		}
		if out["producer"] != "user" || out["content"] != "x" {
			t.Errorf("ForceUserProducer(%s) = %v, want producer=user and other fields kept", in, out)
		}
	}
	if got := ForceUserProducer(`{bad`); got != `{bad` {
		t.Errorf("unparseable args must pass through unchanged, got %q", got)
	}
}
