package state

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/scoutme/milk/internal/memory"
	"github.com/scoutme/milk/internal/session"
)

// writeStateRoot creates a temp state root containing the given
// relative-path → content layout and returns the root path.
func writeStateRoot(t *testing.T, layout map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for rel, content := range layout {
		p := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// sessionJSON renders a minimal but valid session.Session document.
func sessionJSON(t *testing.T, id, name, cwd string, lastUsed time.Time) string {
	t.Helper()
	s := session.Session{
		ID: id, Name: name, CWD: cwd,
		CreatedAt: lastUsed.Add(-time.Hour), LastUsed: lastUsed,
		History: []session.Turn{},
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// storeFileJSON renders a memory store-file envelope.
func storeFileJSON(t *testing.T, sf memory.StoreFile) string {
	t.Helper()
	data, err := json.Marshal(sf)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func percept(id, content string, updatedAt time.Time) memory.Percept {
	return memory.Percept{
		ID: id, Content: content,
		CreatedAt: updatedAt.Add(-time.Hour), UpdatedAt: updatedAt,
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}
