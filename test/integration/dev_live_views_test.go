package integration

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func devLiveFixture(t *testing.T) (*pgxpool.Pool, *postgres.Repository, string) {
	t.Helper()
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated TEST_DATABASE_URL required")
	}
	ctx := context.Background()
	admin, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = admin.Exec(ctx, "CREATE SCHEMA dev_stand"); e != nil {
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
		_, _ = admin.Exec(ctx, "DROP SCHEMA IF EXISTS stand_seed_dataset CASCADE;DROP SCHEMA IF EXISTS stand_seed_ingress CASCADE;DROP SCHEMA IF EXISTS dev_dataset CASCADE;DROP SCHEMA IF EXISTS dev_ingress CASCADE;DROP SCHEMA dev_stand CASCADE")
		admin.Close()
	})
	if e = migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	target := uuid.NewString()
	_, e = p.Exec(ctx, `INSERT INTO dev_seed_manifest(dataset_version,target_id,recipe_version,fingerprint,options,state)VALUES('dev100-v1',$1,'dev-manual-v2',repeat('a',64),'{"cohort_hash":"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb","options":{"as_of":"2026-10-26T00:00:00Z"}}','ready')`, target)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO app_cohort(version,manifest_sha256)VALUES('dev100-v1',repeat('b',64))`); e != nil {
		t.Fatal(e)
	}
	_, e = p.Exec(ctx, `INSERT INTO well(id,unitek_id,armits_id,ngdu,department,fund_type) OVERRIDING SYSTEM VALUE SELECT n,-910000-(n-2001),-910000-(n-2001),0,0,'presentation' FROM generate_series(2001,2100)n;INSERT INTO app_cohort_member(version,well_id,unitek_id,armits_id,revision) SELECT 'dev100-v1',id,unitek_id,armits_id,1 FROM well;INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id)VALUES('pulse:2001','2026-10-25T23:00Z','{"F_out":0}','dev_seed_v2')`)
	if e != nil {
		t.Fatal(e)
	}
	return p, postgres.New(p), target
}

func TestDevLiveViewsSeedAndWatermark(t *testing.T) {
	p, r, target := devLiveFixture(t)
	ctx := context.Background()
	recipe := strings.Repeat("c", 64)
	if e := r.PublishDevLiveViews(ctx, target, "", "", recipe); e != nil {
		t.Fatal(e)
	}
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `INSERT INTO dev_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values)VALUES($1,$2,2001,'2026-10-26T00:05Z','{"F_out":0,"Ia":null}')`, target, recipe); e != nil {
		t.Fatal(e)
	}
	var count int
	if e = p.QueryRow(ctx, "SELECT count(*) FROM dev_dataset.telemetry").Scan(&count); e != nil || count != 1 {
		t.Fatal(count, e)
	}
	if _, e = tx.Exec(ctx, `UPDATE dev_ingress.live_state SET committed_until='2026-10-26T00:05Z' WHERE target_id=$1`, target); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	var until time.Time
	if e = p.QueryRow(ctx, "SELECT available_until FROM dev_dataset.identity").Scan(&until); e != nil || until.UTC().Format(time.RFC3339) != "2026-10-26T00:05:00Z" {
		t.Fatal(until, e)
	}
	if e = p.QueryRow(ctx, "SELECT count(*) FROM dev_dataset.telemetry").Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
	// Operational Connector copies are never read back as upstream.
	if _, e = p.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,source_id)VALUES('pulse:2001','2026-10-26T00:05Z','{"F_out":99}','connector')`); e != nil {
		t.Fatal(e)
	}
	if e = p.QueryRow(ctx, "SELECT count(*) FROM dev_dataset.telemetry").Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
	if e = r.PublishDevLiveViews(ctx, uuid.NewString(), "", "", recipe); e == nil {
		t.Fatal("wrong target accepted")
	}
	if e = r.PublishDevLiveViews(ctx, target, "", "", strings.Repeat("d", 64)); e == nil {
		t.Fatal("recipe changed")
	}
	// Frozen rollback reads only immutable seed, retaining additive identity fields.
	if e = r.PublishDevReadViews(ctx, target, ""); e != nil {
		t.Fatal(e)
	}
	if e = p.QueryRow(ctx, "SELECT count(*) FROM dev_dataset.telemetry").Scan(&count); e != nil || count != 1 {
		t.Fatal("frozen rollback", count, e)
	}
	if e = r.PublishDevLiveViews(ctx, target, "", "", recipe); e != nil {
		t.Fatal(e)
	}

}

func TestDevReaderCannotWriteAndWriterCannotWriteApp(t *testing.T) {
	p, r, target := devLiveFixture(t)
	ctx := context.Background()
	recipe := strings.Repeat("c", 64)
	reader := "live_ro_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	writer := "live_rw_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	for _, role := range []string{reader, writer} {
		q := pgx.Identifier{role}.Sanitize()
		if _, e := p.Exec(ctx, "CREATE ROLE "+q+" NOLOGIN"); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() { _, _ = p.Exec(ctx, "DROP OWNED BY "+q); _, _ = p.Exec(ctx, "DROP ROLE "+q) })
	}
	if e := r.PublishDevLiveViews(ctx, target, reader, writer, recipe); e != nil {
		t.Fatal(e)
	}
	check := func(role, sql string, wantErr bool) {
		t.Helper()
		tx, e := p.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer tx.Rollback(ctx)
		if _, e = tx.Exec(ctx, "SET LOCAL ROLE "+pgx.Identifier{role}.Sanitize()); e != nil {
			t.Fatal(e)
		}
		_, e = tx.Exec(ctx, sql)
		if (e != nil) != wantErr {
			t.Fatalf("%s %s error=%v wantErr=%v", role, sql, e, wantErr)
		}
	}
	check(reader, "SELECT * FROM dev_dataset.identity", false)
	check(reader, "SELECT * FROM dev_stand.auth_user", true)
	check(reader, "DELETE FROM dev_ingress.live_measurement", true)
	check(reader, "INSERT INTO dev_dataset.telemetry VALUES(2001,-910000,now(),'{}')", true)
	check(writer, "SELECT * FROM dev_dataset.live_binding", false)
	check(writer, "SELECT * FROM dev_stand.auth_user", true)
	check(writer, "DELETE FROM dev_stand.telemetry_measurement", true)
	check(writer, fmt.Sprintf("INSERT INTO dev_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values)VALUES('%s','%s',2001,'2026-10-26T00:05Z','{}')", target, recipe), false)
	check(writer, fmt.Sprintf("INSERT INTO dev_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values)VALUES('%s','%s',2001,now(),'{}')", uuid.NewString(), recipe), true)
	check(writer, "UPDATE dev_ingress.live_state SET recipe_hash=repeat('d',64)", true)
}
