package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/dailyflow"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type dailyProvider struct {
	DailyFlowProvider
	rows []domain.DailyFlowSourceRow
}

func (p *dailyProvider) Read(context.Context, int64, string, string) ([]domain.DailyFlowSourceRow, error) {
	return p.rows, nil
}
func dailySetup(t *testing.T) (*DailyFlow, *dailyProvider, *cohortFixture) {
	t.Helper()
	p, e := dailyflow.New(time.Date(2026, 10, 25, 0, 0, 0, 0, time.UTC))
	if e != nil {
		t.Fatal(e)
	}
	f := &cohortFixture{cohort: domain.Cohort{ExpectedCount: 100, Version: "presentation-v1", ManifestSHA256: p.Profile().CohortManifestSHA256}}
	for _, m := range p.Profile().Members {
		u, a := m.UnitekID, m.ArmitsID
		f.wells = append(f.wells, domain.Well{ID: m.WellID, UnitekID: &u, ArmitsID: &a, FundType: "presentation", Active: true})
	}
	scope, e := NewFundScope(internalFixtureContext(), f, "presentation-v1")
	if e != nil {
		t.Fatal(e)
	}
	provider := &dailyProvider{DailyFlowProvider: p}
	return NewDailyFlow(NewCatalog(f).WithScope(scope), scope, provider, nil, "synthetic"), provider, f
}
func TestDailyFlowComparisonAndCoverage(t *testing.T) {
	cases := []struct {
		a, e       *int64
		delta, pct *float64
		status     string
	}{{ptr(int64(9000)), ptr(int64(10000)), ptr(-10.0), ptr(-10.0), "paired"}, {ptr(int64(0)), ptr(int64(10000)), ptr(-100.0), ptr(-100.0), "paired"}, {ptr(int64(0)), ptr(int64(0)), ptr(0.0), nil, "zero_expected"}, {ptr(int64(1000)), ptr(int64(0)), ptr(10.0), nil, "zero_expected"}, {nil, ptr(int64(100)), nil, nil, "missing_actual"}, {ptr(int64(1)), nil, nil, nil, "missing_expected"}, {nil, nil, nil, nil, "missing_both"}, {ptr(int64(19999)), ptr(int64(20000)), ptr(-0.01), ptr(-0.01), "paired"}, {ptr(int64(20001)), ptr(int64(20000)), ptr(0.01), ptr(0.01), "paired"}}
	for _, c := range cases {
		s, p, _ := dailySetup(t)
		p.rows = []domain.DailyFlowSourceRow{{Date: "2026-10-24", ActualHundredths: c.a, ExpectedHundredths: c.e, RecordState: "present"}}
		r, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{StartDate: "2026-10-24", EndDate: "2026-10-24"})
		if e != nil {
			t.Fatal(e)
		}
		v := r.View.Rows[0]
		eq := func(a, b *float64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
		if !eq(v.Delta, c.delta) || !eq(v.DeltaPercent, c.pct) || v.ComparisonStatus != c.status {
			t.Fatalf("%+v", v)
		}
	}
	s, p, _ := dailySetup(t)
	p.rows = []domain.DailyFlowSourceRow{{Date: "2026-10-23", ActualHundredths: ptr(int64(0)), ExpectedHundredths: ptr(int64(0)), RecordState: "present"}}
	r, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if r.View.StartDate != "2026-09-25" || len(r.View.Rows) != 30 || r.View.Rows[29].Actual != nil || r.View.Rows[29].RecordState != "missing_day" || r.View.Coverage.PairedDays != 1 || r.View.Coverage.ComparablePercentDays != 0 {
		t.Fatal(r.View)
	}
}
func TestDailyFlowReadIntervals(t *testing.T) {
	s, _, _ := dailySetup(t)
	for _, q := range []domain.DailyFlowQuery{{StartDate: "2026-10-24"}, {StartDate: "2026-10-25", EndDate: "2026-10-25"}, {StartDate: "2026-10-24", EndDate: "2026-10-23"}, {StartDate: "2026-07-26", EndDate: "2026-10-24"}, {StartDate: "2026-02-29", EndDate: "2026-10-24"}} {
		if _, e := s.Read(internalFixtureContext(), 1001, q); e == nil {
			t.Fatal(q)
		}
	}
	for _, n := range []int{1, 7, 30, 90} {
		end, _ := time.Parse("2006-01-02", "2026-10-24")
		r, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{StartDate: end.AddDate(0, 0, 1-n).Format("2006-01-02"), EndDate: "2026-10-24"})
		if e != nil || len(r.View.Rows) != n {
			t.Fatal(n, e)
		}
	}
}
func TestDailyFlowAuthBeforeProfile(t *testing.T) {
	s, p, f := dailySetup(t)
	s.provider = nil
	s.mode = "off"
	if _, e := s.Read(context.Background(), 1001, domain.DailyFlowQuery{DatasetVersion: "bad"}); e == nil {
		t.Fatal("anonymous accepted")
	}
	if _, e := s.Read(internalFixtureContext(), 9999, domain.DailyFlowQuery{}); e == nil {
		t.Fatal("outside cohort accepted")
	}
	s.mode = "synthetic"
	s.provider = p
	f.wells[0].UnitekID = ptr(int64(-42))
	if _, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{}); e == nil {
		t.Fatal("binding accepted")
	}
}

