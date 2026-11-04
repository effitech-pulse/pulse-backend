package service

import (
	"context"
	"io"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type OperatingReportEncoder interface {
	EncodeOperatingReport(context.Context, io.Writer, domain.OperatingReportExport) error
}
type OperatingStore interface {
	OperatingCapabilities(context.Context, domain.OperatingPolicy) (domain.OperatingCapabilities, error)
	ReadOperatingSnapshot(context.Context, domain.OperatingPolicy, domain.OperatingQuery) (domain.OperatingSnapshot, error)
	ReadOperatingTimeline(context.Context, domain.OperatingPolicy, domain.PassportID, domain.OperatingTimelineRequest) (domain.OperatingTimelineSnapshot, error)
	ReadOperatingHistory(context.Context, domain.OperatingPolicy, domain.PassportID, domain.PassportID, domain.OperatingHistoryRequest) (domain.OperatingHistoryPage, error)
	ApplyOperatingCommand(context.Context, domain.OperatingPolicy, domain.PassportID, domain.OperatingCommand) (domain.OperatingReceipt, error)
	RevalidateOperatingGuard(context.Context, domain.OperatingPolicy, domain.OperatingGuard, ...domain.Permission) error
}
