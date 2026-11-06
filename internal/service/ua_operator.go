package service

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UAOperatorStore interface {
	UAGrantStore
	BeginUAErase(context.Context, domain.UAEraseSubjectInput, time.Time) (domain.UAEraseReceipt, error)
	ApplyUADeletion(context.Context, domain.UADeletionEntry, domain.UALedgerWatermark, time.Time) error
	RecordUAErase(context.Context, domain.UAEraseSubjectInput, domain.UAEraseReceipt, time.Time) error
	AdvanceUALedger(context.Context, domain.UALedgerWatermark) error
	ReadUALedgerCheckpoint(context.Context) (domain.UALedgerWatermark, error)
	ValidateUARestore(context.Context, domain.UARestoreInput) (domain.UARestoreProgress, error)
	PrepareUARestore(context.Context, domain.UARestorePrepareInput, time.Time) (domain.UARestoreReceipt, error)
	ReconcileUARestore(context.Context, domain.UARestoreInput, time.Time) (domain.UARestoreProgress, error)
	VerifyUARestore(context.Context, domain.UARestoreInput, time.Time) (domain.UARestoreProof, error)
	OpenUARestore(context.Context, domain.UARestoreOpenInput, time.Time) (domain.UARestoreReceipt, error)
	SweepUA(context.Context, time.Time, int) (domain.UASweepProgress, error)
}
type UAOperator struct {
	store  UAOperatorStore
	ledger domain.UADeletionLedgerGuard
	now    func() time.Time
}

