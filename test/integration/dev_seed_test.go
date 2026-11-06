package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/effitech-pulse/pulse-backend/internal/bootstrap"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDevSeedRealDomainAndReadyNoOp(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("own TEST_DATABASE_URL required")
	}
	ctx := context.Background()
	admin, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer admin.Close()
	if _, e = admin.Exec(ctx, `CREATE SCHEMA dev_stand`); e != nil {
		t.Fatal(e)
	}
	defer admin.Exec(ctx, `DROP SCHEMA IF EXISTS dev_dataset CASCADE;DROP SCHEMA IF EXISTS dev_ingress CASCADE;DROP SCHEMA dev_stand CASCADE`)
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal(e)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	p, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	if e = migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	plan, e := service.PlanDevSeed(domain.DefaultDevSeedOptions())
	if e != nil {
		t.Fatal(e)
	}
	creds := make([]domain.DevCredential, 10)
	for i, v := range plan.Personas {
		creds[i] = domain.DevCredential{Login: v.Login, Password: "Devstand synthetic password 2026"}
	}
	r := postgres.New(p).WithExecutionProfile("local", "cohort")
	target := uuid.NewString()

	if _, e = p.Exec(ctx, `INSERT INTO well(unitek_id,armits_id,ngdu,department)VALUES(-1,-1,0,0)`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ApplyDevScaffold(ctx, plan, creds, target); e == nil {
		t.Fatal("foreign row accepted")
	}
	if _, e = p.Exec(ctx, `DELETE FROM well`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE work_record_activation SET mode='active',generation=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ApplyDevScaffold(ctx, plan, creds, target); e == nil {
		t.Fatal("changed singleton accepted")
	}
	if _, e = p.Exec(ctx, `UPDATE work_record_activation SET mode='off',generation=0`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE role_id=(SELECT id FROM auth_role WHERE builtin_key='admin') AND permission_key='wells.read'`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ApplyDevScaffold(ctx, plan, creds, target); e == nil {
		t.Fatal("builtin drift accepted")
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,'wells.read' FROM auth_role WHERE builtin_key='admin'`); e != nil {
		t.Fatal(e)
	}

	for _, change := range []string{"generation=2", "policy_approved=true,policy_version='p1'", "restore_ready=true", "ledger_watermark=1,ledger_digest=repeat('a',64)"} {
		if _, e = p.Exec(ctx, "UPDATE ua_activation SET "+change); e != nil {
			t.Fatal(e)
		}
		if _, e = r.ApplyDevScaffold(ctx, plan, creds, target); e == nil {
			t.Fatal("changed UA singleton accepted", change)
		}
		if _, e = p.Exec(ctx, `UPDATE ua_activation SET generation=1,policy_approved=false,policy_version='',restore_ready=false,ledger_watermark=0,ledger_digest=''`); e != nil {
			t.Fatal(e)
		}
	}

	cancelled, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	_, cancelErr := r.ApplyDevScaffold(cancelled, plan, creds, target)
	cancel()
	if cancelErr == nil {
		t.Fatal("cancelled COPY committed")
	}
	var partial bool
	if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM dev_seed_manifest) OR EXISTS(SELECT 1 FROM well) OR EXISTS(SELECT 1 FROM auth_role WHERE name='dev.seed.bootstrap.work.v1')`).Scan(&partial); e != nil || partial {
		t.Fatal("partial scaffold after cancellation", partial, e)
	}
	if _, e = r.ApplyDevScaffold(ctx, plan, creds, target); e != nil {
		t.Fatal(e)
	}
	var binding []byte
	if e = p.QueryRow(ctx, `SELECT receipt FROM dev_seed_operation WHERE operation_key='bootstrap-work'`).Scan(&binding); e != nil {
		t.Fatal(e)
	}
	var b struct {
		AdminID, RoleID int64
		Permissions     []domain.Permission
		Fingerprint     string
	}
	if e = json.Unmarshal(binding, &b); e != nil || len(b.Permissions) != 6 || len(b.Fingerprint) != 64 {
		t.Fatal(string(binding), e)
	}
	var assignments, usersWithRole int
	if e = p.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE user_id=(SELECT id FROM auth_user WHERE login='demo.admin')) FROM auth_user_role WHERE role_id=(SELECT id FROM auth_role WHERE name='dev.seed.bootstrap.work.v1')`).Scan(&assignments, &usersWithRole); e != nil || assignments != 1 || usersWithRole != 1 {
		t.Fatal(assignments, usersWithRole, e)
	}

	client, e := bootstrap.NewDevDomainClient(r, creds)
	if e != nil {
		t.Fatal(e)
	}
	crash := &devCrashClient{inner: client, p: p}
	if _, e = service.PopulateDevDataset(ctx, plan, crash, r); e == nil {
		t.Fatal("injected unknown-commit failure missing")
	}
	var firstCount int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM work_record WHERE effect='applied_replacement'`).Scan(&firstCount); e != nil || firstCount != 1 {
		t.Fatal(firstCount, e)
	}
	if _, e = p.Exec(ctx, `UPDATE work_preview SET expires_at=clock_timestamp()-interval '1 minute' WHERE id=(SELECT preview_id FROM dev_seed_operation WHERE operation_key='work-replacements/000')`); e != nil {
		t.Fatal(e)
	}

	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	access.WithRBACMode(domain.RBACEnforce)
	_, token, e := access.Login(ctx, creds[0].Login, creds[0].Password, "recovery-test")
	if e != nil {
		t.Fatal(e)
	}
	principal, e := access.Identify(ctx, token)
	if e != nil {
		t.Fatal(e)
	}
	actor := domain.WithRBACMode(domain.WithPrincipal(ctx, principal), domain.RBACEnforce)
	if _, e = r.SetWorkActivation(actor, uuid.NewString(), "writes_paused"); e != nil {
		t.Fatal(e)
	}
	if _, e = r.SetWorkActivation(actor, uuid.NewString(), "active"); e != nil {
		t.Fatal(e)
	}

	if _, e = p.Exec(ctx, `UPDATE auth_user SET name='Manual pending drift' WHERE login='demo.tech.a1'`); e != nil {
		t.Fatal(e)
	}
	if _, e = service.PopulateDevDataset(ctx, plan, client, r); e == nil {
		t.Fatal("pending drift accepted")
	}
	var pending string
	if e = p.QueryRow(ctx, `SELECT state FROM dev_seed_manifest`).Scan(&pending); e != nil || pending != "pending" {
		t.Fatal(pending, e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET name=$1 WHERE login='demo.tech.a1'`, plan.Personas[2].Name); e != nil {
		t.Fatal(e)
	}

	readyCrash := &devReadyCrashJournal{DevSeedJournal: r}
	if _, e = service.PopulateDevDataset(ctx, plan, client, readyCrash); e == nil {
		t.Fatal("missing failure after verify receipt before ready")
	}
	var verifyState string
	if e = p.QueryRow(ctx, `SELECT state FROM dev_seed_operation WHERE operation_key='verify'`).Scan(&verifyState); e != nil || verifyState != "completed" {
		t.Fatal("verify receipt was not durable", verifyState, e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET job_title='Manual drift after verify receipt' WHERE login='demo.tech.a1'`); e != nil {
		t.Fatal(e)
	}
	if _, e = service.PopulateDevDataset(ctx, plan, client, r); e == nil {
		t.Fatal("completed verify receipt bypassed current pending profile drift")
	}
	if e = p.QueryRow(ctx, `SELECT state FROM dev_seed_manifest`).Scan(&pending); e != nil || pending != "pending" {
		t.Fatal("drift promoted pending dataset", pending, e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET job_title='Синтетический сотрудник' WHERE login='demo.tech.a1'`); e != nil {
		t.Fatal(e)
	}
	if _, e = service.PopulateDevDataset(ctx, plan, client, r); e != nil {
		t.Fatal(e)
	}

	if e = r.PublishDevReadViews(ctx, target, ""); e != nil {
		t.Fatal(e)
	}
	if e = r.ValidateDevReady(ctx, uuid.NewString()); e == nil {
		t.Fatal("foreign target ready")
	}
	if e = r.ValidateDevReady(ctx, target); e != nil {
		t.Fatal(e)
	}
	if e = r.PublishDevReadViews(ctx, target, "postgres"); e == nil {
		t.Fatal("privileged reader accepted")
	}

	reader := "dev_ro_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	quoted := pgx.Identifier{reader}.Sanitize()
	if _, e = p.Exec(ctx, "CREATE ROLE "+quoted+" NOLOGIN"); e != nil {
		t.Fatal(e)
	}
	defer func() { _, _ = p.Exec(ctx, "DROP OWNED BY "+quoted); _, _ = p.Exec(ctx, "DROP ROLE "+quoted) }()
	if e = r.PublishDevReadViews(ctx, target, reader); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, "GRANT UPDATE ON dev_dataset.identity TO "+quoted); e != nil {
		t.Fatal(e)
	}
	if e = r.PublishDevReadViews(ctx, target, reader); e == nil {
		t.Fatal("writable reader accepted")
	}
	var writable bool
	if e = p.QueryRow(ctx, `SELECT has_table_privilege($1,'dev_dataset.identity','UPDATE')`, reader).Scan(&writable); e != nil || !writable {
		t.Fatal("refusal repaired/changed preexisting grant", writable, e)
	}
	if _, e = p.Exec(ctx, "REVOKE UPDATE ON dev_dataset.identity FROM "+quoted); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, "GRANT UPDATE(target_id) ON dev_dataset.identity TO "+quoted); e != nil {
		t.Fatal(e)
	}
	if e = r.PublishDevReadViews(ctx, target, reader); e == nil {
		t.Fatal("column-writable reader accepted")
	}
	if _, e = p.Exec(ctx, "REVOKE UPDATE(target_id) ON dev_dataset.identity FROM "+quoted); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `CREATE VIEW dev_dataset.extra_secret AS SELECT target_id FROM dev_stand.dev_seed_manifest`); e != nil {
		t.Fatal(e)
	}
	if e = r.PublishDevReadViews(ctx, target, reader); e == nil {
		t.Fatal("foreign view accepted")
	}
	var exposed bool
	if e = p.QueryRow(ctx, `SELECT has_table_privilege($1,'dev_dataset.extra_secret','SELECT')`, reader).Scan(&exposed); e != nil || exposed {
		t.Fatal("foreign view exposed", exposed, e)
	}
	if _, e = p.Exec(ctx, `DROP VIEW dev_dataset.extra_secret`); e != nil {
		t.Fatal(e)
	}
	if e = r.PublishDevReadViews(ctx, target, reader); e != nil {
		t.Fatal(e)
	}

	if _, e = p.Exec(ctx, "GRANT SELECT(login) ON dev_stand.auth_user TO "+quoted); e != nil {
		t.Fatal(e)
	}
	if e = r.PublishDevReadViews(ctx, target, reader); e == nil {
		t.Fatal("underlying app column grant accepted")
	}
	if _, e = p.Exec(ctx, "REVOKE SELECT(login) ON dev_stand.auth_user FROM "+quoted); e != nil {
		t.Fatal(e)
	}
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, "SET LOCAL ROLE "+quoted); e != nil {
		t.Fatal(e)
	}
	var visible int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM dev_dataset.identity`).Scan(&visible); e != nil || visible != 1 {
		t.Fatal(visible, e)
	}
	if _, e = tx.Exec(ctx, `UPDATE dev_dataset.identity SET target_id=target_id`); e == nil {
		t.Fatal("reader can update identity")
	}
	_ = tx.Rollback(ctx)
	var rows, bytes int64
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM telemetry_measurement),(SELECT sum(pg_total_relation_size(format('%I.%I',schemaname,tablename))) FROM pg_tables WHERE schemaname='dev_stand')`).Scan(&rows, &bytes); e != nil {
		t.Fatal(e)
	}
	if rows > 216000 || rows < 210000 || bytes > 3*1024*1024*1024 {
		t.Fatal(rows, bytes)
	}
	t.Logf("actual telemetry=%d app_schema_bytes=%d", rows, bytes)

	var users, wells, components, works, failures int
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM auth_user),(SELECT count(*) FROM well),(SELECT count(*) FROM equipment_passport_component),(SELECT count(*) FROM work_record),(SELECT count(*) FROM telemetry_collection_log WHERE outcome='failed')`).Scan(&users, &wells, &components, &works, &failures); e != nil {
		t.Fatal(e)
	}
	if users != 10 || wells != 100 || components != 273 || works != 138 || failures != 2 {
		t.Fatal(users, wells, components, works, failures)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET name='Manual user name',password_hash='manually changed' WHERE login='demo.admin'`); e != nil {
		t.Fatal(e)
	}

	if _, e = p.Exec(ctx, `DELETE FROM auth_user_role WHERE role_id=(SELECT id FROM auth_role WHERE name='dev.seed.bootstrap.work.v1')`); e != nil {
		t.Fatal(e)
	}
	result, e := r.ApplyDevScaffold(ctx, plan, creds, target)
	if e != nil || !result.NoOp || result.State != "ready" {
		t.Fatal(result, e)
	}
	var restored int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM auth_user_role WHERE role_id=(SELECT id FROM auth_role WHERE name='dev.seed.bootstrap.work.v1')`).Scan(&restored); e != nil || restored != 0 {
		t.Fatal("ready replay restored grant", restored, e)
	}

}

type devCrashClient struct {
	inner   service.DevDomainClient
	p       *pgxpool.Pool
	crashed bool
}

func (c *devCrashClient) ExecuteDevOperation(ctx context.Context, p domain.DevSeedPlan, op domain.DevSeedOperation) ([]byte, error) {
	if op.Kind != "work-replacements" || c.crashed {
		return c.inner.ExecuteDevOperation(ctx, p, op)
	}
	c.crashed = true
	_, e := c.p.Exec(ctx, `CREATE FUNCTION dev_test_crash() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF OLD.operation_key='work-replacements/000' AND NEW.state='completed' THEN RAISE EXCEPTION 'injected_after_commit';END IF;RETURN NEW;END $$;CREATE TRIGGER dev_test_crash BEFORE UPDATE ON dev_seed_operation FOR EACH ROW EXECUTE FUNCTION dev_test_crash()`)
	if e != nil {
		return nil, e
	}
	raw, e := c.inner.ExecuteDevOperation(ctx, p, op)
	_, cleanup := c.p.Exec(ctx, `DROP TRIGGER dev_test_crash ON dev_seed_operation;DROP FUNCTION dev_test_crash()`)
	if cleanup != nil {
		return nil, cleanup
	}
	if e == nil {
		return nil, fmt.Errorf("crash trigger did not fire")
	}
	return raw, e
}

// devReadyCrashJournal моделирует сбой уже после durable verify receipt.
type devReadyCrashJournal struct {
	service.DevSeedJournal
	crashed bool
}

func (j *devReadyCrashJournal) CompleteDevPhase(ctx context.Context, dataset, phase string, ready bool) error {
	if ready && !j.crashed {
		j.crashed = true
		return fmt.Errorf("injected_after_verify_receipt_before_ready")
	}
	return j.DevSeedJournal.CompleteDevPhase(ctx, dataset, phase, ready)
}
