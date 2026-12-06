package integration

import (
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"sync"
	"testing"
	"time"
)

func TestUATaskReviewSubmissionLifecycle(t *testing.T) {
	p, s, ctx, actor := uaTasksFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,'ua.tasks.employee.manage' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	// Personal completion must remain outside the review ledger.
	v, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(880), Visibility: "personal", Title: "Личное", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.Command(ctx, v.Task.ID, domain.UATaskCommand{RequestID: uaReq(881), ExpectedRevision: 1, Action: "start"})
	if e != nil {
		t.Fatal(e)
	}
	note := "Готово"
	_, e = s.Command(ctx, v.Task.ID, domain.UATaskCommand{RequestID: uaReq(882), ExpectedRevision: 2, Action: "complete", CompletionNote: &note})
	if e != nil {
		t.Fatal(e)
	}
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_submission`).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}

func TestUATaskReviewReturnReplayAndResubmission(t *testing.T) {
	p, s, managerCtx, manager := uaTasksFixture(t)
	r := postgres.New(p)
	if _, e := p.Exec(managerCtx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, manager); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(managerCtx, manager)
	if e != nil {
		t.Fatal(e)
	}
	managerCtx = domain.WithPrincipal(managerCtx, domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &a})
	employee := rbacReadUser(t, p, "review-employee", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	if _, e = p.Exec(managerCtx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) SELECT $2,$1,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k`, employee, manager); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(managerCtx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, employee); e != nil {
		t.Fatal(e)
	}
	ea, e := r.Authorization(managerCtx, employee)
	if e != nil {
		t.Fatal(e)
	}
	employeeCtx := domain.WithPrincipal(managerCtx, domain.Principal{AccountID: &employee, Authenticated: true, Mechanism: "session", Authorization: &ea})
	created, e := s.Create(managerCtx, domain.UATaskCreate{RequestID: uaReq(890), Visibility: "managed", AssigneeID: &employee, Title: "Проверить", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	id := created.Task.ID
	if _, e = s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(891), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	note := "Готовый результат"
	completed, e := s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(892), ExpectedRevision: 2, Action: "complete", CompletionNote: &note})
	if e != nil {
		t.Fatal(e)
	}
	if completed.Task.ResultReview.PendingSubmissionID == nil {
		t.Fatal("missing submission", completed)
	}
	sid := *completed.Task.ResultReview.PendingSubmissionID
	scope := domain.UAScope{Principal: domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &a}, AppScope: "research", PolicyVersion: "p1", Now: time.Date(2026, 11, 4, 13, 0, 0, 0, time.UTC)}
	reason := "Нужна проверка"
	in := domain.UATaskReviewCommand{RequestID: uaReq(893), ExpectedRevision: 3, SubmissionID: sid, Verdict: "returned", Reason: &reason}
	selfScope := scope
	selfScope.Principal = *func() *domain.Principal { p, _ := domain.CurrentPrincipal(employeeCtx); return &p }()
	if _, e = r.ReviewTask(employeeCtx, selfScope, id, in); e == nil {
		t.Fatal("self-review allowed")
	}
	if _, e = p.Exec(managerCtx, `CREATE FUNCTION fail_review_resolution()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'forced resolution failure';END$$;CREATE TRIGGER fail_review_resolution BEFORE INSERT ON ua_task_submission_resolution FOR EACH ROW EXECUTE FUNCTION fail_review_resolution()`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ReviewTask(managerCtx, scope, id, in); e == nil {
		t.Fatal("forced failure accepted")
	}
	var revision int64
	if e = p.QueryRow(managerCtx, `SELECT revision FROM ua_task WHERE task_id=$1`, id).Scan(&revision); e != nil || revision != 3 {
		t.Fatal("partial reopen", revision, e)
	}
	var receipts int
	if e = p.QueryRow(managerCtx, `SELECT count(*) FROM ua_task_command WHERE actor_id=$1 AND request_id=$2::uuid`, manager, in.RequestID).Scan(&receipts); e != nil || receipts != 0 {
		t.Fatal("partial receipt", receipts, e)
	}
	if _, e = p.Exec(managerCtx, `DROP TRIGGER fail_review_resolution ON ua_task_submission_resolution;DROP FUNCTION fail_review_resolution()`); e != nil {
		t.Fatal(e)
	}
	returned, e := r.ReviewTask(managerCtx, scope, id, in)
	if e != nil {
		t.Fatal(e)
	}
	if returned.Task.Status != "assigned" || returned.Task.Revision != 4 || returned.Task.DueDate != "2026-11-05" || returned.Task.AssigneeID != employee || returned.Submission.State != "returned" || returned.Submission.Completion == nil || *returned.Submission.Completion.Note != note {
		t.Fatalf("%+v", returned)
	}
	replay, e := r.ReviewTask(managerCtx, scope, id, in)
	if e != nil || !replay.Replay || replay.Receipt != returned.Receipt {
		t.Fatal(replay, e)
	}
	in.Verdict = "accepted"
	in.Reason = nil
	if _, e = r.ReviewTask(managerCtx, scope, id, in); e == nil {
		t.Fatal("payload reuse accepted")
	}
	if _, e = s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(894), ExpectedRevision: 4, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	next, e := s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(895), ExpectedRevision: 5, Action: "complete", CompletionNote: &note})
	if e != nil {
		t.Fatal(e)
	}
	in = domain.UATaskReviewCommand{RequestID: uaReq(896), ExpectedRevision: 6, SubmissionID: *next.Task.ResultReview.PendingSubmissionID, Verdict: "accepted"}
	var wg sync.WaitGroup
	results := make(chan domain.UATaskReviewResult, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			cmd := in
			cmd.RequestID = uaReq(896 + i)
			v, e := r.ReviewTask(managerCtx, scope, id, cmd)
			results <- v
			errs <- e
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	var accepted domain.UATaskReviewResult
	success, conflicts := 0, 0
	for e := range errs {
		if e == nil {
			success++
		} else {
			conflicts++
		}
	}
	for v := range results {
		if v.Receipt.RequestID != "" {
			accepted = v
		}
	}
	if success != 1 || conflicts != 1 {
		t.Fatal("concurrent verdicts", success, conflicts)
	}
	if accepted.Task.Status != "completed" || accepted.Task.Revision != 6 || accepted.Submission.AttemptNumber == nil || *accepted.Submission.AttemptNumber != 2 {
		t.Fatal(accepted)
	}
	if _, e = s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(898), ExpectedRevision: 6, Action: "reopen", Reason: "Обычная доработка", DueDate: "2026-11-05"}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(899), ExpectedRevision: 7, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	third, e := s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(900), ExpectedRevision: 8, Action: "complete", CompletionNote: &note})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Command(employeeCtx, id, domain.UATaskCommand{RequestID: uaReq(901), ExpectedRevision: 9, Action: "reopen", Reason: "Снятие без вердикта", DueDate: "2026-11-05"}); e != nil {
		t.Fatal(e)
	}
	var state string
	if e = p.QueryRow(managerCtx, `SELECT kind FROM ua_task_submission_resolution WHERE submission_id=$1`, third.Task.ResultReview.PendingSubmissionID).Scan(&state); e != nil || state != "withdrawn" {
		t.Fatal(state, e)
	}
	var n int
	if e = p.QueryRow(managerCtx, `SELECT count(*) FROM ua_task_submission_resolution WHERE kind='returned'`).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
}

