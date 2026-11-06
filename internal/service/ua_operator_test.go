package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaOperatorPendingStore struct {
	UAOperatorStore
	pending, applied, saved bool
}

func (s *uaOperatorPendingStore) BeginUAErase(context.Context, domain.UAEraseSubjectInput, time.Time) (domain.UAEraseReceipt, error) {
	s.pending = true
	return domain.UAEraseReceipt{Generation: 2}, nil
}
func (s *uaOperatorPendingStore) ReadUALedgerCheckpoint(context.Context) (domain.UALedgerWatermark, error) {
	return domain.UALedgerWatermark{}, nil
}
func (s *uaOperatorPendingStore) ApplyUADeletion(context.Context, domain.UADeletionEntry, domain.UALedgerWatermark, time.Time) error {
	s.applied = true
	return nil
}
func (s *uaOperatorPendingStore) RecordUAErase(context.Context, domain.UAEraseSubjectInput, domain.UAEraseReceipt, time.Time) error {
	s.saved = true
	return nil
}

type uaFailingLedger struct {
	domain.UADeletionLedgerGuard
	store *uaOperatorPendingStore
}

func (l *uaFailingLedger) ReadSince(context.Context, domain.UALedgerWatermark) ([]domain.UADeletionEntry, error) {
	return nil, nil
}
func (l *uaFailingLedger) Append(context.Context, domain.UADeletionEntry) (domain.UALedgerWatermark, error) {
	if !l.store.pending {
		panic("ledger preceded exclusion")
	}
	return domain.UALedgerWatermark{}, errors.New("synthetic durability failure")
}
func TestUAOperatorPendingExclusionBeforeLedgerFailure(t *testing.T) {
	store := &uaOperatorPendingStore{}
	ledger := &uaFailingLedger{store: store}
	s, e := NewUAOperator(store, ledger, nil)
	if e != nil {
		t.Fatal(e)
	}
	receipt, e := s.EraseSubject(context.Background(), domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: "6e201904-7599-4b1c-a9a1-000000000001", ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: 2})
	if e == nil || !store.pending || store.applied || store.saved || receipt.Generation != 0 {
		t.Fatal("durability failure acknowledged", receipt, e)
	}
}