type dailyBlockingWriter struct {
	started   chan struct{}
	release   chan struct{}
	oversized bool
}

func (w *dailyBlockingWriter) WriteDailyFlow(ctx context.Context, _ domain.DailyFlowView) ([]byte, error) {
	if w.oversized {
		return make([]byte, DailyFlowXLSXLimit+1), nil
	}
	w.started <- struct{}{}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-w.release:
		return []byte("xlsx"), nil
	}
}
func TestDailyFlowExportBounds(t *testing.T) {
	s, _, _ := dailySetup(t)
	r, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{})
	if e != nil {
		t.Fatal(e)
	}
	q := domain.DailyFlowQuery{StartDate: r.View.StartDate, EndDate: r.View.EndDate, DatasetVersion: r.View.DatasetVersion, ViewID: r.View.ViewID}
	w := &dailyBlockingWriter{started: make(chan struct{}, 2), release: make(chan struct{})}
	s.writer = w
	ctx, cancel := context.WithCancel(internalFixtureContext())
	done := make(chan error, 2)
	for range 2 {
		go func() { _, e := s.Export(ctx, 1001, q); done <- e }()
	}
	for range 2 {
		<-w.started
	}
	if _, e = s.Export(internalFixtureContext(), 1001, q); e == nil {
		t.Fatal("third export admitted")
	}
	cancel()
	for range 2 {
		if e = <-done; e == nil {
			t.Fatal("cancel ignored")
		}
	}
	w.oversized = true
	if _, e = s.Export(internalFixtureContext(), 1001, q); e == nil {
		t.Fatal("oversize admitted")
	}
	s.writer = &dailyBlockingWriter{oversized: true}
	q.ViewID = "wrong"
	if _, e = s.Export(internalFixtureContext(), 1001, q); e == nil {
		t.Fatal("view pin ignored")
	}
	s.mode = "off"
	if _, e = s.Export(internalFixtureContext(), 1001, q); e == nil {
		t.Fatal("disabled export")
	}
}
func TestDailyFlowRejectsMalformedProviderAndMetadataBounds(t *testing.T) {
	s, p, _ := dailySetup(t)
	for _, rows := range [][]domain.DailyFlowSourceRow{{{Date: "2026-10-24", ActualHundredths: ptr(int64(-1)), RecordState: "present"}}, {{Date: "2026-10-24", ActualHundredths: ptr(int64(30001)), RecordState: "present"}}, {{Date: "2026-10-24", RecordState: "unknown"}}, {{Date: "2026-10-24", RecordState: "present"}, {Date: "2026-10-24", RecordState: "present"}}} {
		p.rows = rows
		if _, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{}); e == nil {
			t.Fatal(rows)
		}
	}
}

type dailyProfileProvider struct {
	DailyFlowProvider
	profile domain.DailyFlowProfile
}

func (p dailyProfileProvider) Profile() domain.DailyFlowProfile { return p.profile }

type dailyCanceledProvider struct {
	DailyFlowProvider
	deadline chan time.Duration
}

