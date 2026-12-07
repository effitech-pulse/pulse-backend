package integration

import (
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestSourceMeasurementCollisionPreservesMergedAndReplay(t *testing.T) {
	p, r, s, ctx, _ := sourceFieldsFixture(t)
	sources := make([]domain.TelemetrySource, 2)
	for i := range sources {
		source, e := s.Save(ctx, "", domain.SourceInput{TelemetrySource: domain.TelemetrySource{Name: "Collision", Kind: "json_push", WellIdentity: "pulse", WellField: "w", TimeField: "t", IntervalSeconds: 5, Mappings: []domain.Mapping{{Field: "n", Parameter: "load", Unit: "%", Scale: 1, ReportField: &domain.SourceFieldOptions{Name: "Нагрузка", Type: "number", Purpose: "measurement", ColumnEnabled: true}}}}})
		if e != nil {
			t.Fatal(e)
		}
		sources[i], e = s.Status(ctx, source.ID, "running")
		if e != nil {
			t.Fatal(e)
		}
	}
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	for i, source := range sources {
		out, e := s.Ingest(ctx, source.ID, []map[string]any{{"w": "1", "t": at, "n": float64(10 + i)}})
		if e != nil || out.Accepted != 1-i || out.Duplicates != i {
			t.Fatal("legacy counters changed", out, e)
		}
	}
	assertValue := func(source string, want float64) {
		t.Helper()
		out, e := r.TelemetryFromSource(ctx, "pulse:1", source, at, at)
		if e != nil || len(out.Points) != 1 {
			t.Fatal(out, e)
		}
		value := out.Points[0].Values["load"]
		if value == nil || *value != want {
			t.Fatal("wrong source value", source, out)
		}
	}
	assertValue("", 10)
	assertValue(sources[0].ID, 10)
	assertValue(sources[1].ID, 11)
	// Replays, including changed duplicates, keep the first observation per source.
	for _, source := range sources {
		out, e := s.Ingest(ctx, source.ID, []map[string]any{{"w": "1", "t": at, "n": 99.}})
		if e != nil || out.Accepted != 0 || out.Duplicates != 1 {
			t.Fatal(out, e)
		}
	}
	assertValue(sources[0].ID, 10)
	assertValue(sources[1].ID, 11)
	var count int
	if e := p.QueryRow(ctx, `SELECT count(*)FROM telemetry_source_collision`).Scan(&count); e != nil || count != 1 {
		t.Fatal("same-source retry created extra collision", count, e)
	}
	// The losing source is published history too: changing its physical mapping
	// would reinterpret the captured report and must require a new key.
	sources[1].Mappings[0].Scale = 2
	if _, e := s.Save(ctx, sources[1].ID, domain.SourceInput{TelemetrySource: sources[1]}); e == nil {
		t.Fatal("collision history did not protect published mapping")
	}
}
