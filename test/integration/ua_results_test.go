package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func uaSourceSetup(t *testing.T, p *pgxpool.Pool, r *postgres.Repository, ctx context.Context) (context.Context, *service.UATasks, *service.UAResults) {
	t.Helper()
	return uaSourceSetupWithClock(t, p, r, ctx, uaSourceReadClock(t, p, time.Now))
}

// Work/passport stamps come from PostgreSQL; manual/check source attribution
// uses Go. Content/ACL/link fixtures read after both current clocks, so a VM clock
// offset cannot make an already committed source look like a future result.
// Time-window behavior is tested separately with an explicitly controlled clock.
func uaSourceReadClock(t *testing.T, p *pgxpool.Pool, hostNow func() time.Time) func() time.Time {
	t.Helper()
	return func() time.Time {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		var databaseNow time.Time
		if e := p.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&databaseNow); e != nil {
			t.Errorf("read UA fixture database clock: %v", e)
			return hostNow().UTC()
		}
		host := hostNow().UTC()
		if databaseNow.After(host) {
			return databaseNow.UTC()
		}
		return host
	}
}

func uaSourceSetupWithClock(t *testing.T, p *pgxpool.Pool, r *postgres.Repository, ctx context.Context, now func() time.Time) (context.Context, *service.UATasks, *service.UAResults) {
	t.Helper()
	principal, _ := domain.CurrentPrincipal(ctx)
	id := *principal.AccountID
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.tasks.self','ua.results.self.read','ua.work.employee.read','ua.tasks.employee.manage']) k WHERE user_id=$1 ON CONFLICT DO NOTHING`, id); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,tasks=true,self_history=true,policy_approved=true,policy_version='p1',cutoff_at='2000-01-01'`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1') ON CONFLICT DO NOTHING`, id); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	principal = domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Name: principal.Name, Authorization: &a}
	ctx = domain.WithRBACMode(domain.WithPrincipal(ctx, principal), domain.RBACEnforce)
	opts := service.UAOptions{AuthMode: "local", CursorKey: bytes.Repeat([]byte{'k'}, 32), Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Данные работы", EmployeeRecipients: []string{"Уполномоченный руководитель"}}}
	opts.Now = now
	tasks, e := service.NewUATasks(r, opts)
	if e != nil {
		t.Fatal(e)
	}
	results, e := service.NewUAResults(r, opts)
	if e != nil {
		t.Fatal(e)
	}
	return ctx, tasks, results
}
func TestUAResultPassportOwnerRedactionAndUniqueLink(t *testing.T) {
	p, r, ctx := equipmentFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	receipt := equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(1))))
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil || len(page.Items) != 1 || page.Items[0].Kind != "passport_receipt" {
		t.Fatal(page, e)
	}
	target, e := results.Open(ctx, domain.UAOpenInput{OpenToken: page.Items[0].OpenToken})
	if e != nil || target.ReceiptID != int64(receipt.ID) {
		t.Fatal(target, e)
	}
	owner := int64(1)
	for _, permission := range []string{"ua.work.employee.read", "ua.tasks.employee.manage"} {
		if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES(1,1,$1,'research','','organization')`, permission); e != nil {
			t.Fatal(e)
		}
	}
	task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(101), Visibility: "managed", AssigneeID: &owner, Title: "Сохранить основание", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	linked, e := tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(102), ExpectedRevision: 1, Action: "link", ResultToken: page.Items[0].ResultToken})
	if e != nil || len(linked.Task.Links) != 1 || linked.Task.Links[0].Result == nil {
		t.Fatal(linked, e)
	}
	manager := rbacReadUser(t, p, "ua-source-manager", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.work.employee.read", "wells.read", "equipment_passports.read", "equipment_passports.update")
	if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,1,'ua.work.employee.read','research','','organization')`, manager); e != nil {
		t.Fatal(e)
	}
	auth, e := r.Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	managerctx := domain.WithPrincipal(ctx, domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &auth})
	hidden, e := tasks.Get(managerctx, task.Task.ID)
	if e != nil || len(hidden.Links) != 1 || hidden.Links[0].Availability != "unavailable" || hidden.Links[0].Result != nil {
		t.Fatal(hidden, e)
	}
	raw, _ := json.Marshal(hidden.Links)
	for _, s := range []string{"result_token", "open_token", "passport_receipt", "label"} {
		if strings.Contains(string(raw), s) {
			t.Fatal("source leak", string(raw))
		}
	}
	if _, e = r.ReadPassportReceipt(managerctx, equipmentPolicy, receipt.ID); e == nil {
		t.Fatal("manager opened owner receipt")
	}
	// Another receipt concurrently linked to two tasks is globally unique.
	nextReceipt := equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(2))))
	_ = nextReceipt
	page, e = results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil {
		t.Fatal(e)
	}
	token := page.Items[0].ResultToken
	var ids []int64
	for i := 0; i < 2; i++ {
		v, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(103 + i), Visibility: "personal", Title: "Личное", DueDate: "2026-11-05"})
		if e != nil {
			t.Fatal(e)
		}
		ids = append(ids, v.Task.ID)
	}
	errs := make(chan error, 2)
	var wg sync.WaitGroup
	for i, id := range ids {
		wg.Add(1)
		go func(i int, id int64) {
			defer wg.Done()
			_, e := tasks.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(105 + i), ExpectedRevision: 1, Action: "link", ResultToken: token})
			errs <- e
		}(i, id)
	}
	wg.Wait()
	close(errs)
	success, conflict := 0, 0
	for e := range errs {
		if e == nil {
			success++
		} else {
			var ue *domain.UAError
			if !errors.As(e, &ue) || ue.Detail != "result_already_linked" {
				t.Fatal(e)
			}
			conflict++
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal(success, conflict)
	}
}
func TestUAManualActorAtomicCutoff(t *testing.T) {
	p, _, ctx, id := uaTasksFixture(t)
	r := postgres.New(p)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['wells.read','checks.read','checks.run','telemetry.read'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, id); e != nil {
		t.Fatal(e)
	}
	ctx, _, results := uaSourceSetup(t, p, r, ctx)
	var well int64
	if e := p.QueryRow(ctx, `INSERT INTO well(ngdu,department)VALUES(0,0)RETURNING id`).Scan(&well); e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	v := domain.ManualCheck{ID: "ua_manual_new", RequestID: "ua-manual-request", WellID: well, Start: now.Add(-time.Hour), End: now, CreatedAt: now, PointsCount: 1, Resolution: "1m", InputSHA256: strings.Repeat("a", 64)}
	if _, e := r.SaveManualCheck(ctx, v); e != nil {
		t.Fatal(e)
	}
	var actor int64
	var kind string
	var recorded time.Time
	if e := p.QueryRow(ctx, `SELECT actor_kind,actor_account_id,source_recorded_at FROM manual_check WHERE id=$1`, v.ID).Scan(&kind, &actor, &recorded); e != nil || kind != "personal" || actor != id || recorded.IsZero() {
		t.Fatal(kind, actor, e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO manual_check(id,well_id,request_id,start_at,end_at,created_at,input_sha256,points_count,resolution,result)SELECT 'ua_manual_old',well_id,'old-key',start_at,end_at,created_at,input_sha256,points_count,resolution,result FROM manual_check WHERE id=$1`, v.ID); e != nil {
		t.Fatal(e)
	}
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil || len(page.Items) != 1 {
		t.Fatal(page, e)
	}
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_fail_manual()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic rollback';END$$;CREATE TRIGGER ua_fail_manual BEFORE INSERT ON manual_check FOR EACH ROW EXECUTE FUNCTION ua_fail_manual()`); e != nil {
		t.Fatal(e)
	}
	v.ID = "ua_manual_rollback"
	v.RequestID = "rollback-key"
	if _, e = r.SaveManualCheck(ctx, v); e == nil {
		t.Fatal("forced rollback accepted")
	}
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM manual_check WHERE id=$1`, v.ID).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}

func TestUAExactWorkEventKeepsRevisionAndPerformer(t *testing.T) {
	p, r, ctx := workFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	mutation := workFact()
	mutation.Performer = domain.Field[string]{Present: true, Value: "Бригада 17"}
	receipt := workCommit(t, r, ctx, workPrepare(t, r, ctx, mutation))
	work := receipt.Rows[0].Work
	var eventID int64
	if e := p.QueryRow(ctx, `SELECT id FROM work_record_event WHERE work_id=$1 AND revision=1`, int64(work.ID)).Scan(&eventID); e != nil {
		t.Fatal(e)
	}
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil || len(page.Items) != 1 {
		t.Fatal(page, e)
	}
	task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(401), Visibility: "personal", Title: "Зафиксировать работу", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	for i, action := range []string{"link", "start", "complete"} {
		token := ""
		if action == "link" {
			token = page.Items[0].ResultToken
		}
		if _, e = tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(402 + i), ExpectedRevision: int64(i + 1), Action: action, ResultToken: token}); e != nil {
			t.Fatal(e)
		}
	}
	mutation.Action = "void"
	mutation.WorkID = &work.ID
	mutation.ExpectedRevision = work.Revision
	mutation.Reason = "Ошибочная запись"
	workCommit(t, r, ctx, workPrepare(t, r, ctx, mutation))
	ev, e := r.ReadWorkEvent(ctx, equipmentPolicy, work.ID, domain.PassportID(eventID))
	if e != nil || ev.Revision != 1 || ev.After.State != "recorded" || ev.After.Performer == nil || *ev.After.Performer != "Бригада 17" || ev.Actor.Name == *ev.After.Performer {
		t.Fatal(ev, e)
	}
	if _, e = r.ReadWorkEvent(ctx, equipmentPolicy, work.ID+1, domain.PassportID(eventID)); e == nil {
		t.Fatal("wrong work exact event")
	}
	current, e := tasks.Get(ctx, task.Task.ID)
	if e != nil || current.Status != "completed" || current.Completion.Kind != "result" || current.Links[0].Availability != "voided" {
		t.Fatal(current, e)
	}
	page, e = results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil || len(page.Items) != 2 {
		t.Fatal(page, e)
	}
}
func TestUAExactFileReviewRev1AfterRev2(t *testing.T) {
	p, ctx, r, checks, input := fileJobSetup(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role(name)VALUES('ua-file-source');INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['wells.read','telemetry.read','filechecks.read','filechecks.run','filechecks.review'])k WHERE name='ua-file-source';INSERT INTO auth_user_role SELECT 1,id FROM auth_role WHERE name='ua-file-source';UPDATE auth_user SET organization_scope='{"kind":"organization","ngdu_id":null,"department_id":null}' WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	ctx, _, results := uaSourceSetup(t, p, r, ctx)
	if _, e := r.AcceptFileJob(ctx, input); e != nil {
		t.Fatal(e)
	}
	lease, e := r.ClaimFileJob(context.Background(), fileJobMessage(t, p, input.Input.ID), strings.Repeat("d", 32))
	if e != nil {
		t.Fatal(e)
	}
	computed, e := checks.ComputeStoredInput(ctx, input.Input.ID)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.FinishFileJob(context.Background(), *lease, &computed, nil); e != nil {
		t.Fatal(e)
	}
	reviews := service.NewReviews(r).WithCatalog(r)
	well := int64(1)
	first := domain.ReviewInput{RequestID: "ua-exact-review-1", Status: "in_progress", Owner: "Owner", Comment: "Первая"}
	v, e := reviews.Update(ctx, "file_check", input.Input.ID, &well, first, domain.ReviewActor{ID: "user:1", Name: "Owner", Authenticated: true})
	if e != nil {
		t.Fatal(e)
	}
	first.RequestID = "ua-exact-review-2"
	first.Revision = v.State.Revision
	first.Status = "closed"
	first.Conclusion = "confirmed"
	first.Comment = "Вторая"
	if _, e = reviews.Update(ctx, "file_check", input.Input.ID, &well, first, domain.ReviewActor{ID: "user:1", Name: "Owner", Authenticated: true}); e != nil {
		t.Fatal(e)
	}
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil || len(page.Items) != 3 {
		t.Fatal(page, e)
	}
	for _, item := range page.Items {
		target, e := results.Open(ctx, domain.UAOpenInput{OpenToken: item.OpenToken})
		if e != nil {
			t.Fatal(e)
		}
		if item.Kind == "file_check" && target.CheckID != "q1_"+input.Input.ID {
			t.Fatal(target)
		}
		if item.Kind == "file_check_review" && (target.JobID != input.Input.ID || target.ReviewRevision <= 0) {
			t.Fatal(target)
		}
	}
	saved, e := r.FileJobReviewEvent(ctx, well, input.Input.ID, 1)
	if e != nil || saved.Event.Revision != 1 || saved.Event.After.Status != "in_progress" || saved.Event.Comment != "Первая" {
		t.Fatal(saved, e)
	}
	if _, e = r.FileJobReviewEvent(ctx, well, input.Input.ID, 99); e == nil {
		t.Fatal("latest fallback")
	}
	if _, e = r.FileJobReviewEvent(ctx, well+1, input.Input.ID, 1); e == nil {
		t.Fatal("wrong well")
	}
	foreign := rbacReadUser(t, p, "foreign-exact", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "filechecks.read")
	a, e := r.Authorization(ctx, foreign)
	if e != nil {
		t.Fatal(e)
	}
	foreignctx := domain.WithPrincipal(ctx, domain.TrustedCompatibilityPrincipal(domain.Principal{AccountID: &foreign, Authenticated: true, Mechanism: "session", Authorization: &a}))
	if _, e = r.FileJobReviewEvent(foreignctx, well, input.Input.ID, 1); e == nil {
		t.Fatal("foreign exact review")
	}
}

func TestUAResultCompleteRechecksSourceAndHistory(t *testing.T) {
	p, r, ctx := equipmentFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(1))))
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil {
		t.Fatal(e)
	}
	task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(301), Visibility: "personal", Title: "Проверить основание", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	command := func(n int, action string, revision int64, token string) (domain.UATaskCommandResult, error) {
		return tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(n), ExpectedRevision: revision, Action: action, ResultToken: token})
	}
	if _, e = command(302, "link", 1, page.Items[0].OpenToken); e == nil {
		t.Fatal("open token used as result")
	}
	linked, e := command(303, "link", 1, page.Items[0].ResultToken)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = command(304, "start", 2, ""); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='equipment_passports.read' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=1)`); e != nil {
		t.Fatal(e)
	}
	if _, e = command(305, "complete", 3, ""); e == nil {
		t.Fatal("completed with unreadable source")
	} else {
		var ue *domain.UAError
		if !errors.As(e, &ue) || ue.Detail != "result_unavailable" {
			t.Fatal(e)
		}
	}
	current, e := tasks.Get(ctx, task.Task.ID)
	if e != nil || current.Revision != 3 || current.Links[0].Result != nil {
		t.Fatal(current, e)
	}
	history, e := tasks.History(ctx, task.Task.ID, domain.UAPageQuery{})
	if e != nil {
		t.Fatal(e)
	}
	for _, h := range history.Items {
		for _, s := range []*domain.UATaskHistoryState{h.Before, &h.After} {
			if s != nil {
				for _, l := range s.Links {
					if l.Result != nil || l.Availability != "unavailable" {
						t.Fatal("history source leak")
					}
				}
			}
		}
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,'equipment_passports.read' FROM auth_user_role WHERE user_id=1 ON CONFLICT DO NOTHING`); e != nil {
		t.Fatal(e)
	}
	completed, e := command(306, "complete", 3, "")
	if e != nil || completed.Task.Completion.Kind != "result" {
		t.Fatal(completed, e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='equipment_passports.read' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=1)`); e != nil {
		t.Fatal(e)
	}
	current, e = tasks.Get(ctx, task.Task.ID)
	if e != nil || current.Status != "completed" || current.Completion.Kind != "result" || current.Links[0].Availability != "unavailable" {
		t.Fatal(current, e)
	}
	// Removing an unreadable link uses task authority only, preserving the original completion.
	out, e := tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(307), ExpectedRevision: 4, Action: "unlink", LinkID: linked.Task.Links[0].LinkID, Reason: "Заменить основание"})
	if e != nil || out.Task.Completion.Kind != "result" || len(out.Task.Links) != 0 {
		t.Fatal(out, e)
	}
	var leaks bool
	if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_task_event WHERE task_id=$1 AND (before_state::text||after_state::text) LIKE '%passport_receipt%')`, task.Task.ID).Scan(&leaks); e != nil || leaks {
		t.Fatal("source snapshot persisted", e)
	}
}

func TestUAResultSourceAttributionIndependentOfGates(t *testing.T) {
	p, r, ctx := equipmentFixture(t)
	ctx, _, _ = uaSourceSetup(t, p, r, ctx)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['checks.read','checks.review','checks.run','telemetry.read','wells.update','wells.history.read']) k WHERE user_id=1 ON CONFLICT DO NOTHING;UPDATE ua_activation SET tasks=false,self_history=false,collection=false,manager_usage=false,product=false,feedback=false`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	principal, _ := domain.CurrentPrincipal(ctx)
	principal.Authorization = &a
	ctx = domain.WithPrincipal(ctx, principal)
	now := time.Now()
	check, e := r.SaveManualCheck(ctx, domain.ManualCheck{ID: "ua_source_personal", RequestID: "ua-source-check", WellID: 1, Start: now.Add(-time.Hour), End: now, CreatedAt: now, PointsCount: 1})
	if e != nil {
		t.Fatal(e)
	}
	reviews := service.NewReviews(r).WithCatalog(r)
	well := int64(1)
	if _, e = reviews.Update(ctx, "check", check.ID, &well, domain.ReviewInput{RequestID: "ua-source-review", Status: "new", Comment: "Новая запись"}, domain.ReviewActor{ID: "user:1", Name: "Legacy", Authenticated: true}); e != nil {
		t.Fatal(e)
	}
	w, e := r.PatchWell(ctx, 1, domain.WellPatch{Revision: domain.Field[int64]{Present: true, Value: 1}, WellNumber: domain.Field[string]{Present: true, Value: "UA-1"}})
	if e != nil {
		t.Fatal(e)
	}
	for _, table := range []string{"manual_check", "review_event", "well_event"} {
		var kind string
		var actor int64
		var at time.Time
		if e = p.QueryRow(ctx, "SELECT actor_kind,actor_account_id,source_recorded_at FROM "+table+" ORDER BY source_recorded_at DESC LIMIT 1").Scan(&kind, &actor, &at); e != nil || kind != "personal" || actor != 1 || at.IsZero() {
			t.Fatal(table, kind, actor, e)
		}
	}
	compatPrincipal := principal
	compatPrincipal.Role = "technologist"
	compatPrincipal.Scope = domain.AccessScope{Funds: []string{"operational"}}
	compat := domain.WithPrincipal(ctx, domain.TrustedCompatibilityPrincipal(compatPrincipal))
	if _, e = r.PatchWell(compat, 1, domain.WellPatch{Revision: domain.Field[int64]{Present: true, Value: w.Revision}, WellNumber: domain.Field[string]{Present: true, Value: "UA-compat"}}); e != nil {
		t.Fatal(e)
	}
	if _, e = reviews.Update(compat, "check", check.ID, &well, domain.ReviewInput{RequestID: "ua-source-review-compat", Revision: 1, Status: "new", Comment: "Совместимый сеанс"}, domain.ReviewActor{ID: "user:1", Name: "Legacy", Authenticated: true}); e != nil {
		t.Fatal(e)
	}
	for _, table := range []string{"review_event", "well_event"} {
		var kind string
		var actor *int64
		if e = p.QueryRow(ctx, "SELECT actor_kind,actor_account_id FROM "+table+" ORDER BY source_recorded_at DESC LIMIT 1").Scan(&kind, &actor); e != nil || kind != "shared" || actor != nil {
			t.Fatal(table, kind, actor, e)
		}
	}
	// A rejected source update never leaves an orphan attribution row.
	var before int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM well_event`).Scan(&before); e != nil {
		t.Fatal(e)
	}
	if _, e = r.PatchWell(ctx, 1, domain.WellPatch{Revision: domain.Field[int64]{Present: true, Value: 1}, WellNumber: domain.Field[string]{Present: true, Value: "stale"}}); e == nil {
		t.Fatal("stale update")
	}
	var after int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM well_event`).Scan(&after); e != nil || after != before {
		t.Fatal(before, after, e)
	}
}

