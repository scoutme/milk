package memory

import (
	"math"
	"path/filepath"
	"testing"
)

// LoadStoreFile's non-ENOENT read failure (state bundle import path, the
// codecov patch report on PR #612): a directory at the store path is
// neither a file nor absent and must surface as an error.
func TestLoadStoreFile_ReadError(t *testing.T) {
	if _, err := LoadStoreFile(t.TempDir()); err == nil {
		t.Fatal("LoadStoreFile on a directory must fail")
	}
}

// SaveStoreFile's marshal failure: a percept carrying a non-JSON value
// (NaN weight — reachable only from in-memory state, never from decoded
// JSON, since JSON has no NaN literal) must surface as an error instead of
// writing a truncated store.
func TestSaveStoreFile_MarshalError(t *testing.T) {
	sf := StoreFile{Percepts: []Percept{{ID: "bad", Content: "x", W: math.NaN()}}}
	if err := SaveStoreFile(filepath.Join(t.TempDir(), "g.json"), sf); err == nil {
		t.Fatal("SaveStoreFile with a NaN weight must fail")
	}
}
