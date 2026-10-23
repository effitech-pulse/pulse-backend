package service

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type analyticsTelemetryFixture struct {
	set domain.AnalyticsTelemetryInputSet
	err error
}

func (f analyticsTelemetryFixture) ReadComplete(context.Context, domain.AnalyticsAccess, domain.AnalyticsTelemetryInput) (domain.AnalyticsTelemetryInputSet, error) {
	return f.set, f.err
}
func atFloat(n float64) *float64 { return &n }
func atFixture() (domain.TelemetrySchemaSnapshot, domain.AnalyticsPlan, domain.AnalyticsAccess, domain.AnalyticsExecutionPin, domain.AnalyticsTelemetryInputSet) {
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	schema := domain.TelemetrySchemaSnapshot{SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", Channels: []domain.TelemetryChannel{{Canonical: "F_out", Scale: 0.1}, {Canonical: "R_izol", Scale: 1, Missing: "9999"}, {Canonical: "energy_Input_energy_reactive_total_a", Scale: 1, Missing: "9999;999.9"}, {Canonical: "set_pressure", Scale: 1, IsSet: true}}}
	plan := domain.AnalyticsPlan{Kind: "table", Query: domain.AnalyticsQueryDefinition{DatasetID: "telemetry", ReadProfile: "local_stored", Mode: "aggregate", Metrics: []domain.AnalyticsMetric{{ID: "avg", Op: "avg", FieldID: "channel:F_out"}}, Where: []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{json.RawMessage(`"1"`)}}}, {Target: domain.AnalyticsTarget{Kind: "field", ID: "telemetry.timestamp"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: from.Format(time.RFC3339), To: from.Add(24 * time.Hour).Format(time.RFC3339)}}}}}, Grain: []string{"well.id", "telemetry.timestamp"}}
	access := domain.AnalyticsAccess{Enabled: true, CanRead: true, CanQuery: true, Principal: domain.Principal{Role: "admin"}}
	pin := domain.AnalyticsExecutionPin{EvaluatedAt: from.Add(48 * time.Hour)}
	set := domain.AnalyticsTelemetryInputSet{Complete: true, From: from, To: from.Add(24 * time.Hour), WellFields: map[string]domain.AnalyticsScalar{"well.id": json.RawMessage(`"1"`)}, Points: []domain.AnalyticsTelemetryPoint{{Measurement: domain.Measurement{WellID: "pulse:1", Timestamp: from, Values: map[string]*float64{"F_out": atFloat(0)}}, Source: "pulse", Units: "engineering"}, {Measurement: domain.Measurement{WellID: "pulse:1", Timestamp: from.Add(time.Hour), Values: map[string]*float64{"F_out": atFloat(40)}}, Source: "pulse", Units: "engineering"}}}
	return schema, plan, access, pin, set
}
func TestAnalyticsTelemetryRejectsIncompleteBeforeAggregation(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	for _, name := range []string{"truncated", "candidate", "bytes", "archive_bytes"} {
		t.Run(name, func(t *testing.T) {
			bad := set
			switch name {
			case "truncated":
				bad.Complete = false
			case "candidate":
				bad.CandidateCount = 100001
			case "bytes":
				bad.InputBytes = 16<<20 + 1
			case "archive_bytes":
				bad.ArchiveBytes = 8<<20 + 1
			}
			b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: bad}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{Size: 1})
			if e == nil || len(b.Rows) != 0 {
				t.Fatalf("partial aggregate accepted: %+v %v", b, e)
			}
		})
	}
}
func TestAnalyticsTelemetryMarkersScaleAndMissing(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	p.Query.Metrics = append(p.Query.Metrics, domain.AnalyticsMetric{ID: "r", Op: "avg", FieldID: "channel:R_izol"}, domain.AnalyticsMetric{ID: "e", Op: "avg", FieldID: "channel:energy_Input_energy_reactive_total_a"})
	set.Points[0].Values["R_izol"] = atFloat(9999)
	set.Points[1].Values["R_izol"] = nil
	set.Points[0].Values["energy_Input_energy_reactive_total_a"] = atFloat(999.9)
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{Size: 1})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "20" || string(b.Rows[0][1]) != "null" || string(b.Rows[0][2]) != "null" {
		t.Fatalf("normalization: %+v %v", b, e)
	}
	if b.Meta.Channels[1].MarkerCount != 1 || b.Meta.Channels[1].NullCount != 1 || b.Meta.Channels[2].AbsentCount != 1 {
		t.Fatal(b.Meta)
	}
	p.Query.Metrics[0].FieldID = "channel:set_pressure"
	if _, e = NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{}); e == nil {
		t.Fatal("setpoint accepted")
	}
}
func TestAnalyticsTelemetryFullAggregatesAndHistogram(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	set.Points = nil
	for i := range 1001 {
		set.Points = append(set.Points, domain.AnalyticsTelemetryPoint{Measurement: domain.Measurement{Timestamp: set.From.Add(time.Duration(i) * time.Second), Values: map[string]*float64{"F_out": atFloat(float64(i))}}, Source: "pulse", Units: "engineering"})
	}
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{Size: 1})
	if e != nil || string(b.Rows[0][0]) != "500" {
		t.Fatal(b, e)
	}
	p.Kind = "histogram"
	p.Query.Mode = "rows"
	p.Query.Metrics = nil
	p.Query.Histogram = &domain.AnalyticsHistogram{FieldID: "channel:F_out", BinCount: 2}
	b, e = NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{Size: 1})
	if e != nil || len(b.Rows) != 2 || string(b.Rows[0][2]) != "500" || string(b.Rows[1][2]) != "501" {
		t.Fatal(b, e)
	}
}
func TestAnalyticsArchiveRightEdgeAndWholePointOverride(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	p.Query.ReadProfile = "archive_overlay"
	p.Query.Mode = "rows"
	p.Query.Metrics = nil
	p.Query.Columns = []string{"telemetry.timestamp", "channel:F_out", "channel:R_izol"}
	set.Points = nil
	for _, v := range []struct {
		hour   int
		source string
		values map[string]*float64
	}{{-1, "archive", map[string]*float64{"F_out": atFloat(100)}}, {0, "archive", map[string]*float64{"F_out": atFloat(100), "R_izol": atFloat(10)}}, {0, "legacy", map[string]*float64{"F_out": atFloat(20), "R_izol": atFloat(20)}}, {0, "pulse", map[string]*float64{"F_out": atFloat(0)}}, {2, "archive", map[string]*float64{"F_out": nil}}, {24, "archive", map[string]*float64{"F_out": atFloat(100)}}} {
		set.Points = append(set.Points, domain.AnalyticsTelemetryPoint{Measurement: domain.Measurement{Timestamp: set.From.Add(time.Duration(v.hour) * time.Hour), Values: v.values}, Source: v.source, Units: "engineering"})
	}
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 2 || string(b.Rows[0][1]) != "0" || string(b.Rows[0][2]) != "null" || string(b.Rows[1][1]) != "null" || b.Meta.AggregationBasis != "mixed_samples" || b.Meta.Channels[1].AbsentCount != 2 {
		t.Fatal(b, e)
	}
}
func TestAnalyticsTelemetryHiddenReferencesAndCancelledInput(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	for i := range 8 {
		id := fmt.Sprintf("extra%d", i)
		schema.Channels = append(schema.Channels, domain.TelemetryChannel{Canonical: id, Scale: 1})
		p.Query.Where = append(p.Query.Where, domain.AnalyticsPredicate{Target: domain.AnalyticsTarget{ID: "channel:" + id}, Filter: domain.AnalyticsFilter{Op: "is_null"}})
	}
	if _, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{}); e == nil {
		t.Fatal("hidden channels bypass cap")
	}
	schema, p, a, pin, set = atFixture()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(ctx, a, p, pin, domain.AnalyticsQueryPage{})
	if e == nil || len(b.Rows) != 0 {
		t.Fatal("cancelled aggregate")
	}
}
func TestAnalyticsTelemetryRawScaleAndEngineeringSentinel(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	schema.Channels[0].Missing = "9999"
	set.Points[0].Units = "raw"
	set.Points[0].Values["F_out"] = atFloat(9999)
	set.Points[1].Values["F_out"] = atFloat(9999)
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || string(b.Rows[0][0]) != "9999" || b.Meta.MarkerCount != 1 {
		t.Fatal(b, e)
	}
}
func TestAnalyticsTelemetryUnknownAliasFailsClosed(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	schema.Channels[0].Aliases = []string{"4x010D F_out"}
	delete(set.Points[0].Values, "F_out")
	set.Points[0].Values["4x010D F_out"] = atFloat(100)
	if _, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{}); e == nil {
		t.Fatal("ambiguous stored alias accepted")
	}
}
func TestAnalyticsTelemetryTypedPaginationAndBuckets(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	p.Query.Mode = "rows"
	p.Query.Metrics = nil
	p.Query.Columns = []string{"telemetry.timestamp", "channel:F_out", "well.active"}
	set.WellFields["well.active"] = json.RawMessage("false")
	set.Points[1].Timestamp = set.From.Add(time.Nanosecond)
	p.Sorts = []domain.AnalyticsSort{{Target: domain.AnalyticsTarget{ID: "telemetry.timestamp"}, Direction: "asc"}}
	engine := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema)
	b, e := engine.Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{Size: 1})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][1]) != "0" || string(b.Rows[0][2]) != "false" || b.NextKey == nil {
		t.Fatal(b, e)
	}
	b, e = engine.Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{Size: 1, After: b.NextKey})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][1]) != "40" || b.NextKey != nil {
		t.Fatal(b, e)
	}
}
func TestAnalyticsTelemetryRuntimeNarrowsMandatoryBounds(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	p.Query.Where = append(p.Query.Where, domain.AnalyticsPredicate{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Filter: domain.AnalyticsFilter{Op: "eq", Values: []domain.AnalyticsScalar{json.RawMessage(`"1"`)}}}, domain.AnalyticsPredicate{Target: domain.AnalyticsTarget{Kind: "field", ID: "telemetry.timestamp"}, Filter: domain.AnalyticsFilter{Op: "range", Range: &domain.AnalyticsTimeRange{Kind: "absolute", From: "2026-10-01T01:00:00Z", To: "2026-10-01T02:00:00Z"}}})
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "40" {
		t.Fatal(b, e)
	}
	p.Query.Where[len(p.Query.Where)-2].Filter.Values = []domain.AnalyticsScalar{json.RawMessage(`"2"`)}
	b, e = NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "null" {
		t.Fatal("runtime widened mandatory well", b, e)
	}
}
func TestAnalyticsTelemetryGroupHavingBucketsAndNullsLast(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	p.Timezone = "Europe/Moscow"
	p.Kind = "line"
	p.Query.GroupBy = []domain.AnalyticsDimension{{FieldID: "telemetry.timestamp", Bucket: "day"}}
	p.Query.Having = []domain.AnalyticsPredicate{{Target: domain.AnalyticsTarget{Kind: "metric", ID: "avg"}, Filter: domain.AnalyticsFilter{Op: "gt", Values: []domain.AnalyticsScalar{json.RawMessage("10")}}}}
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != `"2026-09-30T21:00:00Z"` || string(b.Rows[0][1]) != "20" {
		t.Fatal(b, e)
	}
	p.Query.Mode = "rows"
	p.Kind = "table"
	p.Query.GroupBy = nil
	p.Query.Having = nil
	p.Query.Metrics = nil
	p.Query.Columns = []string{"channel:F_out"}
	set.Points[0].Values["F_out"] = nil
	p.Sorts = []domain.AnalyticsSort{{Target: domain.AnalyticsTarget{ID: "channel:F_out"}, Direction: "desc"}}
	b, e = NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 2 || string(b.Rows[0][0]) != "40" || string(b.Rows[1][0]) != "null" {
		t.Fatal(b, e)
	}
}
func TestAnalyticsTelemetryAcceptsAuthoritativeDigest(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	schema.SHA256 = "sha256:" + schema.SHA256
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "20" {
		t.Fatal(b, e)
	}
	schema.SHA256 = "sha256:invalid"
	if _, e = NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, p, pin, domain.AnalyticsQueryPage{}); e == nil {
		t.Fatal("invalid digest accepted")
	}
}
func TestAnalyticsTelemetryCountRowsRetainsHiddenChannelReferences(t *testing.T) {
	schema, p, a, pin, set := atFixture()
	catalog, e := (AnalyticsCatalog{Schema: &schema, ReadProfiles: []domain.AnalyticsReadProfile{{ID: "local_stored", InputResolution: "sample"}}}).Build(context.Background(), a)
	if e != nil {
		t.Fatal(e)
	}
	w := analyticsTestWidget()
	w.Kind = "kpi"
	w.Query = p.Query
	w.Query.Metrics = []domain.AnalyticsMetric{{ID: "n", Op: "count_rows"}}
	w.Interactions = []domain.AnalyticsInteraction{{Target: domain.AnalyticsTarget{Kind: "field", ID: "channel:F_out"}, CanFilter: true}}
	plan, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, catalog)
	if e != nil {
		t.Fatal("valid channel reference rejected", e)
	}
	b, e := NewAnalyticsTelemetry(analyticsTelemetryFixture{set: set}).WithSchema(schema).Execute(context.Background(), a, plan, pin, domain.AnalyticsQueryPage{})
	if e != nil || len(b.Rows) != 1 || string(b.Rows[0][0]) != "2" || len(b.Meta.Channels) != 1 {
		t.Fatal(b, e)
	}
}
func TestAnalyticsTelemetryReferencesAreStableAndCursorBound(t *testing.T) {
	schema, p, a, _, _ := atFixture()
	catalog, e := (AnalyticsCatalog{Schema: &schema, ReadProfiles: []domain.AnalyticsReadProfile{{ID: "local_stored", InputResolution: "sample"}}}).Build(context.Background(), a)
	if e != nil {
		t.Fatal(e)
	}
	w := analyticsTestWidget()
	w.Query = p.Query
	w.Query.Mode = "rows"
	w.Query.Metrics = nil
	w.Query.Columns = []string{"channel:F_out"}
	w.Interactions = []domain.AnalyticsInteraction{{Target: domain.AnalyticsTarget{Kind: "field", ID: "channel:R_izol"}, CanFilter: true}, {Target: domain.AnalyticsTarget{Kind: "field", ID: "channel:F_out"}, CanFilter: true}}
	first, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, catalog)
	if e != nil {
		t.Fatal(e)
	}
	if fmt.Sprint(first.TelemetryChannels) != "[F_out R_izol]" {
		t.Fatal(first.TelemetryChannels)
	}
	w.Interactions[0], w.Interactions[1] = w.Interactions[1], w.Interactions[0]
	second, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, catalog)
	if e != nil || analyticsDigest(first) != analyticsDigest(second) {
		t.Fatal("unstable channel order", e)
	}
	tokens, e := NewAnalyticsTokens([]byte("12345678901234567890123456789012"))
	if e != nil {
		t.Fatal(e)
	}
	binding := domain.AnalyticsCursorBinding{QueryDigest: analyticsDigest(first), ExpiresAt: time.Now().Add(time.Minute)}
	token, e := tokens.EncodeQueryCursor(domain.AnalyticsKeyset{}, binding)
	if e != nil {
		t.Fatal(e)
	}
	w.Interactions = w.Interactions[:1]
	changed, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, catalog)
	if e != nil {
		t.Fatal(e)
	}
	binding.QueryDigest = analyticsDigest(changed)
	if _, e = tokens.DecodeQueryCursor(token, binding, time.Now()); e == nil {
		t.Fatal("cursor reused after hidden channel change")
	}
}
