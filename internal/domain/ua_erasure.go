package domain

import "context"

// Maintenance receipts expose only bounded operational state, never user content.
type UASweepProgress struct {
	PendingLedger int64
	Changed       int64
	More          bool
}
type UAOperatorExpected struct {
	RequestID, ExpectedPolicy string
	ExpectedGeneration        int64
}
type UAEraseSubjectInput struct {
	UAOperatorExpected
	SubjectID int64
}
type UAEraseReceipt struct {
	Replay     bool `json:"-"`
	RequestID  string
	Generation int64
	Watermark  UALedgerWatermark
	Complete   bool
}
type UARestorePrepareInput struct{ UAOperatorExpected }
type UARestoreInput struct {
	UAOperatorExpected
	RestoreID      string
	ExpectedLedger UALedgerWatermark
}
type UARestoreOpenInput struct {
	UARestoreInput
	VerifyDigest string
}
type UARestoreReceipt struct {
	RequestID, RestoreID string
	Generation           int64
	Applied              UALedgerWatermark
	RecordedAt           string
	Ready                bool
}
type UARestoreProgress struct {
	Replay bool `json:"-"`
	UARestoreReceipt
	Remaining int64
}
type UARestoreProof struct {
	UARestoreReceipt
	Digest    string
	Remaining int64
}
type UAOperatorDBProfile struct {
	Database, Schema, Role, AppRole string
	AccountID                       int64
}

// UADeletionLedgerGuard pins an independently supplied high-watermark until a bounded DB commit.
type UADeletionLedgerGuard interface {
	UADeletionLedger
	WithCurrent(context.Context, UALedgerWatermark, func(context.Context) error) error
}

// UAReadLedgerGuard validates freshness without DB-to-filesystem lock waits.
type UAReadLedgerGuard interface {
	TryCurrent(context.Context) (UALedgerWatermark, error)
}
