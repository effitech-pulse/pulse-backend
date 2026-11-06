package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func uaTasksFixture(t *testing.T) (*pgxpool.Pool, *service.UATasks, context.Context, int64) {
	p := testDB(t)
	r := postgres.New(p)
	ctx := context.Background()
	id := rbacReadUser(t, p, "tasks-self", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,tasks=true,policy_approved=true,policy_version='p1',cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, id); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithRBACMode(domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &a}), domain.RBACEnforce)
	s, e := service.NewUATasks(r, service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Работа в Pulse", EmployeeRecipients: []string{"Уполномоченный руководитель"}}, Now: func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC) }})
	if e != nil {
		t.Fatal(e)
	}
	return p, s, ctx, id
}
func uaReq(i int) string { return fmt.Sprintf("6e201904-7599-4b1c-a9a1-%012d", i) }
func TestUATaskRaceReplay(t *testing.T) {
	p, s, ctx, _ := uaTasksFixture(t)
	created, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(1), Visibility: "personal", Title: "Проверить", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	id := created.Task.ID
	_, e = s.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(2), ExpectedRevision: 1, Action: "start"})
	if e != nil {
		t.Fatal(e)
	}
	note := "Готово"
	in := domain.UATaskCommand{RequestID: uaReq(3), ExpectedRevision: 2, Action: "complete", CompletionNote: &note}
	var wg sync.WaitGroup
	results := make(chan domain.UATaskCommandResult, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			v := in
			v.RequestID = uaReq(3 + i)
			out, e := s.Command(ctx, id, v)
			results <- out
			errs <- e
		}(i)
	}
	wg.Wait()
	close(errs)
	close(results)
	success, conflict := 0, 0
	var receipt domain.UATaskReceipt
	for e := range errs {
		if e == nil {
			success++
		} else {
			var ua *domain.UAError
			if errors.As(e, &ua) && ua.Detail == "revision_conflict" {
				conflict++
			} else {
				t.Fatal(e)
			}
		}
	}
	for v := range results {
		if v.Receipt.RequestID != "" {
			receipt = v.Receipt
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal(success, conflict)
	}
	in.RequestID = receipt.RequestID
	_, e = s.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(5), ExpectedRevision: 3, Action: "reopen", Reason: "Ещё проверка", DueDate: "2026-11-06"})
	if e != nil {
		t.Fatal(e)
	}
	replay, e := s.Command(ctx, id, in)
	if e != nil || replay.Receipt != receipt || replay.Task.Revision != 4 {
		t.Fatal(replay, e)
	}
	other := "Изменено"
	in.CompletionNote = &other
	if _, e = s.Command(ctx, id, in); e == nil {
		t.Fatal("payload conflict accepted")
	}
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_event WHERE task_id=$1`, id).Scan(&n); e != nil || n != 4 {
		t.Fatal(n, e)
	}
	// Failure at mandatory event insertion must roll back task and receipt.
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_test_fail_event() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'forced event failure'; END $$;CREATE TRIGGER ua_test_fail_event BEFORE INSERT ON ua_task_event FOR EACH ROW EXECUTE FUNCTION ua_test_fail_event()`); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(6), ExpectedRevision: 4, Action: "start"}); e == nil {
		t.Fatal("forced failure accepted")
	}
	if e = p.QueryRow(ctx, `SELECT revision FROM ua_task WHERE task_id=$1`, id).Scan(&n); e != nil || n != 4 {
		t.Fatal(n, e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_command WHERE request_id=$1::uuid`, uaReq(6)).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}
func TestUATaskPrivateScope(t *testing.T) {
	p, s, ctx, _ := uaTasksFixture(t)
	v, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(10), Visibility: "personal", Title: "Личное", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	r := postgres.New(p)
	for i, permission := range []string{"ua.tasks.self", "ua.work.employee.read", "ua.product.read"} {
		id := rbacReadUser(t, p, fmt.Sprint("foreign", i), `{"kind":"organization","ngdu_id":null,"department_id":null}`, permission)
		a, e := r.Authorization(ctx, id)
		if e != nil {
			t.Fatal(e)
		}
		foreign := domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &a})
		_, e = s.Get(foreign, v.Task.ID)
		rbacReadErrorKind(t, e, domain.Missing)
	}
	page, e := s.List(ctx, domain.UATaskQuery{View: "self", Limit: 1})
	if e != nil || len(page.Items) != 1 {
		t.Fatal(page, e)
	}
	if _, e = s.List(ctx, domain.UATaskQuery{View: "self", Limit: 1, Cursor: "corrupt"}); e == nil {
		t.Fatal("bad cursor")
	}
}

func TestUATaskManagedRaceInactiveAndCreatorRevocation(t *testing.T) {
	p, s, ctx, manager := uaTasksFixture(t)
	r := postgres.New(p)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage']) k WHERE user_id=$1 ON CONFLICT DO NOTHING`, manager); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &a})
	b := rbacReadUser(t, p, "tasks-b", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	c := rbacReadUser(t, p, "tasks-c", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	for _, subject := range []int64{manager, b, c} {
		if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) SELECT $1,$2,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage']) k`, manager, subject); e != nil {
			t.Fatal(e)
		}
	}
	created, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(20), Visibility: "managed", AssigneeID: &manager, Title: "Управляемое", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	id := created.Task.ID
	if _, e = s.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(21), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	note := "Выполнено"
	commands := []domain.UATaskCommand{{RequestID: uaReq(22), ExpectedRevision: 2, Action: "complete", CompletionNote: &note}, {RequestID: uaReq(23), ExpectedRevision: 2, Action: "reassign", AssigneeID: &b, DueDate: "2026-11-06", Reason: "Передача"}}
	errs := make(chan error, 2)
	for _, in := range commands {
		go func(in domain.UATaskCommand) { _, e := s.Command(ctx, id, in); errs <- e }(in)
	}
	success, conflict := 0, 0
	for range commands {
		e := <-errs
		if e == nil {
			success++
		} else {
			var ua *domain.UAError
			if !errors.As(e, &ua) || ua.Detail != "revision_conflict" {
				t.Fatal(e)
			}
			conflict++
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatal(success, conflict)
	}
	var events int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_event WHERE task_id=$1`, id).Scan(&events); e != nil || events != 3 {
		t.Fatal(events, e)
	}
	// Separate managed task permits an explicit reassignment of inactive B.
	v, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(24), Visibility: "managed", AssigneeID: &b, Title: "Передать", DueDate: "2026-11-05"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=false WHERE id=$1`, b); e != nil {
		t.Fatal(e)
	}
	v, e = s.Command(ctx, v.Task.ID, domain.UATaskCommand{RequestID: uaReq(25), ExpectedRevision: 1, Action: "reassign", AssigneeID: &c, DueDate: "2026-11-07", Reason: "Исполнитель неактивен"})
	if e != nil || v.Task.AssigneeID != c || v.Task.Status != "assigned" {
		t.Fatal(v, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_employee_grant SET revoked_at=now() WHERE viewer_id=$1 AND subject_id=$2`, manager, c); e != nil {
		t.Fatal(e)
	}
	_, e = s.Get(ctx, v.Task.ID)
	rbacReadErrorKind(t, e, domain.Missing)
}
func TestUATaskPaginationNoopAndCurrentHistory(t *testing.T) {
	_, s, ctx, _ := uaTasksFixture(t)
	var first domain.UATask
	for i := 0; i < 3; i++ {
		v, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(40 + i), Visibility: "personal", Title: fmt.Sprint("Task", i), DueDate: "2026-11-05"})
		if e != nil {
			t.Fatal(e)
		}
		if i == 0 {
			first = v.Task
		}
	}
	page, e := s.List(ctx, domain.UATaskQuery{View: "self", Limit: 1})
	if e != nil || len(page.Items) != 1 || page.NextCursor == nil {
		t.Fatal(page, e)
	}
	next, e := s.List(ctx, domain.UATaskQuery{View: "self", Limit: 1, Cursor: *page.NextCursor})
	if e != nil || len(next.Items) != 1 || next.Items[0].ID == page.Items[0].ID {
		t.Fatal(next, e)
	}
	if _, e = s.List(ctx, domain.UATaskQuery{View: "self", Status: "assigned", Limit: 1, Cursor: *page.NextCursor}); e == nil {
		t.Fatal("filter mismatch cursor")
	}
	noOp, e := s.Command(ctx, first.ID, domain.UATaskCommand{RequestID: uaReq(43), ExpectedRevision: 1, Action: "edit", Title: first.Title, Description: first.Description, DueDate: first.DueDate})
	if e != nil || noOp.Receipt.Changed || noOp.Task.Revision != 1 {
		t.Fatal(noOp, e)
	}
	h, e := s.History(ctx, first.ID, domain.UAPageQuery{Limit: 25})
	if e != nil || len(h.Items) != 1 || h.Items[0].Action != "create" {
		t.Fatal(h, e)
	}
}

func TestUATaskHTTPUnionAndLostResponse(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), p, &fakeML{})
	a, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	admin, e := a.Bootstrap(ctx, accountInput("admin", "admin"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,'ua.tasks.self' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, admin.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,tasks=true,policy_approved=true,policy_version='p1',cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, admin.ID); e != nil {
		t.Fatal(e)
	}
	opts := service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Данные заданий", EmployeeRecipients: []string{"Уполномоченный руководитель"}}}
	app.http.UATasks, e = service.NewUATasks(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	app.http.UAAccess, e = service.NewUAAccess(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	a.WithRBACMode(domain.RBACEnforce)
	app.http.Access = a
	app.http.Config.AuthMode = "local"
	h := app.Handler()
	cookie := loginCookie(t, h, "admin")
	body := fmt.Sprintf(`{"request_id":%q,"visibility":"personal","title":"Задание","description":"","due_date":"2026-11-05","well_id":null}`, uaReq(60))
	created := authRequest(t, h, "POST", "/api/v1/ua/tasks", body, cookie, 201)
	var v domain.UATaskCommandResult
	if e = json.Unmarshal(created.Body.Bytes(), &v); e != nil {
		t.Fatal(e)
	}
	path := fmt.Sprintf("/api/v1/ua/tasks/%d/commands", v.Task.ID)
	retry := authRequest(t, h, "POST", "/api/v1/ua/tasks", body, cookie, 200)
	if !strings.Contains(retry.Body.String(), `"applied_revision":"1"`) {
		t.Fatal(retry.Body.String())
	}
	authRequest(t, h, "POST", path, fmt.Sprintf(`{"request_id":%q,"expected_revision":"1","action":"complete","completion_note":"Готово"}`, uaReq(61)), cookie, 409)
	// Discard the successful response: replay uses the same domain request ID.
	start := fmt.Sprintf(`{"request_id":%q,"expected_revision":"1","action":"start"}`, uaReq(62))
	authRequest(t, h, "POST", path, start, cookie, 200)
	authRequest(t, h, "POST", path, start, cookie, 200)
	authRequest(t, h, "POST", path, fmt.Sprintf(`{"request_id":%q,"expected_revision":"2","action":"complete","completion_note":null}`, uaReq(63)), cookie, 422)
	authRequest(t, h, "POST", path, fmt.Sprintf(`{"request_id":%q,"expected_revision":"2","action":"start","visibility":"managed"}`, uaReq(64)), cookie, 422)
	authRequest(t, h, "POST", "/api/v1/ua/tasks", strings.Replace(body, `"well_id":null`, `"well_id":null,"assignee_id":"1"`, 1), cookie, 422)
	authRequest(t, h, "GET", "/api/v1/ua/tasks?view=self&view=manager", "", cookie, 422)
	authRequest(t, h, "GET", fmt.Sprintf("/api/v1/ua/tasks/%d/history", v.Task.ID), "", cookie, 200)
}

func TestUATaskCurrentAuthorityBeforeLookup(t *testing.T) {
	p, s, ctx, id := uaTasksFixture(t)
	if _, e := p.Exec(ctx, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1`, id); e != nil {
		t.Fatal(e)
	}
	_, e := s.Get(ctx, 999999)
	rbacReadErrorKind(t, e, domain.Unauthorized)
}

