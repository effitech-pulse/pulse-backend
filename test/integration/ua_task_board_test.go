package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUATaskBoardFiltersAndScope(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO ngdu(id,name)VALUES(-900,'Connector');UPDATE well SET ngdu=-900,well_number='Север %_\' WHERE id=9007199254740993;UPDATE well SET ngdu=0,well_number='Юг' WHERE id=9007199254740997`); e != nil {
		t.Fatal(e)
	}
	task, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(910), Visibility: "personal", Title: "Board", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(911), Visibility: "personal", Title: "Zero", DueDate: "2026-11-20", WellsInput: true, WellIDs: []int64{}}); e != nil {
		t.Fatal(e)
	}
	unknown := int64(777)
	empty, e := s.List(ctx, domain.UATaskQuery{View: "self", NGDUID: &unknown})
	if e != nil || len(empty.Items) != 0 {
		t.Fatal(empty, e)
	}
	var q domain.UATaskQuery
	if e = json.Unmarshal([]byte(`{"View":"self","NGDUID":-900,"WellSearch":"Юг"}`), &q); e != nil {
		t.Fatal(e)
	}
	page, e := s.List(ctx, q)
	if e != nil || len(page.Items) != 0 {
		t.Fatal("different members matched AND", page, e)
	}
	if e = json.Unmarshal([]byte(`{"View":"self","NGDUID":-900,"WellSearch":"Север %_\\"}`), &q); e != nil {
		t.Fatal(e)
	}
	page, e = s.List(ctx, q)
	if e != nil || len(page.Items) != 1 || page.Items[0].ID != task.Task.ID {
		t.Fatal(page, e)
	}
	second, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(912), Visibility: "personal", Title: "Second", DueDate: "2026-11-20", WellIDs: ids[:1], WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	q.Limit = 1
	first, e := s.List(ctx, q)
	if e != nil || len(first.Items) != 1 || first.NextCursor == nil {
		t.Fatal(first, e)
	}
	q.Cursor = *first.NextCursor
	secondPage, e := s.List(ctx, q)
	if e != nil || len(secondPage.Items) != 1 || secondPage.Items[0].ID != second.Task.ID {
		t.Fatal(secondPage, e)
	}
	changed := q
	changed.Status = "completed"
	if _, e = s.List(ctx, changed); e == nil {
		t.Fatal("column cursor reused")
	}
	q.Cursor = ""
	byID, e := s.List(ctx, domain.UATaskQuery{View: "self", WellSearch: "9007199254740997"})
	if e != nil || len(byID.Items) != 1 || byID.Items[0].ID != task.Task.ID {
		t.Fatal(byID, e)
	}
	raw, _ := json.Marshal(page.Items[0])
	t.Logf("UA_BOARD_TASK_FIXTURE %s", raw)
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE id=$1`, ids[1]); e != nil {
		t.Fatal(e)
	}
	page, e = s.List(ctx, q)
	if e != nil || len(page.Items) != 1 || page.Items[0].ID != second.Task.ID {
		t.Fatal("partial member rescued task", page, e)
	}
}

func TestUATaskBoardNGDUOptionsAndMetadata(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO ngdu(id,name)VALUES(-900,'Connector');UPDATE well SET ngdu=-900 WHERE id=9007199254740993;UPDATE well SET ngdu=0 WHERE id=9007199254740997`); e != nil {
		t.Fatal(e)
	}
	task, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(920), Visibility: "personal", Title: "Board", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	var third int64
	if e = p.QueryRow(ctx, `INSERT INTO well(ngdu,department)VALUES(1,1)RETURNING id`).Scan(&third); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(921), Visibility: "personal", Title: "Third", DueDate: "2026-11-20", WellID: &third}); e != nil {
		t.Fatal(e)
	}

	stateBefore := uaWOSyntheticTaskState(t, p)
	page, e := s.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self", Limit: 1})
	if e != nil || len(page.Items) != 1 || page.Items[0].NGDUID != -900 || page.NextCursor == nil {
		t.Fatal(page, e)
	}
	next, e := s.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self", Limit: 1, Cursor: *page.NextCursor})
	if e != nil || len(next.Items) != 1 || next.Items[0].NGDUID != 0 || next.Items[0].Name != nil || next.NextCursor == nil {
		t.Fatal(next, e)
	}
	last, e := s.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self", Limit: 1, Cursor: *next.NextCursor})
	if e != nil || len(last.Items) != 1 || last.Items[0].NGDUID != 1 {
		t.Fatal("zero continuation lost", last, e)
	}
	if _, e = s.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self", Search: "Connector", Limit: 1, Cursor: *page.NextCursor}); e == nil {
		t.Fatal("reference cursor filter reused")
	}

	searched, e := s.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self", Search: "-900"})
	if e != nil || len(searched.Items) != 1 || searched.Items[0].NGDUID != -900 {
		t.Fatal(searched, e)
	}
	literal, e := s.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self", Search: "%_\\"})
	if e != nil || len(literal.Items) != 0 {
		t.Fatal(literal, e)
	}
	raw, _ := json.Marshal(next)
	t.Logf("UA_BOARD_NGDUS_FIXTURE %s", raw)
	before, e := json.Marshal(domain.UATaskSnapshot(task.Task))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ngdu SET name='Новый Connector' WHERE id=-900`); e != nil {
		t.Fatal(e)
	}
	current, e := s.Get(ctx, task.Task.ID)
	if e != nil {
		t.Fatal(e)
	}
	after, _ := json.Marshal(domain.UATaskSnapshot(current))
	if string(before) != string(after) || current.Revision != 1 {
		t.Fatal("location rename changed history")
	}
	if current.WellLocations[0].NGDUName == nil || *current.WellLocations[0].NGDUName != "Новый Connector" {
		t.Fatal(current)
	}
	if stateAfter := uaWOSyntheticTaskState(t, p); stateAfter != stateBefore {
		t.Fatal("read/rename mutated task event or receipt bytes")
	}
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE id=$1`, ids[1]); e != nil {
		t.Fatal(e)
	}
	hidden, e := s.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self"})
	if e != nil || len(hidden.Items) != 1 || hidden.Items[0].NGDUID != 1 {
		t.Fatal("partial task locations leaked", hidden, e)
	}
}

