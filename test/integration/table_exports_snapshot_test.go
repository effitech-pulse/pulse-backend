package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestTableExportsPinnedCohortRun(t *testing.T) {
	ctx := legacyResearchFixtureContext()
	pool := testDB(t)
	r := postgres.New(pool)
	for i := 0; i < 100; i++ {
		u := int64(-900000 - i)
		if _, e := r.CreateWell(ctx, domain.Well{UnitekID: &u, FundType: "presentation", NGDU: -900, Department: -900, Active: true}); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := r.CaptureCohort(ctx, "export-v1"); e != nil {
		t.Fatal(e)
	}
	_, members, e := r.CohortMembers(ctx, "export-v1")
	if e != nil {
		t.Fatal(e)
	}
	var ids []int64
	for i, risk := range []float64{.9, .1} {
		var id int64
		if e := pool.QueryRow(ctx, `INSERT INTO ml_run(status,trigger,profile,cohort_version,started_at,finished_at)VALUES('done','export-fixture','cohort','export-v1',now(),now())RETURNING id`).Scan(&id); e != nil {
			t.Fatal(e)
		}
		ids = append(ids, id)
		sid := fmt.Sprintf("export-snapshot-%d", i)
		asof := time.Date(2026, 10, 20+i, 0, 0, 0, 0, time.UTC)
		snapshot := domain.CohortSnapshot{Profile: "cohort", CohortVersion: "export-v1", RunID: &id, SnapshotID: &sid, AsOf: &asof, ProvenanceStatus: "partial", OutcomeCompleteness: "complete"}
		verdict := "alert"
		if i == 1 {
			verdict = "norm"
		}
		for _, w := range members {
			snapshot.Outcomes = append(snapshot.Outcomes, domain.CohortOutcome{AppWellID: w.ID, Metadata: w, Status: "scored", ReasonCode: "scored", Result: &domain.UploadResult{Verdict: verdict, LatestRisk: risk, Timeline: []domain.TimelinePoint{{WindowEnd: "2026-10-01T00:00:00Z", Risk: risk}}}})
		}
		snapshot.Recount()
		raw, e := json.Marshal(snapshot)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = pool.Exec(ctx, `INSERT INTO ml_run_snapshot(run_id,snapshot_id,format_version,cohort_version,as_of,provenance_status,output_sha256,snapshot)VALUES($1,$2,1,'export-v1',$3,'partial',repeat('a',64),$4)`, id, sid, asof, raw); e != nil {
			t.Fatal(e)
		}
		if verdict == "alert" {
			for _, w := range members {
				if _, e = pool.Exec(ctx, `INSERT INTO ml_alert(run_id,app_well_id,risk,status)VALUES($1,$2,$3,'new')`, id, w.ID, risk); e != nil {
					t.Fatal(e)
				}
			}
		}

	}
	actor := rbacReadUser(t, pool, "exporter", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "wells.export", "risks.read", "risks.export", "cohort.runs.read", "runs.read", "runs.export")
	if _, e = pool.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	scope, e := service.NewFundScope(ctx, r, "export-v1")
	if e != nil {
		t.Fatal(e)
	}
	catalog := service.NewCatalog(r).WithScope(scope)
	ml := service.NewML(r, r, nil, service.RunOptions{Profile: "cohort", CohortVersion: "export-v1"}).WithCohort(scope, nil, r)
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: catalog, ML: ml}, spreadsheet.TableExportEncoder{})
	file, e := exports.Export(exportPrincipal(t, r, actor), domain.TableExportRequest{ReportKey: "alerts", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"well", "model", "processing", "reason"}, Context: domain.TableExportContext{RunID: &ids[0]}, Query: domain.TableQuery{Version: 1}})
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 101 || rows[1][1] != "Тревога\nРиск 90.0%" || rows[1][2] != "Новая" {
		t.Fatalf("wrong pinned source: %d %v", len(rows), rows[1])
	}
	file, e = exports.Export(exportPrincipal(t, r, actor), domain.TableExportRequest{ReportKey: "calculation-runs", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"id", "state", "result"}, Query: domain.TableQuery{Version: 1}})
	if e != nil {
		t.Fatal(e)
	}
	rows = exportCSVRows(t, file)
	if len(rows) != 3 || !strings.Contains(rows[1][2], "100 скважин с оценкой") {
		t.Fatalf("run scoped counters: %v", rows)
	}
}
func TestTableExportsTelemetryFullPeriodBeyondChartCap(t *testing.T) {
	pool := testDB(t)
	ctx := domain.WithSystemPrincipal(context.Background())
	r := postgres.New(pool)
	eventsWell(t, pool, 11, 0)
	if _, e := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) SELECT 'pulse:11','2026-10-01T00:00:00Z'::timestamptz+i*interval '1 second',jsonb_build_object('F_out',i%2,'R_izol',CASE WHEN i=1 THEN 9999 ELSE 10 END),'good','export-fixture' FROM generate_series(1,11001) i`); e != nil {
		t.Fatal(e)
	}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Integrations: service.NewIntegrations(r, nil, nil)}, spreadsheet.TableExportEncoder{})
	well := int64(11)
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "telemetry", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"timestamp", "parameter:F_out", "parameter:R_izol", "quality"}, Context: domain.TableExportContext{WellID: &well, Start: &start, End: &end, Channels: []string{"F_out", "R_izol"}}, Query: domain.TableQuery{Version: 1}})
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 11002 || rows[1][2] != "" || rows[1][3] != "Пропуски" || rows[2][1] != "0" {
		t.Fatalf("period full/markers/zero: %d first=%v second=%v", len(rows), rows[1], rows[2])
	}
}

func TestTableExportsTelemetryFiltersBeforeLimit(t *testing.T) {
	pool := testDB(t)
	ctx := domain.WithSystemPrincipal(context.Background())
	r := postgres.New(pool)
	eventsWell(t, pool, 11, 0)
	if _, e := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) SELECT 'pulse:11','2026-10-01T00:00:00Z'::timestamptz+i*interval '1 second',jsonb_build_object('F_out',i%2),'good','export-fixture' FROM generate_series(1,60001) i`); e != nil {
		t.Fatal(e)
	}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Integrations: service.NewIntegrations(r, nil, nil)}, spreadsheet.TableExportEncoder{})
	well := int64(11)
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "telemetry", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"timestamp", "parameter:F_out"}, Context: domain.TableExportContext{WellID: &well, Start: &start, End: &end, Channels: []string{"F_out"}}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "F_out", Op: "range", From: json.RawMessage(`0`), To: json.RawMessage(`0`)}}}})
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 30001 {
		t.Fatalf("filtered source: %d", len(rows))
	}
}