func (p dailyCanceledProvider) Read(ctx context.Context, _ int64, _, _ string) ([]domain.DailyFlowSourceRow, error) {
	deadline, ok := ctx.Deadline()
	if !ok {
		return nil, domain.NewError(domain.Unavailable, "missing deadline")
	}
	p.deadline <- time.Until(deadline)
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestDailyFlowDeadlineAndJSONBounds(t *testing.T) {
	s, p, _ := dailySetup(t)
	profile := p.Profile()
	profile.RecipeVersion = string(make([]byte, DailyFlowJSONLimit))
	s.provider = dailyProfileProvider{DailyFlowProvider: p, profile: profile}
	if _, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{}); e == nil {
		t.Fatal("JSON size bound ignored")
	}
	deadlines := make(chan time.Duration, 1)
	s.provider = dailyCanceledProvider{DailyFlowProvider: p, deadline: deadlines}
	ctx, cancel := context.WithTimeout(internalFixtureContext(), 20*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, e := s.Read(ctx, 1001, domain.DailyFlowQuery{}); e == nil {
		t.Fatal("canceled read succeeded")
	}
	if duration := <-deadlines; duration <= 0 || duration > 5*time.Second {
		t.Fatal(duration)
	}
	if time.Since(start) > time.Second {
		t.Fatal("cancellation did not propagate")
	}
}

type dailyFailingCatalog struct {
	Store
	err error
}

func (s dailyFailingCatalog) Well(context.Context, int64) (domain.Well, error) {
	return domain.Well{}, s.err
}
func TestDailyFlowCatalogDependencyError(t *testing.T) {
	s, _, _ := dailySetup(t)
	for _, kind := range []domain.Kind{domain.Unauthorized, domain.Forbidden, domain.Missing, domain.Unavailable} {
		s.catalog = NewCatalog(dailyFailingCatalog{err: domain.NewError(kind, "guard")})
		_, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{DatasetVersion: "wrong"})
		var de *domain.Error
		if !errors.As(e, &de) || de.Kind != kind {
			t.Fatalf("domain kind lost: %v", e)
		}
	}
	for _, err := range []error{errors.New("private database unavailable"), context.Canceled, context.DeadlineExceeded} {
		s.catalog = NewCatalog(dailyFailingCatalog{err: err})
		_, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{DatasetVersion: "wrong"})
		var de *domain.Error
		if !errors.As(e, &de) || de.Kind != domain.Unavailable || de.Message != "daily_flow_unavailable" {
			t.Fatalf("dependency must be controlled503, got %v", e)
		}
	}
}

type dailyFailingScope struct {
	FundScope
	err error
}

func (s dailyFailingScope) RequireWell(context.Context, int64) (domain.Well, error) {
	return domain.Well{}, s.err
}
func TestDailyFlowScopeDependencyError(t *testing.T) {
	s, _, f := dailySetup(t)
	scope := dailyFailingScope{FundScope: s.scope, err: errors.New("private cohort query")}
	s.catalog = NewCatalog(f).WithScope(scope)
	_, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{DatasetVersion: "wrong"})
	var de *domain.Error
	if !errors.As(e, &de) || de.Kind != domain.Unavailable || de.Message != "daily_flow_unavailable" {
		t.Fatalf("cohort must be controlled503: %v", e)
	}
}

func TestStandDailyReadPreservesRetainedViewAndAggregateGuard(t *testing.T) {
	s, original, _ := dailySetup(t)
	base, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{})
	if e != nil {
		t.Fatal(e)
	}
	aggregate := original.Profile()
	aggregate.StartDate = "2026-08-10"
	aggregate.EndDate = "2026-11-07"
	aggregate.RecipeVersion = "stand-physical-v1"
	aggregate.DatasetVersion = "stand-seed-daily-v1"
	s.provider = &StandDailyFlowProvider{profile: aggregate, owned: map[int64]bool{}, retained: original}
	s.mode = "stand_synthetic"
	view, e := s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{})
	if e != nil || view.View.ViewID != base.View.ViewID || view.View.EndDate != "2026-10-24" || view.View.Source.ExpectedDefinition != "synthetic_reference" {
		t.Fatal("retained source changed", e, view)
	}
	if _, e = s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{StartDate: "2026-11-07", EndDate: "2026-11-07"}); e == nil {
		t.Fatal("old source range expanded")
	}
	provider := s.provider.(*StandDailyFlowProvider)
	provider.profile.CohortManifestSHA256 = "wrong"
	if _, e = s.Read(internalFixtureContext(), 1001, domain.DailyFlowQuery{}); e == nil {
		t.Fatal("retained source bypassed aggregate binding")
	}
}
func TestStandDailyPhysicalSourceDefinition(t *testing.T) {
	profile := domain.DailyFlowProfile{DatasetVersion: "stand-seed-daily-v1", RecipeVersion: "stand-physical-v1", StartDate: "2026-11-07", EndDate: "2026-11-07"}
	view, e := dailyView(context.Background(), 1, "2026-11-07", "2026-11-07", profile, "stand_synthetic", []domain.DailyFlowSourceRow{{Date: "2026-11-07", RecordState: "present", ActualHundredths: ptr(int64(0))}})
	if e != nil || view.Source.Kind != "stand_synthetic" || view.Source.ExpectedDefinition != "stand_physical_nominal_without_degradation_v1" || view.Rows[0].Actual == nil || *view.Rows[0].Actual != 0 || view.Rows[0].Expected != nil {
		t.Fatal(view, e)
	}
}
