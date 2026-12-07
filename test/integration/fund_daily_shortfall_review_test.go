package integration

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type fundRequiredSource struct {
	service.FundDailyStore
	cohort, target string
}

func (s fundRequiredSource) ReadFundDailySnapshot(ctx context.Context, in service.FundDailyRead) (service.FundDailySnapshot, error) {
	in.CohortVersion = s.cohort
	in.TargetID = s.target
	in.Recipe = "fixture"
	in.OwnedIDs = []int64{1}
	in.MetadataOnly = false
	return s.FundDailyStore.ReadFundDailySnapshot(ctx, in)
}
func TestFundDailyRequiredSourceMissingIsUnavailable(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), pool, &fakeML{})
	access, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = access.Bootstrap(ctx, accountInput("fund-source-admin", "admin")); e != nil {
		t.Fatal(e)
	}
	app.http.Access = access.WithRBACMode(domain.RBACEnforce)
	if _, e = pool.Exec(ctx, `INSERT INTO well(id,ngdu,department,fund_type,active) OVERRIDING SYSTEM VALUE VALUES(1,0,0,'operational',true)`); e != nil {
		t.Fatal(e)
	}
	app.http.DailyFlow = service.NewDailyFlow(app.http.Catalog, nil, nil, nil, "off")
	h := app.Handler()
	cookie := loginCookie(t, h, "fund-source-admin")
	for _, source := range []fundRequiredSource{{FundDailyStore: app.store, cohort: "absent-cohort"}, {FundDailyStore: app.store, target: "absent-stand-manifest"}} {
		app.http.DailyFlow.WithFundStore(source)
		r := authRequest(t, h, "GET", "/api/v1/fund/daily-shortfall?date=2026-10-24&department_id=0", "", cookie, 503)
		var envelope struct {
			Message string `json:"message"`
		}
		if e = json.Unmarshal(r.Body.Bytes(), &envelope); e != nil || envelope.Message != "daily_flow_unavailable" {
			t.Fatal(r.Body, e)
		}
	}
	app.http.DailyFlow.WithFundStore(app.store)
	authRequest(t, h, "GET", "/api/v1/fund/daily-shortfall?date=2026-10-24&department_id=99", "", cookie, 404)
}

type fundTailProvider struct{}

func (fundTailProvider) Profile() domain.DailyFlowProfile {
	return domain.DailyFlowProfile{DatasetVersion: "fixture", RecipeVersion: "daily-liquid-synthetic-v1", StartDate: "2026-10-24", EndDate: "2026-10-24", Members: []domain.DailyFlowMember{{WellID: 10002, UnitekID: -10002, ArmitsID: -10002}}}
}
func (fundTailProvider) Read(context.Context, int64, string, string) ([]domain.DailyFlowSourceRow, error) {
	a, e := int64(8000), int64(10000)
	return []domain.DailyFlowSourceRow{{Date: "2026-10-24", ActualHundredths: &a, ExpectedHundredths: &e, RecordState: "present"}}, nil
}
func TestFundDailyLargeFundKeepsOptionsAndBoundsSelectedDepartment(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), pool, &fakeML{})
	access, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = access.Bootstrap(ctx, accountInput("fund-limit-admin", "admin")); e != nil {
		t.Fatal(e)
	}
	app.http.Access = access.WithRBACMode(domain.RBACEnforce)
	if _, e = pool.Exec(ctx, `INSERT INTO well(id,unitek_id,armits_id,ngdu,department,fund_type,active) OVERRIDING SYSTEM VALUE SELECT id,-id,-id,0,CASE WHEN id=10002 THEN 1 ELSE 0 END,'operational',true FROM generate_series(1,10002) id`); e != nil {
		t.Fatal(e)
	}
	app.http.DailyFlow = service.NewDailyFlow(app.http.Catalog, nil, fundTailProvider{}, nil, "synthetic").WithFundStore(app.store)
	h := app.Handler()
	cookie := loginCookie(t, h, "fund-limit-admin")
	const path = "/api/v1/fund/daily-shortfall?date=2026-10-24"
	options := authRequest(t, h, "GET", path, "", cookie, 200)
	var r domain.FundDailyReport
	if e = json.Unmarshal(options.Body.Bytes(), &r); e != nil || len(r.Departments) != 2 || r.Departments[1].ID != "1" {
		t.Fatal(options.Body, e)
	}
	selected := authRequest(t, h, "GET", path+"&department_id=1", "", cookie, 200)
	if e = json.Unmarshal(selected.Body.Bytes(), &r); e != nil || r.Coverage.TotalWells != 1 || r.Coverage.ComparableWells != 1 || *r.Summary.TotalShortfall != 20 || r.Shortfalls[0].WellID != "10002" {
		t.Fatal(selected.Body, e)
	}
	overflow := authRequest(t, h, "GET", path+"&department_id=0", "", cookie, 503)
	var envelope struct {
		Message string `json:"message"`
	}
	if e = json.Unmarshal(overflow.Body.Bytes(), &envelope); e != nil || envelope.Message != "daily_flow_unavailable" {
		t.Fatal(overflow.Body, e)
	}
}
