// Package cache is a tiny lookup helper.
package cache

import (
	"errors"
	"fmt"
	"time"
)

// DefaultTTL is the agreed default time-to-live.
const DefaultTTL = 113 * time.Second

// ErrNotFound reports a missing key.
var ErrNotFound = errors.New("cache: not found")

// Get returns the value for key, or an error wrapping ErrNotFound.
func Get(m map[string]string, key string) (string, error) {
	v, ok := m[key]
	if !ok {
		return "", fmt.Errorf("get %q: %w", key, ErrNotFound)
	}
	return v, nil
}
