package integration

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func standUpstreamFixture(t *testing.T, preserve ...bool) (*pgxpool.Pool, *postgres.Repository, domain.StandSeedBinding) {
	return standUpstreamFixtureAt(t, time.Time{}, preserve...)
}
func standUpstreamFixtureAt(t *testing.T, overrideT0 time.Time, preserve ...bool) (*pgxpool.Pool, *postgres.Repository, domain.StandSeedBinding) {
	t.Helper()
	return standUpstreamFixtureConfigured(t, overrideT0, false, preserve...)
}

// standUpstreamFixtureWithoutStatistics отключает autoanalyze до первой загрузки фикстуры.
func standUpstreamFixtureWithoutStatistics(t *testing.T) (*pgxpool.Pool, *postgres.Repository, domain.StandSeedBinding) {
	t.Helper()
	return standUpstreamFixtureConfigured(t, time.Time{}, true)
}

func standUpstreamFixtureConfigured(t *testing.T, overrideT0 time.Time, withoutStatistics bool, preserve ...bool) (*pgxpool.Pool, *postgres.Repository, domain.StandSeedBinding) {
	t.Helper()
	keep := len(preserve) == 1 && preserve[0]
	if keep && t.Name() != "TestStandSeedStorageDataHandoff" && t.Name() != "TestStandSeedDataHandoff" && t.Name() != "TestStandSeedNativeCapacityPrepare" {
		t.Fatal("only explicit Data handoff can persist fixture")
	}
	dsn := os.Getenv("TEST_DATABASE_URL")
	if !keep {
		dsn = standPrivateTestDatabase(t)
	}
	if dsn == "" {
		t.Skip("isolated TEST_DATABASE_URL required")
	}
	ctx := legacyResearchFixtureContext()
	admin, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	var occupied bool
	if e = admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname IN ('dev_stand','stand_seed_ingress','stand_seed_dataset','dev_ingress','dev_dataset'))`).Scan(&occupied); e != nil || occupied {
		admin.Close()
		t.Fatal("isolated fixture schemas must be absent", e)
	}
	// CREATE fails closed on any prior schema; fixture never drops another target.
	if _, e = admin.Exec(ctx, "CREATE SCHEMA dev_stand"); e != nil {
		admin.Close()
		t.Fatal(e)
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal(e)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	p, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		p.Close()
		if keep {
			admin.Close()
			return
		}
		_, _ = admin.Exec(context.Background(), "DROP SCHEMA IF EXISTS stand_seed_dataset CASCADE;DROP SCHEMA IF EXISTS stand_seed_ingress CASCADE;DROP SCHEMA IF EXISTS dev_dataset CASCADE;DROP SCHEMA IF EXISTS dev_ingress CASCADE;DROP SCHEMA dev_stand CASCADE")
		admin.Close()
	})
	if e = migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	if withoutStatistics {
		// Поздний ALTER после seed/publication оставляет окно для autoanalyze и
		// не удаляет уже созданную статистику. Все эти таблицы ещё пусты здесь.
		for _, table := range []string{"dev_stand.well", "dev_stand.app_cohort", "dev_stand.app_cohort_member", "dev_stand.stand_seed_upstream_binding", "dev_stand.telemetry_measurement", "stand_seed_ingress.member", "stand_seed_ingress.live_state", "stand_seed_ingress.live_measurement", "stand_seed_ingress.measurement_ack"} {
			if _, e = p.Exec(ctx, "ALTER TABLE "+table+" SET(autovacuum_enabled=false)"); e != nil {
				t.Fatal(e)
			}
		}
	}
	r := postgres.New(p)
	raw, e := os.ReadFile("../../configs/stand-seed-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var config domain.StandSeedConfig
	if e = json.Unmarshal(raw, &config); e != nil {
		t.Fatal(e)
	}
	if !overrideT0.IsZero() {
		config.T0 = overrideT0
	}
	plan, e := service.PlanStandSeed(config)
	if e != nil {
		t.Fatal(e)
	}
	b := domain.StandSeedBinding{TargetID: uuid.NewString(), DatasetVersion: "stand-seed-v1", OwnedCohortVersion: "stand-seed-v1", ActiveCohortVersion: "stand-fleet-v1", RecipeSHA256: "0b80cb505c9036aba26142f5c44d1d3b4e5b3581df724d39a7b3b1af1a3f4e35", PlanSHA256: plan.Fingerprint, SourceID: "stand-connector", Epoch: plan.Epoch, T0: config.T0}
	if e = r.RegisterStandSeedManifest(ctx, b.TargetID, plan); e != nil {
		t.Fatal(e)
	}
	_, e = p.Exec(ctx, `INSERT INTO well(id,unitek_id,armits_id,ngdu,department,fund_type,active) OVERRIDING SYSTEM VALUE SELECT n,-920000-(n-70001),-920000-(n-70001),0,0,'operational',true FROM generate_series(70001,71000)n;INSERT INTO well(id,unitek_id,armits_id,ngdu,department,fund_type,active) OVERRIDING SYSTEM VALUE SELECT n,-910000-(n-80001),-910000-(n-80001),0,0,'operational',true FROM generate_series(80001,80100)n`)
	if e != nil {
		t.Fatal(e)
	}
	owned := []domain.Well{}
	all := []domain.Well{}
	rows, e := p.Query(ctx, `SELECT id,unitek_id,armits_id,revision FROM well ORDER BY id`)
	if e != nil {
		t.Fatal(e)
	}
	for rows.Next() {
		var w domain.Well
		if e = rows.Scan(&w.ID, &w.UnitekID, &w.ArmitsID, &w.Revision); e != nil {
			t.Fatal(e)
		}
		all = append(all, w)
		if w.ID < 80000 {
			owned = append(owned, w)
			b.Members = append(b.Members, domain.StandSeedUpstreamMember{Ordinal: len(owned) - 1, WellID: w.ID, UnitekID: *w.UnitekID, ArmitsID: *w.ArmitsID})
		}
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		t.Fatal(e)
	}
	for _, f := range []struct {
		v string
		w []domain.Well
	}{{b.OwnedCohortVersion, owned}, {b.ActiveCohortVersion, all}} {
		c, e := r.CaptureFund(ctx, standSeedCaptureInput(t, ctx, r, f.v, f.w))
		if e != nil {
			t.Fatal(e)
		}
		if len(f.w) == 1000 {
			b.OwnedCohortSHA256 = c.ManifestSHA256
		} else {
			b.ActiveCohortSHA256 = c.ManifestSHA256
		}
	}
	request := domain.StandSeedRequest{RequestID: uuid.NewString(), Body: json.RawMessage(`{"fixture":"catalog"}`)}
	h, _ := domain.StandSeedRequestCommitment(request)
	op, e := r.BeginStandSeedOperation(ctx, b.TargetID, "catalog", request, h)
	if e != nil {
		t.Fatal(e)
	}
	receipt := domain.StandSeedReceipt{ReceiptID: uuid.NewString(), Payload: json.RawMessage(`{"fixture":true}`)}
	for _, w := range owned {
		receipt.Objects = append(receipt.Objects, domain.StandSeedObject{Kind: "well", Key: jsonNumber(w.ID), ObjectID: w.ID, OriginalSHA256: strings.Repeat("a", 64), OriginalRevision: w.Revision})
	}
	if e = r.CompleteStandSeedOperation(ctx, op, receipt); e != nil {
		t.Fatal(e)
	}
	s := domain.TelemetrySource{ID: b.SourceID, Name: "Стенд", Status: "paused", ProfileVersion: 7, Kind: "json_pull", Endpoint: "http://stand-data:8092/v1/stream", WellIdentity: "unitek", RecordsPath: "points", WellField: "well_id", TimeField: "timestamp", IntervalSeconds: 60, Mappings: domain.StandSeedMappings()}
	preview, e := domain.PreviewStandSeedSource(s)
	if e != nil {
		t.Fatal(e)
	}
	b.SourcePreparation = preview.Preparation
	b.SourceConfigSHA256 = preview.ConfigSHA256
	b.SourceProfileVersion = preview.After.ProfileVersion
	raw, _ = json.Marshal(s)
	if _, e = p.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES($1,$2);`, s.ID, raw); e != nil {
		t.Fatal(e)
	}
	return p, r, b
}
func jsonNumber(n int64) string { raw, _ := json.Marshal(n); return string(raw) }
func TestStandSeedUpstreamPublication(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal("exact replay", e)
	}
	var n, version int
	var status string
	var cursor time.Time
	if e := p.QueryRow(ctx, `SELECT count(*) FROM stand_seed_dataset.registry`).Scan(&n); e != nil || n != 1000 {
		t.Fatal(n, e)
	}
	if e := p.QueryRow(ctx, `SELECT (config->>'profile_version')::int,config->>'status',last_measured FROM telemetry_source WHERE id=$1`, b.SourceID).Scan(&version, &status, &cursor); e != nil || version != 8 || status != "running" || !cursor.Equal(b.Epoch.Add(-time.Microsecond)) {
		t.Fatal("atomic source preparation", version, status, cursor, e)
	}
	if e := p.QueryRow(ctx, `SELECT count(*) FROM telemetry_source_profile WHERE source_id=$1`, b.SourceID).Scan(&n); e != nil || n != 1 {
		t.Fatal("replay bumped profile", n, e)
	}
	if lease, e := r.ClaimSource(ctx, b.SourceID, true); e != nil || lease != nil {
		t.Fatal("scheduler claimed backfill", e)
	}
	if _, e := p.Exec(ctx, `UPDATE telemetry_source SET config=jsonb_set(config,'{status}','"paused"') WHERE id=$1`, b.SourceID); e != nil {
		t.Fatal(e)
	}
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e == nil {
		t.Fatal("replay normalized manual pause")
	}
	var live int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM stand_seed_dataset.live_binding`).Scan(&live); e != nil || live != 0 {
		t.Fatal("drifted source disclosed", live, e)
	}
}

func TestStandSeedUpstreamRejectsStalePreparationAndRollsBack(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	for _, tc := range []struct{ name, setup, reset string }{
		{"profile", `UPDATE telemetry_source SET config=jsonb_set(config,'{profile_version}','9')`, `UPDATE telemetry_source SET config=jsonb_set(config,'{profile_version}','7')`},
		{"paused hash", `UPDATE telemetry_source SET config=jsonb_set(config,'{status}','"running"')`, `UPDATE telemetry_source SET config=jsonb_set(config,'{status}','"paused"')`},
		{"lease", `UPDATE telemetry_source SET lease_until=clock_timestamp()+interval '1 hour'`, `UPDATE telemetry_source SET lease_until='-infinity'`},
		{"cursor", `UPDATE telemetry_source SET last_measured=clock_timestamp()`, `UPDATE telemetry_source SET last_measured=NULL`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, e := p.Exec(ctx, tc.setup); e != nil {
				t.Fatal(e)
			}
			if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e == nil {
				t.Fatal("unsafe source accepted")
			}
			var n int
			if e := p.QueryRow(ctx, `SELECT (SELECT count(*) FROM stand_seed_upstream_binding)+(SELECT count(*) FROM stand_seed_ingress.live_state)+(SELECT count(*) FROM telemetry_source_profile)+(SELECT count(*) FROM stand_seed_operation WHERE operation_key='upstream:stand-seed-v1')`).Scan(&n); e != nil || n != 0 {
				t.Fatal("orphan publication", n, e)
			}
			if _, e := p.Exec(ctx, tc.reset); e != nil {
				t.Fatal(e)
			}
		})
	}
	bad := b
	bad.SourcePreparation.PreviousConfigSHA256 = strings.Repeat("d", 64)
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", bad); e == nil {
		t.Fatal("stale hash accepted")
	}
	// Rejection after the profile UPDATE/receipt INSERT must roll back the entire preparation.
	if _, e := p.Exec(ctx, `CREATE TABLE stand_seed_dataset.foreign_relation(id int)`); e != nil {
		t.Fatal(e)
	}
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e == nil {
		t.Fatal("foreign schema relation accepted")
	}
	var version, n int
	if e := p.QueryRow(ctx, `SELECT (config->>'profile_version')::int,(SELECT count(*) FROM telemetry_source_profile) FROM telemetry_source WHERE id=$1`, b.SourceID).Scan(&version, &n); e != nil || version != 7 || n != 0 {
		t.Fatal("prepared profile escaped rollback", version, n, e)
	}
}

func TestStandSeedUpstreamRoleBoundaries(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	reader := "stand_ro_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	writer := "stand_rw_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	for _, role := range []string{reader, writer} {
		q := pgx.Identifier{role}.Sanitize()
		if _, e := p.Exec(ctx, "CREATE ROLE "+q+" NOLOGIN"); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _, _ = p.Exec(ctx, "DROP OWNED BY "+q); _, _ = p.Exec(ctx, "DROP ROLE "+q) })
	}
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, reader, writer, b); e != nil {
		t.Fatal(e)
	}
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, reader, writer, b); e != nil {
		t.Fatal("role replay", e)
	}
	// Dedicated identities must reject pre-existing grants outside the contract.
	for _, extra := range []struct{ name, grant, revoke string }{
		{"writer_hold_read", "GRANT SELECT ON stand_seed_ingress.input_hold TO " + pgx.Identifier{writer}.Sanitize(), "REVOKE SELECT ON stand_seed_ingress.input_hold FROM " + pgx.Identifier{writer}.Sanitize()},
		{"reader_write_view", "GRANT UPDATE ON stand_seed_dataset.registry TO " + pgx.Identifier{reader}.Sanitize(), "REVOKE UPDATE ON stand_seed_dataset.registry FROM " + pgx.Identifier{reader}.Sanitize()},
	} {
		t.Run(extra.name, func(t *testing.T) {
			if _, e := p.Exec(ctx, extra.grant); e != nil {
				t.Fatal(e)
			}
			defer p.Exec(ctx, extra.revoke)
			if e := r.PublishStandSeedUpstream(ctx, b.TargetID, reader, writer, b); e == nil {
				t.Error("broader role privilege accepted")
			}
		})
	}
	extraSchema := pgx.Identifier{"stand_extra_" + strings.ReplaceAll(uuid.NewString(), "-", "")}.Sanitize()
	if _, e := p.Exec(ctx, "CREATE SCHEMA "+extraSchema+";CREATE TABLE "+extraSchema+".foreign_data(id integer)"); e != nil {
		t.Fatal(e)
	}
	defer p.Exec(ctx, "DROP SCHEMA "+extraSchema+" CASCADE")
	for _, extra := range []struct{ name, grant, revoke string }{
		{"foreign_schema_create", "GRANT CREATE ON SCHEMA " + extraSchema + " TO " + pgx.Identifier{writer}.Sanitize(), "REVOKE CREATE ON SCHEMA " + extraSchema + " FROM " + pgx.Identifier{writer}.Sanitize()},
		{"foreign_table_read", "GRANT SELECT ON " + extraSchema + ".foreign_data TO " + pgx.Identifier{reader}.Sanitize(), "REVOKE SELECT ON " + extraSchema + ".foreign_data FROM " + pgx.Identifier{reader}.Sanitize()},
	} {
		t.Run(extra.name, func(t *testing.T) {
			if _, e := p.Exec(ctx, extra.grant); e != nil {
				t.Fatal(e)
			}
			defer p.Exec(ctx, extra.revoke)
			if e := r.PublishStandSeedUpstream(ctx, b.TargetID, reader, writer, b); e == nil {
				t.Error("foreign role privilege accepted")
			}
		})
	}
	values := map[string]*float64{}
	v := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &v
	}
	raw, _ := json.Marshal(values)
	hash, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, b.Members[0].WellID, b.Epoch, values, "")
	if e != nil {
		t.Fatal(e)
	}
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{writer}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,quality,content_sha256)VALUES($1,$2,$3,$4,$5,'',$6)`, b.TargetID, b.RecipeSHA256, b.Members[0].WellID, b.Epoch, raw, hash); e != nil {
		t.Fatal("writer INSERT", e)
	}
	if _, e = tx.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2,status='running',last_tick_at=clock_timestamp() WHERE target_id=$1`, b.TargetID, b.Epoch); e != nil {
		t.Fatal("writer state transition", e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	denied := []struct{ role, sql string }{
		{writer, `UPDATE stand_seed_ingress.measurement_ack SET acknowledged_at=clock_timestamp()`},
		{writer, `SELECT * FROM stand_seed_ingress.measurement_ack`},
		{writer, `INSERT INTO stand_seed_ingress.measurement_ack(target_id,well_id,measured_at,acknowledged_content_sha256) SELECT NULL,1,clock_timestamp(),decode(repeat('a',64),'hex') WHERE false`},
		{reader, `SELECT * FROM stand_seed_ingress.measurement_ack`},
		{reader, `SELECT * FROM stand_seed_dataset.producer_budget`},
		{writer, `DELETE FROM stand_seed_ingress.live_measurement`},
		{writer, `UPDATE stand_seed_ingress.live_state SET recipe_hash=repeat('a',64)`},
		{writer, `SELECT * FROM stand_seed_ingress.input_hold`},
		{writer, `SELECT * FROM dev_stand.telemetry_measurement`},
		{reader, `SELECT * FROM stand_seed_ingress.live_measurement`},
		{reader, `INSERT INTO dev_stand.well(ngdu,department)VALUES(0,0)`},
	}
	for _, test := range denied {
		tx, e := p.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{test.role}.Sanitize()); e != nil {
			t.Fatal(e)
		}
		_, e = tx.Exec(ctx, test.sql)
		tx.Rollback(ctx)
		if e == nil {
			t.Fatal("role privilege escaped", test.sql)
		}
	}
	tx, e = p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{reader}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	var count int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM stand_seed_dataset.telemetry`).Scan(&count); e != nil || count != 1 {
		t.Fatal("reader view", count, e)
	}
}

