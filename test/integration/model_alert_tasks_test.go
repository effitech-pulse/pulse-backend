package integration

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestModelAlertTaskPublicationEpisode(t *testing.T) {
	p := testDB(t)
	ctx := legacyResearchFixtureContext()
	r := postgres.New(p).WithModelAlertTasks(true, "research", "")
	actor := rbacReadUser(t, p, "Орлова Валерия Ивановна", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read", "risks.read", "alerts.read", "alerts.review")
	if _, e := p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET tasks=true,restore_ready=true,policy_approved=true,policy_version='p1',cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	members := []domain.Well{}
	for i := 0; i < 100; i++ {
		u := int64(-900000 - i)
		name := "Орлова Валерия Ивановна"
		w, e := r.CreateWell(ctx, domain.Well{UnitekID: &u, NGDU: -900, Department: -900, FundType: "presentation", Active: true, Responsible: &name})
		if e != nil {
			t.Fatal(e)
		}
		members = append(members, w)
	}
	if _, e := r.CaptureCohort(ctx, "auto-v1"); e != nil {
		t.Fatal(e)
	}
	failPublication := false
	saved := map[int64]domain.CohortSnapshot{}
	publish := func(verdict string) int64 {
		t.Helper()
		l, ok, e := r.Reserve(ctx)
		if e != nil || !ok {
			t.Fatal(e)
		}
		defer l.Close()
		id, e := l.BeginCohort(ctx, "test", "auto-v1")
		if e != nil {
			t.Fatal(e)
		}
		sid := fmt.Sprintf("auto-%d", id)
		now := time.Now().UTC()
		s := domain.CohortSnapshot{Profile: "cohort", CohortVersion: "auto-v1", RunID: &id, SnapshotID: &sid, AsOf: &now, ProvenanceStatus: "partial", OutcomeCompleteness: "complete"}
		for i, w := range members {
			o := domain.CohortOutcome{AppWellID: w.ID, Metadata: w, Status: "insufficient", ReasonCode: "no_data"}
			if i == 0 {
				o.Status = "scored"
				o.Result = &domain.UploadResult{Verdict: verdict, LatestRisk: .8}
			}
			s.Outcomes = append(s.Outcomes, o)
		}
		if e = l.(service.CohortRunLease).PersistCohort(ctx, id, s); e != nil {
			if !failPublication {
				t.Fatal(e)
			}
			if e = l.Fail(ctx, id, "injected"); e != nil {
				t.Fatal(e)
			}
			return id
		}
		if failPublication {
			t.Fatal("fault/gate did not abort publication")
		}
		saved[id] = s
		return id
	}

	// Publication failure after task insert must roll back snapshot, alerts, task and source together.
	if _, e := p.Exec(ctx, `CREATE FUNCTION fail_auto_task() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'injected';END $$;CREATE TRIGGER fail_auto_task BEFORE INSERT ON ua_task_event FOR EACH ROW EXECUTE FUNCTION fail_auto_task()`); e != nil {
		t.Fatal(e)
	}
	failPublication = true
	publish("watch")
	var absent int
	if e := p.QueryRow(ctx, `SELECT(SELECT count(*) FROM ua_task)+(SELECT count(*) FROM ua_model_task_alert)+(SELECT count(*) FROM ml_alert)+(SELECT count(*) FROM ml_run_snapshot)`).Scan(&absent); e != nil || absent != 0 {
		t.Fatal("partial publish", absent, e)
	}
	if _, e := p.Exec(ctx, `DROP TRIGGER fail_auto_task ON ua_task_event;UPDATE ua_activation SET restore_ready=false`); e != nil {
		t.Fatal(e)
	}
	publish("watch")
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true`); e != nil {
		t.Fatal(e)
	}
	failPublication = false
	firstRun := publish("watch")
	var task, assignee, revision int64
	var priority, scope, source string
	if e := p.QueryRow(ctx, `SELECT task_id,assignee_id,revision,priority,app_scope,source_cohort_version FROM ua_task`).Scan(&task, &assignee, &revision, &priority, &scope, &source); e != nil {
		t.Fatal(e)
	}
	if assignee != actor || priority != "normal" || scope != "research" || source != "auto-v1" {
		t.Fatal(assignee, priority, scope, source)
	}

	if _, e := p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, actor); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	personal := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &a}), domain.RBACEnforce)
	svc, e := service.NewUATasks(r, service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Работа в Pulse", EmployeeRecipients: []string{"Уполномоченный руководитель"}}})
	if e != nil {
		t.Fatal(e)
	}
	first, e := svc.Get(personal, task)
	if e != nil {
		t.Fatal(e)
	}
	if first.Source == nil || first.Source.FirstRunID == nil || first.Source.AlertCount != 1 {
		t.Fatalf("source %+v", first.Source)
	}
	started, e := svc.Command(personal, task, domain.UATaskCommand{RequestID: uaReq(9001), ExpectedRevision: 1, Action: "start"})
	if e != nil {
		t.Fatal(e)
	}
	var reviewStatus string
	if e = p.QueryRow(ctx, `SELECT state->>'status' FROM case_review WHERE kind='alert'`).Scan(&reviewStatus); e != nil || reviewStatus != "in_progress" {
		t.Fatal(reviewStatus, e)
	}
	_ = started
	publish("alert")
	publish("watch")
	publish("norm")
	var count int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM ua_model_task_alert WHERE task_id=$1`, task).Scan(&count); e != nil || count != 3 {
		t.Fatal(count, e)
	}
	if e := p.QueryRow(ctx, `SELECT revision,priority FROM ua_task WHERE task_id=$1`, task).Scan(&revision, &priority); e != nil || priority != "high" || revision != 4 {
		t.Fatal(priority, revision, e)
	}
	updated, e := svc.Get(personal, task)
	if e != nil {
		t.Fatal(e)
	}
	if updated.Source.FirstAlertID == nil || *updated.Source.FirstAlertID != *first.Source.FirstAlertID || *updated.Source.LatestAlertID == *first.Source.FirstAlertID {
		t.Fatal("source first/latest changed incorrectly")
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='alerts.read' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)`, actor); e != nil {
		t.Fatal(e)
	}
	hidden, e := svc.Get(personal, task)
	if e != nil {
		t.Fatal(e)
	}
	if hidden.Source == nil || hidden.Source.Availability != "unavailable" || hidden.Source.FirstAlertID != nil || hidden.Source.AlertCount != 0 {
		t.Fatal("source ACL leak", hidden.Source)
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,'alerts.read' FROM auth_user_role WHERE user_id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	note, conclusion := "Проверено", "confirmed"
	if _, e = svc.Command(personal, task, domain.UATaskCommand{RequestID: uaReq(9002), ExpectedRevision: 4, Action: "complete", CompletionNote: &note}); e == nil {
		t.Fatal("missing conclusion accepted")
	}
	completed, e := svc.Command(personal, task, domain.UATaskCommand{RequestID: uaReq(9003), ExpectedRevision: 4, Action: "complete", CompletionNote: &note, CompletionConclusion: &conclusion})
	if e != nil {
		t.Fatal(e)
	}
	if completed.Task.Status != "completed" {
		t.Fatal(completed.Task.Status)
	}
	var closed int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM case_review WHERE state->>'status'='closed' AND state->>'conclusion'='confirmed'`).Scan(&closed); e != nil || closed != 3 {
		t.Fatal(closed, e)
	}
	publish("watch")
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task`).Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
	// Replaying an old snapshot after terminal task never creates an episode.
	oldLease, ok, e := r.Reserve(ctx)
	if e != nil || !ok {
		t.Fatal(e)
	}
	if e = oldLease.(service.CohortRunLease).PersistCohort(ctx, firstRun, saved[firstRun]); e != nil {
		t.Fatal(e)
	}
	oldLease.Close()
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task`).Scan(&count); e != nil || count != 2 {
		t.Fatal("old replay created task", count, e)
	}
	var latestAlert, latestTask int64
	if e = p.QueryRow(ctx, `SELECT max(alert_id),max(task_id) FROM ua_model_task_alert`).Scan(&latestAlert, &latestTask); e != nil {
		t.Fatal(e)
	}
	if _, e = svc.Command(personal, latestTask, domain.UATaskCommand{RequestID: uaReq(9005), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal("new episode cannot start", e)
	}
	reviews := service.NewReviews(r).WithCatalog(r)
	if _, e = reviews.Update(personal, "alert", fmt.Sprint(latestAlert), nil, domain.ReviewInput{RequestID: uaReq(9004), Revision: 1, Status: "closed", Owner: "Орлова", Conclusion: "not_confirmed", Comment: "Проверено по месту"}, domain.ReviewActor{ID: fmt.Sprint(actor), Name: "Орлова Валерия Ивановна", Authenticated: true}); e != nil {
		t.Fatal(e)
	}
	var latestStatus string
	if e = p.QueryRow(ctx, `SELECT status FROM ua_task WHERE task_id=$1`, latestTask).Scan(&latestStatus); e != nil || latestStatus != "completed" {
		t.Fatal("inverse sync", latestStatus, e)
	}

	// Strict surname mismatch remains pending; existing explicit employee grants route a manager queue without a manager graph.
	if _, e = p.Exec(ctx, `UPDATE well SET responsible='Орлова' WHERE id=$1`, members[0].ID); e != nil {
		t.Fatal(e)
	}
	publish("watch")
	var pending int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_model_task_alert WHERE task_id IS NULL`).Scan(&pending); e != nil || pending != 1 {
		t.Fatal("missing owner not pending", pending, e)
	}
	manager := rbacReadUser(t, p, "Руководитель Отдела", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "ua.work.employee.read", "ua.tasks.employee.manage", "wells.read", "risks.read", "alerts.read", "alerts.review")
	if _, e = p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, manager); e != nil {
		t.Fatal(e)
	}
	for _, permission := range []string{"ua.work.employee.read", "ua.tasks.employee.manage"} {
		if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,$3,'research','','organization')`, manager, actor, permission); e != nil {
			t.Fatal(e)
		}
	}
	publish("norm")
	operator := uaMaintenanceContext(t, p, r, ctx, actor)
	input := domain.ModelTaskOperatorInput{Action: "reconcile", SourceCohortVersion: "auto-v1"}
	preview, e := r.ModelAlertTaskOperator(operator, domain.UAScope{AppScope: "research", PolicyVersion: "p1"}, input)
	if e != nil {
		t.Fatal(e)
	}
	if len(preview.Items) != 1 {
		t.Fatal("pending after norm missing", preview.Items)
	}
	input.Apply = true
	input.ExpectedRunID = preview.RunID
	input.ExpectedSnapshotID = preview.SnapshotID
	input.ExpectedSHA256 = preview.SHA256
	if _, e = r.ModelAlertTaskOperator(operator, domain.UAScope{AppScope: "research", PolicyVersion: "p1"}, input); e != nil {
		t.Fatal(e)
	}
	publish("alert")
	var queueTask int64
	if e = p.QueryRow(ctx, `SELECT task_id FROM ua_task WHERE assignee_id=$1 AND assignment_required`, manager).Scan(&queueTask); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, manager); e != nil {
		t.Fatal(e)
	}
	ma, e := r.Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	managerCtx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &ma}), domain.RBACEnforce)
	queue, e := svc.Get(managerCtx, queueTask)
	if e != nil {
		t.Fatal(e)
	}
	if queue.Actions.Start || queue.Actions.Complete || !queue.Actions.Reassign {
		t.Fatal("queue actions", queue.Actions)
	}
	reassigned, e := svc.Command(managerCtx, queueTask, domain.UATaskCommand{RequestID: uaReq(9010), ExpectedRevision: queue.Revision, Action: "reassign", AssigneeID: &actor, DueDate: "2026-11-25", Reason: "Назначен технолог"})
	if e != nil {
		t.Fatal(e)
	}
	if reassigned.Task.AssignmentRequired || reassigned.Task.AssigneeID != actor {
		t.Fatal("queue not assigned")
	}
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_model_task_alert WHERE task_id=$1`, queueTask).Scan(&count); e != nil || count != 2 {
		t.Fatal("pending interval", count, e)
	}

	// A profile edit committed while publication waits for its preflight user lock invalidates the frame.
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SELECT id FROM auth_user WHERE id=$1 FOR UPDATE`, actor); e != nil {
		t.Fatal(e)
	}
	failPublication = true
	done := make(chan int64, 1)
	go func() { done <- publish("watch") }()
	deadline := time.Now().Add(5 * time.Second)
	waiting := false
	for time.Now().Before(deadline) {
		if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%auth_user%' AND pid<>pg_backend_pid())`).Scan(&waiting); e != nil {
			t.Fatal(e)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("publication did not reach preflight lock")
	}
	if _, e = tx.Exec(ctx, `UPDATE auth_user SET name='Орлова Новое Имя' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("publication failed to release after routing edit")
	}
	failPublication = false
	var bindingsAfter int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_model_task_alert WHERE task_id=$1`, queueTask).Scan(&bindingsAfter); e != nil || bindingsAfter != 2 {
		t.Fatal("stale frame published", bindingsAfter, e)
	}

}