func TestUATaskBoardHTTPNarrowCompatibility(t *testing.T) {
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
	if _, e = p.Exec(ctx, `INSERT INTO well(id,ngdu,department,well_number) OVERRIDING SYSTEM VALUE VALUES(9007199254740993,0,0,'W1'),(9007199254740997,0,0,'W2')`); e != nil {
		t.Fatal(e)
	}

	if _, e = p.Exec(ctx, `INSERT INTO ngdu(id,name)VALUES(-900,'Connector');UPDATE well SET ngdu=-900 WHERE id=9007199254740993`); e != nil {
		t.Fatal(e)
	}
	body := fmt.Sprintf(`{"request_id":%q,"visibility":"personal","title":"Board HTTP","description":"","due_date":"2026-11-20","well_ids":["9007199254740993","9007199254740997"]}`, uaReq(930))
	authRequest(t, h, "POST", "/api/v1/ua/tasks", body, cookie, 201)
	for _, tc := range []struct {
		q      string
		status int
	}{
		{"view=wrong&ngdu_id=0", 422}, {"view=self&status=wrong&ngdu_id=0", 422}, {"view=self&due=wrong&well_search=W", 422}, {"view=self&cursor=bad&ngdu_id=0", 422}, {"view=self&limit=101&ngdu_id=0", 422}, {"view=self&ngdu_id=-0", 400}, {"view=self&well_search=%0A", 400}, {"view=self&ngdu_id=0&ngdu_id=1", 400},
	} {
		authRequest(t, h, "GET", "/api/v1/ua/tasks?"+tc.q, "", cookie, tc.status)
	}
	for _, ref := range []string{"2147483647", "2147483648", "-2147483648", "-2147483649", "9223372036854775807", "-9223372036854775808"} {
		response := authRequest(t, h, "GET", "/api/v1/ua/tasks?view=self&ngdu_id="+ref, "", cookie, 200)
		var empty domain.UATaskPage
		if e = json.Unmarshal(response.Body.Bytes(), &empty); e != nil || len(empty.Items) != 0 {
			t.Fatal(ref, response.Body.String(), e)
		}
	}
	listed := authRequest(t, h, "GET", "/api/v1/ua/tasks?view=self&ngdu_id=-900&well_search=W1", "", cookie, 200)
	t.Logf("UA_BOARD_HTTP_TASKS_FIXTURE %s", listed.Body.String())
	options := authRequest(t, h, "GET", "/api/v1/ua/task-ngdus?view=self", "", cookie, 200)
	t.Logf("UA_BOARD_HTTP_NGDUS_FIXTURE %s", options.Body.String())
	authRequest(t, h, "GET", "/api/v1/ua/task-ngdus?view=self&employee_id=1", "", cookie, 400)
	authRequest(t, h, "GET", "/api/v1/ua/task-ngdus?view=self&status=assigned", "", cookie, 400)
}