func TestUATaskReviewSubmissionKeepsFrozenLinkSet(t *testing.T) {
	p, s, ctx, owner := uaTasksFixture(t)
	r := postgres.New(p)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.tasks.employee.manage','ua.work.employee.read'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, owner); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)SELECT $1,$1,k,'research','','organization' FROM unnest(ARRAY['ua.tasks.employee.manage','ua.work.employee.read'])k`, owner); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, owner)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &owner, Authenticated: true, Mechanism: "session", Authorization: &a})
	created, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(930), Visibility: "managed", AssigneeID: &owner, Title: "Со ссылкой", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	var frozen int64
	if e = p.QueryRow(ctx, `INSERT INTO ua_task_result_link(task_id,source_kind,source_key,protected_locator,created_revision)VALUES($1,'manual_check','frozen',convert_to('{}','UTF8'),1)RETURNING link_id`, created.Task.ID).Scan(&frozen); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(931), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	note := "Источники могут стать недоступны"
	if _, e = s.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(932), ExpectedRevision: 2, Action: "complete", CompletionNote: &note}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(933), ExpectedRevision: 3, Action: "unlink", LinkID: frozen, Reason: "Изменён текущий список"}); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_task_result_link(task_id,source_kind,source_key,protected_locator,created_revision)VALUES($1,'manual_check','later',convert_to('{}','UTF8'),4)`, created.Task.ID); e != nil {
		t.Fatal(e)
	}
	page, e := s.Submissions(ctx, domain.UATaskReviewQuery{TaskID: created.Task.ID, Limit: 10})
	if e != nil {
		t.Fatal(e)
	}
	if len(page.Items) != 1 || len(page.Items[0].Links) != 1 || page.Items[0].Links[0].LinkID != frozen || page.Items[0].Links[0].Availability != "unavailable" || page.Items[0].Links[0].Result != nil {
		t.Fatal(page)
	}
}
