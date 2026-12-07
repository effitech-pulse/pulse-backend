package service

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type fundDailyFixture struct {
	snapshot FundDailySnapshot
	err      error
	calls    int
}

func (f *fundDailyFixture) ReadFundDailySnapshot(context.Context, FundDailyRead) (FundDailySnapshot, error) {
	f.calls++
	return f.snapshot, f.err
}
func TestFundDailyShortfallPairsAndSort(t *testing.T) {
	s, p, _ := dailySetup(t)
	// The public report seam preserves valid zero and does not offset positive gaps.
	p.rows = []domain.DailyFlowSourceRow{{Date: "2026-10-24", ActualHundredths: ptr(int64(8000)), ExpectedHundredths: ptr(int64(10000)), RecordState: "present"}}
	f := &fundDailyFixture{snapshot: FundDailySnapshot{Departments: []domain.FundDailyDepartment{{ID: "-900"}}, Guard: "same"}}
	for _, id := range []int64{1010, 1002, 1001} {
		for _, m := range p.Profile().Members {
			if m.WellID == id {
				u, a := m.UnitekID, m.ArmitsID
				f.snapshot.Wells = append(f.snapshot.Wells, domain.Well{ID: id, Department: -900, UnitekID: &u, ArmitsID: &a})
			}
		}
	}
	s.fundStore = f
	for _, sort := range []string{"asc", "desc"} {
		raw, e := s.ReadFundJSON(internalFixtureContext(), domain.FundDailyQuery{Date: "2026-10-24", DepartmentID: ptr(int64(-900)), Sort: sort})
		if e != nil {
			t.Fatal(e)
		}
		var v domain.FundDailyReport
		if e = json.Unmarshal(raw, &v); e != nil {
			t.Fatal(e)
		}
		if v.Summary.TotalShortfall == nil || *v.Summary.TotalShortfall != 60 || v.Coverage.ComparableWells != 3 || len(v.Shortfalls) != 3 || v.Shortfalls[0].WellID != "1001" || v.Shortfalls[1].WellID != "1002" {
			t.Fatalf("%s", raw)
		}
	}
}

type fundRowsProvider struct {
	profile domain.DailyFlowProfile
	rows    map[int64][]domain.DailyFlowSourceRow
	err     error
}

