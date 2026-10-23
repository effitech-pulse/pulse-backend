package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

func aqFixture(t *testing.T) (*pgxpool.Pool, *postgres.AnalyticsQueryStore, domain.AnalyticsAccess) {
	t.Helper()
	p := testDB(t)
	_, e := p.Exec(context.Background(), `INSERT INTO ngdu(id,name) OVERRIDING SYSTEM VALUE VALUES(-900,'Visible'),(0,'Zero'),(1,'Hidden');INSERT INTO department(id,name) OVERRIDING SYSTEM VALUE VALUES(-900,'Visible'),(0,'Zero'),(1,'Hidden');INSERT INTO well(id,ngdu,department,active,well_number) OVERRIDING SYSTEM VALUE VALUES(1,-900,-900,false,'A'),(2,0,0,true,NULL),(3,1,1,true,'C'),(9007199254740993,-900,-900,true,'A')`)
	if e != nil {
		t.Fatal(e)
	}
	a := domain.AnalyticsAccess{Enabled: true, CanRead: true, CanQuery: true, CanPreview: true, CanCreate: true, Principal: domain.Principal{Role: "admin"}}
	return p, postgres.NewAnalyticsQueryStore(p), a
}
func aqPlan(dataset, mode string, columns ...string) domain.AnalyticsPlan {
	return domain.AnalyticsPlan{Kind: "table", Timezone: "Europe/Moscow", Query: domain.AnalyticsQueryDefinition{DatasetID: dataset, Mode: mode, Columns: columns}, Grain: []string{"well.id"}}
}
func aqRun(t *testing.T, s *postgres.AnalyticsQueryStore, a domain.AnalyticsAccess, p domain.AnalyticsPlan, size int, after *domain.AnalyticsKeyset) domain.AnalyticsQueryBatch {
	t.Helper()
	b, e := s.Execute(context.Background(), a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Date(2026, 10, 23, 12, 0, 0, 0, time.UTC)}, domain.AnalyticsQueryPage{Size: size, After: after})
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func TestAnalyticsScopeBeforeAggregationAndPagination(t *testing.T) {
	_, s, a := aqFixture(t)
	p := aqPlan("wells", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	b := aqRun(t, s, a, p, 50, nil)
	if string(b.Rows[0][0]) != "4" {
		t.Fatal(b)
	}
	a.WellIDs = []int64{}
	b = aqRun(t, s, a, p, 50, nil)
	if string(b.Rows[0][0]) != "0" {
		t.Fatal(b)
	}
	a.WellIDs = []int64{1, 2, 3}
	a.Principal.Role = "technologist"
	a.Scope = domain.AccessScope{Funds: []string{"operational"}, NGDUs: ptr([]int64{-900})}
	b = aqRun(t, s, a, p, 50, nil)
	if string(b.Rows[0][0]) != "1" {
		t.Fatal(b)
	}
	p = aqPlan("wells", "rows", "well.id", "well.active")
	b = aqRun(t, s, a, p, 1, nil)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != `"1"` || string(b.Rows[0][1]) != "false" || b.NextKey != nil {
		t.Fatal(b)
	}
	a.CanEdit = true
	opt, e := s.Options(context.Background(), a, domain.AnalyticsOptionsQuery{Kind: "field", DatasetID: "incidents", FieldID: "well.ngdu_id"}, domain.AnalyticsOptionsPage{Limit: 20})
	if e != nil || len(opt.Items) != 1 || opt.Items[0].Value != "-900" {
		t.Fatal(opt, e)
	}
	_, e = s.Options(context.Background(), a, domain.AnalyticsOptionsQuery{Kind: "field", DatasetID: "wells", FieldID: "well.id", Values: []string{"1", "3"}}, domain.AnalyticsOptionsPage{Limit: 20})
	analyticsKind(t, e, domain.Missing)
}
func TestAnalyticsSQLWhereHavingAndStableKeys(t *testing.T) {
	_, s, a := aqFixture(t)
	p := aqPlan("wells", "rows", "well.id", "well.number")
	p.Sorts = []domain.AnalyticsSort{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.number"}, Direction: "asc"}}
	var ids []string
	var key *domain.AnalyticsKeyset
	for range 4 {
		b := aqRun(t, s, a, p, 1, key)
		if len(b.Rows) != 1 {
			t.Fatal(b)
		}
		ids = append(ids, string(b.Rows[0][0]))
		key = b.NextKey
	}
	if fmt.Sprint(ids) != `["1" "9007199254740993" "3" "2"]` {
		t.Fatal(ids)
	}
	p = aqPlan("wells", "aggregate")
	p.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "well.ngdu_id"}}
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	p.Query.Having = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "metric", ID: "n"}, Filter: domain.AnalyticsFilter{Op: "gt", Values: []domain.AnalyticsScalar{json.RawMessage("1")}}}}
	b := aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != `"-900"` || string(b.Rows[0][1]) != "2" {
		t.Fatal(b)
	}
}
func TestAnalyticsDateAndRelativeTimeSemantics(t *testing.T) {
	db, s, a := aqFixture(t)
	_, e := db.Exec(context.Background(), `INSERT INTO incident(well_id,failure_type,failure_date,created_at) VALUES(1,'a','2026-10-22','2026-10-22 21:30:00'),(1,'b','2026-10-23','2026-10-23 00:30:00')`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("incidents", "rows", "incident.failure_date")
	p.Grain = []string{"incident.id"}
	p.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "incident.failure_date"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-22", To: "2026-10-23"}}}}
	b := aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != `"2026-10-22"` {
		t.Fatal(b)
	}
	p.Query.Where[0].Filter.Range = &domain.AnalyticsTimeRange{Kind: "relative_days", Days: 1}
	b = aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != `"2026-10-23"` {
		t.Fatal(b)
	}
	p.Query.Mode = "aggregate"
	p.Query.Columns = nil
	p.Query.Where = nil
	p.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "incident.created_at", Bucket: "day"}}
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	b = aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != `"2026-10-22T21:00:00.000000Z"` || string(b.Rows[0][1]) != "2" {
		t.Fatal(b)
	}
}
func TestAnalyticsSQLBudgetsRejectBeforeAggregate(t *testing.T) {
	db, s, a := aqFixture(t)
	_, e := db.Exec(context.Background(), `INSERT INTO well(id,ngdu,department,active) OVERRIDING SYSTEM VALUE SELECT g,-900,-900,true FROM generate_series(10,100010) g`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("wells", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	p.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.active"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{json.RawMessage("false")}}}}
	b, e := s.Execute(context.Background(), a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{Size: 50})
	if e == nil || len(b.Rows) > 0 {
		t.Fatal("partial or accepted oversized input", b, e)
	}
	analyticsKind(t, e, domain.Invalid)
}

func aqSnapshot(t *testing.T, p *pgxpool.Pool, id int64, outcomes string) {
	t.Helper()
	_, e := p.Exec(context.Background(), `INSERT INTO ml_run(id,status,trigger,profile,cohort_version) OVERRIDING SYSTEM VALUE VALUES($1,'done','manual','cohort','aq-test')`, id)
	if e != nil {
		t.Fatal(e)
	}
	_, e = p.Exec(context.Background(), `INSERT INTO ml_run_snapshot(run_id,snapshot_id,format_version,cohort_version,as_of,provenance_status,output_sha256,snapshot) VALUES($1,$2,1,'aq-test','2026-10-23T09:00:00Z','complete',repeat('a',64),$3::jsonb)`, id, fmt.Sprintf("aq-%d", id), `{"outcomes":`+outcomes+`}`)
	if e != nil {
		t.Fatal(e)
	}
}
func TestAnalyticsImmutableCohortPinAndNullableChecks(t *testing.T) {
	db, s, a := aqFixture(t)
	ctx := context.Background()
	a.CohortVersion = "aq-test"
	a.WellIDs = []int64{1, 2}
	_, e := db.Exec(ctx, `INSERT INTO app_cohort(version,manifest_sha256) VALUES('aq-test',repeat('a',64));INSERT INTO manual_check(id,well_id,request_id,start_at,end_at,created_at,input_sha256,points_count,resolution,result) VALUES(repeat('a',32),1,'a','2026-10-20','2026-10-21','2026-10-22',repeat('a',64),10,'hour','{"verdict":"insufficient","n_windows":0,"latest_risk":0,"peak_risk":0}'),(repeat('b',32),2,'b','2026-10-20','2026-10-21','2026-10-22',repeat('a',64),10,'hour','{"verdict":"norm","n_windows":2,"latest_risk":0,"peak_risk":0}')`)
	if e != nil {
		t.Fatal(e)
	}
	aqSnapshot(t, db, 100, `[{"app_well_id":1,"status":"error","reason_code":"input_error","result":null,"metadata":{"well_number":"historical"}},{"app_well_id":2,"status":"scored","reason_code":"ok","result":{"verdict":"norm","n_windows":2,"latest_risk":0,"peak_risk":0}}]`)
	aqSnapshot(t, db, 101, `[{"app_well_id":3,"status":"error","reason_code":"hidden","result":null}]`)
	pin, e := s.ResolveExecution(ctx, a, domain.AnalyticsRunRef{Kind: "latest"}, "7")
	if e != nil || pin.CohortRunID == nil || *pin.CohortRunID != "100" || pin.DefinitionRevision != "7" {
		t.Fatal(pin, e)
	}
	aqSnapshot(t, db, 102, `[{"app_well_id":1,"status":"insufficient","reason_code":"new","result":null}]`)
	p := aqPlan("cohort_outcomes", "rows", "well.id", "cohort.run_id", "cohort.latest_risk", "cohort.status", "well.number")
	p.Grain = []string{"cohort.run_id", "well.id"}
	b, e := s.Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{Size: 50})
	if e != nil || len(b.Rows) != 2 || string(b.Rows[0][1]) != `"100"` || string(b.Rows[0][2]) != "null" || string(b.Rows[1][2]) != "0" || string(b.Rows[0][4]) != `"A"` {
		t.Fatal(b, e)
	}
	if b.Meta.CohortAsOf == nil || b.Meta.DefinitionRevision == nil || *b.Meta.DefinitionRevision != "7" {
		t.Fatal(b.Meta)
	}
	p = aqPlan("manual_checks", "rows", "check.id", "check.latest_risk", "check.verdict")
	p.Grain = []string{"check.id"}
	b = aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 2 || string(b.Rows[0][1]) != "null" || string(b.Rows[1][1]) != "0" {
		t.Fatal(b)
	}
	p.Kind = "histogram"
	p.Query.Mode = "histogram"
	p.Query.Columns = nil
	p.Query.Histogram = &domain.AnalyticsHistogram{FieldID: "check.latest_risk", BinCount: 20}
	h := aqRun(t, s, a, p, 50, nil)
	if h.Meta.NullCount != 1 || h.Meta.ValidCount != 1 || len(h.Rows) != 1 {
		t.Fatal("risk histogram counts", h)
	}
	options, e := s.Options(ctx, a, domain.AnalyticsOptionsQuery{Kind: "cohort_run"}, domain.AnalyticsOptionsPage{Limit: 20})
	if e != nil || len(options.Items) != 2 || options.Items[0].Value != "102" || options.Items[1].Value != "100" {
		t.Fatal(options, e)
	}
	_, e = s.ResolveExecution(ctx, a, domain.AnalyticsRunRef{Kind: "selected", RunID: "101"}, "")
	analyticsKind(t, e, domain.Missing)
	_, e = s.Options(ctx, a, domain.AnalyticsOptionsQuery{Kind: "cohort_run", Values: []string{"100", "101"}}, domain.AnalyticsOptionsPage{Limit: 20})
	analyticsKind(t, e, domain.Missing)
}
func TestAnalyticsHistogramFullSQLInputAndScopedNulls(t *testing.T) {
	db, s, a := aqFixture(t)
	_, e := db.Exec(context.Background(), `INSERT INTO incident(well_id,failure_type,failure_date,days_before) SELECT 1,'a','2026-10-23',g FROM generate_series(0,999) g;INSERT INTO incident(well_id,failure_type,failure_date,days_before) VALUES(3,'hidden','2026-10-23',1000000)`)
	if e != nil {
		t.Fatal(e)
	}
	a.WellIDs = []int64{1}
	p := aqPlan("incidents", "histogram")
	p.Kind = "histogram"
	p.Query.Histogram = &domain.AnalyticsHistogram{FieldID: "incident.days_before", BinCount: 20}
	b := aqRun(t, s, a, p, 50, nil)
	var total int
	for _, r := range b.Rows {
		var n int
		_ = json.Unmarshal(r[2], &n)
		total += n
	}
	if total != 1000 || len(b.Rows) != 20 || string(b.Rows[19][1]) != "999" {
		t.Fatal(total, b)
	}
	a.WellIDs = []int64{}
	b = aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 0 || b.Meta.ValidCount != 0 {
		t.Fatal(b)
	}
}

func TestAnalyticsTypedResultIncompatibleAndInputBytes(t *testing.T) {
	db, s, a := aqFixture(t)
	ctx := context.Background()
	_, e := db.Exec(ctx, `INSERT INTO manual_check(id,well_id,request_id,start_at,end_at,created_at,input_sha256,points_count,resolution,result) VALUES(repeat('a',32),1,'a','2026-10-20','2026-10-21','2026-10-22',repeat('a',64),10,'hour','{"verdict":"norm","n_windows":2,"latest_risk":"malformed","peak_risk":0}'),(repeat('b',32),2,'b','2026-10-20','2026-10-21','2026-10-22',repeat('a',64),10,'hour','{"verdict":"future_unknown","n_windows":2,"latest_risk":0,"peak_risk":0}')`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("manual_checks", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "avg", Op: "avg", FieldID: "check.latest_risk"}}
	b := aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != "null" || b.Meta.ValidCount != 0 || b.Meta.NullCount != 2 || len(b.Meta.Warnings) < 2 {
		t.Fatal(b)
	}
	p.Query.Metrics = append(p.Query.Metrics, domain.AnalyticsMetric{ID: "peak_avg", Op: "avg", FieldID: "check.peak_risk"})
	b = aqRun(t, s, a, p, 50, nil)
	if !slices.Contains(b.Meta.Warnings, "risk_quality:check.peak_risk:valid=1:null=1") {
		t.Fatal("missing second risk quality", b.Meta)
	}
	_, e = db.Exec(ctx, `UPDATE well SET responsible=repeat('x',17*1024*1024) WHERE id=1`)
	if e != nil {
		t.Fatal(e)
	}
	p = aqPlan("wells", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	_, e = s.Execute(ctx, a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{Size: 50})
	analyticsKind(t, e, domain.Invalid)
}
func TestAnalyticsCalendarWeekMonthAndDescendingNullKeys(t *testing.T) {
	db, s, a := aqFixture(t)
	ctx := context.Background()
	_, e := db.Exec(ctx, `INSERT INTO incident(well_id,failure_type,failure_date,created_at) VALUES(1,'sun','2026-11-01','2026-11-01 20:59:59'),(1,'mon','2026-11-02','2026-11-01 21:00:00'),(1,'oct','2026-10-31','2026-10-31 20:59:59')`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("incidents", "aggregate")
	p.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "incident.created_at", Bucket: "week"}}
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	b := aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 2 || string(b.Rows[0][0]) != `"2026-10-25T21:00:00.000000Z"` || string(b.Rows[0][1]) != "2" || string(b.Rows[1][1]) != "1" {
		t.Fatal(b)
	}
	p.Query.GroupBy[0].Bucket = "month"
	b = aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 2 || string(b.Rows[0][0]) != `"2026-09-30T21:00:00.000000Z"` || string(b.Rows[1][0]) != `"2026-10-31T21:00:00.000000Z"` {
		t.Fatal(b)
	}
	p = aqPlan("wells", "rows", "well.id", "well.number")
	p.Sorts = []domain.AnalyticsSort{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.number"}, Direction: "desc"}}
	b = aqRun(t, s, a, p, 3, nil)
	if len(b.Rows) != 3 || string(b.Rows[0][0]) != `"3"` || b.NextKey == nil {
		t.Fatal(b)
	}
	b = aqRun(t, s, a, p, 3, b.NextKey)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != `"2"` || b.NextKey != nil {
		t.Fatal(b)
	}
}
func TestAnalyticsSQLResultAndOutputBudgets(t *testing.T) {
	db, s, a := aqFixture(t)
	ctx := context.Background()
	_, e := db.Exec(ctx, `INSERT INTO well(id,ngdu,department,active,well_number) OVERRIDING SYSTEM VALUE SELECT g,-900,-900,true,g::text FROM generate_series(10,2100) g`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("wells", "aggregate")
	p.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "well.id"}}
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	_, e = s.Execute(ctx, a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{Size: 50})
	analyticsKind(t, e, domain.Invalid)
	p.Kind = "category_bar"
	a.WellIDs = make([]int64, 101)
	for i := range a.WellIDs {
		a.WellIDs[i] = int64(10 + i)
	}
	_, e = s.Execute(ctx, a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{Size: 50})
	analyticsKind(t, e, domain.Invalid)
	a.WellIDs = []int64{1}
	_, e = db.Exec(ctx, `UPDATE well SET responsible=repeat('x',3*1024*1024) WHERE id=1`)
	if e != nil {
		t.Fatal(e)
	}
	p = aqPlan("wells", "rows", "well.id", "well.responsible")
	b, e := s.Execute(ctx, a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{Size: 50})
	if len(b.Rows) != 0 {
		t.Fatal("partial output", b)
	}
	analyticsKind(t, e, domain.Invalid)
}

func TestAnalyticsCandidateCapIgnoresAdditionalTimeFilters(t *testing.T) {
	db, s, a := aqFixture(t)
	ctx := context.Background()
	_, e := db.Exec(ctx, `INSERT INTO incident(well_id,failure_type,failure_date,created_at) SELECT 1,'a','2026-10-23','2026-10-01' FROM generate_series(1,100001)`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("incidents", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	p.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "incident.failure_date"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01", To: "2026-11-01"}}}, {Target: domain.AnalyticsTarget{Kind: "field", ID: "incident.created_at"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-23T00:00:00Z", To: "2026-10-24T00:00:00Z"}}}}
	b, e := s.Execute(ctx, a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{Size: 50})
	if len(b.Rows) != 0 {
		t.Fatal("partial", b)
	}
	analyticsKind(t, e, domain.Invalid)
}

