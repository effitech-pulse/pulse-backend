package service

import (
	"context"
	"fmt"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func analyticsTestCatalog(t *testing.T) domain.AnalyticsCatalog {
	t.Helper()
	c, e := (AnalyticsCatalog{}).Build(context.Background(), domain.AnalyticsAccess{Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func analyticsTestWidget() domain.WidgetDefinition {
	return domain.WidgetDefinition{ID: "e5aeedb4-ce2a-49d7-8f81-bba2dcf2beaa", Kind: "table", Query: domain.AnalyticsQueryDefinition{DatasetID: "wells", Mode: "rows", Columns: []string{"well.id", "well.active"}}}
}
func TestAnalyticsPermissionsAreIndependentOfDefaults(t *testing.T) {
	c := analyticsTestCatalog(t)
	target := domain.AnalyticsTarget{Kind: "field", ID: "well.active"}
	filter := domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{[]byte("true")}}
	for _, cf := range []bool{false, true} {
		for _, cs := range []bool{false, true} {
			w := analyticsTestWidget()
			w.Interactions = []domain.AnalyticsInteraction{{Target: target, CanFilter: cf, CanSort: cs, DefaultFilter: &filter}}
			w.DefaultSort = []domain.AnalyticsSort{{Target: target, Direction: "asc"}}
			p, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c)
			if e != nil || len(p.Query.Where) != 1 || len(p.Sorts) != 1 {
				t.Fatalf("defaults: %v %+v", e, p)
			}
			_, e = ValidateRuntime(w, domain.AnalyticsRuntime{Filters: []domain.AnalyticsRuntimeFilter{{Target: target}}}, c)
			if (e == nil) != cf {
				t.Fatalf("clear filter allowed=%v: %v", cf, e)
			}
			empty := []domain.AnalyticsSort{}
			p, e = ValidateRuntime(w, domain.AnalyticsRuntime{Sorts: &empty}, c)
			if e != nil || len(p.Sorts) != 0 {
				t.Fatalf("clear sorts: %v", e)
			}
			sorts := []domain.AnalyticsSort{{Target: target, Direction: "desc"}}
			_, e = ValidateRuntime(w, domain.AnalyticsRuntime{Sorts: &sorts}, c)
			if (e == nil) != cs {
				t.Fatalf("sort allowed=%v: %v", cs, e)
			}
		}
	}
}
func TestAnalyticsHiddenFieldFilterAndMetricHaving(t *testing.T) {
	c := analyticsTestCatalog(t)
	w := analyticsTestWidget()
	w.Query.Mode = "aggregate"
	w.Query.Columns = nil
	w.Query.Metrics = []domain.AnalyticsMetric{{ID: "well_count", Op: "count_rows"}}
	raw := domain.AnalyticsTarget{Kind: "field", ID: "well.archived"}
	metric := domain.AnalyticsTarget{Kind: "metric", ID: "well_count"}
	w.Interactions = []domain.AnalyticsInteraction{{Target: raw, CanFilter: true}, {Target: metric, CanFilter: true}}
	p, e := ValidateRuntime(w, domain.AnalyticsRuntime{Filters: []domain.AnalyticsRuntimeFilter{{Target: raw, Filter: &domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{[]byte("false")}}}, {Target: metric, Filter: &domain.AnalyticsFilter{Op: "gte", Values: []domain.AnalyticsScalar{[]byte("2")}}}}}, c)
	if e != nil || len(p.Query.Where) != 1 || len(p.Query.Having) != 1 {
		t.Fatalf("where/having: %+v %v", p, e)
	}
}
func TestAnalyticsRejectsForgedTargetsAndInvalidWidgetShapes(t *testing.T) {
	c := analyticsTestCatalog(t)
	for _, tc := range []struct {
		name   string
		change func(*domain.WidgetDefinition)
	}{
		{"injection", func(w *domain.WidgetDefinition) { w.Query.Columns = []string{"well.id; DROP TABLE well"} }},
		{"unknown op", func(w *domain.WidgetDefinition) {
			w.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "sql"}}}
		}},
		{"ID arithmetic", func(w *domain.WidgetDefinition) {
			w.Kind = "kpi"
			w.Query = domain.AnalyticsQueryDefinition{DatasetID: "wells", Mode: "aggregate", Metrics: []domain.AnalyticsMetric{{ID: "id_avg", Op: "avg", FieldID: "well.id"}}}
		}},
		{"line sort", func(w *domain.WidgetDefinition) {
			w.Kind = "line"
			w.DefaultSort = []domain.AnalyticsSort{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Direction: "asc"}}
		}},
		{"hist alias", func(w *domain.WidgetDefinition) {
			w.Kind = "histogram"
			w.Query.Mode = "histogram"
			w.Query.Columns = nil
			w.Query.Histogram = &domain.AnalyticsHistogram{FieldID: "well.id", BinCount: 20}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := analyticsTestWidget()
			tc.change(&w)
			if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
				t.Fatal("accepted invalid definition")
			}
		})
	}
}
func analyticsTelemetryWidget() domain.WidgetDefinition {
	w := analyticsTestWidget()
	w.Query = domain.AnalyticsQueryDefinition{DatasetID: "telemetry", ReadProfile: "local_stored", Mode: "rows", Columns: []string{"channel:c0"}, Where: []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{[]byte(`"9007199254740993"`)}}}, {Target: domain.AnalyticsTarget{Kind: "field", ID: "telemetry.timestamp"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "relative_days", Days: 7}}}}}
	return w
}
func TestAnalyticsTelemetryMandatoryBoundsCannotBeReplaced(t *testing.T) {
	c := analyticsTelemetryCatalog(t)
	w := analyticsTelemetryWidget()
	target := domain.AnalyticsTarget{Kind: "field", ID: "well.id"}
	w.Interactions = []domain.AnalyticsInteraction{{Target: target, CanFilter: true}}
	p, e := ValidateRuntime(w, domain.AnalyticsRuntime{Filters: []domain.AnalyticsRuntimeFilter{{Target: target}}}, c)
	if e != nil || len(p.Query.Where) != 2 {
		t.Fatalf("mandatory bounds removed: %+v %v", p, e)
	}
	w.Query.Where = append(w.Query.Where, w.Query.Where[0])
	if _, e = ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
		t.Fatal("duplicate mandatory well accepted")
	}
}
func TestAnalyticsTelemetryHiddenChannelsCountTowardCap(t *testing.T) {
	c := analyticsTelemetryCatalog(t)
	w := analyticsTelemetryWidget()
	for i := 1; i < 9; i++ {
		w.Interactions = append(w.Interactions, domain.AnalyticsInteraction{Target: domain.AnalyticsTarget{Kind: "field", ID: fmt.Sprintf("channel:c%d", i)}, CanFilter: true})
	}
	if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
		t.Fatal("hidden channels bypassed limit")
	}
}
func TestAnalyticsDashboardValidationAndResponsiveLayouts(t *testing.T) {
	c := analyticsTestCatalog(t)
	w := analyticsTestWidget()
	d := domain.DashboardDefinition{SchemaVersion: 1, Title: "Дашборд", Timezone: "Europe/Moscow", CohortRun: domain.AnalyticsRunRef{Kind: "latest"}, Widgets: []domain.WidgetDefinition{w}, Layouts: domain.AnalyticsLayouts{LG: []domain.AnalyticsGridItem{{WidgetID: w.ID, W: 6, H: 8}}}}
	if e := ValidateDashboard(d, c); e != nil {
		t.Fatalf("missing old breakpoints should normalize: %v", e)
	}
	d.Timezone = "bad/zone"
	if e := ValidateDashboard(d, c); e == nil {
		t.Fatal("invalid timezone")
	}
}
func TestAnalyticsManualCheckIdentityIsOpaqueHex(t *testing.T) {
	c := analyticsTestCatalog(t)
	w := analyticsTestWidget()
	w.Query = domain.AnalyticsQueryDefinition{DatasetID: "manual_checks", Mode: "rows", Columns: []string{"check.id"}, Where: []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "check.created_at"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "relative_days", Days: 30}}}, {Target: domain.AnalyticsTarget{Kind: "field", ID: "check.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{[]byte(`"abcdef0123456789abcdef0123456789"`)}}}}}
	if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e != nil {
		t.Fatalf("actual check identity rejected: %v", e)
	}
}
func TestAnalyticsTimeAndScalarValidation(t *testing.T) {
	c := analyticsTestCatalog(t)
	for _, tc := range []struct {
		name           string
		dataset, field string
		filter         domain.AnalyticsFilter
		valid          bool
	}{
		{name: "calendar date", dataset: "incidents", field: "incident.failure_date", filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01", To: "2026-10-23"}}, valid: true},
		{name: "date rejects timestamp", dataset: "incidents", field: "incident.failure_date", filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01T00:00:00Z", To: "2026-10-23T00:00:00Z"}}},
		{name: "timestamp requires zone", dataset: "manual_checks", field: "check.created_at", filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01T00:00:00", To: "2026-10-23T00:00:00"}}},
		{name: "range limit", dataset: "incidents", field: "incident.failure_date", filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "relative_days", Days: 367}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := analyticsTestWidget()
			w.Query.DatasetID = tc.dataset
			w.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: tc.field}, Filter: tc.filter}}
			_, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c)
			if (e == nil) != tc.valid {
				t.Fatalf("valid=%v: %v", tc.valid, e)
			}
		})
	}
	for _, raw := range []string{`0`, `false`, `null`, `{"sql":"x"}`, `[1]`, `"1" true`, `9007199254740993`} {
		w := analyticsTestWidget()
		w.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{[]byte(raw)}}}}
		if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
			t.Fatalf("invalid ID scalar %s accepted", raw)
		}
	}
}
func TestAnalyticsNewDashboardDefaults(t *testing.T) {
	d := NewAnalyticsDashboard("e5aeedb4-ce2a-49d7-8f81-bba2dcf2beaa")
	if e := ValidateDashboard(d, analyticsTestCatalog(t)); e != nil {
		t.Fatal(e)
	}
	if d.Title != "Новый дашборд" || d.Timezone != "Europe/Moscow" || len(d.Widgets) != 1 || d.Widgets[0].Query.DatasetID != "wells" || len(d.Widgets[0].Query.Where) != 0 || d.Layouts.SM[0].W != 4 {
		t.Fatalf("defaults %+v", d)
	}
}
func TestAnalyticsLineBucketCannotBeFinerThanInput(t *testing.T) {
	c := analyticsTelemetryCatalog(t)
	for i := range c.Datasets {
		if c.Datasets[i].ID == "telemetry" {
			c.Datasets[i].ReadProfiles[0].InputResolution = "day"
		}
	}
	w := analyticsTelemetryWidget()
	w.Kind = "line"
	w.Query.Mode = "aggregate"
	w.Query.Columns = nil
	w.Query.Metrics = []domain.AnalyticsMetric{{ID: "avg_channel", Op: "avg", FieldID: "channel:c0"}}
	w.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "telemetry.timestamp", Bucket: "hour"}}
	if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
		t.Fatal("hour bucket accepted for daily input")
	}
}

