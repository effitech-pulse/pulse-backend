package service

import (
	"context"
	"strings"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UADeviationStore interface {
	CreateDeviationTask(context.Context, domain.UAScope, domain.DeviationTaskCreate) (domain.DeviationTaskResult, error)
	ApplyDeviationObservation(context.Context, domain.UAScope, int64, domain.DeviationObservationCommand) (domain.UATaskCommandResult, error)
	DeviationTaskResults(context.Context, domain.UAScope, int64, string, string) (domain.DeviationTaskResults, error)
	CreateTelemetryObservation(context.Context, domain.UAScope, domain.TelemetryObservationCreate) (domain.TelemetryObservation, error)
	ReadTelemetryObservations(context.Context, domain.UAScope, int64, int64, string, bool, ...domain.ObservationPeriod) (domain.TelemetryObservationPage, error)
	WithdrawTelemetryObservation(context.Context, domain.UAScope, int64) (domain.TelemetryObservation, error)
}

func (s *UATasks) deviationStore(ctx context.Context) (UADeviationStore, domain.UAScope, error) {
	scope, e := s.scope(ctx)
	if e != nil {
		return nil, scope, e
	}
	store, ok := s.store.(UADeviationStore)
	if !ok {
		return nil, scope, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return store, scope, nil
}
func (s *UATasks) CreateDeviation(ctx context.Context, in domain.DeviationTaskCreate) (domain.DeviationTaskResult, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	if !uaUUID(in.RequestID) || len(in.ContextToken) == 0 || len(in.ContextToken) > 2048 || in.AssigneeID <= 0 || !domain.UATaskDate(in.DueDate) || !domain.UATaskText(in.Title, 1, 160) || !domain.UATaskText(in.Description, 0, 2000) {
		return domain.DeviationTaskResult{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	store, scope, e := s.deviationStore(ctx)
	if e != nil {
		return domain.DeviationTaskResult{}, e
	}
	return store.CreateDeviationTask(ctx, scope, in)
}
func (s *UATasks) LinkObservation(ctx context.Context, id int64, in domain.DeviationObservationCommand) (domain.UATaskCommandResult, error) {
	in.Reason = strings.TrimSpace(in.Reason)
	if id <= 0 || !uaUUID(in.RequestID) || in.ExpectedRevision <= 0 || in.ObservationID <= 0 || (in.Action != "link_observation" && in.Action != "unlink_observation") || in.Action == "unlink_observation" && !domain.UATaskText(in.Reason, 1, 1000) {
		return domain.UATaskCommandResult{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	store, scope, e := s.deviationStore(ctx)
	if e != nil {
		return domain.UATaskCommandResult{}, e
	}
	return store.ApplyDeviationObservation(ctx, scope, id, in)
}
func (s *UATasks) DeviationResults(ctx context.Context, well int64, measurement, setpoint string) (domain.DeviationTaskResults, error) {
	if well <= 0 || measurement == "" || setpoint == "" {
		return domain.DeviationTaskResults{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	store, scope, e := s.deviationStore(ctx)
	if e != nil {
		return domain.DeviationTaskResults{}, e
	}
	return store.DeviationTaskResults(ctx, scope, well, measurement, setpoint)
}
func (s *UATasks) CreateObservation(ctx context.Context, in domain.TelemetryObservationCreate) (domain.TelemetryObservation, error) {
	in.Comment = strings.TrimSpace(in.Comment)
	if !uaUUID(in.RequestID) {
		return domain.TelemetryObservation{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if e := domain.ValidateTelemetryObservation(in); e != nil {
		return domain.TelemetryObservation{}, e
	}
	store, scope, e := s.deviationStore(ctx)
	if e != nil {
		return domain.TelemetryObservation{}, e
	}
	return store.CreateTelemetryObservation(ctx, scope, in)
}
func (s *UATasks) Observations(ctx context.Context, well, id int64, source string, export bool, period ...domain.ObservationPeriod) (domain.TelemetryObservationPage, error) {
	if well <= 0 && id <= 0 || len(period) > 1 || len(period) == 1 && !period[0].To.After(period[0].From) {
		return domain.TelemetryObservationPage{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	store, scope, e := s.deviationStore(ctx)
	if e != nil {
		return domain.TelemetryObservationPage{}, e
	}
	return store.ReadTelemetryObservations(ctx, scope, well, id, source, export, period...)
}
func (s *UATasks) WithdrawObservation(ctx context.Context, id int64) (domain.TelemetryObservation, error) {
	if id <= 0 {
		return domain.TelemetryObservation{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	store, scope, e := s.deviationStore(ctx)
	if e != nil {
		return domain.TelemetryObservation{}, e
	}
	return store.WithdrawTelemetryObservation(ctx, scope, id)
}

// EnrichDeviationRows keeps filtering of the checks view before pagination.
func (s *UATasks) EnrichDeviationRows(ctx context.Context, q domain.DeviationQuery, rows []domain.DeviationRow) ([]domain.DeviationRow, error) {
	scope, e := s.scope(ctx)
	if e != nil {
		return nil, e
	}
	store, ok := s.store.(interface {
		DeviationTaskResultsBatch(context.Context, domain.UAScope, []int64, string) (map[int64]domain.DeviationRowResults, error)
	})
	if !ok {
		return nil, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	ids := make([]int64, len(rows))
	for i, row := range rows {
		ids[i] = int64(row.WellID)
	}
	results, e := store.DeviationTaskResultsBatch(ctx, scope, ids, q.PairID)
	if e != nil {
		return nil, e
	}
	out := make([]domain.DeviationRow, 0, len(rows))
	for _, row := range rows {
		result := results[int64(row.WellID)]
		if q.View == "checks" && result.Open == nil && result.LatestCompleted == nil {
			continue
		}
		row.Results = &result
		out = append(out, row)
	}
	return out, nil
}
