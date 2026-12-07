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

func (s *standTelemetryDailyFixture) StandTelemetryDailyFlow(context.Context, int64) (time.Time, time.Time, []domain.DailyFlowSourceRow, error) {
	s.calls++
	return time.Date(2025, 11, 9, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC), []domain.DailyFlowSourceRow{
		{Date: "2026-10-24", ActualHundredths: ptr(int64(0)), RecordState: "present"},
	}, nil
}

func TestStandTelemetryDailyFlowACLAndExpected(t *testing.T) {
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
		if !result.Enabled || v == nil || len(v.Rows) != period || v.Source.Kind != "stand_telemetry" || !v.Source.Synthetic || v.Source.ExpectedDefinition != "stand_nominal_without_degradation_v1" {
			t.Fatalf("invalid view: %+v", v)
		}
		actual := v.Rows[period-1]
		if actual.Actual == nil || *actual.Actual != 0 || actual.Expected == nil || *actual.Expected != 83.94 ||
			actual.Delta == nil || *actual.Delta != -83.94 || actual.DeltaPercent == nil || *actual.DeltaPercent != -100 ||
			actual.ComparisonStatus != "paired" || v.Rows[0].ComparisonStatus != "missing_actual" || v.Rows[0].Delta != nil ||
			v.Coverage.ActualDays != 1 || v.Coverage.ExpectedDays != period || v.Coverage.PairedDays != 1 {
			t.Fatalf("invalid actual and expected series: %+v", v)
		}
	}
}
