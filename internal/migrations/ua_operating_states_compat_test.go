package migrations

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Frozen upstream WO-R1 schema27 from 25f6018, 3051 bytes. Test-only fixture;
// checked against the production migration27 registration.
//
//go:embed testdata/ua_wo_r1_schema27.sql
var uaWO27Fixture string

const uaWO27SHA = "b67430b54d3eead05b5ffdabec4e4b3f614fa5af622597b6ea6f09fffdf589c1"
const uaWO27Marker = "INSERT INTO backend_schema_migration(version) VALUES(27);\n"

func uaWO27DDL(t *testing.T) string {
	t.Helper()
	if len(uaWO27Fixture) != 3051 || fmt.Sprintf("%x", sha256.Sum256([]byte(uaWO27Fixture))) != uaWO27SHA {
		t.Fatal("WO-R1 fixture identity changed")
	}
	if !strings.HasSuffix(uaWO27Fixture, uaWO27Marker) || strings.Count(uaWO27Fixture, strings.TrimSuffix(uaWO27Marker, "\n")) != 1 {
		t.Fatal("expected exactly one final schema27 marker")
	}
	return strings.TrimSuffix(uaWO27Fixture, uaWO27Marker)
}
func TestUAOperatingStatesFixtureIdentity(t *testing.T) {
	ddl := uaWO27DDL(t)
	if len(featureMigrations) != 2 || featureMigrations[0].Version != 27 || featureMigrations[0].SQL != ddl || featureMigrations[0].Validate == nil || featureMigrations[1].Version != 28 {
		t.Fatal("production registry must preserve exact published27 DDL before UA28")
	}
	for _, table := range []string{"operating_timeline", "operating_interval", "operating_event", "operating_receipt"} {
		if !strings.Contains(ddl, "CREATE TABLE "+table+" (") {
			t.Fatalf("actual operating table %s missing", table)
		}
	}
	if strings.Contains(ddl, "INSERT INTO backend_schema_migration") {
		t.Fatal("test registry must not double-insert marker")
	}
}
func uaWO27Registry(t *testing.T) []featureMigration {
	t.Helper()
	if operatingStatesSchema != uaWO27Fixture {
		t.Fatal("published migration27 differs from frozen fixture")
	}
	return slices.Clone(featureMigrations)
}

func testValidateWO27(ctx context.Context, tx pgx.Tx) error {
	return validateOperatingStatesSchema(ctx, tx)
}

func uaWOExec(t *testing.T, p *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := p.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}
func uaWOMarkers(t *testing.T, p *pgxpool.Pool, n27, n28 int) {
	t.Helper()
	var got27, got28 int
	if err := p.QueryRow(context.Background(), `SELECT count(*) FILTER(WHERE version=27),count(*) FILTER(WHERE version=28) FROM backend_schema_migration`).Scan(&got27, &got28); err != nil || got27 != n27 || got28 != n28 {
		t.Fatalf("markers27/28: %d/%d want%d/%d: %v", got27, got28, n27, n28, err)
	}
}
func uaWOOff(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	var off, grants, roles bool
	if err := p.QueryRow(context.Background(), `SELECT NOT(tasks OR self_history OR collection OR manager_usage OR product OR feedback OR restore_ready OR policy_approved),(SELECT count(*)=0 FROM ua_employee_grant),(SELECT count(*)=0 FROM auth_role_permission WHERE permission_key LIKE 'ua.%') FROM ua_activation`).Scan(&off, &grants, &roles); err != nil || !off || !grants || !roles {
		t.Fatalf("migration enabled UA/grants: %t/%t/%t %v", off, grants, roles, err)
	}
}
func uaWOAbsent(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	var count int
	if err := p.QueryRow(context.Background(), `SELECT count(*) FROM information_schema.tables WHERE table_schema=current_schema() AND table_name=ANY($1::text[])`, []string{"operating_timeline", "operating_interval", "operating_event", "operating_receipt"}).Scan(&count); err != nil || count != 0 {
		t.Fatalf("unexpected operating tables: %d %v", count, err)
	}
}
func uaWOSnapshot(t *testing.T, p *pgxpool.Pool, sql string, args ...any) string {
	t.Helper()
	var result string
	if err := p.QueryRow(context.Background(), sql, args...).Scan(&result); err != nil {
		t.Fatal(err)
	}
	return result
}