func TestAnalyticsSynthetic1700AndExactCandidateCap(t *testing.T) {
	db, s, a := aqFixture(t)
	ctx := context.Background()
	_, e := db.Exec(ctx, `INSERT INTO well(id,ngdu,department,active) OVERRIDING SYSTEM VALUE SELECT g,-900,-900,true FROM generate_series(10,1705) g`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("wells", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	start := time.Now()
	b := aqRun(t, s, a, p, 50, nil)
	t.Logf("1700 wells aggregate: %s", time.Since(start))
	if string(b.Rows[0][0]) != "1700" {
		t.Fatal(b)
	}
	_, e = db.Exec(ctx, `INSERT INTO incident(well_id,failure_type,failure_date,created_at,days_before) SELECT 1,'a','2026-10-23','2026-10-23',g%1000 FROM generate_series(1,100000) g`)
	if e != nil {
		t.Fatal(e)
	}
	p = aqPlan("incidents", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	p.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "incident.failure_date"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01", To: "2026-11-01"}}}}
	start = time.Now()
	b = aqRun(t, s, a, p, 50, nil)
	t.Logf("100000 candidates count: %s", time.Since(start))
	if string(b.Rows[0][0]) != "100000" || b.Meta.InputCount != 100000 {
		t.Fatal(b)
	}
	p.Kind = "histogram"
	p.Query.Mode = "histogram"
	p.Query.Metrics = nil
	p.Query.Histogram = &domain.AnalyticsHistogram{FieldID: "incident.days_before", BinCount: 20}
	start = time.Now()
	b = aqRun(t, s, a, p, 50, nil)
	t.Logf("100000 candidates histogram: %s", time.Since(start))
	var total int
	for _, r := range b.Rows {
		var n int
		_ = json.Unmarshal(r[2], &n)
		total += n
	}
	if total != 100000 || b.Meta.ValidCount != 100000 {
		t.Fatal(total, b.Meta)
	}
	_, e = db.Exec(ctx, `INSERT INTO manual_check(id,well_id,request_id,start_at,end_at,created_at,input_sha256,points_count,resolution,result) SELECT lpad(to_hex(id),32,'0'),id,id::text,'2026-10-01','2026-10-02','2026-10-23',repeat('a',64),10,'hour','{"verdict":"norm","n_windows":2,"latest_risk":0,"peak_risk":0}'::jsonb FROM well; INSERT INTO app_cohort(version,manifest_sha256)VALUES('aq-test',repeat('a',64));INSERT INTO ml_run(id,status,trigger,profile,cohort_version) OVERRIDING SYSTEM VALUE VALUES(100,'done','manual','cohort','aq-test'); INSERT INTO ml_run_snapshot(run_id,snapshot_id,format_version,cohort_version,as_of,provenance_status,output_sha256,snapshot) SELECT 100,'aq-perf',1,'aq-test','2026-10-23','complete',repeat('a',64),jsonb_build_object('outcomes',jsonb_agg(jsonb_build_object('app_well_id',id,'status','scored','reason_code','ok','result',jsonb_build_object('verdict','norm','n_windows',2,'latest_risk',0,'peak_risk',0)))) FROM (SELECT id FROM well ORDER BY id LIMIT 100) w`)
	if e != nil {
		t.Fatal(e)
	}
	checks := aqPlan("manual_checks", "aggregate")
	checks.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	b = aqRun(t, s, a, checks, 50, nil)
	if string(b.Rows[0][0]) != "1700" {
		t.Fatal(b)
	}
	ca := a
	ca.CohortVersion = "aq-test"
	pin, e := s.ResolveExecution(ctx, ca, domain.AnalyticsRunRef{Kind: "latest"}, "")
	if e != nil {
		t.Fatal(e)
	}
	outcomes := aqPlan("cohort_outcomes", "aggregate")
	outcomes.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	b, e = s.Execute(ctx, ca, outcomes, pin, domain.AnalyticsQueryPage{Size: 50})
	if e != nil || string(b.Rows[0][0]) != "100" {
		t.Fatal(b, e)
	}
	explain := []string{
		`EXPLAIN (ANALYZE,BUFFERS) SELECT count(*) FROM well w LEFT JOIN ngdu n ON n.id=w.ngdu LEFT JOIN department d ON d.id=w.department`,
		`EXPLAIN (ANALYZE,BUFFERS) SELECT count(*) FROM incident i JOIN well w ON w.id=i.well_id WHERE i.failure_date>='2026-10-01'::date AND i.failure_date<'2026-11-01'::date`,
		`EXPLAIN (ANALYZE,BUFFERS) SELECT c.id FROM manual_check c JOIN well w ON w.id=c.well_id WHERE c.created_at>='2026-10-01'::timestamptz AND c.created_at<'2026-11-01'::timestamptz ORDER BY c.created_at,c.id LIMIT 51`,
	}
	explain = append(explain, `EXPLAIN (ANALYZE,BUFFERS) SELECT count(*) FROM ml_run_snapshot s CROSS JOIN LATERAL jsonb_array_elements(s.snapshot->'outcomes') o(value) JOIN well w ON o.value->>'app_well_id'=w.id::text WHERE s.run_id=100 AND s.cohort_version='aq-test' AND s.format_version=1`)
	for _, query := range explain {
		rows, e := db.Query(ctx, query)
		if e != nil {
			t.Fatal(e)
		}
		for rows.Next() {
			var line string
			if e = rows.Scan(&line); e != nil {
				t.Fatal(e)
			}
			t.Log(line)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			t.Fatal(e)
		}
	}
	_, e = db.Exec(ctx, `INSERT INTO incident(well_id,failure_type,failure_date,days_before)VALUES(1,'a','2026-10-23',1)`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.Execute(ctx, a, p, domain.AnalyticsExecutionPin{EvaluatedAt: time.Now()}, domain.AnalyticsQueryPage{Size: 50})
	analyticsKind(t, e, domain.Invalid)
}
func TestAnalyticsScopedOptionsNumericPagesAndBatch(t *testing.T) {
	_, s, a := aqFixture(t)
	ctx := context.Background()
	q := domain.AnalyticsOptionsQuery{Kind: "field", DatasetID: "telemetry", FieldID: "well.ngdu_id"}
	b, e := s.Options(ctx, a, q, domain.AnalyticsOptionsPage{Limit: 1})
	if e != nil || len(b.Items) != 1 || b.Items[0].Value != "-900" || b.NextKey == nil {
		t.Fatal(b, e)
	}
	b, e = s.Options(ctx, a, q, domain.AnalyticsOptionsPage{Limit: 1, After: b.NextKey})
	if e != nil || len(b.Items) != 1 || b.Items[0].Value != "0" || b.NextKey == nil {
		t.Fatal(b, e)
	}
	q.Values = []string{"-900", "0"}
	b, e = s.Options(ctx, a, q, domain.AnalyticsOptionsPage{Limit: 1})
	if e != nil || len(b.Items) != 2 || b.Items[1].Value != "0" || b.NextKey != nil {
		t.Fatal(b, e)
	}
	a.WellIDs = []int64{}
	q.Values = nil
	b, e = s.Options(ctx, a, q, domain.AnalyticsOptionsPage{Limit: 20})
	if e != nil || len(b.Items) != 0 {
		t.Fatal(b, e)
	}
	a.WellIDs = nil
	q.FieldID = "well.id"
	q.Search = "A"
	b, e = s.Options(ctx, a, q, domain.AnalyticsOptionsPage{Limit: 20})
	if e != nil || len(b.Items) != 2 || b.Items[1].Value != "9007199254740993" {
		t.Fatal(b, e)
	}
}

func TestAnalyticsUnsafeIntegerAggregatesRemainDecimalStrings(t *testing.T) {
	db, s, a := aqFixture(t)
	_, e := db.Exec(context.Background(), `INSERT INTO manual_check(id,well_id,request_id,start_at,end_at,created_at,input_sha256,points_count,resolution,result) SELECT lpad(to_hex(g),32,'0'),1,g::text,'2026-10-01','2026-10-02','2026-10-23',repeat('a',64),10,'hour','{"verdict":"norm","n_windows":999999999999999,"latest_risk":0,"peak_risk":0}'::jsonb FROM generate_series(1,10) g`)
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("manual_checks", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "windows_sum", Op: "sum", FieldID: "check.n_windows"}}
	b := aqRun(t, s, a, p, 50, nil)
	if len(b.Rows) != 1 || string(b.Rows[0][0]) != `"9999999999999990"` || b.Columns[0].WireEncoding != "decimal_string" {
		t.Fatal(b)
	}
}

func TestReviewEmptyCohortLatest(t *testing.T) {
	_, s, a := aqFixture(t)
	a.CohortVersion = "no-snapshot"
	a.WellIDs = []int64{1}
	ctx := context.Background()
	pin, e := s.ResolveExecution(ctx, a, domain.AnalyticsRunRef{Kind: "latest"}, "1")
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("cohort_outcomes", "rows", "well.id", "cohort.latest_risk")
	p.Grain = []string{"cohort.run_id", "well.id"}
	b, e := s.Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{Size: 50})
	if e != nil {
		t.Fatalf("expected empty successful result without a saved snapshot: %v", e)
	}
	if len(b.Rows) != 0 {
		t.Fatal(b)
	}
}

type reviewPostMutationStore struct {
	service.AnalyticsBoardStore
	after func()
}

func (s reviewPostMutationStore) Mutate(ctx context.Context, a domain.AnalyticsAccess, m domain.AnalyticsMutation) (domain.AnalyticsMutationReceipt, error) {
	out, e := s.AnalyticsBoardStore.Mutate(ctx, a, m)
	if e == nil {
		s.after()
	}
	return out, e
}
func TestReviewRealMutationSelectorRecheck(t *testing.T) {
	db, qs, _ := aqFixture(t)
	ac := analyticsAccess(t, db)
	ac.CanQuery = true
	ac.CanPreview = true
	id := *ac.OwnerAccountID
	principal := domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Role: "technologist", Scope: domain.AccessScope{Funds: []string{"operational"}, NGDUs: ptr([]int64{-900})}}
	ctx := service.WithAnalyticsIdentity(context.Background(), func(context.Context) (domain.Principal, error) { return principal, nil })
	st := reviewPostMutationStore{AnalyticsBoardStore: postgres.NewAnalyticsBoardStore(db), after: func() {
		if _, e := db.Exec(context.Background(), "UPDATE well SET ngdu=1 WHERE id=1"); e != nil {
			t.Fatal(e)
		}
	}}
	tok, _ := service.NewAnalyticsTokens([]byte("12345678901234567890123456789012"))
	app := service.NewAnalyticsBoards(st, qs, service.AnalyticsCatalog{}, service.AnalyticsPolicy{Enabled: true}, tok)
	def := service.NewAnalyticsDashboard("f324ce3b-14d1-4c55-b87a-15438a181201")
	def.Widgets[0].Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{json.RawMessage(`"1"`)}}}}
	for range 2 {
		if _, e := db.Exec(ctx, "UPDATE well SET ngdu=-900 WHERE id=1"); e != nil {
			t.Fatal(e)
		}
		receipt, e := app.Create(ctx, domain.AnalyticsCreateRequest{RequestID: "f324ce3b-14d1-4c55-b87a-15438a181202", Definition: def})
		var problem *domain.Error
		if !errors.As(e, &problem) || problem.Kind != "scope_changed" || receipt.BoardID != "" {
			t.Fatalf("create/replay receipt escaped reauthorization: %v", e)
		}
	}
}

