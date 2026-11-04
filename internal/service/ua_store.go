package service

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UAOptions struct {
	AuthMode  string
	Scope     FundScope
	Policy    domain.UAPolicy
	Now       func() time.Time
	CursorKey []byte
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