func TestUATaskEmployeeUsageDirectoryIndependentGate(t *testing.T) {
	p, s, ctx, id := uaTasksFixture(t)
	r := postgres.New(p)
	subject := rbacReadUser(t, p, "usage-target", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,'ua.usage.employee.read' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, id); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,'ua.usage.employee.read','research','','organization')`, id, subject); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET tasks=false,manager_usage=true`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &a})
	page, e := s.Employees(ctx, domain.UAEmployeeQuery{Purpose: "usage"})
	if e != nil || len(page.Items) != 1 || page.Items[0].AccountID != subject {
		t.Fatal(page, e)
	}
}

func TestUATaskInactiveManagedCapability(t *testing.T) {
	p, s, ctx, id := uaTasksFixture(t)
	r := postgres.New(p)
	subject := rbacReadUser(t, p, "inactive-cap", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage']) k WHERE user_id=$1 ON CONFLICT DO NOTHING`, id); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)SELECT $1,$2,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage']) k`, id, subject); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	principal := domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &a}
	ctx = domain.WithPrincipal(ctx, principal)
	if _, e = s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(80), Visibility: "managed", AssigneeID: &subject, Title: "Переназначить", DueDate: "2026-11-05"}); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=false WHERE id=$1`, subject); e != nil {
		t.Fatal(e)
	}
	state, e := r.UAAccessState(ctx, domain.UAScope{Principal: principal, AppScope: "research", PolicyVersion: "p1"})
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for _, permission := range state.EmployeePermissions {
		if permission == domain.UAWorkEmployeeRead {
			found = true
		}
	}
	if !found {
		t.Fatal("inactive assigned employee hides manager work capability")
	}
	page, e := s.Employees(ctx, domain.UAEmployeeQuery{Purpose: "work"})
	if e != nil || len(page.Items) != 1 || page.Items[0].Active {
		t.Fatal(page, e)
	}
}

