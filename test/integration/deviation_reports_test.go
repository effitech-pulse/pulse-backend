package integration

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestDeviationReportHistoryAndConfiguration(t *testing.T) {
	r, ctx, pool := operatingFixtureDB(t)
	if _, e := pool.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}'; INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['telemetry.read','integrations.read','integrations.update'])k WHERE name='operating-test'`); e != nil {
		t.Fatal(e)
	}
	auth, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	principal, _ := domain.CurrentPrincipal(ctx)
	principal.Authorization = &auth
	ctx = domain.WithPrincipal(ctx, principal)
	source := domain.TelemetrySource{ID: "history", WellIdentity: "pulse", Mappings: []domain.Mapping{{Parameter: "Ped_load", Unit: "%"}, {Parameter: "set_Underload_setting", Unit: "%", IsSet: true}, {Parameter: "F_out", Unit: "Hz"}}}
	raw, _ := json.Marshal(source)
	if _, e = pool.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES('history',$1)`, raw); e != nil {
		t.Fatal(e)
	}
	pair := domain.DeviationPair{PairID: "load", SourceID: "history", MeasurementFieldID: "history:Ped_load", SetpointFieldID: "history:set_Underload_setting", MeasurementChannel: "Ped_load", SetpointChannel: "set_Underload_setting", Unit: "%", SetpointUnit: "%", AbsoluteUnit: "п.п.", Direction: "below", MaxAgeSeconds: 3600, RunningField: "F_out", RunningThreshold: 1, MappingVersion: "1", Demo: true}
	if _, e = r.SaveDeviationPair(ctx, pair); e != nil {
		t.Fatal(e)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	old := at.Add(-time.Hour)
	later := at.Add(time.Minute)
	if _, e = pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES('pulse:1',$1,'{"Ped_load":50,"F_out":40}','','history'),('pulse:2',$1,'{"Ped_load":50,"F_out":40}','','history')`, at); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `INSERT INTO telemetry_setpoint(source_id,profile_version,well_id,field_id,valid_from,value,quality)VALUES('history',1,1,'set_Underload_setting',$1,65,''),('history',1,1,'set_Underload_setting',$2,40,''),('history',1,2,'set_Underload_setting',$1,55,'')`, old, later); e != nil {
		t.Fatal(e)
	}
	policy := domain.OperatingPolicy{AppScope: "research"}
	q := domain.DeviationQuery{AsOf: at, PairID: "load", Direction: "below", Mode: "absolute", Threshold: 10, View: "all"}
	got, e := r.ReadDeviationReport(ctx, policy, q, []domain.OperatingWell{{WellID: 1}, {WellID: 2}})
	if e != nil {
		t.Fatal(e)
	}
	if len(got.Items) != 2 || got.Items[0].Status != "deviation" || got.Items[0].Context.Setpoint != 65 || got.Items[1].Status != "normal" {
		t.Fatalf("%+v", got)
	}
	var tokens int
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM deviation_context`).Scan(&tokens); e != nil || tokens != 0 {
		t.Fatalf("read wrote tokens: %d %v", tokens, e)
	}
	if _, e = pool.Exec(ctx, `INSERT INTO deviation_context(token,actor_id,app_scope,cohort_version,snapshot,expires_at)VALUES('expired',1,'research','','{}',now()-interval '1 minute')`); e != nil {
		t.Fatal(e)
	}
	if e = r.IssueDeviationTokens(ctx, policy, got.Items); e != nil {
		t.Fatal(e)
	}
	if e = pool.QueryRow(ctx, `SELECT count(*) FROM deviation_context`).Scan(&tokens); e != nil || tokens != 1 {
		t.Fatalf("expiry/visible token count: %d %v", tokens, e)
	}
	if got.Items[0].ContextToken == "" {
		t.Fatal("missing page token")
	}
	catalog, e := r.DeviationCatalog(ctx, policy)
	if e != nil || len(catalog) != 1 {
		t.Fatalf("catalog=%+v err=%v", catalog, e)
	}
	pair.PairID = "load-2"
	if _, e = r.SaveDeviationPair(ctx, pair); e != nil {
		t.Fatal(e)
	}
	catalog, e = r.DeviationCatalog(ctx, policy)
	if e != nil || len(catalog) != 2 {
		t.Fatalf("second pair=%+v err=%v", catalog, e)
	}
	// A bad frequency sample cannot confirm that the installation was running.
	if _, e = pool.Exec(ctx, `UPDATE telemetry_measurement SET values=values-'F_out' WHERE well_id='pulse:1'`); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES('pulse:1',$1,'{"F_out":40}','bad','history')`, at.Add(-time.Second)); e != nil {
		t.Fatal(e)
	}
	unknown, e := r.ReadDeviationReport(ctx, policy, q, []domain.OperatingWell{{WellID: 1}})
	if e != nil || len(unknown.Items) != 1 || unknown.Items[0].Status != "unavailable" || unknown.Items[0].Reason != "unknown_state" {
		t.Fatalf("bad running sample admitted: %+v, %v", unknown, e)
	}
	previous := source
	previous.Mappings = append([]domain.Mapping(nil), source.Mappings...)
	previous.Mappings[0].Unit = "°F"
	oldMapping, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `INSERT INTO telemetry_source_profile(source_id,version,config)VALUES('history',1,$1)`, oldMapping); err != nil {
		t.Fatal(err)
	}
	changed, err := r.ReadDeviationReport(ctx, policy, q, []domain.OperatingWell{{WellID: 2}})
	if err != nil || len(changed.Items) != 1 || changed.Items[0].Reason != "incompatible_mapping_history" || changed.Items[0].Context != nil {
		t.Fatalf("reinterpreted historical values: %+v %v", changed, err)
	}
	// The actual source adapter preserves sparse setpoint history separately from measurements.
	points, _ := service.MapTelemetryAt([]map[string]any{{"w": "1", "t": at, "f": 0., "s": 65.}, {"w": "1", "t": later, "f": 50.}}, domain.TelemetrySource{WellField: "w", TimeField: "t", Mappings: []domain.Mapping{{Field: "f", Parameter: "Ped_load", Scale: 1}, {Field: "s", Parameter: "set_Underload_setting", IsSet: true, Scale: 1}}}, later)
	if len(points) != 2 || len(points[0].Setpoints) != 1 || len(points[1].Setpoints) != 0 {
		t.Fatalf("sparse: %+v", points)
	}
}

