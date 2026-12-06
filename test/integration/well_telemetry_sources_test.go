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

func TestWellTelemetrySourcesActualMeasurements(t *testing.T) {
	p, _, ctx, actor, well, _, _ := deviationFixture(t)
	r := postgres.New(p)
	source := domain.TelemetrySource{ID: "collision", Name: "Архив", Mappings: []domain.Mapping{
		{Parameter: "zero", Unit: "Hz", ReportField: &domain.SourceFieldOptions{Name: "Частота", Type: "number", Purpose: "measurement"}},
		{Parameter: "null"}, {Parameter: "text"}, {Parameter: "absent"}, {Parameter: "set_hidden"}, {Parameter: "flag", IsSet: true},
		{Parameter: "attr", ReportField: &domain.SourceFieldOptions{Name: "Атрибут", Type: "number", Purpose: "attribute"}},
	}}
	raw, _ := json.Marshal(source)
	if _, err := p.Exec(ctx, `INSERT INTO telemetry_source(id,config,archived_at)VALUES('collision',$1,now())`, raw); err != nil {
		t.Fatal(err)
	}
	var stamp time.Time
	if err := p.QueryRow(ctx, `SELECT measured_at FROM telemetry_measurement LIMIT 1`).Scan(&stamp); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `INSERT INTO telemetry_source_collision(source_id,well_id,measured_at,values,profile_version)VALUES('collision','pulse:'||$1::text,$2,'{"zero":0,"null":null,"text":"4","set_hidden":1,"flag":1,"attr":3}',1)`, fmt.Sprint(well), stamp); err != nil {
		t.Fatal(err)
	}

	// Other wells and null-only source rows must not make a channel available here.
	if _, err := p.Exec(ctx, `INSERT INTO telemetry_source_collision(source_id,well_id,measured_at,values,profile_version)VALUES('collision','pulse:99999999',$1,'{"null":42,"absent":8}',1)`, stamp.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES('null-only',$1)`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `INSERT INTO telemetry_source_collision(source_id,well_id,measured_at,values,profile_version)VALUES('null-only','pulse:'||$1::text,$2,'{"zero":null}',1)`, fmt.Sprint(well), stamp); err != nil {
		t.Fatal(err)
	}
	integrations := service.NewIntegrations(r, nil, nil)
	out, err := integrations.ReadAppSources(ctx, domain.Well{ID: well})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 {
		t.Fatalf("catalog: %+v", out)
	}
	got := out.Items[0]
	if got.SourceID != "collision" || len(got.Channels) != 1 || got.Channels[0].Channel != "zero" || got.Channels[0].Label != "Частота" || !got.From.Equal(stamp) || !got.To.Equal(stamp.Add(time.Microsecond)) {
		t.Fatalf("collision/zero/single point: %+v", got)
	}
	var emptyWell int64
	if err = p.QueryRow(ctx, `INSERT INTO well(well_number,ngdu,department)VALUES('empty-archive',1,1)RETURNING id`).Scan(&emptyWell); err != nil {
		t.Fatal(err)
	}
	empty, err := integrations.ReadAppSources(ctx, domain.Well{ID: emptyWell})
	if err != nil || empty.Items == nil || len(empty.Items) != 0 {
		t.Fatalf("empty: %+v %v", empty, err)
	}

	if _, err = r.WellTelemetrySources(ctx, well, domain.OperatingPolicy{AppScope: "cohort", CohortVersion: "not-a-member"}); err == nil {
		t.Fatal("catalog bypassed cohort membership")
	}
	if _, err = integrations.ReadAppSources(ctx, domain.Well{ID: 99999999}); err == nil {
		t.Fatal("catalog leaked unavailable well")
	}
	// The optional store capability must recheck current grants, regardless of the captured principal.
	for _, permission := range []string{"integrations.read", "telemetry.read", "wells.read"} {
		if _, err = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key=$1`, permission); err != nil {
			t.Fatal(err)
		}
		if _, err = integrations.ReadAppSources(ctx, domain.Well{ID: well}); err == nil {
			t.Fatalf("catalog bypassed revoked %s", permission)
		}
		if _, err = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor, permission); err != nil {
			t.Fatal(err)
		}
	}

}

func TestTelemetryObservationNewSelectionAndReplay(t *testing.T) {
	p, s, ctx, _, well, c, _ := deviationFixture(t)
	in := domain.TelemetryObservationCreate{RequestID: uaReq(88001), WellID: well, SourceID: "obs", Channels: []string{"Ped_load"}, From: c.GraphFrom.AddDate(-1, 0, 0).Truncate(time.Microsecond), To: c.GraphTo.AddDate(-1, 0, 0).Truncate(time.Microsecond), Comment: "Разрыв сигнала"}
	saved, err := s.CreateObservation(ctx, in)
	if err != nil {
		t.Fatal(err)
	}

	bad := in
	bad.RequestID = uaReq(88004)
	bad.Channels = []string{"set_Underload_setting"}
	if _, err = s.CreateObservation(ctx, bad); err == nil {
		t.Fatal("new setpoint accepted")
	}
	if _, err = p.Exec(ctx, `UPDATE telemetry_source SET config=jsonb_set(config,'{mappings}',(config->'mappings')||'[{"parameter":"not_measured"}]'::jsonb) WHERE id='obs'`); err != nil {
		t.Fatal(err)
	}
	bad.RequestID = uaReq(88005)
	bad.Channels = []string{"not_measured"}
	if _, err = s.CreateObservation(ctx, bad); err == nil {
		t.Fatal("mapping-only channel accepted")
	}
	if _, err = p.Exec(ctx, `UPDATE telemetry_source SET config=jsonb_set(config,'{mappings,0,report_field}','{"name":"Атрибут","type":"number","purpose":"attribute"}') WHERE id='obs'`); err != nil {
		t.Fatal(err)
	}
	replay, err := s.CreateObservation(ctx, in)
	if err != nil || replay.ID != saved.ID {
		t.Fatalf("replay: %+v %v", replay, err)
	}
	if _, err = s.Observations(ctx, well, 0, "", true); err != nil {
		t.Fatal(err)
	}
	in.RequestID = uaReq(88002)
	if _, err = s.CreateObservation(ctx, in); err == nil {
		t.Fatal("new attribute observation accepted")
	}
	in.Channels = []string{"F_out"}
	in.From = in.From.Add(time.Nanosecond)
	in.RequestID = uaReq(88003)
	if _, err = s.CreateObservation(ctx, in); err == nil {
		t.Fatal("submicrosecond accepted")
	}
}
