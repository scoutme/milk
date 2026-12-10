// Package gamma keeps a leveled audit log.
package gamma

import (
	"errors"

	"example.com/teamhub/pkg/contract"
)

// Severity levels, ordered info < warn < error.
const (
	LevelInfo  = "info"
	LevelWarn  = "warn"
	LevelError = "error"
)

// Entry is one audit line.
type Entry struct {
	Level string
	Text  string
}

// Log is an append-only audit log.
type Log struct {
	entries []Entry
}

// Add appends one entry.
func (l *Log) Add(level, text string) {
	l.entries = append(l.entries, Entry{Level: level, Text: text})
}

// All returns every entry in order (defensive copy).
func (l *Log) All() []Entry {
	out := make([]Entry, len(l.entries))
	copy(out, l.entries)
	return out
}

// FromEvent maps a contract event to an info entry.
func FromEvent(ev contract.Event) Entry {
	return Entry{Level: LevelInfo, Text: ev.Type}
}

// ErrInvalidMax is returned by Rotate when max < 1.
var ErrInvalidMax = errors.New("gamma: max must be at least 1")

// Rotate keeps only the latest max entries.
func (l *Log) Rotate(max int) error {
	if max < 1 {
		return ErrInvalidMax
	}
	if len(l.entries) > max {
		l.entries = append([]Entry(nil), l.entries[len(l.entries)-max:]...)
	}
	return nil
}
