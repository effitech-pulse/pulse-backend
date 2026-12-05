package service

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *OperatingReports) SourceFieldCatalog(ctx context.Context) ([]domain.OperatingSourceColumn, error) {
	if e := operatingServiceAuthority(ctx, "operating_reports.read"); e != nil {
		return nil, e
	}
	store, ok := s.store.(interface {
		OperatingSourceCatalog(context.Context, domain.OperatingPolicy) ([]domain.OperatingSourceColumn, error)
	})
	if !ok {
		return nil, domain.OperatingError(domain.Unavailable, "report_unavailable")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	v, e := store.OperatingSourceCatalog(ctx, s.policy())
	return v, operatingServiceError(e)
}
