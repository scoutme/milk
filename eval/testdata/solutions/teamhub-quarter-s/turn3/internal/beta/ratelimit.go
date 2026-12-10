// Package beta provides a small per-key token bucket limiter.
package beta

// Limiter is a per-key token bucket with a fixed capacity per key.
type Limiter struct {
	capacity int
	tokens   map[string]int
}

// New returns a limiter whose keys start with capacity tokens.
func New(capacity int) *Limiter {
	if capacity < 0 {
		capacity = 0
	}
	return &Limiter{capacity: capacity, tokens: map[string]int{}}
}

// Allow takes one token for key, if any are available.
func (l *Limiter) Allow(key string) bool {
	if l.Available(key) < 1 {
		return false
	}
	l.tokens[key]--
	return true
}

// Available reports the tokens left for key; unseen keys start full.
func (l *Limiter) Available(key string) int {
	n, ok := l.tokens[key]
	if !ok {
		l.tokens[key] = l.capacity
		return l.capacity
	}
	return n
}

// SetBurst lets key hold n extra tokens beyond its capacity.
func (l *Limiter) SetBurst(key string, n int) {
	l.tokens[key] = l.Available(key) + n
}
