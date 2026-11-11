package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/ualedger"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type modelReviewRig struct {
	p       *pgxpool.Pool
	r       *postgres.Repository
	system  context.Context
	owner   int64
	members []domain.Well
	tasks   *service.UATasks
}

func newModelReviewRig(t *testing.T) *modelReviewRig {
	t.Helper()
	p := testDB(t)
	ctx := legacyResearchFixtureContext()
	r := postgres.New(p).WithModelAlertTasks(true, "research", "")
	rbacReadUser(t, p, "unrelated-one", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	rbacReadUser(t, p, "unrelated-two", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	owner := rbacReadUser(t, p, "Орлова Валерия Ивановна", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read", "risks.read", "alerts.read", "alerts.review")
	if _, e := p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, owner); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET tasks=true,restore_ready=true,policy_approved=true,policy_version='p1',cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, owner); e != nil {
		t.Fatal(e)
	}
	fixture := &modelReviewRig{p: p, r: r, system: ctx, owner: owner}
	for i := 0; i < 100; i++ {
		u := int64(-900000 - i)
		name := "Орлова Валерия Ивановна"
		w, e := r.CreateWell(ctx, domain.Well{UnitekID: &u, NGDU: -900, Department: -900, FundType: "presentation", Active: true, Responsible: &name})
		if e != nil {
			t.Fatal(e)
		}
		fixture.members = append(fixture.members, w)
	}
	if _, e := r.CaptureCohort(ctx, "review-v1"); e != nil {
		t.Fatal(e)
	}
	tasks, e := service.NewUATasks(r, service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Работа в Pulse", EmployeeRecipients: []string{"Уполномоченный руководитель"}}})
	if e != nil {
		t.Fatal(e)
	}
	fixture.tasks = tasks
	return fixture
}
func (f *modelReviewRig) personal(t *testing.T, id int64) context.Context {
	t.Helper()
	a, e := f.r.Authorization(f.system, id)
	if e != nil {
		t.Fatal(e)
	}
	return domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &a}), domain.RBACEnforce)
}
func (f *modelReviewRig) publishE(verdict string, all bool) (int64, error) {
	ctx, cancel := context.WithTimeout(f.system, 10*time.Second)
	defer cancel()
	lease, ok, e := f.r.Reserve(ctx)
	if e != nil {
		return 0, e
	}
	if !ok {
		return 0, fmt.Errorf("fixture publication lock busy")
	}
	defer lease.Close()
	run, e := lease.BeginCohort(ctx, "review-regression", "review-v1")
	if e != nil {
		return 0, e
	}
	sid := fmt.Sprintf("review-%d", run)
	now := time.Now().UTC()
	snapshot := domain.CohortSnapshot{Profile: "cohort", CohortVersion: "review-v1", RunID: &run, SnapshotID: &sid, AsOf: &now, ProvenanceStatus: "partial", OutcomeCompleteness: "complete"}
	for i, w := range f.members {
		o := domain.CohortOutcome{AppWellID: w.ID, Metadata: w, Status: "insufficient", ReasonCode: "no_data"}
		if all || i == 0 {
			o.Status = "scored"
			v := verdict
			if all && i%2 == 1 {
				v = "alert"
			}
			o.Result = &domain.UploadResult{Verdict: v, LatestRisk: .8}
		}
		snapshot.Outcomes = append(snapshot.Outcomes, o)
	}
	e = lease.(service.CohortRunLease).PersistCohort(ctx, run, snapshot)
	if e != nil {
		_ = lease.Fail(context.Background(), run, "fixture_failed")
	}
	return run, e
}
func (f *modelReviewRig) publish(t *testing.T, v string) int64 {
	t.Helper()
	run, e := f.publishE(v, false)
	if e != nil {
		t.Fatal(e)
	}
	return run
}
func (f *modelReviewRig) taskAndAlert(t *testing.T) (int64, int64) {
	t.Helper()
	var task, alert int64
	if e := f.p.QueryRow(f.system, `SELECT task_id,alert_id FROM ua_model_task_alert ORDER BY alert_id DESC LIMIT 1`).Scan(&task, &alert); e != nil {
		t.Fatal(e)
	}
	return task, alert
}
func (f *modelReviewRig) exec(t *testing.T, query string, args ...any) {
	t.Helper()
	if _, e := f.p.Exec(f.system, query, args...); e != nil {
		t.Fatal(e)
	}
}
func (f *modelReviewRig) reconcile(t *testing.T) {
	t.Helper()
	operator := uaMaintenanceContext(t, f.p, f.r, f.system, f.owner)
	scope := domain.UAScope{AppScope: "research", PolicyVersion: "p1"}
	in := domain.ModelTaskOperatorInput{Action: "reconcile", SourceCohortVersion: "review-v1"}
	preview, e := f.r.ModelAlertTaskOperator(operator, scope, in)
	if e != nil {
		t.Fatal(e)
	}
	in.Apply = true
	in.ExpectedRunID = preview.RunID
	in.ExpectedSnapshotID = preview.SnapshotID
	in.ExpectedSHA256 = preview.SHA256
	if _, e = f.r.ModelAlertTaskOperator(operator, scope, in); e != nil {
		t.Fatal(e)
	}
}
func TestModelAlertTaskPendingSeverityReviewRegression(t *testing.T) {
	for _, path := range []string{"reconcile", "next-watch"} {
		t.Run(path, func(t *testing.T) {
			f := newModelReviewRig(t)
			f.exec(t, `UPDATE well SET responsible='Unresolved Person'`)
			first := f.publish(t, "alert")
			f.publish(t, "watch")
			var firstAt time.Time
			if e := f.p.QueryRow(f.system, `SELECT recorded_at FROM ua_model_task_alert WHERE run_id=$1`, first).Scan(&firstAt); e != nil {
				t.Fatal(e)
			}
			expectedDue := firstAt.In(time.FixedZone(domain.UATimezone, 10800)).AddDate(0, 0, 1).Format("2006-01-02")
			f.exec(t, `UPDATE well SET responsible='Орлова Валерия Ивановна'`)
			if path == "reconcile" {
				f.reconcile(t)
			} else {
				f.publish(t, "watch")
			}
			var priority, due string
			var sources int
			if e := f.p.QueryRow(f.system, `SELECT priority,to_char(due_date,'YYYY-MM-DD'),(SELECT count(*) FROM ua_model_task_alert WHERE task_id=t.task_id) FROM ua_task t`).Scan(&priority, &due, &sources); e != nil {
				t.Fatal(e)
			}
			if priority != "high" || due != expectedDue {
				t.Fatalf("pending interval downgraded/prolonged priority=%s due=%s sources=%d", priority, due, sources)
			}
		})
	}
}
func TestModelAlertTaskOptionalInverseReviewAuthority(t *testing.T) {
	for _, condition := range []string{"tasks_off", "notice_absent", "restore_unavailable", "self_revoked"} {
		t.Run(condition, func(t *testing.T) {
			f := newModelReviewRig(t)
			f.publish(t, "watch")
			task, alert := f.taskAndAlert(t)
			f.r.WithModelAlertTasks(false, "research", "")
			switch condition {
			case "tasks_off":
				f.exec(t, `UPDATE ua_activation SET tasks=false`)
			case "notice_absent":
				f.exec(t, `DELETE FROM ua_policy_notice WHERE subject_id=$1`, f.owner)
			case "restore_unavailable":
				f.exec(t, `UPDATE ua_activation SET restore_ready=false`)
			case "self_revoked":
				f.exec(t, `DELETE FROM auth_role_permission WHERE permission_key='ua.tasks.self' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)`, f.owner)
			}
			reviews := service.NewReviews(f.r).WithCatalog(f.r)
			got, e := reviews.Update(f.personal(t, f.owner), "alert", fmt.Sprint(alert), nil, domain.ReviewInput{RequestID: uaReq(99501), Revision: 0, Status: "in_progress", Owner: "Орлова", Comment: "Существующее право на обработку"}, domain.ReviewActor{ID: fmt.Sprint(f.owner), Name: "Орлова", Authenticated: true})
			if e != nil || got.State.Status != "in_progress" {
				t.Fatal("baseline review rejected by optional UA", e)
			}
			var status string
			var revision int64
			if e = f.p.QueryRow(f.system, `SELECT status,revision FROM ua_task WHERE task_id=$1`, task).Scan(&status, &revision); e != nil || status != "assigned" || revision != 1 {
				t.Fatal("ineligible task changed", status, revision, e)
			}
		})
	}
}
func TestModelAlertTaskSourceUpdateRetainsLinkSnapshots(t *testing.T) {
	f := newModelReviewRig(t)
	f.publish(t, "watch")
	task, _ := f.taskAndAlert(t)
	var link int64
	if e := f.p.QueryRow(f.system, `INSERT INTO ua_task_result_link(task_id,source_kind,source_key,protected_locator,actor_account_id,created_revision)VALUES($1,'manual_check','private-fixture','\x00',$2,1)RETURNING link_id`, task, f.owner).Scan(&link); e != nil {
		t.Fatal(e)
	}
	f.publish(t, "alert")
	var before, after []byte
	if e := f.p.QueryRow(f.system, `SELECT before_state->'links',after_state->'links' FROM ua_task_event WHERE task_id=$1 AND action='source_update'`, task).Scan(&before, &after); e != nil {
		t.Fatal(e)
	}
	for _, raw := range [][]byte{before, after} {
		var links []domain.UAResultLink
		if e := json.Unmarshal(raw, &links); e != nil {
			t.Fatal(e)
		}
		if len(links) != 1 || links[0].LinkID != link || links[0].Availability != "unavailable" || links[0].Result != nil {
			t.Fatalf("wrong or leaking history links %s", raw)
		}
	}
	var live int
	if e := f.p.QueryRow(f.system, `SELECT count(*) FROM ua_task_result_link WHERE task_id=$1 AND link_id=$2 AND removed_revision IS NULL`, task, link).Scan(&live); e != nil || live != 1 {
		t.Fatal(live, e)
	}
}
func TestModelAlertTaskHundredScoredPublicationBudget(t *testing.T) {
	f := newModelReviewRig(t)
	started := time.Now()
	_, e := f.publishE("watch", true)
	elapsed := time.Since(started)
	if e != nil {
		t.Fatal(e)
	}
	var total, high, sources int
	if e = f.p.QueryRow(f.system, `SELECT(SELECT count(*) FROM ua_task),(SELECT count(*) FROM ua_task WHERE priority='high'),(SELECT count(*) FROM ua_model_task_alert WHERE task_id IS NOT NULL)`).Scan(&total, &high, &sources); e != nil || total != 100 || high != 50 || sources != 100 {
		t.Fatal(total, high, sources, e)
	}
	if elapsed >= 10*time.Second {
		t.Fatalf("100task publication exceeded10s budget: %s", elapsed)
	}
	t.Logf("100 scored→100 tasks publication elapsed=%s", elapsed)
}
func TestModelAlertTaskNonAssigneeReviewDoesNotActForOwner(t *testing.T) {
	f := newModelReviewRig(t)
	f.publish(t, "watch")
	task, alert := f.taskAndAlert(t)
	reviewer := rbacReadUser(t, f.p, "Другой Технолог", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "risks.read", "alerts.read", "alerts.review")
	f.exec(t, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, reviewer)
	reviews := service.NewReviews(f.r).WithCatalog(f.r)
	_, e := reviews.Update(f.personal(t, reviewer), "alert", fmt.Sprint(alert), nil, domain.ReviewInput{RequestID: uaReq(99502), Revision: 0, Status: "closed", Owner: "Другой Технолог", Conclusion: "confirmed", Comment: "Подтверждено другим рецензентом"}, domain.ReviewActor{ID: fmt.Sprint(reviewer), Name: "Другой Технолог", Authenticated: true})
	if e != nil {
		t.Fatal(e)
	}
	var status string
	var revision int64
	if e = f.p.QueryRow(f.system, `SELECT status,revision FROM ua_task WHERE task_id=$1`, task).Scan(&status, &revision); e != nil || status != "assigned" || revision != 1 {
		t.Fatal(status, revision, e)
	}
	if _, e = f.tasks.Command(f.personal(t, f.owner), task, domain.UATaskCommand{RequestID: uaReq(99503), ExpectedRevision: 1, Action: "start"}); e == nil {
		t.Fatal("owner task silently reopened other's closed review")
	}
}
func TestModelAlertTaskErasureClearsPIIAndOpenCursor(t *testing.T) {
	f := newModelReviewRig(t)
	f.publish(t, "watch")
	task, _ := f.taskAndAlert(t)
	ownerCtx := f.personal(t, f.owner)
	if _, e := f.tasks.Command(ownerCtx, task, domain.UATaskCommand{RequestID: uaReq(99504), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	note, conclusion := "Личное заключение Орловой", "confirmed"
	if _, e := f.tasks.Command(ownerCtx, task, domain.UATaskCommand{RequestID: uaReq(99505), ExpectedRevision: 2, Action: "complete", CompletionNote: &note, CompletionConclusion: &conclusion}); e != nil {
		t.Fatal(e)
	}
	f.publish(t, "watch")
	open, _ := f.taskAndAlert(t)
	if _, e := f.tasks.Command(ownerCtx, open, domain.UATaskCommand{RequestID: uaReq(99506), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	operatorID := rbacReadUser(t, f.p, "Реальный Оператор", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "access.manage_global")
	operatorCtx := uaMaintenanceContext(t, f.p, f.r, f.system, operatorID)
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	operator, e := service.NewUAOperator(f.r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	if _, e = operator.EraseSubject(operatorCtx, domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(99507), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: f.owner}); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 100; i++ {
		progress, e := f.r.SweepUA(operatorCtx, now, 20)
		if e != nil {
			t.Fatal(e)
		}
		if !progress.More {
			break
		}
	}
	var remaining int
	if e = f.p.QueryRow(f.system, `SELECT(SELECT count(*) FROM ua_task WHERE assignee_id=$1 OR completion_note IS NOT NULL OR completion_conclusion IS NOT NULL)+(SELECT count(*) FROM ua_model_task_state WHERE open_task_id IS NOT NULL)+(SELECT count(*) FROM ua_task_event WHERE actor_id=$1 OR(actor_kind='personal' AND actor_id IS NULL))`, f.owner).Scan(&remaining); e != nil || remaining != 0 {
		t.Fatal("model erasure incomplete", remaining, e)
	}
	var history string
	if e = f.p.QueryRow(f.system, `SELECT string_agg(after_state::text,'') FROM ua_task_event`).Scan(&history); e != nil || strings.Contains(history, "Орлов") || strings.Contains(history, "Личное заключение") {
		t.Fatal("PII retained in task history", e)
	}
	f.publish(t, "watch")
	var tasks int
	if e = f.p.QueryRow(f.system, `SELECT count(*) FROM ua_task`).Scan(&tasks); e != nil || tasks != 2 {
		t.Fatal("erased identity restored as new task", tasks, e)
	}
}
func TestModelAlertTaskPublishRacesCompletion(t *testing.T) {
	f := newModelReviewRig(t)
	f.publish(t, "watch")
	task, _ := f.taskAndAlert(t)
	ownerCtx := f.personal(t, f.owner)
	if _, e := f.tasks.Command(ownerCtx, task, domain.UATaskCommand{RequestID: uaReq(99508), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	tx, e := f.p.Begin(f.system)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(f.system)
	if _, e = tx.Exec(f.system, `SELECT 1 FROM ua_model_task_state WHERE open_task_id=$1 FOR UPDATE`, task); e != nil {
		t.Fatal(e)
	}
	published := make(chan error, 1)
	completed := make(chan error, 1)
	note, conclusion := "Проверка завершена", "inconclusive"
	go func() { _, e := f.publishE("alert", false); published <- e }()
	go func() {
		_, e := f.tasks.Command(ownerCtx, task, domain.UATaskCommand{RequestID: uaReq(99509), ExpectedRevision: 2, Action: "complete", CompletionNote: &note, CompletionConclusion: &conclusion})
		completed <- e
	}()
	deadline := time.Now().Add(750 * time.Millisecond)
	blocked := 0
	for time.Now().Before(deadline) {
		if e = f.p.QueryRow(f.system, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%ua_model_task_state%' AND pid<>pg_backend_pid()`).Scan(&blocked); e != nil {
			t.Fatal(e)
		}
		if blocked >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if blocked < 2 {
		t.Fatal("both competing operations did not reach state lock", blocked)
	}
	if e = tx.Commit(f.system); e != nil {
		t.Fatal(e)
	}
	if e = <-published; e != nil {
		t.Fatal("publication race failed", e)
	}
	e = <-completed
	if e != nil {
		var conflict *domain.UAError
		if !errors.As(e, &conflict) || conflict.Kind != domain.Duplicate {
			t.Fatal(e)
		}
		current, e := f.tasks.Get(ownerCtx, task)
		if e != nil {
			t.Fatal(e)
		}
		if current.Status == "in_progress" {
			if _, e = f.tasks.Command(ownerCtx, task, domain.UATaskCommand{RequestID: uaReq(99510), ExpectedRevision: current.Revision, Action: "complete", CompletionNote: &note, CompletionConclusion: &conclusion}); e != nil {
				t.Fatal(e)
			}
		}
	}
	var opened, closed int
	if e = f.p.QueryRow(f.system, `SELECT count(*) FILTER(WHERE status IN('assigned','in_progress')),count(*) FILTER(WHERE status='completed') FROM ua_task`).Scan(&opened, &closed); e != nil || opened > 1 || closed != 1 {
		t.Fatal("inconsistent raced episodes", opened, closed, e)
	}
	var unclosed int
	if e = f.p.QueryRow(f.system, `SELECT count(*) FROM ua_model_task_alert a JOIN ua_task t ON t.task_id=a.task_id LEFT JOIN case_review c ON c.kind='alert' AND c.alert_id=a.alert_id WHERE t.task_id=$1 AND(c.state->>'status' IS DISTINCT FROM 'closed')`, task).Scan(&unclosed); e != nil || unclosed != 0 {
		t.Fatal("partial task/review race commit", unclosed, e)
	}
}

func TestModelAlertTaskRoutingUsesIdentityAndNarrowExplicitManagers(t *testing.T) {
	f := newModelReviewRig(t)
	f.exec(t, `UPDATE well SET responsible='Unresolved Person'`)
	f.publish(t, "alert")
	op := rbacReadUser(t, f.p, "Оператор Доступа", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "access.manage_global")
	operator := uaMaintenanceContext(t, f.p, f.r, f.system, op)
	f.exec(t, `UPDATE auth_user SET organization_scope='{"kind":"department","ngdu_id":-900,"department_id":-900}' WHERE id=$1`, f.owner)
	manager := func(name, org string) int64 {
		id := rbacReadUser(t, f.p, name, org, "ua.tasks.self", "ua.tasks.employee.manage", "ua.work.employee.read", "wells.read", "risks.read", "alerts.read")
		f.exec(t, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, id)
		for _, permission := range []string{"ua.tasks.employee.manage", "ua.work.employee.read"} {
			f.exec(t, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind,ngdu_id,department_id)VALUES($1,$2,$3,'research','','department',-900,-900)`, id, f.owner, permission)
		}
		return id
	}
	department := manager("Руководитель Цеха", `{"kind":"department","ngdu_id":-900,"department_id":-900}`)
	ngdu := manager("Руководитель НГДУ", `{"kind":"ngdu","ngdu_id":-900,"department_id":null}`)
	inspect := func(want int64, queue bool, reason string) {
		t.Helper()
		report, e := f.r.ModelAlertTaskOperator(operator, domain.UAScope{AppScope: "research", PolicyVersion: "p1"}, domain.ModelTaskOperatorInput{Action: "inspect", SourceCohortVersion: "review-v1"})
		if e != nil {
			t.Fatal(e)
		}
		if len(report.Items) != 1 {
			t.Fatal(report.Items)
		}
		got := report.Items[0]
		if want == 0 && got.AssigneeID != nil || want != 0 && (got.AssigneeID == nil || *got.AssigneeID != want) || got.AssignmentRequired != queue {
			t.Fatalf("routing want%d/queue%t got%+v", want, queue, got)
		}
		if reason != "" && (got.RoutingReason == nil || *got.RoutingReason != reason) {
			t.Fatalf("reason want%s got%v", reason, got.RoutingReason)
		}
	}
	f.exec(t, `UPDATE well SET responsible='  ОРЛОВА   Валерия Ивановна  '`)
	inspect(f.owner, false, "")
	f.exec(t, `DELETE FROM auth_role_permission WHERE permission_key='alerts.review' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)`, f.owner)
	f.exec(t, `UPDATE auth_user SET manager_account_id=$2 WHERE id=$1`, f.owner, ngdu)
	inspect(ngdu, true, "permissions_missing")
	f.exec(t, `UPDATE auth_user SET manager_account_id=NULL WHERE id=$1`, f.owner)
	inspect(department, true, "permissions_missing")
	duplicate := rbacReadUser(t, f.p, "identity-duplicate", `{"kind":"department","ngdu_id":-900,"department_id":-900}`)
	f.exec(t, `UPDATE auth_user SET name='Орлова Валерия Ивановна',active=false WHERE id=$1`, duplicate)
	inspect(department, true, "owner_ambiguous")
	f.exec(t, `UPDATE auth_user SET name='Другой Человек' WHERE id=$1`, duplicate)
	f.exec(t, `UPDATE auth_user SET active=false WHERE id=$1`, f.owner)
	// Inactive subjects do not make stale employee grants into current manager authority.
	inspect(0, false, "manager_missing")
	f.exec(t, `UPDATE auth_user SET active=true WHERE id=$1`, f.owner)
	another := manager("Другой Руководитель Цеха", `{"kind":"department","ngdu_id":-900,"department_id":-900}`)
	_ = another
	inspect(0, false, "manager_ambiguous")
}

func TestModelAlertTaskAuthorizationCacheKeepsPerWellScope(t *testing.T) {
	f := newModelReviewRig(t)
	f.exec(t, `UPDATE auth_user SET organization_scope='{"kind":"department","ngdu_id":-900,"department_id":-900}' WHERE id=$1`, f.owner)
	outside, e := f.r.PatchWell(f.system, f.members[1].ID, domain.WellPatch{Department: domain.Field[int64]{Present: true, Value: -901}})
	if e != nil {
		t.Fatal(e)
	}
	f.members[1] = outside
	if _, e = f.publishE("watch", true); e != nil {
		t.Fatal(e)
	}
	var tasks, pending int
	if e = f.p.QueryRow(f.system, `SELECT(SELECT count(*) FROM ua_task),(SELECT count(*) FROM ua_model_task_alert WHERE well_id=$1 AND task_id IS NULL)`, outside.ID).Scan(&tasks, &pending); e != nil || tasks != 99 || pending != 1 {
		t.Fatal("cached account bypassed individual well scope", tasks, pending, e)
	}
}
