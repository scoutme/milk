package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The session store's stability promise: a session file written by a version
// that knew a field survives a save by a version that does not (see
// config.PreserveUnknownKeys). Session files are durable user data — a
// downgrade + resume must not silently rewrite them to the older schema.
func TestSave_PreservesUnknownSessionKeys(t *testing.T) {
	t.Setenv("MILK_CONFIG_ROOT", t.TempDir())

	dir, err := sessionsDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s1.json")
	fixture := `{"id": "s1", "name": "Old", "future_field": {"deep": 1}}`
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Session{ID: "s1", Name: "New"}
	if err := Save(s); err != nil {
		t.Fatalf("save: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	out := string(data)
	for _, want := range []string{`"future_field"`, `"deep": 1`, `"name": "New"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %s after save:\n%s", want, out)
		}
	}
	if strings.Contains(out, `"Old"`) {
		t.Errorf("old known value resurrected:\n%s", out)
	}
}
