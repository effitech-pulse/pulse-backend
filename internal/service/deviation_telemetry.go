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
