package migrations

import (
	"context"
	"testing"
)

func TestModelAlertTaskSchema31UpgradeAndConstraints(t *testing.T) {
	p, s := uaWOBase26(t)
	ctx := context.Background()
	if e := applyWithFeatures(ctx, p, featureMigrations[:4]); e != nil {
		t.Fatal(e)
	}
	uaWOExec(t, p, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,due_date,org_kind,app_scope,cohort_version)VALUES($1,$1,'personal','keep','2026-11-20','organization','research','')`, s.Actor)
	before := uaWOSnapshot(t, p, `SELECT jsonb_agg(to_jsonb(t)-'source_kind'-'priority'-'assignment_required'-'completion_conclusion'-'source_cohort_version')::text FROM ua_task t`)
	for i := 0; i < 2; i++ {
		if e := Apply(ctx, p); e != nil {
			t.Fatal(e)
		}
	}
	after := uaWOSnapshot(t, p, `SELECT jsonb_agg(to_jsonb(t)-'source_kind'-'priority'-'assignment_required'-'completion_conclusion'-'source_cohort_version')::text FROM ua_task t`)
	if before != after {
		t.Fatal("legacy bytes changed")
	}
	uaWOExpectedSQLFailure(t, p, "23514", `UPDATE ua_task SET priority='urgent'`)
	uaWOExpectedSQLFailure(t, p, "23514", `UPDATE ua_task SET completion_conclusion='yes'`)
	var version int
	if e := p.QueryRow(ctx, `SELECT max(version) FROM backend_schema_migration`).Scan(&version); e != nil || version != CurrentVersion {
		t.Fatalf("version %d %v", version, e)
	}
}
func TestModelAlertTaskLineageRejectsMissingForeignKey(t *testing.T) {
	p, _ := uaWOBase26(t)
	ctx := context.Background()
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	uaWOExec(t, p, `ALTER TABLE ua_model_task_alert DROP CONSTRAINT ua_model_task_alert_task_id_fkey`)
	if e := Apply(ctx, p); e == nil {
		t.Fatal("missing model source FK accepted")
	}
}

func TestModelAlertTaskTTLPartialMaintenanceLineage(t *testing.T) {
	p, s := uaWOBase26(t)
	ctx := context.Background()
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	uaWOExec(t, p, `INSERT INTO ua_task(assignee_id,visibility,status,title,due_date,org_kind,app_scope,cohort_version,well_id,terminal_at,source_kind,source_cohort_version)VALUES($1,'managed','completed','Expired','2026-11-20','organization','research','',$2,now()-interval '366 days','model_alert','source-v1')`, s.Actor, s.Well)
	if e := Apply(ctx, p); e != nil {
		t.Fatal("expired child-only maintenance blocked migration", e)
	}
}