func NewUAOperator(store UAOperatorStore, ledger domain.UADeletionLedgerGuard, now func() time.Time) (*UAOperator, error) {
	if store == nil || ledger == nil {
		return nil, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	if now == nil {
		now = time.Now
	}
	return &UAOperator{store: store, ledger: ledger, now: now}, nil
}
func uaValidOperatorExpected(in domain.UAOperatorExpected) error {
	if !uaUUID(in.RequestID) || in.ExpectedGeneration <= 0 || in.ExpectedPolicy == "" || len(in.ExpectedPolicy) > 200 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
func (s *UAOperator) EraseSubject(ctx context.Context, in domain.UAEraseSubjectInput) (domain.UAEraseReceipt, error) {
	if e := uaValidOperatorExpected(in.UAOperatorExpected); e != nil {
		return domain.UAEraseReceipt{}, e
	}
	if in.SubjectID <= 0 {
		return domain.UAEraseReceipt{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	// Commit exclusion before attempting independent durability. Failure never acknowledges erasure.
	now := s.now().UTC()
	out, e := s.store.BeginUAErase(ctx, in, now)
	if e != nil {
		return out, e
	}
	if e = s.validateKnownLedger(ctx); e != nil {
		return domain.UAEraseReceipt{}, e
	}
	if out.Replay {
		return out, nil
	}
	entry := domain.UADeletionEntry{SubjectID: in.SubjectID, RequestID: in.RequestID, RequestedAt: now}
	w, e := s.ledger.Append(ctx, entry)
	if e != nil {
		return domain.UAEraseReceipt{}, e
	}
	if e = s.store.ApplyUADeletion(ctx, entry, w, now); e != nil {
		return domain.UAEraseReceipt{}, e
	}
	// Catch up every independent prefix entry before publishing freshness, without opening gates.
	tip, e := s.ledger.Current(ctx)
	if e != nil {
		return domain.UAEraseReceipt{}, e
	}
	entries, e := s.ledger.ReadSince(ctx, domain.UALedgerWatermark{})
	if e != nil {
		return domain.UAEraseReceipt{}, e
	}
	for _, previous := range entries {
		if e = s.store.ApplyUADeletion(ctx, previous, tip, now); e != nil {
			return domain.UAEraseReceipt{}, e
		}
	}
	if e = s.ledger.WithCurrent(ctx, tip, func(ctx context.Context) error { return s.store.AdvanceUALedger(ctx, tip) }); e != nil {
		return domain.UAEraseReceipt{}, e
	}
	out.Watermark = w
	if e = s.store.RecordUAErase(ctx, in, out, now); e != nil {
		return domain.UAEraseReceipt{}, e
	}
	return out, nil
}
func (s *UAOperator) RestorePrepare(ctx context.Context, in domain.UARestorePrepareInput) (domain.UARestoreReceipt, error) {
	if e := uaValidOperatorExpected(in.UAOperatorExpected); e != nil {
		return domain.UARestoreReceipt{}, e
	}
	return s.store.PrepareUARestore(ctx, in, s.now().UTC())
}
func uaValidRestore(in domain.UARestoreInput) error {
	if e := uaValidOperatorExpected(in.UAOperatorExpected); e != nil {
		return e
	}
	if !uaUUID(in.RestoreID) || in.ExpectedLedger.Sequence < 0 || in.ExpectedLedger.Sequence == 0 && in.ExpectedLedger.Digest != "" || in.ExpectedLedger.Sequence > 0 && len(in.ExpectedLedger.Digest) != 64 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}
func (s *UAOperator) RestoreReconcile(ctx context.Context, in domain.UARestoreInput) (domain.UARestoreProgress, error) {
	if e := uaValidRestore(in); e != nil {
		return domain.UARestoreProgress{}, e
	}
	// Preserve evidence already known to the restored DB. Release the authority
	// transaction before touching the file, keeping the file-before-DB lock order.
	if e := s.validateKnownLedger(ctx); e != nil {
		return domain.UARestoreProgress{}, e
	}
	// Reading a complete validated prefix occurs before any DB lock.
	current, e := s.ledger.Current(ctx)
	if e != nil || current != in.ExpectedLedger {
		return domain.UARestoreProgress{}, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	entries, e := s.ledger.ReadSince(ctx, domain.UALedgerWatermark{})
	if e != nil {
		return domain.UARestoreProgress{}, e
	}
	// Prepare/check checkpoint first; no mutation on wrong restore ID/generation/policy.
	prior, e := s.store.ValidateUARestore(ctx, in)
	if e != nil {
		return domain.UARestoreProgress{}, e
	}
	if prior.Replay {
		return prior, nil
	}
	for _, entry := range entries {
		if e = s.store.ApplyUADeletion(ctx, entry, current, s.now().UTC()); e != nil {
			return domain.UARestoreProgress{}, e
		}
	}
	// One bounded batch per command invocation; repeat safely until Remaining=0.
	if _, e = s.store.SweepUA(ctx, s.now().UTC(), 1000); e != nil {
		return domain.UARestoreProgress{}, e
	}
	return s.store.ReconcileUARestore(ctx, in, s.now().UTC())
}
func (s *UAOperator) Verify(ctx context.Context, in domain.UARestoreInput) (out domain.UARestoreProof, err error) {
	if e := uaValidRestore(in); e != nil {
		return out, e
	}
	if err = s.validateKnownLedger(ctx); err != nil {
		return out, err
	}
	err = s.ledger.WithCurrent(ctx, in.ExpectedLedger, func(ctx context.Context) error {
		var e error
		out, e = s.store.VerifyUARestore(ctx, in, s.now().UTC())
		return e
	})
	return out, err
}
func (s *UAOperator) RestoreOpen(ctx context.Context, in domain.UARestoreOpenInput) (out domain.UARestoreReceipt, err error) {
	if e := uaValidRestore(in.UARestoreInput); e != nil {
		return out, e
	}
	if len(in.VerifyDigest) != 64 {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if err = s.validateKnownLedger(ctx); err != nil {
		return out, err
	}
	err = s.ledger.WithCurrent(ctx, in.ExpectedLedger, func(ctx context.Context) error {
		var e error
		out, e = s.store.OpenUARestore(ctx, in, s.now().UTC())
		return e
	})
	return out, err
}
func (s *UAOperator) PreviewGrant(ctx context.Context, scope domain.UAScope, in domain.UAGrantChange) (domain.UAGrantPreview, error) {
	return s.store.UAPreviewGrant(ctx, scope, in)
}
func (s *UAOperator) ApplyGrant(ctx context.Context, scope domain.UAScope, in domain.UAGrantChange, digest string) (domain.UAGrantReceipt, error) {
	return s.store.UAApplyGrant(ctx, scope, in, digest)
}

// validateKnownLedger refuses an independently supplied journal that has lost
// evidence already durably known to the DB, including on historical receipt replay.
func (s *UAOperator) validateKnownLedger(ctx context.Context) error {
	known, err := s.store.ReadUALedgerCheckpoint(ctx)
	if err != nil {
		return err
	}
	_, err = s.ledger.ReadSince(ctx, known)
	return err
}
