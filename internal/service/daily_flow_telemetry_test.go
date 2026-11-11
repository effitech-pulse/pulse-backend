package service

import (
	"context"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type standTelemetryDailyFixture struct {
	calls int
}

func (s *standTelemetryDailyFixture) StandTelemetryDailyFlow(context.Context, int64) (time.Time, []domain.DailyFlowSourceRow, error) {
	s.calls++
	return time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC), []domain.DailyFlowSourceRow{
		{Date: "2026-10-24", ActualHundredths: ptr(int64(0)), RecordState: "present"},
	}, nil
}

func TestStandTelemetryDailyFlowACLAndActualOnly(t *testing.T) {
	store := &standTelemetryDailyFixture{}
	catalog := NewCatalog(&cohortFixture{wells: []domain.Well{{ID: 1, Active: true}}})
	s := NewStandTelemetryDailyFlow(catalog, store, nil)
	if _, err := s.Read(context.Background(), 1, domain.DailyFlowQuery{}); err == nil || store.calls != 0 {
		t.Fatalf("unauthorized read: calls=%d err=%v", store.calls, err)
	}
	ctx := internalFixtureContext()
	for _, period := range []int{7, 30, 90} {
		end := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
		q := domain.DailyFlowQuery{StartDate: end.AddDate(0, 0, 1-period).Format(time.DateOnly), EndDate: "2026-10-24"}
		result, err := s.Read(ctx, 1, q)
		if err != nil {
			t.Fatal(err)
		}
		v := result.View
		if !result.Enabled || v == nil || len(v.Rows) != period || v.Source.Kind != "stand_telemetry" || !v.Source.Synthetic || v.Source.ExpectedDefinition != "unavailable" {
			t.Fatalf("invalid view: %+v", v)
		}
		actual := v.Rows[period-1]
		if actual.Actual == nil || *actual.Actual != 0 || actual.Expected != nil || actual.Delta != nil || actual.DeltaPercent != nil ||
			actual.ComparisonStatus != "missing_expected" || v.Rows[0].RecordState != "missing_day" || v.Coverage.ActualDays != 1 || v.Coverage.ExpectedDays != 0 {
			t.Fatalf("invalid actual-only series: %+v", v)
		}
	}
}
