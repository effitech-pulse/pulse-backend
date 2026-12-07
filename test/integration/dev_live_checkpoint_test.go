package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestDevLiveCheckpointGuardedInitialization(t *testing.T) {
	p, r, target := devLiveFixture(t)
	ctx := context.Background()
	source := domain.TelemetrySource{ID: "exact-connector", Kind: "json_pull", Status: "paused", ProfileVersion: 5, Endpoint: "http://data:8092/v1/stream", WellIdentity: "unitek", RecordsPath: "points", WellField: "well_id", TimeField: "timestamp"}
	for _, channel := range []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF", "R_izol", "Motor_winding_temperature", "Pump_intake_pressure_kgs", "Annulus_pressure", "Vibration_X", "Vibration_Y", "Vibration_Z"} {
		missing := ""
		if channel == "R_izol" {
			missing = "9999"
		}
		source.Mappings = append(source.Mappings, domain.Mapping{Field: "values." + channel, Parameter: channel, Scale: 1, Missing: missing})
	}
	raw, _ := json.Marshal(source)
	if _, e := p.Exec(ctx, `INSERT INTO telemetry_source(id,config,error)VALUES($1,$2,'prior diagnostic')`, source.ID, raw); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope)VALUES('checkpoint-admin','Synthetic','unused','admin','{}');INSERT INTO collection_job(id,actor_account_id,replay_key_sha256,request_sha256,intent,state,deadline)SELECT repeat('a',32),id,repeat('a',64),repeat('b',64),'{}','pending_dispatch',now()+interval '1 hour' FROM auth_user WHERE login='checkpoint-admin'`); e != nil {
		t.Fatal(e)
	}
	binding := domain.DevLiveConnectorBinding{SourceID: source.ID, ProfileVersion: 5}
	recipe := strings.Repeat("c", 64)
	publish := func() error { return r.PublishDevLiveViews(ctx, target, "", "", recipe, binding) }
	assertNull := func() {
		t.Helper()
		var null bool
		if e := p.QueryRow(ctx, `SELECT last_measured IS NULL FROM telemetry_source WHERE id=$1`, source.ID).Scan(&null); e != nil || !null {
			t.Fatal("checkpoint unexpectedly changed", e)
		}
	}
	for _, test := range []struct{ name, setup, reset string }{
		{"profile", `UPDATE telemetry_source SET config=jsonb_set(config,'{profile_version}','6')`, `UPDATE telemetry_source SET config=jsonb_set(config,'{profile_version}','5')`},
		{"running", `UPDATE telemetry_source SET config=jsonb_set(config,'{status}','"running"')`, `UPDATE telemetry_source SET config=jsonb_set(config,'{status}','"paused"')`},
		{"endpoint", `UPDATE telemetry_source SET config=jsonb_set(config,'{endpoint}','"http://other/stream"')`, `UPDATE telemetry_source SET config=jsonb_set(config,'{endpoint}','"http://data:8092/v1/stream"')`},
		{"archived", `UPDATE telemetry_source SET archived_at=now()`, `UPDATE telemetry_source SET archived_at=NULL`},
		{"mapping", `UPDATE telemetry_source SET config=jsonb_set(config,'{mappings,0,scale}','2')`, `UPDATE telemetry_source SET config=jsonb_set(config,'{mappings,0,scale}','1')`},
		{"job hold", `INSERT INTO collection_job_source_hold(source_id,job_id,source_generation)VALUES('exact-connector',repeat('a',32),0)`, `DELETE FROM collection_job_source_hold WHERE source_id='exact-connector'`},
		{"lease", `UPDATE telemetry_source SET lease_until=now()+interval '1 hour'`, `UPDATE telemetry_source SET lease_until='-infinity'`},
		{"accepted", `INSERT INTO telemetry_collection_log(source_id,accepted,duplicates,rejected,message)VALUES('exact-connector',1,0,0,'old')`, `DELETE FROM telemetry_collection_log WHERE source_id='exact-connector'`},
		{"measurement", `INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id)VALUES('pulse:2001','2026-10-26T00:01Z','{}','exact-connector')`, `DELETE FROM telemetry_measurement WHERE source_id='exact-connector'`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, e := p.Exec(ctx, test.setup); e != nil {
				t.Fatal(e)
			}
			if e := publish(); e == nil {
				t.Fatal("unsafe checkpoint accepted")
			}
			assertNull()
			if _, e := p.Exec(ctx, test.reset); e != nil {
				t.Fatal(e)
			}
		})
	}
	for range 2 {
		if e := publish(); e != nil {
			t.Fatal(e)
		}
	}
	var checkpoint time.Time
	var config []byte
	var diagnostic string
	if e := p.QueryRow(ctx, `SELECT last_measured,config,error FROM telemetry_source WHERE id=$1`, source.ID).Scan(&checkpoint, &config, &diagnostic); e != nil {
		t.Fatal(e)
	}
	if checkpoint.UTC().Format(time.RFC3339) != "2026-10-26T00:00:00Z" || diagnostic != "prior diagnostic" {
		t.Fatal(checkpoint, diagnostic)
	}
	var got domain.TelemetrySource
	if e := json.Unmarshal(config, &got); e != nil || got.ProfileVersion != 5 || got.Status != "paused" {
		t.Fatal(got, e)
	}
	var receipts, audits, measurements int
	if e := p.QueryRow(ctx, `SELECT (SELECT count(*) FROM dev_seed_operation WHERE kind='live-checkpoint'),(SELECT count(*) FROM action_log WHERE path LIKE 'devseed/live-checkpoint/%'),(SELECT count(*) FROM telemetry_measurement WHERE source_id='exact-connector')`).Scan(&receipts, &audits, &measurements); e != nil || receipts != 1 || audits != 1 || measurements != 0 {
		t.Fatal(receipts, audits, measurements, e)
	}
	// A later operational cursor is never rewound by repeated preparation.
	if _, e := p.Exec(ctx, `UPDATE telemetry_source SET last_measured='2026-10-27T00:00Z' WHERE id=$1`, source.ID); e != nil {
		t.Fatal(e)
	}
	if e := publish(); e != nil {
		t.Fatal(e)
	}
	if e := p.QueryRow(ctx, `SELECT last_measured FROM telemetry_source WHERE id=$1`, source.ID).Scan(&checkpoint); e != nil || checkpoint.UTC().Day() != 27 {
		t.Fatal(checkpoint, e)
	}
	// A receipt cannot authorize reinitializing a manually cleared cursor.
	if _, e := p.Exec(ctx, `UPDATE telemetry_source SET last_measured=NULL WHERE id=$1`, source.ID); e != nil {
		t.Fatal(e)
	}
	if e := publish(); e == nil {
		t.Fatal("completed initialization replayed into cleared cursor")
	}
	assertNull()

}
