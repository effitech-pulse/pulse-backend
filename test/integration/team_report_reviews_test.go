package integration

import (
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// A return later accepted must never improve first-attempt quality; decisions
// at the exclusive boundary must remain pending in the historical drilldown.
func TestTeamReportReviewGolden(t *testing.T) {
	p, _, ctx, actor := uaTasksFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) SELECT $1,$1,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_task_review_tracking SET started_at='2026-11-01Z'`); e != nil {
		t.Fatal(e)
	}
	r := postgres.New(p)
	a, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &a})
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	svc, e := service.NewUATasks(r, uaIngestOptions(&now, domain.UAIngestLimits{}))
	if e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 13; i++ {
		task, e := svc.Create(ctx, domain.UATaskCreate{RequestID: uaReq(65000 + i), Visibility: "managed", AssigneeID: &actor, Title: "Результат", DueDate: "2026-12-11"})
		if e != nil {
			t.Fatal(e)
		}
		var sid int64
		e = p.QueryRow(ctx, `INSERT INTO ua_task_submission(task_id,attempt_no,attempt_number,completion_revision,submitted_at,submitted_by,assignee_id,snapshot) SELECT task_id,1,1,2,'2026-12-02Z',$2::bigint,$2::bigint,jsonb_build_object('title',title,'due_date',due_date::text,'status','completed','assignee',jsonb_build_object('account_id',($2::bigint)::text,'display_name','Исполнитель','active',true),'links','[]'::jsonb) FROM ua_task WHERE task_id=$1 RETURNING submission_id`, task.Task.ID, actor).Scan(&sid)
		if e != nil {
			t.Fatal(e)
		}
		kind := "accepted"
		if i >= 8 {
			kind = "returned"
		}
		if i < 10 {
			if _, e = p.Exec(ctx, `INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,reason,task_revision)VALUES($1,$2,$3,'2026-12-03Z',CASE WHEN $2='returned' THEN 'Исправить' END,2)`, sid, kind, actor); e != nil {
				t.Fatal(e)
			}
		}
		if i == 10 {
			if _, e = p.Exec(ctx, `INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,task_revision)VALUES($1,'accepted',$2,'2026-12-07T21:00:00Z',2)`, sid, actor); e != nil {
				t.Fatal(e)
			}
		}
	}
	now = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	q := domain.TeamReportQuery{From: "2026-12-01", To: "2026-12-08", EmployeeID: &actor}
	report, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	quality := report.Employees[0].Quality
	if !quality.Available || quality.FirstAcceptancePercent == nil || *quality.FirstAcceptancePercent != "80.0" {
		t.Fatalf("quality %+v", quality)
	}
	for metric, want := range map[string]int{"first_accepted": 8, "first_returned": 2, "first_reviewed": 10, "closing_pending_reviews": 3, "other_review_decisions": 0} {
		dq := q
		dq.Metric = metric
		dq.Limit = 100
		dq.ExpectedViewID = report.ViewID
		rows, e := svc.TeamReportDetails(ctx, dq)
		if e != nil || len(rows.Items) != want {
			t.Fatalf("%s: %d want %d %v", metric, len(rows.Items), want, e)
		}
		for _, row := range rows.Items {
			if row.Review == nil {
				t.Fatal("missing frozen submission")
			}
			if metric == "closing_pending_reviews" && (row.Review.State != "pending" || row.Review.Resolution != nil || row.Review.Actions.Accept || row.Action != "pending") {
				t.Fatalf("future verdict leaked %+v", row)
			}
		}
	}

	// Historical attribution does not grant access to an inaccessible current task.
	hidden := rbacReadUser(t, p, "review-report-hidden", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	if _, e = p.Exec(ctx, `UPDATE ua_task SET assignee_id=$1 WHERE task_id=(SELECT task_id FROM ua_task_submission ORDER BY submission_id LIMIT 1)`, hidden); e != nil {
		t.Fatal(e)
	}
	restricted, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if metricValue(restricted.Employees[0].Quality.FirstAccepted) != "7" || metricValue(restricted.Employees[0].Quality.FirstReviewed) != "9" {
		t.Fatalf("current task permission %+v", restricted)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task SET assignee_id=$1 WHERE task_id=(SELECT task_id FROM ua_task_submission ORDER BY submission_id LIMIT 1)`, actor); e != nil {
		t.Fatal(e)
	}
	// A later acceptance after a first return belongs only to other decisions.
	if _, e = p.Exec(ctx, `WITH old AS (SELECT s.* FROM ua_task_submission s JOIN ua_task_submission_resolution x USING(submission_id) WHERE x.kind='returned' ORDER BY submission_id LIMIT 1),new AS (INSERT INTO ua_task_submission(task_id,attempt_no,attempt_number,completion_revision,submitted_at,submitted_by,assignee_id,snapshot) SELECT task_id,2,2,3,'2026-12-04Z',submitted_by,assignee_id,snapshot FROM old RETURNING submission_id) INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,task_revision)SELECT submission_id,'accepted',$1,'2026-12-05Z',3 FROM new`, actor); e != nil {
		t.Fatal(e)
	}
	repeated, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if *repeated.Employees[0].Quality.FirstAcceptancePercent != "80.0" || metricValue(repeated.Employees[0].Quality.OtherReviewDecisions) != "1" {
		t.Fatalf("repeat %+v", repeated)
	}
	// A withdrawal creates no review decision.
	if _, e = p.Exec(ctx, `INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,reason,task_revision) SELECT submission_id,'withdrawn',$1,'2026-12-04Z','Снято',2 FROM ua_task_submission WHERE submission_id=(SELECT max(submission_id) FROM ua_task_submission WHERE attempt_no=1)`, actor); e != nil {
		t.Fatal(e)
	}
	withdrawn, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if metricValue(withdrawn.Employees[0].Quality.FirstReviewed) != "10" || metricValue(withdrawn.Employees[0].Quality.ClosingPendingReviews) != "2" || metricValue(withdrawn.Employees[0].Quality.OtherReviewDecisions) != "1" {
		t.Fatalf("withdrawn %+v", withdrawn)
	}

	// Unknown legacy numbering remains visible separately; it must not make
	// the coverage of newly tracked decisions incomplete.
	now = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	legacy, e := svc.Create(ctx, domain.UATaskCreate{RequestID: uaReq(65100), Visibility: "managed", AssigneeID: &actor, Title: "Старая история", DueDate: "2026-12-11"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `WITH new AS (INSERT INTO ua_task_submission(task_id,attempt_no,completion_revision,submitted_at,submitted_by,assignee_id,snapshot) SELECT task_id,1,2,'2026-12-02Z',$2,$2,jsonb_build_object('title',title,'links','[]'::jsonb) FROM ua_task WHERE task_id=$1 RETURNING submission_id) INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,task_revision)SELECT submission_id,'accepted',$2,'2026-12-05Z',2 FROM new`, legacy.Task.ID, actor); e != nil {
		t.Fatal(e)
	}
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `SET LOCAL pulse.ua_maintenance='on'`); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `DELETE FROM ua_task_event WHERE task_id=$1`, legacy.Task.ID); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	now = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	unknown, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if !unknown.Employees[0].Quality.Coverage.Complete || metricValue(unknown.Employees[0].Quality.OtherReviewDecisions) != "2" || metricValue(unknown.Employees[0].Quality.FirstReviewed) != "10" {
		t.Fatalf("unknown legacy %+v", unknown.Employees[0].Quality)
	}

	now = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	captured, e := svc.Create(ctx, domain.UATaskCreate{RequestID: uaReq(65101), Visibility: "managed", AssigneeID: &actor, Title: "Потерянная сдача", DueDate: "2026-12-11"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = svc.Command(ctx, captured.Task.ID, domain.UATaskCommand{RequestID: uaReq(65102), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	note := "Готово"
	if _, e = svc.Command(ctx, captured.Task.ID, domain.UATaskCommand{RequestID: uaReq(65103), ExpectedRevision: 2, Action: "complete", CompletionNote: &note}); e != nil {
		t.Fatal(e)
	}
	tx, e = p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `SET LOCAL pulse.ua_maintenance='on'`); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `DELETE FROM ua_task_submission WHERE task_id=$1`, captured.Task.ID); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	now = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	missing, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if missing.Employees[0].Quality.Coverage.Complete || missing.Employees[0].Quality.Coverage.Reason == nil || *missing.Employees[0].Quality.Coverage.Reason != "history_incomplete" || missing.Employees[0].Quality.FirstAcceptancePercent != nil {
		t.Fatalf("lost capture %+v", missing.Employees[0].Quality)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task_review_tracking SET started_at='2026-12-02Z'`); e != nil {
		t.Fatal(e)
	}
	partial, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if partial.Employees[0].Quality.Available || partial.Employees[0].Quality.FirstAcceptancePercent != nil || partial.Employees[0].Quality.Coverage.Complete {
		t.Fatalf("cutoff %+v", partial)
	}
	dq := q
	dq.Metric = "first_reviewed"
	dq.ExpectedViewID = report.ViewID
	dq.Limit = 100
	if _, e = svc.TeamReportDetails(ctx, dq); e == nil {
		t.Fatal("stale cutoff view accepted")
	}
	if _, e = p.Exec(ctx, `UPDATE ua_employee_grant SET revoked_at=now() WHERE permission='ua.work.employee.read'`); e != nil {
		t.Fatal(e)
	}
	revoked, e := svc.TeamReport(ctx, q)
	if e == nil && len(revoked.Employees) > 0 {
		t.Fatal("revoked employee disclosed")
	}
	if _, e = svc.TeamReportDetails(ctx, dq); e == nil {
		t.Fatal("revoked detail disclosed")
	}

}
