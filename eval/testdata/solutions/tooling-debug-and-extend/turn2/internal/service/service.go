// Package service implements the order lifecycle.
package service

import (
	"example.com/orderflow/internal/audit"
	"example.com/orderflow/internal/notify"
	"example.com/orderflow/internal/store"
)

// Service runs the order lifecycle against the ledger.
type Service struct {
	store  *store.Store
	audit  *audit.Log
	notify notify.Notifier
}

// New wires a Service.
func New(st *store.Store, lg *audit.Log, nt notify.Notifier) *Service {
	return &Service{store: st, audit: lg, notify: nt}
}

// ConfirmOrder reserves and confirms one order reference.
func (s *Service) ConfirmOrder(ref string) error {
	if err := s.store.Reserve(ref); err != nil {
		return err
	}
	if err := s.store.Commit(ref); err != nil {
		_ = s.store.Release(ref)
		return err
	}
	s.audit.Append("order " + ref + " confirmed")
	s.notify.OrderConfirmed(ref)
	return nil
}

// RefundOrder reverses a confirmed order and frees its reference.
func (s *Service) RefundOrder(ref string) error {
	if err := s.store.Refund(ref); err != nil {
		return err
	}
	s.audit.Append("order " + ref + " refunded")
	s.notify.OrderRefunded(ref)
	return nil
}
