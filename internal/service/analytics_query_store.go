package service

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsQueryStore accepts validated plans and decoded keys, never public tokens.
type AnalyticsQueryStore interface {
	Execute(context.Context, domain.AnalyticsAccess, domain.AnalyticsPlan, domain.AnalyticsExecutionPin, domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error)
	ResolveExecution(context.Context, domain.AnalyticsAccess, domain.AnalyticsRunRef, string) (domain.AnalyticsExecutionPin, error)
	Options(context.Context, domain.AnalyticsAccess, domain.AnalyticsOptionsQuery, domain.AnalyticsOptionsPage) (domain.AnalyticsOptionsBatch, error)
}
