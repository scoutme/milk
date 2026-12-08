// Package delta is a tiny key/value cache with hit/miss accounting.
package delta

import "time"

// DefaultTTL is the agreed default time-to-live of an entry.
const DefaultTTL = 113 * time.Second

// Cache stores string values with per-cache hit/miss stats.
type Cache struct {
	values map[string]string
	expiry map[string]time.Time
	now    func() time.Time
	hits   int
	misses int
}

// New returns an empty cache.
func New() *Cache {
	return &Cache{values: map[string]string{}, expiry: map[string]time.Time{}, now: time.Now}
}

// Put stores v under k.
func (c *Cache) Put(k, v string) {
	c.values[k] = v
	c.expiry[k] = c.now().Add(DefaultTTL)
}

// SetClock replaces the time source (for tests).
func (c *Cache) SetClock(now func() time.Time) { c.now = now }

// Get returns the value for k and whether it was present.
func (c *Cache) Get(k string) (string, bool) {
	v, ok := c.values[k]
	if ok && !c.now().Before(c.expiry[k]) {
		delete(c.values, k)
		delete(c.expiry, k)
		ok = false
		v = ""
	}
	if ok {
		c.hits++
	} else {
		c.misses++
	}
	return v, ok
}
