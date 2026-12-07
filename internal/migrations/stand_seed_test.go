package migrations

import (
	"context"
	"testing"
)

func TestStandSeedUpgrade29AndReapplyPreservesOldContext(t *testing.T) {
	p, s := uaWOBase26(t)
	ctx := context.Background()
	if e := applyWithFeatures(ctx, p, featureMigrations[:3]); e != nil {
		t.Fatal(e)
	}
	uaWOExec(t, p, `INSERT INTO app_cohort(version,manifest_sha256)VALUES('dev100-v1',repeat('a',64))`)
	uaWOExec(t, p, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, s.Actor)
	uaWOExec(t, p, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$1,'ua.work.employee.read','cohort','dev100-v1','organization')`, s.Actor)
	for i := 0; i < 3; i++ {
		uaWOExec(t, p, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,app_scope,cohort_version)VALUES($1,$1,'personal','Keep','Old task','2026-11-20','organization','cohort','dev100-v1')`, s.Actor)
	}
	before := uaWOSnapshot(t, p, `SELECT jsonb_build_object('tasks',(SELECT jsonb_agg((to_jsonb(t)-'source_kind'-'priority'-'assignment_required'-'completion_conclusion'-'source_cohort_version') ORDER BY task_id) FROM ua_task t),'grants',(SELECT jsonb_agg(to_jsonb(g)) FROM ua_employee_grant g),'notice',(SELECT jsonb_agg(to_jsonb(n)) FROM ua_policy_notice n),'manifest',(SELECT manifest_sha256 FROM app_cohort WHERE version='dev100-v1'))::text`)
	for i := 0; i < 2; i++ {
		if e := Apply(ctx, p); e != nil {
			t.Fatal(e)
		}
	}
	after := uaWOSnapshot(t, p, `SELECT jsonb_build_object('tasks',(SELECT jsonb_agg((to_jsonb(t)-'source_kind'-'priority'-'assignment_required'-'completion_conclusion'-'source_cohort_version') ORDER BY task_id) FROM ua_task t),'grants',(SELECT jsonb_agg(to_jsonb(g)) FROM ua_employee_grant g),'notice',(SELECT jsonb_agg(to_jsonb(n)) FROM ua_policy_notice n),'manifest',(SELECT manifest_sha256 FROM app_cohort WHERE version='dev100-v1'))::text`)
	if before != after {
		t.Fatal("old UA context rows changed")
	}
	var count int
	if e := p.QueryRow(ctx, `SELECT expected_count FROM app_cohort WHERE version='dev100-v1'`).Scan(&count); e != nil || count != 100 {
		t.Fatal("legacy default", count, e)
	}
	uaWOExpectedSQLFailure(t, p, "P0001", `UPDATE app_cohort SET expected_count=1100 WHERE version='dev100-v1'`)
	uaWOExpectedSQLFailure(t, p, "23514", `INSERT INTO app_cohort(version,manifest_sha256,expected_count)VALUES('bad',repeat('b',64),0)`)
	uaWOSourceUnchanged(t, p, s)
	uaWOExec(t, p, `ALTER TABLE stand_seed_operation DROP CONSTRAINT stand_seed_operation_request_id_key`)
	if e := Apply(ctx, p); e == nil {
		t.Fatal("missing journal unique identity accepted as valid30")
	}

}
