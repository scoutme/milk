package replay

import (
	"context"
	"sync"

	"github.com/scoutme/milk/internal/obs"
)

// Iterator walks the script's flattened call-result list in order. It is
// the dispatch side of a replay: job B hands it to the tool dispatcher so
// each dispatched call consumes the next recorded result instead of
// hitting a real tool.
type Iterator struct {
	mu    sync.Mutex
	calls []Call
	pos   int
}

// Next returns the next recorded call result. callName is the name the
// dispatcher is about to run: a mismatch with the recorded call's name is
// logged as a warning but the recorded result is still returned (sequence
// over assertion — a mismatch means the live agent diverged from the
// recording, not that the recording is wrong). ok=false means the
// recorded call list is exhausted.
func (it *Iterator) Next(callName string) (result string, ok bool) {
	if it == nil {
		return "", false
	}
	it.mu.Lock()
	defer it.mu.Unlock()
	if it.pos >= len(it.calls) {
		return "", false
	}
	c := it.calls[it.pos]
	it.pos++
	if callName != "" && callName != c.Name {
		obs.Warn("replay iterator call name mismatch",
			"dispatched", callName, "recorded", c.Name, "position", it.pos)
	}
	return c.Result, true
}

// Remaining is the number of recorded results not yet consumed.
func (it *Iterator) Remaining() int {
	if it == nil {
		return 0
	}
	it.mu.Lock()
	defer it.mu.Unlock()
	return len(it.calls) - it.pos
}

type iteratorCtxKey struct{}

// WithIterator returns a context carrying it for the tool dispatcher.
// Pure ctx-value plumbing — no dispatch behavior changes here.
func WithIterator(ctx context.Context, it *Iterator) context.Context {
	return context.WithValue(ctx, iteratorCtxKey{}, it)
}

// IteratorFromContext returns the Iterator attached by WithIterator, or
// nil when the context carries none (a normal, non-replay run).
func IteratorFromContext(ctx context.Context) *Iterator {
	it, _ := ctx.Value(iteratorCtxKey{}).(*Iterator)
	return it
}