func TestUATaskBoardReadOnlyManagerOptions(t *testing.T) {
	p, s, ctx, actor, ids := uaMultiFixture(t)
	task, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(940), Visibility: "personal", Title: "Managed", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task SET visibility='managed' WHERE task_id=$1`, task.Task.ID); e != nil {
		t.Fatal(e)
	}
	var foreignWell int64
	if e = p.QueryRow(ctx, `INSERT INTO well(ngdu,department)VALUES(2,1)RETURNING id`).Scan(&foreignWell); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(941), Visibility: "personal", Title: "Foreign private", DueDate: "2026-11-20", WellID: &foreignWell}); e != nil {
		t.Fatal(e)
	}
	manager := rbacReadUser(t, p, "board-read-manager", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.work.employee.read", "wells.read")
	if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,'ua.work.employee.read','research','','organization')`, manager, actor); e != nil {
		t.Fatal(e)
	}
	a, e := postgres.New(p).Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	mctx := domain.WithPrincipal(ctx, domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &a})
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=false WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	page, e := s.TaskNGDUs(mctx, domain.UATaskNGDUQuery{View: "manager", EmployeeID: &actor})
	if e != nil || len(page.Items) != 1 {
		t.Fatal("read-only inactive target denied", page, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task SET status='completed',terminal_at='2025-11-01T12:00:00Z' WHERE task_id=$1`, task.Task.ID); e != nil {
		t.Fatal(e)
	}
	hidden, e := s.TaskNGDUs(mctx, domain.UATaskNGDUQuery{View: "manager"})
	if e != nil || len(hidden.Items) != 0 {
		t.Fatal("expired/private task options leaked", hidden, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task SET status='assigned',terminal_at=NULL WHERE task_id=$1`, task.Task.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_subject_erasure VALUES($1,now(),now(),0)`, actor); e != nil {
		t.Fatal(e)
	}
	hidden, e = s.TaskNGDUs(mctx, domain.UATaskNGDUQuery{View: "manager"})
	if e != nil || len(hidden.Items) != 0 {
		t.Fatal("erased assignee options leaked", hidden, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_employee_grant SET revoked_at=now() WHERE viewer_id=$1`, manager); e != nil {
		t.Fatal(e)
	}
	_, e = s.TaskNGDUs(mctx, domain.UATaskNGDUQuery{View: "manager", EmployeeID: &actor})
	rbacReadErrorKind(t, e, domain.Missing)
}

type uaBoardSQLTrace struct {
	SQL  string
	Args []any
}