func (p *fundRowsProvider) Profile() domain.DailyFlowProfile { return p.profile }
func (p *fundRowsProvider) Read(_ context.Context, id int64, _, _ string) ([]domain.DailyFlowSourceRow, error) {
	return p.rows[id], p.err
}
func TestFundDailyCoverageMissingAndFingerprint(t *testing.T) {
	s, old, _ := dailySetup(t)
	p := &fundRowsProvider{profile: old.Profile(), rows: map[int64][]domain.DailyFlowSourceRow{}}
	f := &fundDailyFixture{snapshot: FundDailySnapshot{Departments: []domain.FundDailyDepartment{{ID: "-900"}}, Guard: "same"}}
	inputs := []struct {
		a, e  *int64
		state string
	}{
		{ptr(int64(8000)), ptr(int64(10000)), "present"},
		{ptr(int64(12000)), ptr(int64(10000)), "present"},
		{ptr(int64(0)), ptr(int64(10000)), "present"},
		{ptr(int64(0)), ptr(int64(0)), "present"},
		{nil, ptr(int64(10000)), "present"},
		{ptr(int64(10000)), nil, "present"},
		{nil, nil, "present"},
		{nil, nil, "missing_day"},
	}
	for i, in := range inputs {
		m := p.profile.Members[i]
		u, a := m.UnitekID, m.ArmitsID
		f.snapshot.Wells = append(f.snapshot.Wells, domain.Well{ID: m.WellID, UnitekID: &u, ArmitsID: &a})
		p.rows[m.WellID] = []domain.DailyFlowSourceRow{{Date: "2026-10-24", ActualHundredths: in.a, ExpectedHundredths: in.e, RecordState: in.state}}
	}
	s.provider = p
	s.fundStore = f
	read := func(date, order string) domain.FundDailyReport {
		t.Helper()
		raw, e := s.ReadFundJSON(internalFixtureContext(), domain.FundDailyQuery{Date: date, DepartmentID: ptr(int64(-900)), Sort: order})
		if e != nil {
			t.Fatal(e)
		}
		var r domain.FundDailyReport
		if e = json.Unmarshal(raw, &r); e != nil {
			t.Fatal(e)
		}
		return r
	}
	r := read("2026-10-24", "desc")
	if *r.Summary.TotalShortfall != 120 || r.Coverage.TotalWells != 8 || r.Coverage.ComparableWells != 4 || len(r.Shortfalls) != 2 || *r.Shortfalls[0].Gap != 100 || *r.Shortfalls[1].Gap != 20 {
		t.Fatalf("%+v", r)
	}
	for i, want := range []string{"missing_actual", "missing_expected", "missing_both", "missing_day"} {
		if r.Missing[i].Reason != want || r.Missing[i].Gap != nil {
			t.Fatal(r.Missing)
		}
	}
	asc := read("2026-10-24", "asc")
	if *asc.Shortfalls[0].Gap != 20 || *asc.Summary.TotalShortfall != 120 {
		t.Fatal(asc)
	}
	// A non-shortfall pair must still be bound into the response fingerprint.
	p.rows[p.profile.Members[1].WellID][0].ActualHundredths = ptr(int64(13000))
	changed := read("2026-10-24", "desc")
	if changed.ViewID == r.ViewID {
		t.Fatal("negative gap omitted from fingerprint")
	}
	outside := read("2026-12-05", "desc")
	if outside.State != "empty" || *outside.EmptyReason != "outside_available" || outside.Summary.TotalShortfall != nil || len(outside.Missing) != 8 || outside.Missing[0].WellViewID != nil {
		t.Fatal(outside)
	}
	p.rows = map[int64][]domain.DailyFlowSourceRow{}
	empty := read("2026-10-24", "desc")
	if empty.State != "empty" || *empty.EmptyReason != "no_comparable" || empty.Summary.TotalShortfall != nil {
		t.Fatal(empty)
	}
	for _, w := range f.snapshot.Wells {
		p.rows[w.ID] = []domain.DailyFlowSourceRow{{Date: "2026-10-24", ActualHundredths: ptr(int64(0)), ExpectedHundredths: ptr(int64(0)), RecordState: "present"}}
	}
	zero := read("2026-10-24", "desc")
	if zero.State != "ready" || zero.Summary.TotalShortfall == nil || *zero.Summary.TotalShortfall != 0 {
		t.Fatal(zero)
	}
}
func TestFundDaily1700WellsAndNumericTies(t *testing.T) {
	p := &fundRowsProvider{profile: domain.DailyFlowProfile{DatasetVersion: "test", RecipeVersion: "daily-liquid-synthetic-v1", StartDate: "2026-01-01", EndDate: "2026-10-24"}, rows: map[int64][]domain.DailyFlowSourceRow{}}
	f := &fundDailyFixture{snapshot: FundDailySnapshot{Departments: []domain.FundDailyDepartment{{ID: "0"}}, Guard: "same"}}
	for id := int64(1700); id > 0; id-- {
		u, a := -id, -id
		p.profile.Members = append(p.profile.Members, domain.DailyFlowMember{WellID: id, UnitekID: u, ArmitsID: a})
		f.snapshot.Wells = append(f.snapshot.Wells, domain.Well{ID: id, UnitekID: &u, ArmitsID: &a})
		p.rows[id] = []domain.DailyFlowSourceRow{{Date: "2026-10-24", ActualHundredths: ptr(int64(8000)), ExpectedHundredths: ptr(int64(10000)), RecordState: "present"}}
	}
	s := NewDailyFlow(nil, nil, p, nil, "synthetic").WithFundStore(f)
	for _, order := range []string{"asc", "desc"} {
		raw, e := s.ReadFundJSON(internalFixtureContext(), domain.FundDailyQuery{Date: "2026-10-24", DepartmentID: ptr(int64(0)), Sort: order})
		if e != nil {
			t.Fatal(e)
		}
		var r domain.FundDailyReport
		if e = json.Unmarshal(raw, &r); e != nil {
			t.Fatal(e)
		}
		if len(r.Shortfalls) != 1700 || r.Shortfalls[1].WellID != "2" || r.Shortfalls[9].WellID != "10" || *r.Summary.TotalShortfall != 34000 {
			t.Fatal(r.Coverage)
		}
	}
	if f.calls != 4 {
		t.Fatal("unbounded source reads", f.calls)
	}
}
func TestFundDailySelectionOffAndInvalidDate(t *testing.T) {
	s, _, _ := dailySetup(t)
	f := &fundDailyFixture{snapshot: FundDailySnapshot{Departments: []domain.FundDailyDepartment{{ID: "-900"}}, Guard: "same"}}
	s.WithFundStore(f)
	for _, mode := range []string{"synthetic", "off"} {
		s.mode = mode
		raw, e := s.ReadFundJSON(internalFixtureContext(), domain.FundDailyQuery{Date: "2026-10-24"})
		if e != nil {
			t.Fatal(e)
		}
		var r domain.FundDailyReport
		_ = json.Unmarshal(raw, &r)
		if r.Summary != nil || r.Coverage != nil || len(r.Departments) != 1 {
			t.Fatal(string(raw))
		}
		if mode == "off" && (r.Enabled || r.Reason != "disabled") {
			t.Fatal(string(raw))
		}
	}
	for _, date := range []string{"2026-02-29", "1999-12-31", "2101-01-01", "2026-1-01", ""} {
		if _, e := s.ReadFundJSON(internalFixtureContext(), domain.FundDailyQuery{Date: date}); e == nil {
			t.Fatal(date)
		}
	}
	if _, e := s.ReadFundJSON(context.Background(), domain.FundDailyQuery{Date: "2026-10-24"}); e == nil {
		t.Fatal("anonymous accepted")
	}
}