func TestUAExactWorkEventEquipmentProjection(t *testing.T) {
	p, r, ctx := workFixture(t)
	receipt := workCommit(t, r, ctx, workPrepare(t, r, ctx, workApply(t, r, ctx)))
	work := receipt.Rows[0].Work
	var id int64
	if e := p.QueryRow(ctx, `SELECT id FROM work_record_event WHERE work_id=$1 AND revision=1`, int64(work.ID)).Scan(&id); e != nil {
		t.Fatal(e)
	}
	event, e := r.ReadWorkEvent(ctx, equipmentPolicy, work.ID, domain.PassportID(id))
	if e != nil || event.After.Equipment == nil {
		t.Fatal(event, e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='equipment_passports.read' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=1)`); e != nil {
		t.Fatal(e)
	}
	event, e = r.ReadWorkEvent(ctx, equipmentPolicy, work.ID, domain.PassportID(id))
	if e != nil || !event.After.EquipmentRedacted || event.After.Equipment != nil {
		t.Fatal(event, e)
	}
}

func TestUAResultLinkTransactionRollbackAndReplay(t *testing.T) {
	p, r, ctx := equipmentFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(1))))
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil {
		t.Fatal(e)
	}
	task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(501), Visibility: "personal", Title: "Атомарная связь", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_fail_link_event()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN IF NEW.action='link' THEN RAISE EXCEPTION 'synthetic rollback';END IF;RETURN NEW;END$$;CREATE TRIGGER ua_fail_link_event BEFORE INSERT ON ua_task_event FOR EACH ROW EXECUTE FUNCTION ua_fail_link_event()`); e != nil {
		t.Fatal(e)
	}
	in := domain.UATaskCommand{RequestID: uaReq(502), Action: "link", ExpectedRevision: 1, ResultToken: page.Items[0].ResultToken}
	if _, e = tasks.Command(ctx, task.Task.ID, in); e == nil {
		t.Fatal("forced event rollback accepted")
	}
	var links, events, commands int
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM ua_task_result_link),(SELECT count(*) FROM ua_task_event),(SELECT count(*) FROM ua_task_command)`).Scan(&links, &events, &commands); e != nil || links != 0 || events != 1 || commands != 1 {
		t.Fatal(links, events, commands, e)
	}
	if _, e = p.Exec(ctx, `DROP TRIGGER ua_fail_link_event ON ua_task_event`); e != nil {
		t.Fatal(e)
	}
	linked, e := tasks.Command(ctx, task.Task.ID, in)
	if e != nil || linked.Task.Revision != 2 {
		t.Fatal(linked, e)
	}
	replay, e := tasks.Command(ctx, task.Task.ID, in)
	if e != nil || !replay.Replay || replay.Receipt.AppliedRevision != 2 || len(replay.Task.Links) != 1 {
		t.Fatal(replay, e)
	}
}

func TestUAResultLinkedOpenIndependentOfCatalogGate(t *testing.T) {
	p, r, ctx := equipmentFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(1))))
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil {
		t.Fatal(e)
	}
	task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(601), Visibility: "personal", Title: "Открыть основание", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	linked, e := tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(602), ExpectedRevision: 1, Action: "link", ResultToken: page.Items[0].ResultToken})
	if e != nil {
		t.Fatal(e)
	}
	token := linked.Task.Links[0].Result.OpenToken
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET self_history=false`); e != nil {
		t.Fatal(e)
	}
	if _, e = results.List(ctx, domain.UAResultQuery{View: "self"}); e == nil {
		t.Fatal("catalog gate bypass")
	}
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: page.Items[0].OpenToken}); e == nil {
		t.Fatal("catalog token gate bypass")
	}
	target, e := results.Open(ctx, domain.UAOpenInput{OpenToken: token})
	if e != nil || target.Kind != "passport_receipt" {
		t.Fatal(target, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET generation=generation+1`); e != nil {
		t.Fatal(e)
	}
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token}); e == nil {
		t.Fatal("old generation token")
	}
	fresh, e := tasks.Get(ctx, task.Task.ID)
	if e != nil {
		t.Fatal(e)
	}
	token = fresh.Links[0].Result.OpenToken
	// Retained history identity still opens after an explicit unlink.
	if _, e = tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(603), ExpectedRevision: 2, Action: "unlink", LinkID: linked.Task.Links[0].LinkID, Reason: "Изменить основание"}); e != nil {
		t.Fatal(e)
	}
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token}); e != nil {
		t.Fatal(e)
	}
	foreign := rbacReadUser(t, p, "ua-open-foreign", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "ua.results.self.read", "wells.read", "equipment_passports.read", "equipment_passports.update")
	a, e := r.Authorization(ctx, foreign)
	if e != nil {
		t.Fatal(e)
	}
	otherctx := domain.WithPrincipal(ctx, domain.Principal{AccountID: &foreign, Authenticated: true, Mechanism: "session", Authorization: &a})
	if _, e = results.Open(otherctx, domain.UAOpenInput{OpenToken: token}); e == nil {
		t.Fatal("foreign actor token")
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='ua.tasks.self' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=1)`); e != nil {
		t.Fatal(e)
	}
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token}); e == nil {
		t.Fatal("task read revoked after token mint")
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,'ua.tasks.self' FROM auth_user_role WHERE user_id=1 ON CONFLICT DO NOTHING;DELETE FROM auth_role_permission WHERE permission_key='equipment_passports.read' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=1)`); e != nil {
		t.Fatal(e)
	}
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token}); e == nil {
		t.Fatal("source read revoked after token mint")
	}
}

func TestUAResultTaskOpenRejectedAfterReassignment(t *testing.T) {
	p, r, ctx := equipmentFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	receipt := equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(1))))
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil {
		t.Fatal(e)
	}
	manager := rbacReadUser(t, p, "ua-task-open-manager", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.work.employee.read", "ua.tasks.employee.manage")
	next := rbacReadUser(t, p, "ua-task-open-assignee", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	for _, subject := range []int64{1, next} {
		for _, permission := range []string{"ua.work.employee.read", "ua.tasks.employee.manage"} {
			if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,$3,'research','','organization')`, manager, subject, permission); e != nil {
				t.Fatal(e)
			}
		}
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, manager); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	managerctx := domain.WithPrincipal(ctx, domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &a})
	owner := int64(1)
	task, e := tasks.Create(managerctx, domain.UATaskCreate{RequestID: uaReq(701), Visibility: "managed", AssigneeID: &owner, Title: "Передать исполнителю", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	linked, e := tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(702), ExpectedRevision: 1, Action: "link", ResultToken: page.Items[0].ResultToken})
	if e != nil {
		t.Fatal(e)
	}
	token := linked.Task.Links[0].Result.OpenToken
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token}); e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Command(managerctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(703), ExpectedRevision: 2, Action: "reassign", AssigneeID: &next, DueDate: "2026-11-05", Reason: "Новый исполнитель"}); e != nil {
		t.Fatal(e)
	}
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token}); e == nil {
		t.Fatal("former assignee task token remained valid")
	}
	if _, e = r.ReadPassportReceipt(ctx, equipmentPolicy, receipt.ID); e != nil {
		t.Fatal("source owner access changed", e)
	}
}