type uaWOSource struct {
	Well, OtherWell, Actor, Work           int64
	WorkBefore, AccountBefore, WellsBefore string
}

func uaWOBase26(t *testing.T) (*pgxpool.Pool, uaWOSource) {
	t.Helper()
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if err := applyWithFeatures(ctx, p, nil); err != nil {
		t.Fatal(err)
	}
	uaWOMarkers(t, p, 0, 0)
	var version int
	if err := p.QueryRow(ctx, `SELECT max(version) FROM backend_schema_migration`).Scan(&version); err != nil || version != 26 {
		t.Fatalf("not base26: %d %v", version, err)
	}
	var s uaWOSource
	for i, target := range []*int64{&s.Well, &s.OtherWell} {
		if err := p.QueryRow(ctx, `INSERT INTO well(unitek_id,armits_id,ngdu,department) VALUES($1,$1,1,1) RETURNING id`, int64(8101+i)).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.QueryRow(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope) VALUES('wo-synthetic','Synthetic','hash','viewer','{"funds":["operational"],"ngdus":null,"departments":null}') RETURNING id`).Scan(&s.Actor); err != nil {
		t.Fatal(err)
	}
	if err := p.QueryRow(ctx, `INSERT INTO work_record(well_id,revision,state,source_namespace,source_record_key,origin,effect,kind,description,completed_on,create_fingerprint,payload) VALUES($1,1,'recorded','synthetic','wo27-sentinel','work_record','none','inspection','Keep source','2026-11-01',$2,'{"synthetic":true,"kept":"source"}') RETURNING id`, s.Well, strings.Repeat("a", 64)).Scan(&s.Work); err != nil {
		t.Fatal(err)
	}
	s.WorkBefore = uaWOSnapshot(t, p, `SELECT to_jsonb(w)::text FROM work_record w WHERE id=$1`, s.Work)
	s.AccountBefore = uaWOSnapshot(t, p, `SELECT to_jsonb(a)::text FROM auth_user a WHERE id=$1`, s.Actor)
	s.WellsBefore = uaWOSnapshot(t, p, `SELECT jsonb_agg(to_jsonb(w) ORDER BY id)::text FROM well w`)
	return p, s
}
func uaWOSourceUnchanged(t *testing.T, p *pgxpool.Pool, s uaWOSource) {
	t.Helper()
	if uaWOSnapshot(t, p, `SELECT to_jsonb(w)::text FROM work_record w WHERE id=$1`, s.Work) != s.WorkBefore || uaWOSnapshot(t, p, `SELECT to_jsonb(a)::text FROM auth_user a WHERE id=$1`, s.Actor) != s.AccountBefore || uaWOSnapshot(t, p, `SELECT jsonb_agg(to_jsonb(w) ORDER BY id)::text FROM well w`) != s.WellsBefore {
		t.Fatal("source/account/well sentinel changed")
	}
}
func uaWOInstall27(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	_ = uaWO27DDL(t)
	ctx := context.Background()
	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(74019322)`); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, uaWO27Fixture); err != nil {
		t.Fatal(err)
	}
	if err = testValidateWO27(ctx, tx); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