func TestUATaskWellRequiresSourceRead(t *testing.T) {
	p, s, ctx, _ := uaTasksFixture(t)
	var well int64
	if e := p.QueryRow(ctx, `INSERT INTO well(ngdu,department,well_number)VALUES(0,0,'UA fixture')RETURNING id`).Scan(&well); e != nil {
		t.Fatal(e)
	}
	_, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(90), Visibility: "personal", Title: "Не открывает скважину", DueDate: "2026-11-05", WellID: &well})
	rbacReadErrorKind(t, e, domain.Missing)
}

func TestUATaskManagerEmployeeFilterScope(t *testing.T) {
	p, s, ctx, id := uaTasksFixture(t)
	r := postgres.New(p)
	subject := rbacReadUser(t, p, "moved-filter", `{"kind":"ngdu","ngdu_id":2,"department_id":null}`, "ua.tasks.self")
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,'ua.work.employee.read' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, id); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE auth_user SET organization_scope='{"kind":"ngdu","ngdu_id":1,"department_id":null}' WHERE id=$1`, id); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind,ngdu_id)VALUES($1,$2,'ua.work.employee.read','research','','ngdu',1)`, id, subject); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &a})
	_, e = s.List(ctx, domain.UATaskQuery{View: "manager", EmployeeID: &subject})
	rbacReadErrorKind(t, e, domain.Missing)
}
