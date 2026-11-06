package domain

import (
	"context"
	"time"
)

// UADeletionEntry — минимальная запись об удалении субъекта без пользовательского содержимого.
type UADeletionEntry struct {
	SubjectID   int64
	RequestID   string
	RequestedAt time.Time
}

// UALedgerWatermark удостоверяет конкретный префикс журнала, а не только его длину.
type UALedgerWatermark struct {
	Sequence int64
	Digest   string
}

type UADeletionLedger interface {
	Append(context.Context, UADeletionEntry) (UALedgerWatermark, error)
	ReadSince(context.Context, UALedgerWatermark) ([]UADeletionEntry, error)
	Current(context.Context) (UALedgerWatermark, error)
}