func TestUAResultCompletionLocksCurrentWorkBasis(t *testing.T) {
	p, r, ctx := workFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	receipt := workCommit(t, r, ctx, workPrepare(t, r, ctx, workFact()))
	work := receipt.Rows[0].Work
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil {
		t.Fatal(e)
	}
	task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(801), Visibility: "personal", Title: "Проверить work basis", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	for i, action := range []string{"link", "start"} {
		token := ""
		if action == "link" {
			token = page.Items[0].ResultToken
		}
		if _, e = tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(802 + i), ExpectedRevision: int64(i + 1), Action: action, ResultToken: token}); e != nil {
			t.Fatal(e)
		}
	}
	blocker, e := p.Acquire(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer blocker.Release()
	if _, e = blocker.Exec(ctx, `SELECT pg_advisory_lock(44223399)`); e != nil {
		t.Fatal(e)
	}
	defer blocker.Exec(ctx, `SELECT pg_advisory_unlock(44223399)`)
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_pause_complete()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN IF NEW.action='complete' THEN PERFORM pg_advisory_xact_lock(44223399);END IF;RETURN NEW;END$$;CREATE TRIGGER ua_pause_complete BEFORE INSERT ON ua_task_event FOR EACH ROW EXECUTE FUNCTION ua_pause_complete()`); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() {
		_, e := tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(804), ExpectedRevision: 3, Action: "complete"})
		done <- e
	}()
	waiting := false
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_locks WHERE locktype='advisory' AND classid=0 AND objid=44223399 AND NOT granted)`).Scan(&waiting); e != nil {
			t.Fatal(e)
		}
		if waiting {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !waiting {
		t.Fatal("complete did not reach controlled commit boundary")
	}
	// The real void writer requires this same current work row FOR UPDATE.
	var id int64
	e = p.QueryRow(ctx, `SELECT id FROM work_record WHERE id=$1 FOR UPDATE NOWAIT`, int64(work.ID)).Scan(&id)
	if e == nil {
		t.Fatal("current work can be voided between basis validation and complete commit")
	}
	var pgError *pgconn.PgError
	if !errors.As(e, &pgError) || pgError.Code != "55P03" {
		t.Fatal("expected concurrent row lock refusal", e)
	}
	if _, e = blocker.Exec(ctx, `SELECT pg_advisory_unlock(44223399)`); e != nil {
		t.Fatal(e)
	}
	if e = <-done; e != nil {
		t.Fatal(e)
	}
}