type exportArchiveFixture struct {
	points    []domain.Measurement
	truncated bool
}

func (a exportArchiveFixture) Read(context.Context, string, time.Time, time.Time) (domain.TelemetryResult, error) {
	return domain.TelemetryResult{Points: a.points, Truncated: a.truncated}, nil
}
func (a exportArchiveFixture) Bounds(context.Context, string) (domain.TelemetryBounds, error) {
	return domain.TelemetryBounds{}, nil
}
func TestTableExportsTelemetryArchiveFiltersBeforeLimit(t *testing.T) {
	pool := testDB(t)
	ctx := domain.WithSystemPrincipal(context.Background())
	r := postgres.New(pool)
	eventsWell(t, pool, 11, 0)
	if _, e := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) SELECT 'pulse:11','2026-10-01T00:00:00Z'::timestamptz+i*interval '1 second',jsonb_build_object('F_out',i%2),'good','export-fixture' FROM generate_series(1,60001) i`); e != nil {
		t.Fatal(e)
	}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Integrations: service.NewIntegrations(r, nil, nil).WithArchive(exportArchiveFixture{})}, spreadsheet.TableExportEncoder{})
	well := int64(11)
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "telemetry", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"timestamp", "parameter:F_out"}, Context: domain.TableExportContext{WellID: &well, Start: &start, End: &end, Channels: []string{"F_out"}}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "F_out", Op: "range", From: json.RawMessage(`0`), To: json.RawMessage(`0`)}}}})
	if e != nil {
		t.Fatal(e)
	}
	if rows := exportCSVRows(t, file); len(rows) != 30001 {
		t.Fatalf("complete remote + local query: %d", len(rows))
	}
}
func TestTableExportsTelemetryArchivePriorityBeforeFilter(t *testing.T) {
	pool := testDB(t)
	ctx := domain.WithSystemPrincipal(context.Background())
	r := postgres.New(pool)
	eventsWell(t, pool, 11, 0)
	if _, e := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES('pulse:11','2026-10-01T00:00:01Z','{"F_out":0}','good','fixture'),('11','2026-10-01T00:00:01Z','{"F_out":1}','good','fixture')`); e != nil {
		t.Fatal(e)
	}
	well := int64(11)
	start := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(24 * time.Hour)
	one := 1.0
	archive := exportArchiveFixture{points: []domain.Measurement{{WellID: "11", Timestamp: start.Add(time.Second), Values: map[string]*float64{"F_out": &one}}, {WellID: "11", Timestamp: start.Add(2 * time.Second), Values: map[string]*float64{"F_out": &one}}}}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Integrations: service.NewIntegrations(r, nil, nil).WithArchive(archive)}, spreadsheet.TableExportEncoder{})
	file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "telemetry", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"timestamp", "parameter:F_out"}, Context: domain.TableExportContext{WellID: &well, Start: &start, End: &end, Channels: []string{"F_out"}}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "F_out", Op: "range", From: json.RawMessage(`1`), To: json.RawMessage(`1`)}}}})
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 2 || !strings.HasSuffix(rows[1][0], "03:00:02") {
		t.Fatalf("collision priority before filter: %v", rows)
	}
}
