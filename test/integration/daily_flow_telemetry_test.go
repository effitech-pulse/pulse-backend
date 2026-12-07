package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestStandTelemetryDailyFlowReadAndExport(t *testing.T) {
	pool := testDBWithSchema(t, "TEST_STAND_DAILY_DATABASE_URL", "pulse_stand")
	ctx := context.Background()
	cfg := testConfig()
	cfg.AuthMode = "local"
	cfg.RBACMode = string(domain.RBACEnforce)
	app := New(cfg, pool, &fakeML{})
	app.http.DailyFlow = service.NewStandTelemetryDailyFlow(app.http.Catalog, app.store, spreadsheet.DailyFlowWriter{}).WithFundStore(app.store)
	access, err := service.NewAccess(app.store, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = access.Bootstrap(ctx, accountInput("daily-stand-admin", "admin")); err != nil {
		t.Fatal(err)
	}
	app.http.Access = access.WithRBACMode(domain.RBACEnforce)

	for _, sql := range []string{
		`CREATE TABLE demo_seed_manifest (fingerprint text PRIMARY KEY, passport jsonb NOT NULL)`,
		`INSERT INTO well(id,ngdu,department,fund_type,active) OVERRIDING SYSTEM VALUE VALUES
			(1,0,0,'operational',true),(2,0,0,'operational',true),(3,0,0,'operational',true)`,
		`INSERT INTO app_cohort(version,manifest_sha256) VALUES('pulse-vps-synthetic-300-v1',repeat('f',64))`,
		`INSERT INTO app_cohort_member(version,well_id,revision) VALUES ('pulse-vps-synthetic-300-v1',1,1),('pulse-vps-synthetic-300-v1',2,1)`,
		`INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) VALUES
			('pulse:1','2026-10-24 20:59:00+00','{"Flowrate for previously day":12.345}', 'synthetic','demo_year_v1'),
			('pulse:1','2026-10-24 21:00:00+00','{"Flowrate for previously day":10}', 'synthetic','demo_year_v1'),
			('pulse:1','2026-10-24 21:10:00+00','{"Flowrate for previously day":0}', 'synthetic','demo_year_v1'),
			('pulse:1','2026-10-24 21:20:00+00','{"Flowrate for previously day":4}', 'synthetic','other_source'),
			('pulse:1','2026-10-24 21:30:00+00','{"Flowrate for previously day":5}', 'real','demo_year_v1'),
			('pulse:1','2026-10-24 21:40:00+00','{"Flowrate for previously day":"6"}', 'synthetic','demo_year_v1'),
			('pulse:1','2026-10-24 21:50:00+00','{"Flowrate for previously day":9999}', 'synthetic','demo_year_v1'),
			('pulse:1','2026-10-25 21:00:00+00','{"Flowrate for current day":5}', 'synthetic','demo_year_v1'),
			('1','2026-10-25 21:00:00+00','{"Flowrate for previously day":6}', 'synthetic','demo_year_v1')`,
	} {
		if _, err = pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	h := app.Handler()
	cookie := loginCookie(t, h, "daily-stand-admin")
	const path = "/api/v1/wells/1/daily-flow"
	authRequest(t, h, "GET", path, "", nil, 401)
	authRequest(t, h, "GET", path, "", cookie, 503)
	if _, err = pool.Exec(ctx, `INSERT INTO demo_seed_manifest VALUES ('133acf819fc633738eb443c6f784fd3dd5f76d7428c8900ee4be4d3e413eed28','{"synthetic":true,"start":"2025-11-09T00:00:00+03:00","end":"2026-11-09T00:00:00+03:00"}')`); err != nil {
		t.Fatal(err)
	}
	wrongConfig := pool.Config()
	wrongConfig.ConnConfig.RuntimeParams["search_path"] = "public,pulse_stand"
	wrongPool, err := pgxpool.NewWithConfig(ctx, wrongConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer wrongPool.Close()
	if _, _, _, err = postgres.New(wrongPool).StandTelemetryDailyFlow(ctx, 1); err == nil {
		t.Fatal("wrong current schema accepted")
	}
	authRequest(t, h, "GET", "/api/v1/wells/3/daily-flow", "", cookie, 503)
	authRequest(t, h, "GET", "/api/v1/fund/daily-shortfall?date=2026-10-24&department_id=0", "", cookie, 503)
	if _, err = pool.Exec(ctx, `UPDATE well SET department=1 WHERE id=3`); err != nil {
		t.Fatal(err)
	}
	fundRead := authRequest(t, h, "GET", "/api/v1/fund/daily-shortfall?date=2026-10-24&department_id=0", "", cookie, 200)
	var fund domain.FundDailyReport
	if err = json.Unmarshal(fundRead.Body.Bytes(), &fund); err != nil || fund.Coverage.TotalWells != 2 || fund.Coverage.ComparableWells != 1 || *fund.Summary.TotalShortfall != 83.94 || fund.Shortfalls[0].Actual == nil || *fund.Shortfalls[0].Actual != 0 {
		t.Fatalf("fund telemetry %s: %v", fundRead.Body, err)
	}
	if fund.Shortfalls[0].WellViewID == nil {
		t.Fatal("missing well view")
	}
	oneRead := authRequest(t, h, "GET", "/api/v1/wells/1/daily-flow?start_date=2026-10-24&end_date=2026-10-24", "", cookie, 200)
	var one domain.DailyFlowView
	if err = json.Unmarshal(oneRead.Body.Bytes(), &one); err != nil || one.ViewID != *fund.Shortfalls[0].WellViewID || one.Source.DatasetSHA256 != fund.Shortfalls[0].DatasetSHA256 {
		t.Fatalf("fund telemetry provenance differs: %s", oneRead.Body)
	}
	empty := authRequest(t, h, "GET", "/api/v1/wells/2/daily-flow", "", cookie, 200)
	var emptyView domain.DailyFlowView
	if err = json.Unmarshal(empty.Body.Bytes(), &emptyView); err != nil || !emptyView.Enabled || len(emptyView.Rows) != 30 || emptyView.Coverage.ActualDays != 0 || emptyView.EndDate != "2026-11-07" {
		t.Fatalf("unexpected empty view: %s err=%v", empty.Body, err)
	}
	defaultRead := authRequest(t, h, "GET", path, "", cookie, 200)
	var defaultView domain.DailyFlowView
	if err = json.Unmarshal(defaultRead.Body.Bytes(), &defaultView); err != nil || len(defaultView.Rows) != 30 ||
		defaultView.Rows[29].Date != "2026-11-07" || defaultView.Rows[29].ComparisonStatus != "missing_actual" {
		t.Fatalf("expected final missing day: %s err=%v", defaultRead.Body, err)
	}

	read := authRequest(t, h, "GET", path+"?start_date=2026-10-18&end_date=2026-10-24", "", cookie, 200)
	var view domain.DailyFlowView
	if err = json.Unmarshal(read.Body.Bytes(), &view); err != nil || len(view.Rows) != 7 || view.Coverage.ActualDays != 2 {
		t.Fatalf("unexpected telemetry view: %s err=%v", read.Body, err)
	}
	before, latest := view.Rows[5], view.Rows[6]
	if before.Date != "2026-10-23" || before.Actual == nil || *before.Actual != 12.35 ||
		latest.Date != "2026-10-24" || latest.Actual == nil || *latest.Actual != 0 || latest.Expected == nil || *latest.Expected != 83.94 {
		t.Fatalf("unexpected MSK previous-day values: %+v %+v", before, latest)
	}
	export := fmt.Sprintf("%s/export?start_date=%s&end_date=%s&dataset_version=%s&view_id=%s", path, view.StartDate, view.EndDate, view.DatasetVersion, view.ViewID)
	file := authRequest(t, h, "GET", export, "", cookie, 200)
	f, err := excelize.OpenReader(bytes.NewReader(file.Body.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	for cell, want := range map[string]string{"A8": "2026-10-24", "B8": "0.00", "C8": "83.94", "D8": "-83.94", "E8": "-100.00"} {
		if got, err := f.GetCellValue("Суточный дебит", cell); err != nil || got != want {
			t.Fatalf("cell %s: got %q want %q err=%v", cell, got, want, err)
		}
	}
	if _, err = pool.Exec(ctx, `UPDATE telemetry_measurement SET values='{"Flowrate for previously day":7}' WHERE well_id='pulse:1' AND measured_at='2026-10-24 21:10:00+00'`); err != nil {
		t.Fatal(err)
	}
	authRequest(t, h, "GET", export, "", cookie, 409)
}