func (t *uaBoardSQLTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "DISTINCT w.ngdu AS ngdu_id") && !strings.HasPrefix(d.SQL, "EXPLAIN") {
		t.SQL = d.SQL
		t.Args = append([]any{}, d.Args...)
	}
	return ctx
}
func (*uaBoardSQLTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func TestUATaskBoardBoundedExplain(t *testing.T) {
	p, _, ctx, actor, ids := uaMultiFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,due_date,org_kind,app_scope,cohort_version)SELECT $1,$1,'personal','Bounded board','2026-11-20','organization','research','' FROM generate_series(1,100)`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_task_well SELECT t.task_id,w.id,row_number()OVER(PARTITION BY t.task_id ORDER BY w.id)::smallint FROM ua_task t CROSS JOIN well w WHERE w.id=ANY($1::bigint[])`, ids); e != nil {
		t.Fatal(e)
	}
	recorder := &uaBoardSQLTrace{}
	cfg := p.Config()
	cfg.ConnConfig.Tracer = recorder
	traced, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer traced.Close()
	tasks, e := service.NewUATasks(postgres.New(traced), service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", NoticeText: "Задания", ContactText: "Поддержка", EmployeeRecipients: []string{"Руководитель"}}})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.TaskNGDUs(ctx, domain.UATaskNGDUQuery{View: "self", Search: "1", Limit: 25}); e != nil {
		t.Fatal(e)
	}
	if recorder.SQL == "" {
		t.Fatal("no production options query captured")
	}
	rows, e := p.Query(ctx, "EXPLAIN (ANALYZE,BUFFERS) "+recorder.SQL, recorder.Args...)
	if e != nil {
		t.Fatal(e)
	}
	defer rows.Close()
	t.Logf("UA_BOARD_EXPLAIN_SQL %s", recorder.SQL)
	for rows.Next() {
		var line string
		if e = rows.Scan(&line); e != nil {
			t.Fatal(e)
		}
		t.Logf("UA_BOARD_EXPLAIN %s", line)
	}
	if e = rows.Err(); e != nil {
		t.Fatal(e)
	}
}

func uaWOSyntheticTaskState(t *testing.T, p *pgxpool.Pool) string {
	t.Helper()
	var state string
	if e := p.QueryRow(context.Background(), `SELECT jsonb_build_object('tasks',(SELECT jsonb_agg(to_jsonb(t)ORDER BY task_id)FROM ua_task t),'events',(SELECT jsonb_agg(to_jsonb(e)ORDER BY event_id)FROM ua_task_event e),'commands',(SELECT jsonb_agg(to_jsonb(c)ORDER BY task_id,request_id)FROM ua_task_command c))::text`).Scan(&state); e != nil {
		t.Fatal(e)
	}
	return state
}
func TestUATaskBoardCohortAllMembers(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	task, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(950), Visibility: "personal", Title: "Cohort", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task SET app_scope='cohort',cohort_version='board-test' WHERE task_id=$1`, task.Task.ID); e != nil {
		t.Fatal(e)
	}
	principal, _ := domain.CurrentPrincipal(ctx)
	scope := domain.UAScope{Principal: principal, AppScope: "cohort", CohortVersion: "board-test", PolicyVersion: "p1", WellIDs: ids[:1], Now: time.Now().UTC()}
	r := postgres.New(p)
	page, e := r.ListTasks(ctx, scope, domain.UATaskQuery{View: "self", WellSearch: "Общий", Limit: 1})
	if e != nil || len(page.Items) != 0 {
		t.Fatal("cohort matched partial task", page, e)
	}
	options, e := r.ListUATaskNGDUs(ctx, scope, domain.UATaskNGDUQuery{View: "self", Limit: 25})
	if e != nil || len(options.Items) != 0 {
		t.Fatal(options, e)
	}
	scope.WellIDs = ids
	page, e = r.ListTasks(ctx, scope, domain.UATaskQuery{View: "self", WellSearch: "Общий", Limit: 1})
	if e != nil || len(page.Items) != 1 || len(page.Items[0].WellLocations) != 2 {
		t.Fatal(page, e)
	}
}
