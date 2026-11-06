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

type uaAtomicReconcileStore struct {
	UAOperatorStore
	sweeps int
}

func (*uaAtomicReconcileStore) ReadUALedgerCheckpoint(context.Context) (domain.UALedgerWatermark, error) {
	return domain.UALedgerWatermark{}, nil
}
func (*uaAtomicReconcileStore) ValidateUARestore(context.Context, domain.UARestoreInput) (domain.UARestoreProgress, error) {
	return domain.UARestoreProgress{}, nil
}
func (*uaAtomicReconcileStore) ReconcileUARestore(context.Context, domain.UARestoreInput, time.Time) (domain.UARestoreProgress, error) {
	return domain.UARestoreProgress{}, nil
}
func (s *uaAtomicReconcileStore) SweepUA(context.Context, time.Time, int) (domain.UASweepProgress, error) {
	s.sweeps++
	return domain.UASweepProgress{}, nil
}

type uaEmptyReconcileLedger struct{ domain.UADeletionLedgerGuard }

func (*uaEmptyReconcileLedger) Current(context.Context) (domain.UALedgerWatermark, error) {
	return domain.UALedgerWatermark{}, nil
}
func (*uaEmptyReconcileLedger) ReadSince(context.Context, domain.UALedgerWatermark) ([]domain.UADeletionEntry, error) {
	return nil, nil
}
func TestUARestoreReconcileDelegatesOneAtomicBatch(t *testing.T) {
	store := &uaAtomicReconcileStore{}
	operator, e := NewUAOperator(store, &uaEmptyReconcileLedger{}, nil)
	if e != nil {
		t.Fatal(e)
	}
	_, e = operator.RestoreReconcile(context.Background(), domain.UARestoreInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: "6e201904-7599-4b1c-a9a1-000000000002", ExpectedPolicy: "p1", ExpectedGeneration: 1}, RestoreID: "6e201904-7599-4b1c-a9a1-000000000001"})
	if e != nil || store.sweeps != 0 {
		t.Fatal("cleanup escaped atomic receipt transaction", store.sweeps, e)
	}
}
