package service

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func analyticsTelemetryCatalog(t *testing.T) domain.AnalyticsCatalog {
	t.Helper()
	s := domain.TelemetrySchemaSnapshot{SHA256: strings.Repeat("a", 64)}
	for i := 0; i < 9; i++ {
		s.Channels = append(s.Channels, domain.TelemetryChannel{Canonical: fmt.Sprintf("c%d", i), Scale: 1})
	}
	s.Channels = append(s.Channels, domain.TelemetryChannel{Canonical: "set_pressure", IsSet: true, Scale: 1})
	c, e := (AnalyticsCatalog{Schema: &s, ReadProfiles: []domain.AnalyticsReadProfile{{ID: "local_stored", InputResolution: "sample"}}}).Build(context.Background(), domain.AnalyticsAccess{Enabled: true})
	if e != nil {
		t.Fatal(e)
	}
	return c
}
func TestAnalyticsCatalogDoesNotExposePrivateOrUnavailableFields(t *testing.T) {
	c := analyticsTestCatalog(t)
	if len(c.Datasets) != 5 {
		t.Fatalf("datasets: %d", len(c.Datasets))
	}
	raw, _ := json.Marshal(c)
	for _, word := range []string{"credentials", "endpoint", "q1_", "truth", "filename", "oilfield", "pump_type", "well.depth", "unitek", "armits"} {
		if strings.Contains(string(raw), word) {
			t.Fatalf("leaked %s", word)
		}
	}
	for _, d := range c.Datasets {
		if len(d.Fields) < 9 {
			t.Fatalf("empty dataset %s", d.ID)
		}
		if d.ID == "telemetry" && (d.Availability != "unavailable" || len(d.ReadProfiles) != 0) {
			t.Fatal("missing schema must fail closed")
		}
	}
	tc := analyticsTelemetryCatalog(t)
	b, _ := json.Marshal(tc)
	if strings.Contains(string(b), "channel:set_pressure") {
		t.Fatal("setpoint exposed")
	}
}
func TestAnalyticsOptionsRespectScopeAndDoNotExposeGlobalValues(t *testing.T) {
	c := analyticsTestCatalog(t)
	dataset, field := "wells", "well.id"
	r, e := ValidateAnalyticsOptions(domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field}, c)
	if e != nil || r.Limit != 20 {
		t.Fatalf("default options: %+v %v", r, e)
	}
	for _, tc := range []struct {
		name string
		req  domain.AnalyticsOptionRequest
	}{
		{"unknown kind", domain.AnalyticsOptionRequest{Kind: "sql"}},
		{"private field", domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: ptr("well.unitek_id")}},
		{"run search", domain.AnalyticsOptionRequest{Kind: "cohort_run", Search: ptr("")}},
		{"unavailable run", domain.AnalyticsOptionRequest{Kind: "cohort_run"}},
		{"global values", domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Values: ptr([]string{})}},
		{"duplicate values", domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Values: ptr([]string{"1", "1"})}},
		{"mixed batch search", domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Values: ptr([]string{"1"}), Search: ptr("1")}},
		{"unsafe ID", domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Values: ptr([]string{"9223372036854775808"})}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, e := ValidateAnalyticsOptions(tc.req, c); e == nil {
				t.Fatal("invalid options accepted")
			}
		})
	}
	// Scope and missing/hidden label lookup belong to the future scoped batch reader;
	// descriptors contain no global values, labels, counts or physical source IDs.
}
func TestAnalyticsCatalogLimitsAndCapabilities(t *testing.T) {
	c := analyticsTestCatalog(t)
	l := c.Limits
	if l.DefinitionBytes != 262144 || l.CandidateRows != 100000 || l.InputBytes != 16777216 || l.OutputBytes != 2097152 || l.ArchiveBytes != 8388608 || l.QueryTimeout != 10*time.Second || l.PGTimeout != 3*time.Second || l.ArchiveTimeout != 8*time.Second || l.LockTimeout != 500*time.Millisecond || l.ActorConcurrency != 4 || l.ProcessConcurrency != 8 || l.PageDefault != 50 || l.PageMax != 500 || l.BoardPageDefault != 20 || l.BoardPageMax != 100 {
		t.Fatalf("wrong budgets %+v", l)
	}
	for _, ds := range c.Datasets {
		for _, f := range ds.Fields {
			if f.Type == "id" && slices.Contains(f.AllowedAggregations, "avg") {
				t.Fatal("ID arithmetic")
			}
			if strings.Contains(f.ID, "risk") && slices.Contains(f.AllowedAggregations, "sum") {
				t.Fatal("sum risk")
			}
		}
	}
}

func TestAnalyticsOptionsSignedStructureIDs(t *testing.T) {
	c := analyticsTestCatalog(t)
	dataset := "wells"
	for _, field := range []string{"well.ngdu_id", "well.department_id"} {
		values := []string{"-900", "0"}
		if _, e := ValidateAnalyticsOptions(domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Values: &values}, c); e != nil {
			t.Fatal(field, e)
		}
		for _, v := range [][]string{{"-0"}, {"01"}, {"+1"}, {"-900", "-900"}, {"9223372036854775808"}} {
			if _, e := ValidateAnalyticsOptions(domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Values: &v}, c); e == nil {
				t.Fatal("accepted", v)
			}
		}
	}
	field := "well.id"
	for _, v := range [][]string{{"0"}, {"-900"}} {
		if _, e := ValidateAnalyticsOptions(domain.AnalyticsOptionRequest{Kind: "field", DatasetID: &dataset, FieldID: &field, Values: &v}, c); e == nil {
			t.Fatal("accepted well", v)
		}
	}
}
func TestAnalyticsTelemetryCatalogFailsClosed(t *testing.T) {
	schema, _, _, _, _ := atFixture()
	access := domain.AnalyticsAccess{Enabled: true}
	for _, pin := range []string{"", "unknown"} {
		catalog, e := (AnalyticsCatalog{Schema: &schema, ArchiveManifest: pin, ReadProfiles: []domain.AnalyticsReadProfile{{ID: "local_stored", InputResolution: "sample"}, {ID: "archive_overlay", InputResolution: "hour"}}}).Build(context.Background(), access)
		if e != nil {
			t.Fatal(e)
		}
		for _, ds := range catalog.Datasets {
			if ds.ID == "telemetry" {
				if ds.Availability != "available" || len(ds.ReadProfiles) != 1 || ds.ReadProfiles[0].ID != "local_stored" {
					t.Fatalf("unverified %s archive exposed: %+v", pin, ds)
				}
			}
		}
	}
}
