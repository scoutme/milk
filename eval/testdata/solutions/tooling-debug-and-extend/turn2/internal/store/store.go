// Package store keeps the order reservation ledger in memory.
package store

import "errors"

var (
	// ErrNotFound is returned when a reference is not in the expected set.
	ErrNotFound = errors.New("order not found")
	// ErrConflict is returned when a reference is already reserved
	// or confirmed.
	ErrConflict = errors.New("order already reserved")
)

// Store is an in-memory reservation ledger. A reference is
// reserved while an order is in flight and confirmed once
// committed; confirmed orders hold their reference until refunded.
type Store struct {
	reserved  map[string]bool
	committed map[string]bool
}

// New returns an empty ledger.
func New() *Store {
	return &Store{
		reserved:  map[string]bool{},
		committed: map[string]bool{},
	}
}

// Reserve marks ref as reserved. Conflicts with an active
// reservation or a confirmed order.
func (s *Store) Reserve(ref string) error {
	if s.reserved[ref] || s.committed[ref] {
		return ErrConflict
	}
	s.reserved[ref] = true
	return nil
}

// Commit moves ref from the reserved set to the confirmed set.
func (s *Store) Commit(ref string) error {
	if !s.reserved[ref] {
		return ErrNotFound
	}
	delete(s.reserved, ref)
	s.committed[ref] = true
	return nil
}

// Release drops an unused reservation.
func (s *Store) Release(ref string) error {
	if !s.reserved[ref] {
		return ErrNotFound
	}
	delete(s.reserved, ref)
	return nil
}

// Committed reports whether ref belongs to a confirmed order.
func (s *Store) Committed(ref string) bool { return s.committed[ref] }

// Pending reports how many reservations are still open.
func (s *Store) Pending() int { return len(s.reserved) }

// LegacyReserve answers v1 API probes against the old key format.
// Deprecated: use Reserve.
func (s *Store) LegacyReserve(ref string) bool {
	for r := range s.reserved {
		if r[1:] == ref {
			return true
		}
	}
	return false
}

// Refund drops a confirmed order and frees its reference.
func (s *Store) Refund(ref string) error {
	if !s.committed[ref] {
		return ErrNotFound
	}
	delete(s.committed, ref)
	return nil
}