type reviewDeadlineArchive struct{}

func (reviewDeadlineArchive) Bounds(context.Context, string) (domain.TelemetryBounds, error) {
	return domain.TelemetryBounds{}, nil
}
func (reviewDeadlineArchive) ReadComplete(ctx context.Context, _ domain.AnalyticsArchiveInput) (domain.AnalyticsTelemetryInputSet, error) {
	<-ctx.Done()
	return domain.AnalyticsTelemetryInputSet{Complete: true}, nil
}
func TestReviewArchivePostDecodeDeadline(t *testing.T) {
	db, _, a := aqFixture(t)
	ctx := context.Background()
	if _, e := db.Exec(ctx, "UPDATE well SET unitek_id=42 WHERE id=1"); e != nil {
		t.Fatal(e)
	}
	reader := postgres.NewAnalyticsTelemetryReader(db, reviewDeadlineArchive{})
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	start := time.Now()
	out, e := reader.ReadComplete(ctx, a, domain.AnalyticsTelemetryInput{WellID: 1, Profile: "archive_overlay", Timezone: "Europe/Moscow", EvaluatedAt: time.Now().UTC(), Range: domain.AnalyticsTimeRange{Kind: "absolute", From: from.Format(time.RFC3339), To: from.Add(time.Hour).Format(time.RFC3339)}})
	if !errors.Is(e, context.DeadlineExceeded) || out.Complete || len(out.Points) > 0 {
		t.Fatalf("complete archive accepted after shared 8s context expired: elapsed=%s complete=%v", time.Since(start), out.Complete)
	}
}

