package service

import (
	"context"
	"io"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type WorkWorkbookCodec interface {
	Decode(context.Context, io.Reader) (domain.WorkWorkbook, error)
	Encode(context.Context, io.Writer, domain.WorkExport) error
}
type WorkRecordStore interface {
	WorkCapabilities(context.Context, domain.WorkPolicy) (domain.WorkCapabilities, error)
	ReadWork(context.Context, domain.WorkPolicy, domain.PassportID) (domain.WorkRecord, error)
	WorkTable(context.Context, domain.WorkPolicy, domain.PassportID, domain.TableRequest) (domain.TableRows[domain.WorkRecord], error)
	WorkHistory(context.Context, domain.WorkPolicy, domain.PassportID, domain.TableRequest) (domain.TableRows[domain.WorkEvent], error)
	PrepareWork(context.Context, domain.WorkPolicy, domain.WorkChangeSet, domain.PassportProvenance, domain.PassportDate) (domain.WorkPreview, error)
	ReadWorkPreview(context.Context, domain.WorkPolicy, domain.PassportID) (domain.WorkPreview, error)
	CancelWorkPreview(context.Context, domain.WorkPolicy, domain.PassportID) error
	CommitWork(context.Context, domain.WorkPolicy, domain.WorkCommitRequest, domain.PassportDate) (domain.WorkReceipt, error)
	ReadWorkReceipt(context.Context, domain.WorkPolicy, domain.PassportID) (domain.WorkReceipt, error)
	LoadWorkExport(context.Context, domain.WorkPolicy, domain.WorkExportRequest, bool) (domain.WorkExport, error)
}