func TestStandSeedUpstreamReapplyRequiresCompleteRetentionDDL(t *testing.T) {
	p, _, _ := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if e := migrations.Apply(ctx, p); e != nil {
		t.Fatal("complete30 reapply", e)
	}
	if _, e := p.Exec(ctx, `DROP INDEX stand_seed_ingress.stand_seed_active_hold`); e != nil {
		t.Fatal(e)
	}
	if e := migrations.Apply(ctx, p); e == nil {
		t.Fatal("partial30 marker accepted without retention index")
	}
}

func TestStandSeedCompactAckLayout(t *testing.T) {
	p, _, _ := standUpstreamFixture(t)
	var okay bool
	if err := p.QueryRow(legacyResearchFixtureContext(), `SELECT to_regclass('stand_seed_ingress.measurement_ack') IS NOT NULL AND NOT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='stand_seed_ingress' AND table_name='live_measurement' AND column_name IN ('acknowledged_at','acknowledged_content_sha256'))`).Scan(&okay); err != nil || !okay {
		t.Fatal("compact immutable ACK layout required", err)
	}
}

func TestStandSeedCompactAckConstraintsAndReapply(t *testing.T) {
	p, r, b := standUpstreamFixture(t)
	ctx := legacyResearchFixtureContext()
	if e := r.PublishStandSeedUpstream(ctx, b.TargetID, "", "", b); e != nil {
		t.Fatal(e)
	}
	retentionPointFixture(t, p, b, 0, b.Epoch, "", "acked")
	for _, sql := range []string{
		`UPDATE stand_seed_ingress.live_measurement SET values=values`,
		`UPDATE stand_seed_ingress.measurement_ack SET acknowledged_at=acknowledged_at`,
		`DELETE FROM stand_seed_ingress.measurement_ack`,
		`INSERT INTO stand_seed_ingress.measurement_ack(target_id,well_id,measured_at,acknowledged_content_sha256)SELECT target_id,well_id,measured_at+interval '1 hour',decode(repeat('a',64),'hex') FROM stand_seed_ingress.measurement_ack`,
	} {
		if _, e := p.Exec(ctx, sql); e == nil {
			t.Fatal("ACK mutation/orphan allowed", sql)
		}
	}
	retentionPointFixture(t, p, b, 1, b.Epoch, "", "unacked")
	if _, e := p.Exec(ctx, `INSERT INTO stand_seed_ingress.measurement_ack(target_id,well_id,measured_at,acknowledged_content_sha256)VALUES($1,$2,$3,decode(repeat('0',64),'hex'))`, b.TargetID, b.Members[1].WellID, b.Epoch); e == nil {
		t.Fatal("wrong ACK hash accepted")
	}
	if _, e := p.Exec(ctx, `DELETE FROM stand_seed_ingress.live_measurement WHERE well_id=$1`, b.Members[0].WellID); e != nil {
		t.Fatal("parent cascade", e)
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM stand_seed_ingress.measurement_ack`).Scan(&n); e != nil || n != 0 {
		t.Fatal("orphan ACK after deletion", n, e)
	}
	if e := migrations.Apply(ctx, p); e != nil {
		t.Fatal("revised30 reapply", e)
	}
	if _, e := p.Exec(ctx, `ALTER TABLE stand_seed_ingress.live_measurement ADD COLUMN acknowledged_at timestamptz`); e != nil {
		t.Fatal(e)
	}
	if e := migrations.Apply(ctx, p); e == nil {
		t.Fatal("old inline ACK layout silently accepted")
	}
	if _, e := p.Exec(ctx, `ALTER TABLE stand_seed_ingress.live_measurement DROP COLUMN acknowledged_at;ALTER TABLE stand_seed_ingress.measurement_ack DISABLE TRIGGER stand_seed_ack_guard`); e != nil {
		t.Fatal(e)
	}
	if e := migrations.Apply(ctx, p); e == nil {
		t.Fatal("disabled ACK guard accepted")
	}
}