type reviewLateBoundsArchive struct{ readCalled *bool }

func (a reviewLateBoundsArchive) Bounds(ctx context.Context, _ string) (domain.TelemetryBounds, error) {
	<-ctx.Done()
	end := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	return domain.TelemetryBounds{Start: &end, End: &end}, nil
}
func (a reviewLateBoundsArchive) ReadComplete(context.Context, domain.AnalyticsArchiveInput) (domain.AnalyticsTelemetryInputSet, error) {
	*a.readCalled = true
	return domain.AnalyticsTelemetryInputSet{Complete: true}, nil
}
func TestReviewArchiveLateBoundsCannotStartRead(t *testing.T) {
	db, _, a := aqFixture(t)
	if _, e := db.Exec(context.Background(), "UPDATE well SET unitek_id=42 WHERE id=1"); e != nil {
		t.Fatal(e)
	}
	called := false
	reader := postgres.NewAnalyticsTelemetryReader(db, reviewLateBoundsArchive{&called})
	out, e := reader.ReadComplete(context.Background(), a, domain.AnalyticsTelemetryInput{WellID: 1, Profile: "archive_overlay", EvaluatedAt: time.Now(), Range: domain.AnalyticsTimeRange{Kind: "latest_available_days", Days: 1}})
	if !errors.Is(e, context.DeadlineExceeded) || out.Complete || called {
		t.Fatalf("late bounds accepted complete=%v read=%v err=%v", out.Complete, called, e)
	}
}
func TestReviewEmptyCohortMetricsAndSelectedMissing(t *testing.T) {
	_, s, a := aqFixture(t)
	a.CohortVersion = "no-snapshot"
	ctx := context.Background()
	pin, e := s.ResolveExecution(ctx, a, domain.AnalyticsRunRef{Kind: "latest"}, "1")
	if e != nil {
		t.Fatal(e)
	}
	p := aqPlan("cohort_outcomes", "aggregate")
	p.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}, {ID: "lo", Op: "min", FieldID: "cohort.latest_risk"}, {ID: "hi", Op: "max", FieldID: "cohort.latest_risk"}, {ID: "avg", Op: "avg", FieldID: "cohort.latest_risk"}}
	b, e := s.Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "0" || string(b.Rows[0][1]) != "null" || string(b.Rows[0][2]) != "null" || string(b.Rows[0][3]) != "null" || b.Meta.CohortRunID != nil || len(b.Columns) != 4 {
		t.Fatal(b, e)
	}
	if _, e = s.ResolveExecution(ctx, a, domain.AnalyticsRunRef{Kind: "selected", RunID: "999"}, "1"); e == nil {
		t.Fatal("unavailable selected run accepted")
	}
}
