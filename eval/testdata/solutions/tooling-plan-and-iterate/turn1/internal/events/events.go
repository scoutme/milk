// Package events is an append-only order event log.
package events

import "sync"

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