func TestDeviationReportRequiresRunningAtMeasurementAndSlice(t *testing.T) {
	for _, tc := range []struct {
		name, initial, later, quality, reason string
		offset                                time.Duration
	}{
		{"later stop", "50", "0", "good", "idle", 30 * time.Second},
		{"later unknown", "50", "null", "good", "unknown_state", 30 * time.Second},
		{"later bad quality", "50", "50", "bad", "unknown_state", 30 * time.Second},
		{"future stop ignored", "50", "0", "good", "", 2 * time.Minute},
		{"future unknown ignored", "50", "null", "good", "", 2 * time.Minute},
		{"stopped at measurement", "0", "50", "good", "idle", 30 * time.Second},
		{"unknown at measurement", "null", "50", "good", "unknown_state", 30 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, _, ctx, _, well, basis, _ := deviationFixture(t)
			wellKey := fmt.Sprintf("pulse:%d", well)
			if _, err := pool.Exec(ctx, `UPDATE telemetry_measurement SET values=jsonb_set(values,'{F_out}',$1::jsonb) WHERE source_id='obs' AND well_id=$2`, tc.initial, wellKey); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES($1,$2,jsonb_build_object('F_out',$3::jsonb),$4,'obs')`, wellKey, basis.MeasuredAt.Add(tc.offset), tc.later, tc.quality); err != nil {
				t.Fatal(err)
			}
			q := basis.Query
			q.View = "all"
			report, err := postgres.New(pool).ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, q, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
			if err != nil || len(report.Items) != 1 {
				t.Fatalf("report=%+v err=%v", report, err)
			}
			row := report.Items[0]
			if tc.reason == "" {
				if row.Status != "deviation" {
					t.Fatalf("future state leaked: %+v", row)
				}
				return
			}
			if row.Status != "unavailable" || row.Reason != tc.reason || row.Context != nil {
				t.Fatalf("state ignored: %+v", row)
			}
			q.View = "deviations"
			report, err = postgres.New(pool).ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, q, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
			if err != nil || len(report.Items) != 0 {
				t.Fatalf("excluded state in deviations: %+v %v", report, err)
			}
		})
	}
}