func uaWOEmpty(t *testing.T, p *pgxpool.Pool) {
	t.Helper()
	var empty bool
	if err := p.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM operating_timeline)+(SELECT count(*) FROM operating_interval)+(SELECT count(*) FROM operating_event)+(SELECT count(*) FROM operating_receipt)=0`).Scan(&empty); err != nil || !empty {
		t.Fatalf("work record backfilled operating data: %v", err)
	}
}

const uaWOIntervalInsert = `INSERT INTO operating_interval(id,well_id,revision,state,effective_from,effective_to,validity,source,recorded_at,last_confirmed_at,actor_account_id,reason,work_ref) VALUES($1,$2,1,$3,'2026-11-01',$4,'recorded','manual','2026-11-02','2026-11-02',$5,'Synthetic interval',$6)`

func uaWOSeedOperating(t *testing.T, p *pgxpool.Pool, s uaWOSource) {
	t.Helper()
	uaWOEmpty(t, p)
	uaWOExec(t, p, `INSERT INTO operating_timeline(well_id,revision) VALUES($1,1)`, s.Well)
	uaWOExec(t, p, uaWOIntervalInsert, int64(701), s.Well, "operating", nil, s.Actor, s.Work)
	uaWOExec(t, p, `INSERT INTO operating_event(id,well_id,interval_id,action,revision,timeline_revision,effective_at,recorded_at,actor,reason,after_payload,request_id) VALUES(801,$1,701,'create',1,1,'2026-11-01','2026-11-02','{"kind":"synthetic"}','Synthetic event','{"kept":"event"}','a1234567-1234-1234-1234-123456789abc')`, s.Well)
	uaWOExec(t, p, `INSERT INTO operating_receipt(actor_account_id,request_id,digest,payload,recorded_at) VALUES($1,'a1234567-1234-1234-1234-123456789abc',$2,'{"kept":"receipt"}','2026-11-02')`, s.Actor, strings.Repeat("a", 64))
}
func uaWOOperatingSnapshot(t *testing.T, p *pgxpool.Pool) string {
	t.Helper()
	return uaWOSnapshot(t, p, `SELECT jsonb_build_object('timeline',(SELECT jsonb_agg(to_jsonb(t) ORDER BY well_id) FROM operating_timeline t),'interval',(SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM operating_interval t),'event',(SELECT jsonb_agg(to_jsonb(t) ORDER BY id) FROM operating_event t),'receipt',(SELECT jsonb_agg(to_jsonb(t) ORDER BY actor_account_id,request_id) FROM operating_receipt t))::text`)
}

func TestUAOperatingStatesMigrationOrders(t *testing.T) {
	for _, order := range []string{"26_to_28", "26_to_27_to_28", "26_to_28_to_late27"} {
		t.Run(order, func(t *testing.T) {
			p, s := uaWOBase26(t)
			ctx := context.Background()
			registry := uaWO27Registry(t)
			if order == "26_to_27_to_28" {
				uaWOInstall27(t, p)
				uaWOMarkers(t, p, 1, 0)
				uaWOSeedOperating(t, p, s)
			}
			before := ""
			if order == "26_to_27_to_28" {
				before = uaWOOperatingSnapshot(t, p)
			}
			if err := applyWithFeatures(ctx, p, []featureMigration{featureMigrations[1]}); err != nil {
				t.Fatal(err)
			}
			uaWOOff(t, p)
			if order == "26_to_28" {
				uaWOAbsent(t, p)
				uaWOMarkers(t, p, 0, 1)
				if err := applyWithFeatures(ctx, p, []featureMigration{featureMigrations[1]}); err != nil {
					t.Fatal(err)
				}
				uaWOAbsent(t, p)
				uaWOMarkers(t, p, 0, 1)
			} else {
				if order == "26_to_28_to_late27" {
					uaWOAbsent(t, p)
					uaWOMarkers(t, p, 0, 1)
					if err := applyWithFeatures(ctx, p, registry); err != nil {
						t.Fatal(err)
					}
					uaWOMarkers(t, p, 1, 1)
					uaWOSeedOperating(t, p, s)
					before = uaWOOperatingSnapshot(t, p)
				}
				for _, features := range [][]featureMigration{featureMigrations, registry, registry, featureMigrations} {
					if err := applyWithFeatures(ctx, p, features); err != nil {
						t.Fatal(err)
					}
				}
				if uaWOOperatingSnapshot(t, p) != before {
					t.Fatal("operating sentinels changed after repeat/late migrations")
				}
				uaWOMarkers(t, p, 1, 1)
				uaWOConstraintBehavior(t, p, s)
			}
			uaWOOff(t, p)
			uaWOSourceUnchanged(t, p, s)
		})
	}
}
func uaWOExpectedSQLFailure(t *testing.T, p *pgxpool.Pool, code, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	tx, err := p.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tx.Exec(ctx, sql, args...)
	var failure *pgconn.PgError
	rollbackErr := tx.Rollback(ctx)
	if !errors.As(err, &failure) || failure.Code != code {
		t.Fatalf("expected SQLSTATE%s, got %v", code, err)
	}
	if rollbackErr != nil {
		t.Fatal(rollbackErr)
	}
}
func uaWOConstraintBehavior(t *testing.T, p *pgxpool.Pool, s uaWOSource) {
	t.Helper()
	before := uaWOOperatingSnapshot(t, p)
	uaWOExpectedSQLFailure(t, p, "23503", uaWOIntervalInsert, int64(702), s.OtherWell, "operating", nil, s.Actor, s.Work)
	uaWOExpectedSQLFailure(t, p, "23514", uaWOIntervalInsert, int64(702), s.Well, "broken", nil, s.Actor, s.Work)
	uaWOExpectedSQLFailure(t, p, "23514", uaWOIntervalInsert, int64(702), s.Well, "operating", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), s.Actor, s.Work)
	uaWOExpectedSQLFailure(t, p, "23503", `INSERT INTO operating_event(well_id,interval_id,action,revision,timeline_revision,effective_at,recorded_at,actor,reason,after_payload,request_id) VALUES($1,701,'correct',2,2,'2026-11-01','2026-11-02','{}','Synthetic','{}','b1234567-1234-1234-1234-123456789abc')`, s.OtherWell)
	uaWOExpectedSQLFailure(t, p, "23514", `INSERT INTO operating_receipt(actor_account_id,request_id,digest,payload,recorded_at) VALUES($1,'b1234567-1234-1234-1234-123456789abc','bad','{}','2026-11-02')`, s.Actor)
	for _, sql := range []string{`UPDATE operating_event SET reason='changed' WHERE id=801`, `DELETE FROM operating_event WHERE id=801`, `UPDATE operating_receipt SET payload='{"changed":true}'`, `DELETE FROM operating_receipt`} {
		uaWOExpectedSQLFailure(t, p, "P0001", sql)
	}
	if uaWOOperatingSnapshot(t, p) != before {
		t.Fatal("failed constraints/immutable operations changed saved rows")
	}
}
func TestUAOperatingStatesMarkedLineage(t *testing.T) {
	p, s := uaWOBase26(t)
	ctx := context.Background()
	uaWOInstall27(t, p)
	if err := applyWithFeatures(ctx, p, []featureMigration{featureMigrations[1]}); err != nil {
		t.Fatal(err)
	}
	uaWOSeedOperating(t, p, s)
	uaWOExec(t, p, `INSERT INTO ua_policy_notice(subject_id,policy_version,acknowledged_at) VALUES($1,'synthetic-lineage','2026-11-02')`, s.Actor)
	uaBefore := uaWOSnapshot(t, p, `SELECT jsonb_build_object('activation',(SELECT to_jsonb(a) FROM ua_activation a),'notice',(SELECT jsonb_agg(to_jsonb(n)) FROM ua_policy_notice n))::text`)
	for _, damage := range []struct{ sql, repair string }{{`DROP INDEX operating_event_well`, `CREATE INDEX operating_event_well ON operating_event(well_id,recorded_at DESC,id DESC)`}, {`ALTER TABLE operating_interval DROP COLUMN last_confirmed_at`, ""}} {
		uaWOExec(t, p, damage.sql)
		operatingBefore := uaWOOperatingSnapshot(t, p)
		err := applyWithFeatures(ctx, p, uaWO27Registry(t))
		if err == nil || !strings.Contains(err.Error(), "feature lineage 27") {
			t.Fatalf("marked damaged27 accepted or wrong error: %v", err)
		}
		uaWOMarkers(t, p, 1, 1)
		uaWOOff(t, p)
		uaWOSourceUnchanged(t, p, s)
		if uaWOOperatingSnapshot(t, p) != operatingBefore || uaWOSnapshot(t, p, `SELECT jsonb_build_object('activation',(SELECT to_jsonb(a) FROM ua_activation a),'notice',(SELECT jsonb_agg(to_jsonb(n)) FROM ua_policy_notice n))::text`) != uaBefore {
			t.Fatal("failed migration transaction changed sentinels")
		}
		if damage.repair != "" {
			uaWOExec(t, p, damage.repair)
		}
	}
}
