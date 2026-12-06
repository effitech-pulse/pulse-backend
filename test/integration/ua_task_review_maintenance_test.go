package integration

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUATaskReviewErasureRetainsVerdictAndAttemptIdentity(t *testing.T) {
	for _, subject := range []int64{1, 2} {
		t.Run(map[int64]string{1: "submitter", 2: "reviewer"}[subject], func(t *testing.T) {
			p, r, ctx, _, today := uaProductFixture(t)
			now := today.Add(12 * time.Hour)
			operatorCtx := uaMaintenanceContext(t, p, r, ctx, 3-subject)
			var task, submission int64
			if e := p.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,status,title,due_date,org_kind,app_scope,cohort_version,terminal_at)VALUES(1,1,'managed','completed','Результат','2026-11-05','organization','research','',$1)RETURNING task_id`, now).Scan(&task); e != nil {
				t.Fatal(e)
			}
			if e := p.QueryRow(ctx, `INSERT INTO ua_task_submission(task_id,attempt_no,attempt_number,completion_revision,submitted_at,submitted_by,assignee_id,snapshot)VALUES($1,1,1,3,$2,1,1,'{"completion":{"kind":"self_reported","note":"Частный результат"},"links":[]}')RETURNING submission_id`, task, now).Scan(&submission); e != nil {
				t.Fatal(e)
			}
			if _, e := p.Exec(ctx, `INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,task_revision)VALUES($1,'accepted',2,$2,3)`, submission, now); e != nil {
				t.Fatal(e)
			}
			ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
			if e != nil {
				t.Fatal(e)
			}
			operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
			if e != nil {
				t.Fatal(e)
			}
			if _, e = operator.EraseSubject(operatorCtx, domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(920), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: subject}); e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 100; i++ {
				v, e := r.SweepUA(operatorCtx, now, 1)
				if e != nil {
					t.Fatal(e)
				}
				if v.Changed > 1 {
					t.Fatal("unbounded", v)
				}
				if !v.More {
					break
				}
			}
			var kind string
			var actor, assignee *int64
			var completion *string
			if e = p.QueryRow(ctx, `SELECT x.kind,x.actor_id,s.assignee_id,s.snapshot->'completion'->>'note' FROM ua_task_submission s JOIN ua_task_submission_resolution x USING(submission_id) WHERE s.submission_id=$1`, submission).Scan(&kind, &actor, &assignee, &completion); e != nil {
				t.Fatal(e)
			}
			if kind != "accepted" {
				t.Fatal("verdict disappeared", kind)
			}
			if subject == 2 && (actor != nil || assignee == nil || completion == nil || *completion != "Частный результат") {
				t.Fatal("reviewer erasure changed submission", actor, assignee, completion)
			}
			if subject == 1 && (assignee != nil || completion != nil) {
				t.Fatal("subject text survived", assignee, completion)
			}
		})
	}
}

func TestUATaskReviewRetentionIsBoundedByLatestTerminalTask(t *testing.T) {
	p, r, ctx, _, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	operatorCtx := uaMaintenanceContext(t, p, r, ctx, 2)
	var oldTask, openTask int64
	if e := p.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,status,title,due_date,org_kind,app_scope,cohort_version,terminal_at)VALUES(1,1,'managed','completed','Старое','2026-11-05','organization','research','',$1::timestamptz-interval '366 days')RETURNING task_id`, now).Scan(&oldTask); e != nil {
		t.Fatal(e)
	}
	if e := p.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,due_date,org_kind,app_scope,cohort_version)VALUES(1,1,'managed','Переоткрытое','2026-11-05','organization','research','')RETURNING task_id`).Scan(&openTask); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_task_submission(task_id,attempt_no,attempt_number,completion_revision,submitted_at,submitted_by,assignee_id,snapshot)SELECT x,1,1,3,$3::timestamptz-interval '500 days',1,1,'{}'::jsonb FROM unnest(ARRAY[$1::bigint,$2::bigint])x`, oldTask, openTask, now); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,task_revision)SELECT submission_id,'accepted',2,$1,3 FROM ua_task_submission`, now); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 100; i++ {
		v, e := r.SweepUA(operatorCtx, now, 1)
		if e != nil {
			t.Fatal(e)
		}
		if v.Changed > 1 {
			t.Fatal("unbounded", v)
		}
		if !v.More {
			break
		}
	}
	var old, retained int
	if e := p.QueryRow(ctx, `SELECT count(*) FILTER(WHERE task_id=$1),count(*) FILTER(WHERE task_id=$2) FROM ua_task_submission`, oldTask, openTask).Scan(&old, &retained); e != nil || old != 0 || retained != 1 {
		t.Fatal(old, retained, e)
	}
}
