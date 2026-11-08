package service

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/dailyflow"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"testing"
	"time"
)

func TestDevDailyAvailabilityQueryCapAndExportBinding(t *testing.T) {
	p, e := dailyflow.NewDev(time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC))
	if e != nil {
		t.Fatal(e)
	}
	profile := p.Profile()
	f := &cohortFixture{cohort: domain.Cohort{ExpectedCount: 100, Version: "dev100-v1", ManifestSHA256: profile.CohortManifestSHA256}}
	for _, m := range profile.Members {
		u, a := m.UnitekID, m.ArmitsID
		f.wells = append(f.wells, domain.Well{ID: m.WellID, UnitekID: &u, ArmitsID: &a, FundType: "presentation", Active: true})
	}
	ctx := internalFixtureContext()
	scope, e := NewFundScope(ctx, f, "dev100-v1")
	if e != nil {
		t.Fatal(e)
	}
	if e = ValidateDailyFlowCohort(ctx, scope, profile); e != nil {
		t.Fatal(e)
	}
	s := NewDailyFlow(NewCatalog(f).WithScope(scope), scope, p, spreadsheet.DailyFlowWriter{}, "dev_synthetic")
	v, e := s.Read(ctx, 2005, domain.DailyFlowQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if v.View.Available.StartDate != "2025-10-26" || v.View.Available.EndDate != "2026-10-25" || len(v.View.Rows) != 30 {
		t.Fatal(v)
	}
	for _, row := range v.View.Rows {
		if row.Expected != nil && *row.Expected == 0 && row.DeltaPercent != nil {
			t.Fatal("division by zero", row)
		}
	}
	q := domain.DailyFlowQuery{StartDate: v.View.StartDate, EndDate: v.View.EndDate, DatasetVersion: v.View.DatasetVersion, ViewID: v.View.ViewID}
	if _, e = s.Export(ctx, 2005, q); e != nil {
		t.Fatal(e)
	}
	q.ViewID = "wrong"
	if _, e = s.Export(ctx, 2005, q); e == nil {
		t.Fatal("export view drift accepted")
	}
	if _, e = s.Read(ctx, 2001, domain.DailyFlowQuery{StartDate: "2025-10-26", EndDate: "2026-10-25"}); e == nil {
		t.Fatal("365day query accepted")
	}
	if _, e = s.Read(ctx, 2001, domain.DailyFlowQuery{StartDate: "2026-07-28", EndDate: "2026-10-25"}); e != nil {
		t.Fatal(e)
	}
	f.wells[0].UnitekID = ptr(int64(-900000))
	if e = ValidateDailyFlowCohort(context.Background(), scope, profile); e == nil {
		t.Fatal("PREP cross binding accepted")
	}
}
