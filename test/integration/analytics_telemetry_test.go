package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func atIntegrationPlan(well string) domain.AnalyticsPlan {
	p := aqPlan("telemetry", "aggregate")
	p.Query.ReadProfile = "local_stored"
	p.Grain = []string{"well.id", "telemetry.timestamp"}
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "avg", Op: "avg", FieldID: "channel:F_out"}}
	p.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{json.RawMessage(fmt.Sprintf("%q", well))}}}, {Target: domain.AnalyticsTarget{Kind: "field", ID: "telemetry.timestamp"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01T00:00:00Z", To: "2026-10-02T00:00:00Z"}}}}
	return p
}
func atIntegrationSchema() domain.TelemetrySchemaSnapshot {
	return domain.TelemetrySchemaSnapshot{SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Channels: []domain.TelemetryChannel{{Canonical: "F_out", Scale: 1}}}
}
func TestAnalyticsTelemetryOneWellPerWidgetAllowsBoardComparison(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx := context.Background()
	_, e := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) VALUES('pulse:1','2026-10-01','{"F_out":0}','','manual'),('pulse:2','2026-10-01','{"F_out":40}','','manual')`)
	if e != nil {
		t.Fatal(e)
	}
	executor := service.NewAnalyticsTelemetry(postgres.NewAnalyticsTelemetryReader(pool, nil)).WithSchema(atIntegrationSchema())
	pin := domain.AnalyticsExecutionPin{EvaluatedAt: time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)}
	for _, tc := range []struct{ well, want string }{{"1", "0"}, {"2", "40"}} {
		b, e := executor.Execute(ctx, a, atIntegrationPlan(tc.well), pin, domain.AnalyticsQueryPage{})
		if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != tc.want {
			t.Fatal(b, e)
		}
	}
	p := atIntegrationPlan("1")
	p.Query.Where[0].Filter.Op = "in"
	p.Query.Where[0].Filter.Values = append(p.Query.Where[0].Filter.Values, json.RawMessage(`"2"`))
	if _, e = executor.Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{}); e == nil {
		t.Fatal("multiwell accepted")
	}
	a.WellIDs = []int64{2}
	if _, e = executor.Execute(ctx, a, atIntegrationPlan("1"), pin, domain.AnalyticsQueryPage{}); e == nil {
		t.Fatal("scope bypass")
	}
}
func TestAnalyticsTelemetryFullPGPreflightBeforeFiltersAndDedup(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx := context.Background()
	executor := service.NewAnalyticsTelemetry(postgres.NewAnalyticsTelemetryReader(pool, nil)).WithSchema(atIntegrationSchema())
	pin := domain.AnalyticsExecutionPin{EvaluatedAt: time.Date(2026, 10, 23, 0, 0, 0, 0, time.UTC)}
	p := atIntegrationPlan("1")
	_, e := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) SELECT 'pulse:1','2026-10-01'::timestamptz+i*interval '0.5 seconds',jsonb_build_object('F_out',i),'','manual' FROM generate_series(0,99999)i`)
	if e != nil {
		t.Fatal(e)
	}
	b, e := executor.Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{Size: 1})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "49999.5" {
		t.Fatal(b, e)
	}
	_, e = pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) VALUES('pulse:1','2026-10-01 23:59:59','{"F_out":100000}','','manual')`)
	if e != nil {
		t.Fatal(e)
	}
	p.Query.Where = append(p.Query.Where, domain.AnalyticsPredicate{Target: domain.AnalyticsTarget{Kind: "field", ID: "channel:F_out"}, Filter: domain.AnalyticsFilter{Op: "lt", Values: []domain.AnalyticsScalar{json.RawMessage("1")}}})
	b, e = executor.Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{})
	if e == nil || len(b.Rows) != 0 {
		t.Fatal("cap+1 accepted", b, e)
	}
}
func TestAnalyticsTelemetryPGBytesBeforeProjectionAndDedup(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx := context.Background()
	_, e := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) SELECT 'pulse:1','2026-10-01'::timestamptz+i*interval '1 hour',jsonb_build_object('F_out',1,'hidden',repeat('x',1048576)),'','manual' FROM generate_series(0,16)i`)
	if e != nil {
		t.Fatal(e)
	}
	executor := service.NewAnalyticsTelemetry(postgres.NewAnalyticsTelemetryReader(pool, nil)).WithSchema(atIntegrationSchema())
	b, e := executor.Execute(ctx, a, atIntegrationPlan("1"), domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{})
	if e == nil || len(b.Rows) > 0 {
		t.Fatal("huge hidden input accepted", b, e)
	}
}
func TestAnalyticsTelemetryLocalPriorityAndLatestBounds(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx := context.Background()
	_, e := pool.Exec(ctx, `UPDATE well SET unitek_id=42 WHERE id=1;INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) VALUES('42','2026-10-01','{"F_out":100}','','manual'),('pulse:1','2026-10-01','{"F_out":0}','','manual'),('pulse:1','2026-10-01 02:00','{"F_out":40}','','manual')`)
	if e != nil {
		t.Fatal(e)
	}
	executor := service.NewAnalyticsTelemetry(postgres.NewAnalyticsTelemetryReader(pool, nil)).WithSchema(atIntegrationSchema())
	p := atIntegrationPlan("1")
	p.Query.Where[1].Filter.Range = &domain.AnalyticsTimeRange{Kind: "latest_available_days", Days: 1}
	b, e := executor.Execute(ctx, a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "20" || b.Meta.InputCount != 2 {
		t.Fatal(b, e)
	}
}

type atArchiveFixture struct {
	set domain.AnalyticsTelemetryInputSet
	err error
}

func (f atArchiveFixture) Bounds(context.Context, string) (domain.TelemetryBounds, error) {
	return domain.TelemetryBounds{}, f.err
}
func (f atArchiveFixture) ReadComplete(context.Context, domain.AnalyticsArchiveInput) (domain.AnalyticsTelemetryInputSet, error) {
	return f.set, f.err
}
func TestAnalyticsTelemetryArchiveFailureHasNoLocalFallback(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx := context.Background()
	_, e := pool.Exec(ctx, `UPDATE well SET unitek_id=42 WHERE id=1;INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) VALUES('pulse:1','2026-10-01','{"F_out":0}','','manual')`)
	if e != nil {
		t.Fatal(e)
	}
	p := atIntegrationPlan("1")
	p.Query.ReadProfile = "archive_overlay"
	pin := domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}
	for _, source := range []atArchiveFixture{{err: domain.NewError(domain.Unavailable, "synthetic unavailable")}, {set: domain.AnalyticsTelemetryInputSet{Complete: false}}, {set: domain.AnalyticsTelemetryInputSet{Complete: true, CandidateCount: 100000}}, {set: domain.AnalyticsTelemetryInputSet{Complete: true, InputBytes: 16 << 20}}, {set: domain.AnalyticsTelemetryInputSet{Complete: true, ArchiveBytes: 8<<20 + 1}}} {
		b, e := service.NewAnalyticsTelemetry(postgres.NewAnalyticsTelemetryReader(pool, source)).WithSchema(atIntegrationSchema()).Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{})
		if e == nil || len(b.Rows) > 0 {
			t.Fatal("partial fallback accepted", b, e)
		}
	}
}
func TestAnalyticsTelemetryPGDeadlineIncludesAcquisition(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b, e := service.NewAnalyticsTelemetry(postgres.NewAnalyticsTelemetryReader(pool, nil)).WithSchema(atIntegrationSchema()).Execute(ctx, a, atIntegrationPlan("1"), domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{})
	if e == nil || len(b.Rows) > 0 {
		t.Fatal("cancelled source accepted", b, e)
	}
}
func TestAnalyticsTelemetryMetadataBudgetBeforeTransfer(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx := context.Background()
	_, e := pool.Exec(ctx, `UPDATE well SET responsible=repeat('x',17*1024*1024) WHERE id=1`)
	if e != nil {
		t.Fatal(e)
	}
	in := domain.AnalyticsTelemetryInput{WellID: 1, Profile: "local_stored", EvaluatedAt: time.Now(), Range: domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01T00:00:00Z", To: "2026-10-02T00:00:00Z"}}
	out, e := postgres.NewAnalyticsTelemetryReader(pool, nil).ReadComplete(ctx, a, in)
	var problem *domain.Error
	if !errors.As(e, &problem) || problem.Kind != domain.Invalid || problem.Message != "incomplete_source" {
		t.Fatalf("metadata budget expected incomplete_source; bytes=%d err=%v", out.InputBytes, e)
	}
	if len(out.WellFields) != 0 {
		t.Fatal("partial metadata returned")
	}
}
func TestAnalyticsTelemetryMetadataCountedOnce(t *testing.T) {
	pool, _, a := aqFixture(t)
	ctx := context.Background()
	_, e := pool.Exec(ctx, `UPDATE well SET responsible=repeat('x',4096) WHERE id=1;INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id) SELECT 'pulse:1','2026-10-01'::timestamptz+i*interval '1 second','{"F_out":0}'::jsonb,'','manual' FROM generate_series(0,99)i`)
	if e != nil {
		t.Fatal(e)
	}
	out, e := postgres.NewAnalyticsTelemetryReader(pool, nil).ReadComplete(ctx, a, domain.AnalyticsTelemetryInput{WellID: 1, Profile: "local_stored", EvaluatedAt: time.Now(), Range: domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01T00:00:00Z", To: "2026-10-02T00:00:00Z"}})
	if e != nil || len(out.Points) != 100 || out.InputBytes < 4096 || out.InputBytes > 32768 {
		t.Fatalf("singleton metadata accounting bytes=%d points=%d err=%v", out.InputBytes, len(out.Points), e)
	}
}