func TestModelAlertTaskDurableNonScoredPublication(t *testing.T) {
	p, ctx, r, v := cohortJobSetup(t)
	r.WithModelAlertTasks(true, "research", "")
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET tasks=true,restore_ready=true,policy_approved=true,policy_version='p1',cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	job, e := r.AcceptCohortJob(ctx, v)
	if e != nil {
		t.Fatal(e)
	}
	claim, e := r.ClaimCohortJob(ctx, cohortMessage(t, p, job.ID), "11111111111111111111111111111111")
	if e != nil || claim == nil {
		t.Fatal(e)
	}
	defer claim.Close()
	for i := 0; i < 100; i++ {
		renewCohortFixture(t, ctx, r, claim.Lease(), i)
		x, e := r.NextCohortMember(ctx, claim.Lease())
		if e != nil || x == nil {
			t.Fatal(i, e)
		}
		if e = r.CheckpointCohortMember(ctx, claim.Lease(), cohortMarkerCheckpoint(t, *x)); e != nil {
			t.Fatal(e)
		}
	}
	started := time.Now()
	result, e := r.FinishCohortJob(ctx, claim.Lease(), nil)
	elapsed := time.Since(started)
	if e != nil || result.Status.State != domain.CohortJobSucceeded {
		t.Fatal(result, e)
	}
	var states, tasks int
	if e = p.QueryRow(ctx, `SELECT(SELECT count(*) FROM ua_model_task_state),(SELECT count(*) FROM ua_task)`).Scan(&states, &tasks); e != nil || states != 100 || tasks != 0 {
		t.Fatal(states, tasks, e)
	}
	t.Logf("enabled durable publication100 elapsed=%s (budget10s)", elapsed)
}