// Content/link tests use two writers: PostgreSQL stamps passport/work records,
// while application source attribution stamps manual checks. This case exposes
// the test fixture's upper-bound assumption without sleeping or racing clocks.
func TestUAResultSourceReadClockWithHostBehindDatabase(t *testing.T) {
	p, r, ctx := workFixture(t)
	hostBehind := func() time.Time { return time.Now().Add(-time.Hour) }
	ctx, _, results := uaSourceSetupWithClock(t, p, r, ctx, uaSourceReadClock(t, p, hostBehind))
	receipt := workCommit(t, r, ctx, workPrepare(t, r, ctx, workFact()))
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil || len(page.Items) != 1 || page.Items[0].Kind != "work_event" {
		t.Fatalf("committed work receipt %s not visible under source clock: page=%+v error=%v", receipt.RecordedAt.Format(time.RFC3339Nano), page, e)
	}
}

func TestUAResultReadClockHidesFutureWorkEvent(t *testing.T) {
	p, r, ctx := workFixture(t)
	readAt := time.Now().UTC()
	ctx, _, results := uaSourceSetupWithClock(t, p, r, ctx, func() time.Time { return readAt })
	receipt := workCommit(t, r, ctx, workPrepare(t, r, ctx, workFact()))
	for _, tt := range []struct {
		name   string
		offset time.Duration
		want   int
	}{{"before", -time.Microsecond, 0}, {"equal", 0, 1}, {"after", time.Microsecond, 1}} {
		t.Run(tt.name, func(t *testing.T) {
			readAt = receipt.RecordedAt.Add(tt.offset)
			page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
			if e != nil || len(page.Items) != tt.want {
				t.Fatalf("read_at=%s recorded_at=%s items=%d want=%d error=%v", readAt.Format(time.RFC3339Nano), receipt.RecordedAt.Format(time.RFC3339Nano), len(page.Items), tt.want, e)
			}
		})
	}
}
