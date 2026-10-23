package migrations

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func TestAnalyticsMigrationUpgrade15PreservesRows(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL required")
	}
	ctx := context.Background()
	admin, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := fmt.Sprintf("analytics_upgrade_%d", time.Now().UnixNano())
	if _, err = admin.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = schema
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pool.Close(); _, _ = admin.Exec(ctx, "DROP SCHEMA "+schema+" CASCADE"); admin.Close() })
	for _, ddl := range []string{initialSchema, `CREATE TABLE backend_schema_migration(version integer PRIMARY KEY,applied_at timestamptz NOT NULL DEFAULT now());INSERT INTO backend_schema_migration(version)VALUES(1)`, integrationSchema, wellIdentitySchema, manualChecksSchema, reviewsSchema, fundTypeSchema, accessSchema, wellLifecycleSchema, cohortSchema, snapshotSchema, runScopeSchema, fileInputsSchema, fileJobsSchema, cohortJobsSchema, collectionJobsSchema} {
		if _, err = pool.Exec(ctx, ddl); err != nil {
			t.Fatal(err)
		}
	}
	if _, err = pool.Exec(ctx, `INSERT INTO well(ngdu,department)VALUES(1,1);INSERT INTO manual_check(id,well_id,request_id,start_at,end_at,created_at,input_sha256,points_count,resolution,result)SELECT 'old',id,'req','2026-01-01Z','2026-01-02Z','2026-01-03Z','hash',1,'raw','{"risk":null,"zero":0,"flag":false}' FROM well;INSERT INTO app_cohort(version,manifest_sha256)VALUES('old',repeat('a',64));INSERT INTO app_cohort_member(version,well_id,revision)SELECT 'old',id,1 FROM well;INSERT INTO telemetry_source(id,config)VALUES('old','{}');INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES('old','2026-01-01Z','{"F_out":0,"R_izol":null}','quality','old')`); err != nil {
		t.Fatal(err)
	}
	fingerprint := func() string {
		var s string
		if e := pool.QueryRow(ctx, `SELECT json_build_array((SELECT json_agg(t) FROM well t),(SELECT json_agg(t) FROM manual_check t),(SELECT json_agg(t) FROM app_cohort t),(SELECT json_agg(t) FROM app_cohort_member t),(SELECT json_agg(t) FROM telemetry_measurement t))::text`).Scan(&s); e != nil {
			t.Fatal(e)
		}
		return s
	}
	before := fingerprint()
	for i := 0; i < 2; i++ {
		if err = Apply(ctx, pool); err != nil {
			t.Fatal(err)
		}
		if after := fingerprint(); after != before {
			t.Fatal("existing rows changed", after)
		}
	}
	var version int
	if err = pool.QueryRow(ctx, `SELECT max(version) FROM backend_schema_migration`).Scan(&version); err != nil || version != 16 {
		t.Fatal("upgrade missing", version, err)
	}
	var n int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM analytics_board`).Scan(&n); err != nil || n != 0 {
		t.Fatal(n, err)
	}
	// DB invariants reject invalid ownership, wrong schema and oversized data,
	// independently of application validation; FK prevents owner/evidence loss.
	for _, query := range []string{
		`INSERT INTO analytics_board(id,namespace,definition,schema_version,revision)VALUES('11111111-1111-4111-8111-111111111111','account','{"schema_version":1}',1,1)`,
		`INSERT INTO analytics_board(id,namespace,owner_account_id,definition,schema_version,revision)VALUES('11111111-1111-4111-8111-111111111111','legacy_workspace',1,'{"schema_version":1}',1,1)`,
		`INSERT INTO analytics_board(id,namespace,definition,schema_version,revision)VALUES('11111111-1111-4111-8111-111111111111','legacy_workspace','{}',1,1)`,
		`INSERT INTO analytics_board(id,namespace,definition,schema_version,revision)VALUES('11111111-1111-4111-8111-111111111111','legacy_workspace','{"schema_version":2}',1,1)`,
		`INSERT INTO analytics_board(id,namespace,definition,schema_version,revision)VALUES('11111111-1111-4111-8111-111111111111','legacy_workspace','{"schema_version":1}',1,0)`,
		`INSERT INTO analytics_board(id,namespace,definition,schema_version,revision)VALUES('11111111-1111-4111-8111-111111111111','legacy_workspace',jsonb_build_object('schema_version',1,'padding',repeat('a',262144)),1,1)`,
	} {
		if _, e := pool.Exec(ctx, query); e == nil {
			t.Fatal("invalid board accepted", query)
		}
	}
	if _, err = pool.Exec(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope)VALUES('owner','Owner','unused','admin','{}');INSERT INTO analytics_board(id,namespace,owner_account_id,definition,schema_version,revision)SELECT '11111111-1111-4111-8111-111111111111','account',id,'{"schema_version":1}',1,1 FROM auth_user`); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, `DELETE FROM auth_user WHERE login='owner'`); err == nil {
		t.Fatal("owner FK not restricted")
	}
	for _, receipt := range []string{`{"definition":{},"rows":[]}`, `{"board_id":"id","revision":"1","created_at":"now","updated_at":"now","deleted":false,"rows":[]}`} {
		if _, err = pool.Exec(ctx, `INSERT INTO analytics_mutation(namespace,actor_key,request_id,request_hash,board_id,operation,resulting_revision,receipt)VALUES('account','account:1','22222222-2222-4222-8222-222222222222',decode(repeat('aa',32),'hex'),'11111111-1111-4111-8111-111111111111','create',1,$1::jsonb)`, receipt); err == nil {
			t.Fatal("unsafe receipt accepted")
		}
	}

}
