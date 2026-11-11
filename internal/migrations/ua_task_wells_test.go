package migrations

import (
	"context"
	"testing"
)

func TestUATaskWellsUpgrade28PreservesHistoryAndReceipts(t *testing.T) {
	p, s := uaWOBase26(t)
	ctx := context.Background()
	if err := applyWithFeatures(ctx, p, featureMigrations[:2]); err != nil {
		t.Fatal(err)
	}
	for _, id := range []any{nil, s.Well, int64(9007199254740993)} {
		uaWOExec(t, p, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,app_scope,cohort_version,well_id,created_at,updated_at) VALUES($1,$1,'personal','Keep','history','2026-11-20','organization','research','', $2,now(),now())`, s.Actor, id)
	}
	uaWOExec(t, p, `INSERT INTO ua_task_event(task_id,revision,actor_id,action,after_state)SELECT task_id,1,$1,'create','{"well_id":"9007199254740993","kept":"old"}'::jsonb FROM ua_task`, s.Actor)
	uaWOExec(t, p, `INSERT INTO ua_task_command(actor_id,request_id,fingerprint,task_id,applied_revision,action,changed)SELECT $1,gen_random_uuid(),decode(repeat('ab',32),'hex'),task_id,1,'create',true FROM ua_task`, s.Actor)
	facts := uaWOSnapshot(t, p, `SELECT jsonb_build_object('events',(SELECT jsonb_agg((to_jsonb(e)-'actor_kind') ORDER BY event_id)FROM ua_task_event e),'commands',(SELECT jsonb_agg(to_jsonb(c) ORDER BY task_id)FROM ua_task_command c))::text`)
	before := uaWOSnapshot(t, p, `SELECT jsonb_agg((to_jsonb(t)-'source_kind'-'priority'-'assignment_required'-'completion_conclusion'-'source_cohort_version') ORDER BY task_id)::text FROM ua_task t`)
	if err := Apply(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, p); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM ua_task_well`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("membership=%d: %v", n, err)
	}
	if got := uaWOSnapshot(t, p, `SELECT jsonb_agg((to_jsonb(t)-'source_kind'-'priority'-'assignment_required'-'completion_conclusion'-'source_cohort_version') ORDER BY task_id)::text FROM ua_task t`); got != before {
		t.Fatal("task rows changed")
	}
	if got := uaWOSnapshot(t, p, `SELECT jsonb_build_object('events',(SELECT jsonb_agg((to_jsonb(e)-'actor_kind') ORDER BY event_id)FROM ua_task_event e),'commands',(SELECT jsonb_agg(to_jsonb(c) ORDER BY task_id)FROM ua_task_command c))::text`); got != facts {
		t.Fatal("history or receipts changed")
	}
	uaWOExpectedSQLFailure(t, p, "23505", `INSERT INTO ua_task_well SELECT task_id,well_id,2 FROM ua_task_well LIMIT 1`)
	uaWOExpectedSQLFailure(t, p, "23505", `INSERT INTO ua_task_well SELECT task_id,well_id+1,position FROM ua_task_well LIMIT 1`)
	uaWOExpectedSQLFailure(t, p, "23514", `INSERT INTO ua_task_well VALUES(1,1,0)`)
	uaWOExpectedSQLFailure(t, p, "23514", `INSERT INTO ua_task_well VALUES(1,1,101)`)
	uaWOExpectedSQLFailure(t, p, "23503", `INSERT INTO ua_task_well VALUES(999999,1,1)`)
}

func TestUATaskWellsInvalidPreflightAndLineage(t *testing.T) {
	p, s := uaWOBase26(t)
	ctx := context.Background()
	if e := applyWithFeatures(ctx, p, featureMigrations[:2]); e != nil {
		t.Fatal(e)
	}
	uaWOExec(t, p, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,app_scope,cohort_version,well_id)VALUES($1,$1,'personal','Invalid','','2026-11-20','organization','research','',0)`, s.Actor)
	if e := Apply(ctx, p); e == nil {
		t.Fatal("nonpositive legacy accepted")
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM backend_schema_migration WHERE version=29`).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
	uaWOExec(t, p, `UPDATE ua_task SET well_id=NULL`)
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	for _, damage := range []string{`ALTER TABLE ua_task_well DROP CONSTRAINT ua_task_well_task_id_fkey`, `ALTER TABLE ua_task_well DROP CONSTRAINT ua_task_well_task_id_position_key`, `ALTER TABLE ua_task_well DROP CONSTRAINT ua_task_well_position_check`} {
		tx, e := p.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = tx.Exec(ctx, damage); e != nil {
			t.Fatal(e)
		}
		if e = validateUATaskWellsSchema(ctx, tx); e == nil {
			t.Fatal("damaged membership accepted", damage)
		}
		_ = tx.Rollback(ctx)
	}
}

func TestUATaskWellsPartialMaintenanceLineage(t *testing.T) {
	p, s := uaWOBase26(t)
	ctx := context.Background()
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var task int64
	if e := p.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,status,title,description,due_date,org_kind,app_scope,cohort_version,well_id,terminal_at)VALUES($1,$1,'personal','completed','Expired','','2026-11-20','organization','research','',$2,now()-interval '366 days')RETURNING task_id`, s.Actor, s.Well).Scan(&task); e != nil {
		t.Fatal(e)
	}
	uaWOExec(t, p, `INSERT INTO ua_task_well VALUES($1,$2,1)`, task, s.Well)
	// A bounded child-only batch leaves an unreadable parent until later batches.
	uaWOExec(t, p, `DELETE FROM ua_task_well WHERE task_id=$1`, task)
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	// Same malformed projection on a retained active task must still fail.
	uaWOExec(t, p, `UPDATE ua_task SET status='assigned',terminal_at=NULL WHERE task_id=$1`, task)
	if e := Apply(ctx, p); e == nil {
		t.Fatal("active projection mismatch accepted")
	}
	// Personal erasure fences keep this task unreadable throughout child-only batches.
	uaWOExec(t, p, `INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark)VALUES($1,now(),now(),1)`, s.Actor)
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	// A managed task is not covered by the personal-erasure exception.
	uaWOExec(t, p, `UPDATE ua_task SET visibility='managed' WHERE task_id=$1`, task)
	if e := Apply(ctx, p); e == nil {
		t.Fatal("managed erasure weakened projection validation")
	}
	// Expired multiwell100 -> singleton1 is another legitimate partial batch.
	uaWOExec(t, p, `UPDATE ua_task SET status='completed',terminal_at=now()-interval '366 days',well_id=NULL WHERE task_id=$1`, task)
	uaWOExec(t, p, `INSERT INTO ua_task_well SELECT $1,n,n::smallint FROM generate_series(1,100)n`, task)
	uaWOExec(t, p, `DELETE FROM ua_task_well WHERE task_id=$1 AND position>1`, task)
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
}
