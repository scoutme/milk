// Package service implements the order lifecycle.
package service

import (
	"path/filepath"

	"example.com/orderflow/internal/audit"
	"example.com/orderflow/internal/events"
	"example.com/orderflow/internal/notify"
	"example.com/orderflow/internal/store"
)

// Service runs the order lifecycle against the ledger.
type Service struct {
	store  *store.Store
	audit  *audit.Log
	notify notify.Notifier
	events *events.Log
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
	if s.events != nil {
		s.events.Append("confirmed", ref, nil)
		return s.events.Save(filepath.Join("data", "events.jsonl"))
	}
	return nil
}

// SetEventLog installs the event log (nil disables event logging).
func (s *Service) SetEventLog(l *events.Log) { s.events = l }

// EventLog returns the installed event log, or nil.
func (s *Service) EventLog() *events.Log { return s.events }

// RestoreFrom recovers the log at path and installs it.
func (s *Service) RestoreFrom(path string) error {
	l, err := events.Recover(path)
	if err != nil {
		return err
	}
	s.events = l
	return nil
}
