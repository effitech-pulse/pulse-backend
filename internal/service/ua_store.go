package service

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UAContextResolver interface {
	ResolveStandSeedUAContext(context.Context, string, int64) (domain.UAScope, error)
}

type UAOptions struct {
	ContextResolver UAContextResolver
	AuthMode        string
	Scope           FundScope
	Policy          domain.UAPolicy
	Now             func() time.Time
	CursorKey       []byte
	IngestLimits    domain.UAIngestLimits
}
type UAAccessStore interface {
	UAAccessState(context.Context, domain.UAScope) (domain.UAAccessState, error)
	UAAcknowledgeNotice(context.Context, domain.UAScope, domain.UANoticeInput) (domain.UANoticeReceipt, error)
	UAEmployeeAuthority(context.Context, domain.UAScope, domain.UAEmployeeAccess) (domain.UAEmployeeAuthority, error)
}

type UAGrantStore interface {
	UAPreviewGrant(context.Context, domain.UAScope, domain.UAGrantChange) (domain.UAGrantPreview, error)
	UAApplyGrant(context.Context, domain.UAScope, domain.UAGrantChange, string) (domain.UAGrantReceipt, error)
}

type UATaskStore interface {
	ListUATaskNGDUs(context.Context, domain.UAScope, domain.UATaskNGDUQuery) (domain.UATaskNGDUPage, error)
	ListUATaskWells(context.Context, domain.UAScope, domain.UATaskWellQuery) (domain.UATaskWellPage, error)
	UAAccessStore
	CreateTask(context.Context, domain.UAScope, domain.UATaskCreate) (domain.UATaskCommandResult, error)
	ApplyTaskCommand(context.Context, domain.UAScope, int64, domain.UATaskCommand) (domain.UATaskCommandResult, error)
	ListTasks(context.Context, domain.UAScope, domain.UATaskQuery) (domain.UATaskPage, error)
	GetTask(context.Context, domain.UAScope, int64) (domain.UATask, error)
	TaskHistory(context.Context, domain.UAScope, int64, domain.UAPageQuery) (domain.UATaskHistoryPage, error)
	ListUAEmployees(context.Context, domain.UAScope, domain.UAEmployeeQuery) (domain.UAEmployeePage, error)
}

type UAResultStore interface {
	UATaskStore
	ListUAResults(context.Context, domain.UAScope, domain.UAResultQuery) (domain.UAResultRecords, error)
	OpenUAResult(context.Context, domain.UAScope, domain.UAOpenInput) (domain.UAOpenTarget, error)
}

type UAUsageStore interface {
	UAAccessStore
	IngestUAIntents(context.Context, domain.UAScope, domain.UAIntentBatch) (domain.UAIngestResult, error)
	ReadUAUsage(context.Context, domain.UAScope, domain.UAUsageQuery) (domain.UAUsageSummary, error)
	RecordUAReadOutcome(context.Context, domain.UAScope, domain.UASourceCapture) error
	ReadUAProductFamily(context.Context, domain.UAScope, time.Time) (domain.UAProductFamily, error)
	SubmitUAFeedback(context.Context, domain.UAScope, domain.UAFeedbackInput) (domain.UAFeedbackReceipt, error)
	ListUAFeedback(context.Context, domain.UAScope, domain.UAFeedbackQuery) (domain.UAFeedbackPage, error)
	CloseUAFeedback(context.Context, domain.UAScope, int64, domain.UAFeedbackCloseInput) (domain.UAFeedbackCloseReceipt, error)
}