type fundRevokedFixture struct{ fundDailyFixture }

func (f *fundRevokedFixture) ReadFundDailySnapshot(ctx context.Context, in FundDailyRead) (FundDailySnapshot, error) {
	if f.calls > 0 {
		return FundDailySnapshot{}, domain.NewError(domain.Unauthorized, "session_expired")
	}
	return f.fundDailyFixture.ReadFundDailySnapshot(ctx, in)
}
func TestFundDailyRejectsRevocationBeforeResponse(t *testing.T) {
	s, _, _ := dailySetup(t)
	f := &fundRevokedFixture{fundDailyFixture{snapshot: FundDailySnapshot{Guard: "same", Departments: []domain.FundDailyDepartment{}}}}
	s.WithFundStore(f)
	if raw, e := s.ReadFundJSON(internalFixtureContext(), domain.FundDailyQuery{Date: "2026-10-24"}); e == nil || raw != nil {
		t.Fatal("revoked actor received report")
	}
}
func TestFundDailyKnownMixedSourcesAndPartialFailure(t *testing.T) {
	old := &fundRowsProvider{profile: domain.DailyFlowProfile{DatasetVersion: "dev100-daily-v1", RecipeVersion: "dev-manual-v2", StartDate: "2025-10-26", EndDate: "2026-10-25", DatasetSHA256: "old"}, rows: map[int64][]domain.DailyFlowSourceRow{1: {{Date: "2026-10-24", ActualHundredths: ptr(int64(8000)), ExpectedHundredths: ptr(int64(10000)), RecordState: "present"}}}}
	p := &StandDailyFlowProvider{profile: domain.DailyFlowProfile{DatasetVersion: "stand-seed-daily-v1", RecipeVersion: "stand-physical-v1", StartDate: "2026-08-10", EndDate: "2026-11-07", DatasetSHA256: "new", Members: []domain.DailyFlowMember{{WellID: 1, UnitekID: -1, ArmitsID: -1}, {WellID: 2, UnitekID: -2, ArmitsID: -2}}}, owned: map[int64]bool{2: true}, retained: old, target: "target", recipe: "recipe"}
	f := &fundDailyFixture{snapshot: FundDailySnapshot{Departments: []domain.FundDailyDepartment{{ID: "0"}}, Guard: "same", Wells: []domain.Well{{ID: 1, UnitekID: ptr(int64(-1)), ArmitsID: ptr(int64(-1))}, {ID: 2, UnitekID: ptr(int64(-2)), ArmitsID: ptr(int64(-2))}}, Captures: map[int64]StandSeedDailyCapture{2: {TargetID: "target", RecipeSHA256: "recipe", WellID: 2, Rows: []domain.DailyFlowSourceRow{{Date: "2026-10-24", ActualHundredths: ptr(int64(0)), ExpectedHundredths: ptr(int64(10000)), RecordState: "present"}}}}}}
	s := NewDailyFlow(nil, nil, p, nil, "stand_synthetic").WithFundStore(f)
	q := domain.FundDailyQuery{Date: "2026-10-24", DepartmentID: ptr(int64(0))}
	raw, e := s.ReadFundJSON(internalFixtureContext(), q)
	if e != nil {
		t.Fatal(e)
	}
	var r domain.FundDailyReport
	_ = json.Unmarshal(raw, &r)
	if !r.MixedSources || len(r.Sources) != 2 || *r.Summary.TotalShortfall != 120 || r.Shortfalls[0].DatasetSHA256 != "new" || r.Shortfalls[1].DatasetSHA256 != "old" {
		t.Fatal(string(raw))
	}
	q.Date = "2026-11-07"
	raw, e = s.ReadFundJSON(internalFixtureContext(), q)
	if e != nil {
		t.Fatal(e)
	}
	_ = json.Unmarshal(raw, &r)
	if r.Missing[0].Reason != "outside_available" {
		t.Fatal(string(raw))
	}
	delete(f.snapshot.Captures, 2)
	if raw, e = s.ReadFundJSON(internalFixtureContext(), q); e == nil || raw != nil {
		t.Fatal("partial result accepted")
	}
	old.profile.RecipeVersion = "unknown"
	q.Date = "2026-10-24"
	if _, e = s.ReadFundJSON(internalFixtureContext(), q); e == nil {
		t.Fatal("unknown definition accepted")
	}
}

func TestFundDailyClosedMoscowDate(t *testing.T) {
	before := time.Date(2026, 12, 5, 20, 59, 59, 0, time.UTC)
	after := before.Add(time.Second)
	q := domain.FundDailyQuery{Date: "2026-12-05"}
	if ValidateFundDailyQuery(q, before) == nil {
		t.Fatal("open Moscow day accepted")
	}
	if e := ValidateFundDailyQuery(q, after); e != nil {
		t.Fatal("closed Moscow day rejected", e)
	}
}