func TestAnalyticsSignedStructureIDs(t *testing.T) {
	c := analyticsTestCatalog(t)
	for _, field := range []string{"well.ngdu_id", "well.department_id"} {
		for _, value := range []string{"-900", "0", "9223372036854775807", "-9223372036854775808"} {
			w := analyticsTestWidget()
			target := domain.AnalyticsTarget{Kind: "field", ID: field}
			f := domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{[]byte(fmt.Sprintf("%q", value))}}
			w.Query.Where = []domain.AnalyticsPredicate{{Target: target, Filter: f}}
			if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e != nil {
				t.Fatalf("scalar %s=%s: %v", field, value, e)
			}
			w.Query.Where = nil
			w.Interactions = []domain.AnalyticsInteraction{{Target: target, CanFilter: true, DefaultFilter: &f}}
			if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e != nil {
				t.Fatal("default", e)
			}
			if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{Filters: []domain.AnalyticsRuntimeFilter{{Target: target, Filter: &f}}}, c); e != nil {
				t.Fatal("runtime", e)
			}
		}
	}
	for _, field := range []string{"well.id", "well.ngdu_id", "well.department_id"} {
		for _, value := range []string{"01", "+1", "-0", "-01", "9223372036854775808", "-9223372036854775809"} {
			w := analyticsTestWidget()
			w.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: field}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{[]byte(fmt.Sprintf("%q", value))}}}}
			if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
				t.Fatalf("accepted %s=%s", field, value)
			}
		}
	}
}

