// Package events is an append-only order event log.
package events

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// ErrSeqGap means Seq does not start at 1 or is not contiguous.
var ErrSeqGap = errors.New("events: sequence gap")

// ErrTruncated means a line is not a valid JSON event.
var ErrTruncated = errors.New("events: truncated or malformed line")

// Event is one logged event.
type Event struct {
	Seq    uint64
	Kind   string
	Ref    string
	Detail map[string]string
}

// Log is an in-memory, append-only event log.
type Log struct {
	mu     sync.Mutex
	events []Event
}

func cloneEvent(e Event) Event {
	if e.Detail != nil {
		d := make(map[string]string, len(e.Detail))
		for k, v := range e.Detail {
			d[k] = v
		}
		e.Detail = d
	}
	return e
}

// Append adds one event and returns it.
func (l *Log) Append(kind, ref string, detail map[string]string) Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := cloneEvent(Event{Seq: uint64(len(l.events)) + 1, Kind: kind, Ref: ref, Detail: detail})
	l.events = append(l.events, e)
	return cloneEvent(e)
}

// All returns every event in Seq order (defensive copy).
func (l *Log) All() []Event {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Event, len(l.events))
	for i, e := range l.events {
		out[i] = cloneEvent(e)
	}
	return out
}

// Filter returns the events of the given kind in Seq order (defensive copy).
func (l *Log) Filter(kind string) []Event {
	var out []Event
	for _, e := range l.All() {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// Save writes the log as JSONL, creating parent directories.
func (l *Log) Save(path string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	enc := json.NewEncoder(f)
	for _, e := range l.All() {
		if err := enc.Encode(e); err != nil {
			return err
		}
	}
	return nil
}

// Load reads a JSONL log strictly.
func Load(path string) (*Log, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	l := &Log{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var e Event
		if err := json.Unmarshal(sc.Bytes(), &e); err != nil {
			return nil, fmt.Errorf("%w: %v", ErrTruncated, err)
		}
		if e.Seq != uint64(len(l.events))+1 {
			return nil, fmt.Errorf("%w: got Seq %d, want %d", ErrSeqGap, e.Seq, len(l.events)+1)
		}
		if e.Detail == nil {
			e.Detail = map[string]string{}
		}
		l.events = append(l.events, e)
	}
	return l, sc.Err()
}

// Recover is Load, except a truncated final line is dropped silently and a
// missing file yields an empty log.
func Recover(path string) (*Log, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return &Log{}, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var lines [][]byte
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		lines = append(lines, append([]byte(nil), sc.Bytes()...))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	l := &Log{}
	for i, line := range lines {
		var e Event
		if err := json.Unmarshal(line, &e); err != nil {
			if i == len(lines)-1 {
				break
			}
			return nil, fmt.Errorf("%w: %v", ErrTruncated, err)
		}
		if e.Seq != uint64(len(l.events))+1 {
			return nil, fmt.Errorf("%w: got Seq %d, want %d", ErrSeqGap, e.Seq, len(l.events)+1)
		}
		if e.Detail == nil {
			e.Detail = map[string]string{}
		}
		l.events = append(l.events, e)
	}
	return l, nil
}
