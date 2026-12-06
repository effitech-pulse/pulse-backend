package service

import (
	"context"
	"strconv"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (s *Integrations) ReadAppSource(ctx context.Context, well domain.Well, source string, start, end time.Time) (domain.TelemetryResult, error) {
	if e := requireDataPermission(ctx, "integrations.read"); e != nil {
		return domain.TelemetryResult{}, e
	}
	current, e := s.currentTelemetryWell(ctx, well)
	if e != nil {
		return domain.TelemetryResult{}, e
	}
	if e = scopedWell(ctx, s.scope, current.ID); e != nil {
		return domain.TelemetryResult{}, e
	}
	if source == "" || len(source) > 200 || !start.Before(end) || end.Sub(start) > 366*24*time.Hour {
		return domain.TelemetryResult{}, domain.NewError(domain.Invalid, "invalid_source_period")
	}
	store, ok := s.store.(interface {
		TelemetryFromSource(context.Context, string, string, time.Time, time.Time) (domain.TelemetryResult, error)
	})
	if !ok {
		return domain.TelemetryResult{}, domain.NewError(domain.Unavailable, "source_unavailable")
	}
	out, e := store.TelemetryFromSource(ctx, PulseTelemetryID(well.ID), source, start, end)
	for n := range out.Points {
		out.Points[n].WellID = strconv.FormatInt(well.ID, 10)
	}
	return out, e
}

func (s *Integrations) ReadAppSources(ctx context.Context, well domain.Well) (domain.WellTelemetrySources, error) {
	if e := requireDataPermission(ctx, "integrations.read"); e != nil {
		return domain.WellTelemetrySources{}, e
	}
	current, e := s.currentTelemetryWell(ctx, well)
	if e != nil {
		return domain.WellTelemetrySources{}, e
	}
	if e = scopedWell(ctx, s.scope, current.ID); e != nil {
		return domain.WellTelemetrySources{}, e
	}
	store, ok := s.store.(interface {
		WellTelemetrySources(context.Context, int64, domain.OperatingPolicy) (domain.WellTelemetrySources, error)
	})
	if !ok {
		return domain.WellTelemetrySources{}, domain.NewError(domain.Unavailable, "source_unavailable")
	}
	policy := domain.OperatingPolicy{AppScope: "research"}
	if s.scope != nil {
		cohort, _, err := s.scope.Members(ctx)
		if err != nil {
			return domain.WellTelemetrySources{}, err
		}
		policy = domain.OperatingPolicy{AppScope: "cohort", CohortVersion: cohort.Version}
	}
	return store.WellTelemetrySources(ctx, current.ID, policy)
}
