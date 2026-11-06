package integration

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestUAOriginImmutableSQLAuthority(t *testing.T) {
	p, _, ctx, _, _ := uaProductFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO equipment_passport_preview(owner_id,epoch,app_scope,cohort_version,source,digest,expires_at)VALUES(1,1,'research','','manual',repeat('a',64),now()+interval '1 hour');INSERT INTO equipment_passport_receipt(owner_id,request_id,target_well_ids,preview_id,digest,app_scope,cohort_version,source,payload,ua_origin)VALUES(1,gen_random_uuid(),ARRAY[1]::bigint[],1,repeat('a',64),'research','','manual','{"preserve":"original domain bytes"}',decode('ff','hex'))`); e != nil {
		t.Fatal(e)
	}
	role := "ua_app_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	roleSQL := pgx.Identifier{role}.Sanitize()
	if _, e := p.Exec(ctx, `CREATE ROLE `+roleSQL+` LOGIN PASSWORD 'ua-only-synthetic';`); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		_, _ = p.Exec(context.Background(), `DROP OWNED BY `+roleSQL)
		_, _ = p.Exec(context.Background(), `DROP ROLE `+roleSQL)
	})
	var schema string
	if e := p.QueryRow(ctx, `SELECT current_schema()`).Scan(&schema); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `GRANT USAGE ON SCHEMA `+pgx.Identifier{schema}.Sanitize()+` TO `+roleSQL+`;GRANT SELECT,UPDATE,DELETE ON equipment_passport_receipt TO `+roleSQL); e != nil {
		t.Fatal(e)
	}
	cfg := p.Config().Copy()
	cfg.ConnConfig.User = role
	cfg.ConnConfig.Password = "ua-only-synthetic"
	app, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer app.Close()
	tx, e := app.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `SET LOCAL pulse.ua_maintenance=on`); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `UPDATE equipment_passport_receipt SET ua_origin=NULL`); e == nil {
		t.Fatal("GUC manufactured SQL privilege")
	}
	_ = tx.Rollback(ctx)
	// Privileged owner can clear only UA metadata, and only with explicit maintenance context.
	tx, e = p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL pulse.ua_maintenance=on`); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `UPDATE equipment_passport_receipt SET ua_origin=NULL`); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	var original bool
	if e = p.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(payload='{"preserve":"original domain bytes"}'::jsonb AND ua_origin IS NULL)FROM equipment_passport_receipt`).Scan(&original); e != nil || !original {
		t.Fatal("receipt domain payload mutated", e)
	}
	for _, query := range []string{`UPDATE equipment_passport_receipt SET payload='{}'::jsonb`, `DELETE FROM equipment_passport_receipt`} {
		tx, e := p.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(ctx, `SET LOCAL pulse.ua_maintenance=on`); e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(ctx, query); e == nil {
			t.Fatal(fmt.Sprint("privileged history mutation accepted"))
		}
		_ = tx.Rollback(ctx)
	}
}

func TestUATaskHistoryRequiresSeparateMaintenanceSQLAuthority(t *testing.T) {
	p, r, ctx, _, today := uaProductFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,due_date,org_kind,app_scope,cohort_version,status,terminal_at)VALUES(1,1,'personal','Expired synthetic','2026-11-05','organization','research','','completed',now()-interval '366 days');INSERT INTO ua_task_event(task_id,revision,actor_id,action,after_state)VALUES(1,1,1,'create','{"status":"assigned"}')`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `DELETE FROM ua_task_event`); e == nil {
		t.Fatal("ordinary history delete")
	}
	if _, e := p.Exec(ctx, `UPDATE ua_task_event SET reason='changed'`); e == nil {
		t.Fatal("ordinary history update")
	}
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	if _, e := r.SweepUA(opctx, today.Add(12*time.Hour), 1000); e != nil {
		t.Fatal("privileged TTL cannot erase history", e)
	}
	var count int
	if e := p.QueryRow(ctx, `SELECT count(*)FROM ua_task_event`).Scan(&count); e != nil || count != 0 {
		t.Fatal(count, e)
	}
}