func TestAnalyticsIdentityListsRejectDuplicatesAndRunOverflow(t *testing.T) {
	c := analyticsTestCatalog(t)
	for _, field := range []string{"well.id", "well.ngdu_id", "well.department_id"} {
		w := analyticsTestWidget()
		w.Query.Where = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: field}, Filter: domain.AnalyticsFilter{Op: "in", Values: []domain.AnalyticsScalar{[]byte(`"1"`), []byte(`"1"`)}}}}
		if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
			t.Fatal("duplicate ID accepted", field)
		}
	}
	for _, value := range []string{"0", "-900", "9223372036854775808"} {
		d := NewAnalyticsDashboard("e5aeedb4-ce2a-49d7-8f81-bba2dcf2beaa")
		d.CohortRun = domain.AnalyticsRunRef{Kind: "selected", RunID: value}
		if e := ValidateDashboard(d, c); e == nil {
			t.Fatal("invalid run", value)
		}
	}
}
func TestAnalyticsArchiveProfileRejectsLocalOnlyHiddenChannels(t *testing.T) {
	schema, _, _, _, _ := atFixture()
	c, e := (AnalyticsCatalog{Schema: &schema, ArchiveManifest: domain.AnalyticsArchiveManifest, ReadProfiles: []domain.AnalyticsReadProfile{{ID: "archive_overlay", InputResolution: "hour"}}}).Build(context.Background(), domain.AnalyticsAccess{Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	w := analyticsTelemetryWidget()
	w.Query.ReadProfile = "archive_overlay"
	w.Query.Columns = []string{"channel:F_out"}
	w.Interactions = []domain.AnalyticsInteraction{{Target: domain.AnalyticsTarget{Kind: "field", ID: "channel:energy_Input_energy_reactive_total_a"}, CanFilter: true}}
	if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e == nil {
		t.Fatal("unsupported hidden archive channel accepted")
	}
	w.Interactions = nil
	if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e != nil {
		t.Fatal(e)
	}
}
