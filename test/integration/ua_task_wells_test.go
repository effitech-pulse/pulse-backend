package integration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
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

func uaMultiFixture(t *testing.T) (*pgxpool.Pool, *service.UATasks, context.Context, int64, []int64) {
	p, s, ctx, actor := uaTasksFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,'wells.read' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	a, e := postgres.New(p).Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &a})
	ids := []int64{9007199254740993, 9007199254740997}
	for _, id := range ids {
		if _, e = p.Exec(ctx, `INSERT INTO well(id,ngdu,department,well_number) OVERRIDING SYSTEM VALUE VALUES($1,1,1,'Общий номер')`, id); e != nil {
			t.Fatal(e)
		}
	}
	return p, s, ctx, actor, ids
}
func TestUATaskWellsHTTPCompatibilityAndReplay(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	in := domain.UATaskCreate{RequestID: uaReq(701), Visibility: "personal", Title: "Общая", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true}
	out, e := s.Create(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	if len(out.Task.Wells) != 2 || out.Task.Well != nil || out.Task.WellID != nil {
		t.Fatalf("lost membership: %+v", out.Task)
	}
	in.WellIDs = []int64{ids[1], ids[0]}
	retry, e := s.Create(ctx, in)
	if e != nil || !retry.Replay || retry.Receipt != out.Receipt {
		t.Fatal(retry, e)
	}
	cmd := domain.UATaskCommand{RequestID: uaReq(702), ExpectedRevision: 1, Action: "edit", Title: in.Title, DueDate: in.DueDate, WellIDs: in.WellIDs, WellsInput: true}
	noOp, e := s.Command(ctx, out.Task.ID, cmd)
	if e != nil || noOp.Receipt.Changed || noOp.Task.Revision != 1 {
		t.Fatal(noOp, e)
	}
	in.WellIDs = ids[:1]
	if _, err := s.Create(ctx, in); err == nil {
		t.Fatal("different set reused request identity")
	}
	cmd.RequestID = uaReq(703)
	cmd.WellsInput = false
	cmd.WellIDs = nil
	_, e = s.Command(ctx, out.Task.ID, cmd)
	rbacReadErrorKind(t, e, domain.Duplicate)
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_event WHERE task_id=$1`, out.Task.ID).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
	if _, e = s.Command(ctx, out.Task.ID, domain.UATaskCommand{RequestID: uaReq(704), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	note := "Выполнено по всему составу"
	completed, e := s.Command(ctx, out.Task.ID, domain.UATaskCommand{RequestID: uaReq(705), ExpectedRevision: 2, Action: "complete", CompletionNote: &note})
	if e != nil || completed.Task.Status != "completed" || len(completed.Task.Wells) != 2 {
		t.Fatal(completed, e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_event WHERE task_id=$1`, out.Task.ID).Scan(&n); e != nil || n != 3 {
		t.Fatal("events multiplied by membership", n, e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_command WHERE task_id=$1`, out.Task.ID).Scan(&n); e != nil || n != 4 {
		t.Fatal("receipts multiplied by membership", n, e)
	}

}
func TestUATaskWellsAllMemberAuthority(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	out, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(710), Visibility: "personal", Title: "Общая", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE id=$1`, ids[1]); e != nil {
		t.Fatal(e)
	}
	_, e = s.Get(ctx, out.Task.ID)
	rbacReadErrorKind(t, e, domain.Missing)
	page, e := s.List(ctx, domain.UATaskQuery{View: "self", Limit: 1})
	if e != nil || len(page.Items) != 0 {
		t.Fatal(page, e)
	}
	_, e = s.History(ctx, out.Task.ID, domain.UAPageQuery{})
	rbacReadErrorKind(t, e, domain.Missing)
	_, e = s.Command(ctx, out.Task.ID, domain.UATaskCommand{RequestID: uaReq(711), ExpectedRevision: 1, Action: "start"})
	rbacReadErrorKind(t, e, domain.Missing)
}

func TestUATaskWellsHistoryCompatibilityRedaction(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	out, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(720), Visibility: "personal", Title: "История", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.Command(ctx, out.Task.ID, domain.UATaskCommand{RequestID: uaReq(721), ExpectedRevision: 1, Action: "edit", Title: "История", DueDate: "2026-11-20", WellIDs: ids[:1], WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE id=$1`, ids[1]); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE well SET well_number='Новое имя' WHERE id=$1`, ids[0]); e != nil {
		t.Fatal(e)
	}
	h, e := s.History(ctx, out.Task.ID, domain.UAPageQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if len(h.Items) != 2 || !h.Items[1].After.WellsUnavailable || len(h.Items[1].After.Wells) != 1 || h.Items[1].After.WellID != nil || h.Items[1].After.Wells[0].Number == nil || *h.Items[1].After.Wells[0].Number != "Общий номер" {
		t.Fatalf("history leaked or lost redaction: %+v", h)
	}
}

func TestUATaskWellDirectoryCurrentScopeAndSearch(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	if _, e := p.Exec(ctx, `UPDATE well SET active=false,archived_at=now() WHERE id=$1`, ids[0]); e != nil {
		t.Fatal(e)
	}
	page, e := s.Wells(ctx, domain.UATaskWellQuery{Visibility: "personal", Search: "Общий", Limit: 1})
	if e != nil || len(page.Items) != 1 || page.NextCursor == nil || page.Items[0].WellID != ids[0] || page.Items[0].Active || !page.Items[0].Archived {
		t.Fatal(page, e)
	}
	next, e := s.Wells(ctx, domain.UATaskWellQuery{Visibility: "personal", Search: "Общий", Limit: 1, Cursor: *page.NextCursor})
	if e != nil || len(next.Items) != 1 || next.Items[0].WellID != ids[1] || next.NextCursor != nil {
		t.Fatal(next, e)
	}
	if _, e = s.Wells(ctx, domain.UATaskWellQuery{Visibility: "personal", Search: "другой", Limit: 1, Cursor: *page.NextCursor}); e == nil {
		t.Fatal("search cursor reused")
	}
	exact, e := s.Wells(ctx, domain.UATaskWellQuery{Visibility: "personal", Search: "9007199254740997"})
	if e != nil || len(exact.Items) != 1 || exact.Items[0].WellID != ids[1] {
		t.Fatal(exact, e)
	}
	if _, e = s.Employees(ctx, domain.UAEmployeeQuery{Purpose: "assign", Limit: 1, Cursor: *page.NextCursor}); e == nil {
		t.Fatal("cross-purpose cursor accepted")
	}
	literal, e := s.Wells(ctx, domain.UATaskWellQuery{Visibility: "personal", Search: "%_\\"})
	if e != nil || len(literal.Items) != 0 {
		t.Fatal(literal, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET generation=generation+1`); e != nil {
		t.Fatal(e)
	}
	_, e = s.Wells(ctx, domain.UATaskWellQuery{Visibility: "personal", Search: "Общий", Limit: 1, Cursor: *page.NextCursor})
	rbacReadErrorKind(t, e, domain.Invalid)

}

func TestUATaskWellsMaintenanceBounded(t *testing.T) {
	p, r, ctx, _, today := uaProductFixture(t)
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	now := today.Add(12 * time.Hour)
	for _, visibility := range []string{"personal", "managed"} {
		var id int64
		if e := p.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,status,title,description,due_date,org_kind,app_scope,cohort_version,terminal_at)VALUES(1,1,$1,'completed','Expired','','2026-11-20','organization','research','',$2::timestamptz-interval '366 days')RETURNING task_id`, visibility, now).Scan(&id); e != nil {
			t.Fatal(e)
		}
		if _, e := p.Exec(ctx, `INSERT INTO ua_task_well SELECT $1,n,n::smallint FROM generate_series(1,100)n`, id); e != nil {
			t.Fatal(e)
		}
	}
	var deleted int64
	for i := 0; i < 210; i++ {
		out, e := r.SweepUA(opctx, now, 1)
		if e != nil {
			t.Fatal(e)
		}
		if out.Changed > 1 {
			t.Fatal("batch exceeded", out)
		}
		deleted += out.Changed
		if !out.More {
			break
		}
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT(SELECT count(*) FROM ua_task)+(SELECT count(*) FROM ua_task_well)`).Scan(&n); e != nil || n != 0 || deleted < 202 {
		t.Fatal("membership TTL incomplete", n, deleted, e)
	}
}

func TestUATaskWellsHTTPCompatibility(t *testing.T) {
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
	body := fmt.Sprintf(`{"request_id":%q,"visibility":"personal","title":"Задание","description":"","due_date":"2026-11-05","well_ids":["9007199254740993","9007199254740997"]}`, uaReq(60))
	created := authRequest(t, h, "POST", "/api/v1/ua/tasks", body, cookie, 201)
	t.Logf("UA_MULTI_TASK_FIXTURE %s", created.Body.String())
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
	authRequest(t, h, "POST", "/api/v1/ua/tasks", strings.Replace(body, `"well_ids":["9007199254740993","9007199254740997"]`, `"well_ids":["2","2"]`, 1), cookie, 400)
	authRequest(t, h, "GET", "/api/v1/ua/tasks?view=self&view=manager", "", cookie, 422)
	legacy := fmt.Sprintf(`{"request_id":%q,"expected_revision":"2","action":"edit","title":"T","description":"","due_date":"2026-11-20","well_id":null}`, uaReq(65))
	authRequest(t, h, "POST", path, legacy, cookie, 409)
	catalogue := authRequest(t, h, "GET", "/api/v1/ua/task-wells?visibility=personal&search=W", "", cookie, 200)
	t.Logf("UA_MULTI_WELLS_FIXTURE %s", catalogue.Body.String())
	authRequest(t, h, "GET", "/api/v1/ua/task-wells?visibility=personal&limit=101", "", cookie, 400)
	historyFixture := authRequest(t, h, "GET", fmt.Sprintf("/api/v1/ua/tasks/%d/history", v.Task.ID), "", cookie, 200)
	t.Logf("UA_MULTI_HISTORY_FIXTURE %s", historyFixture.Body.String())
}

func TestUATaskWellsManagedAuthorityAndEmployeeSearch(t *testing.T) {
	p, s, ctx, manager, ids := uaMultiFixture(t)
	subject := rbacReadUser(t, p, "multi-target", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read")
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.tasks.employee.manage','ua.work.employee.read'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, manager); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE auth_user SET name=$1 WHERE id=$2`, `Сотрудник %_\ проверка`, subject); e != nil {
		t.Fatal(e)
	}
	for _, permission := range []string{"ua.tasks.employee.manage", "ua.work.employee.read"} {
		if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,$3,'research','','organization')`, manager, subject, permission); e != nil {
			t.Fatal(e)
		}
	}
	a, e := postgres.New(p).Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &a})
	page, e := s.Employees(ctx, domain.UAEmployeeQuery{Purpose: "assign", Search: `%_\`})
	if e != nil || len(page.Items) != 1 || page.Items[0].AccountID != subject {
		t.Fatal(page, e)
	}
	options, e := s.Wells(ctx, domain.UATaskWellQuery{Visibility: "managed", AssigneeID: &subject, Limit: 1})
	if e != nil || len(options.Items) != 1 || options.NextCursor == nil {
		t.Fatal(options, e)
	}
	cursor := *options.NextCursor
	out, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(740), Visibility: "managed", AssigneeID: &subject, Title: "Managed", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	denied := rbacReadUser(t, p, "multi-no-wells", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,'ua.tasks.employee.manage','research','','organization')`, manager, denied); e != nil {
		t.Fatal(e)
	}
	_, e = s.Command(ctx, out.Task.ID, domain.UATaskCommand{RequestID: uaReq(742), ExpectedRevision: 1, Action: "reassign", AssigneeID: &denied, DueDate: "2026-11-20", Reason: "Нет доступа к составу"})
	rbacReadErrorKind(t, e, domain.Missing)
	// Target well scope changes after selection; neither catalogue nor edit trusts cached options.
	if _, e = p.Exec(ctx, `UPDATE auth_user SET organization_scope='{"kind":"ngdu","ngdu_id":2,"department_id":null}' WHERE id=$1`, subject); e != nil {
		t.Fatal(e)
	}
	options, e = s.Wells(ctx, domain.UATaskWellQuery{Visibility: "managed", AssigneeID: &subject})
	if e != nil || len(options.Items) != 0 {
		t.Fatal(options, e)
	}
	_, e = s.Command(ctx, out.Task.ID, domain.UATaskCommand{RequestID: uaReq(741), ExpectedRevision: 1, Action: "edit", Title: "Managed", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	rbacReadErrorKind(t, e, domain.Missing)
	if _, e = p.Exec(ctx, `UPDATE ua_employee_grant SET revoked_at=now() WHERE viewer_id=$1 AND subject_id=$2`, manager, subject); e != nil {
		t.Fatal(e)
	}
	_, e = s.Wells(ctx, domain.UATaskWellQuery{Visibility: "managed", AssigneeID: &subject, Limit: 1, Cursor: cursor})
	rbacReadErrorKind(t, e, domain.Missing)
}

func TestUATaskWellsHundredAndAtomicRollback(t *testing.T) {
	p, s, ctx, _, ids := uaMultiFixture(t)
	for i := int64(1); i <= 98; i++ {
		var id int64
		if e := p.QueryRow(ctx, `INSERT INTO well(ngdu,department,well_number)VALUES(1,1,'W')RETURNING id`).Scan(&id); e != nil {
			t.Fatal(e)
		}
		ids = append(ids, id)
	}
	out, e := s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(750), Visibility: "personal", Title: "100", DueDate: "2026-11-20", WellIDs: ids, WellsInput: true})
	if e != nil || len(out.Task.Wells) != 100 {
		t.Fatal(out, e)
	}
	_, e = s.Create(ctx, domain.UATaskCreate{RequestID: uaReq(751), Visibility: "personal", Title: "101", DueDate: "2026-11-20", WellIDs: append(ids, 999999), WellsInput: true})
	rbacReadErrorKind(t, e, domain.Invalid)
	history, e := s.History(ctx, out.Task.ID, domain.UAPageQuery{})
	if e != nil || len(history.Items) != 1 || len(history.Items[0].After.Wells) != 100 {
		t.Fatal(history, e)
	}
	// Event failure must roll back both relational set and singleton projection.
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_multi_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'event failure'; END $$; CREATE TRIGGER ua_multi_fail BEFORE INSERT ON ua_task_event FOR EACH ROW EXECUTE FUNCTION ua_multi_fail()`); e != nil {
		t.Fatal(e)
	}
	_, e = s.Command(ctx, out.Task.ID, domain.UATaskCommand{RequestID: uaReq(752), ExpectedRevision: 1, Action: "edit", Title: "100", DueDate: "2026-11-20", WellIDs: ids[:1], WellsInput: true})
	if e == nil {
		t.Fatal("forced failure accepted")
	}
	after, e := s.Get(ctx, out.Task.ID)
	if e != nil || after.Revision != 1 || len(after.Wells) != 100 || after.WellID != nil {
		t.Fatal(after, e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE id=$1`, ids[99]); e != nil {
		t.Fatal(e)
	}
	_, e = s.Get(ctx, out.Task.ID)
	rbacReadErrorKind(t, e, domain.Missing)

}

func TestUATaskWellsLegacyReceiptReplay(t *testing.T) {
	p, s, ctx, actor, ids := uaMultiFixture(t)
	// Exact schema28 struct layout; new input fields must never enter this hash.
	type oldCreate struct {
		RequestID   string
		Visibility  string
		AssigneeID  *int64
		Title       string
		Description string
		DueDate     string
		WellID      *int64
	}
	in := oldCreate{RequestID: uaReq(760), Visibility: "personal", Title: "Старая", DueDate: "2026-11-20", WellID: &ids[0]}
	bytes, e := json.Marshal(struct {
		Kind  string
		ID    int64
		Input oldCreate
	}{"create", 0, in})
	if e != nil {
		t.Fatal(e)
	}
	fp := sha256.Sum256(bytes)
	var task int64
	if e = p.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,app_scope,cohort_version,well_id)VALUES($1,$1,'personal','Старая','','2026-11-20','organization','research','',$2)RETURNING task_id`, actor, ids[0]).Scan(&task); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_task_well VALUES($1,$2,1)`, task, ids[0]); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_task_command(actor_id,request_id,fingerprint,task_id,applied_revision,action,changed)VALUES($1,$2::uuid,$3,$4,1,'create',true)`, actor, in.RequestID, fp[:], task); e != nil {
		t.Fatal(e)
	}
	out, e := s.Create(ctx, domain.UATaskCreate{RequestID: in.RequestID, Visibility: in.Visibility, Title: in.Title, DueDate: in.DueDate, WellID: in.WellID})
	if e != nil || !out.Replay || out.Task.ID != task || len(out.Task.Wells) != 1 {
		t.Fatal(out, e)
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_command`).Scan(&count); e != nil || count != 1 {
		t.Fatal(count, e)
	}
}

func TestUATaskWellsPersonalEraseAndManagedComposition(t *testing.T) {
	p, r, ctx, _, _ := uaCaptureFixture(t)
	now := time.Now().UTC()
	operatorID := rbacReadUser(t, p, "multi-erase-operator", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "access.manage_global")
	opctx := uaMaintenanceContext(t, p, r, ctx, operatorID)
	ledger, e := ualedger.Create(filepath.Join(t.TempDir(), "ledger"))
	if e != nil {
		t.Fatal(e)
	}
	operator, e := service.NewUAOperator(r, ledger, func() time.Time { return now })
	if e != nil {
		t.Fatal(e)
	}
	for _, visibility := range []string{"personal", "managed"} {
		var id int64
		if e = p.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,app_scope,cohort_version)VALUES(1,2,$1,'Erase','','2026-11-20','organization','research','')RETURNING task_id`, visibility).Scan(&id); e != nil {
			t.Fatal(e)
		}
		if _, e = p.Exec(ctx, `INSERT INTO ua_task_well SELECT $1,n,n::smallint FROM generate_series(1,100)n`, id); e != nil {
			t.Fatal(e)
		}
		if _, e = p.Exec(ctx, `INSERT INTO ua_task_event(task_id,revision,actor_id,action,after_state)VALUES($1,1,1,'create','{"status":"assigned","wells":[{"well_id":"1","number":"Secret"}],"well_id":null}')`, id); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = operator.EraseSubject(opctx, domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(770), ExpectedGeneration: 1, ExpectedPolicy: "p1"}, SubjectID: 1}); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 250; i++ {
		out, e := r.SweepUA(opctx, now, 1)
		if e != nil {
			t.Fatal(e)
		}
		if out.Changed > 1 {
			t.Fatal(out)
		}
		if !out.More {
			break
		}
	}
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task_well`).Scan(&n); e != nil || n != 100 {
		t.Fatal("managed composition lost/personal retained", n, e)
	}
	var state string
	if e = p.QueryRow(ctx, `SELECT after_state::text FROM ua_task_event`).Scan(&state); e != nil || strings.Contains(state, "Secret") || strings.Contains(state, `"well_id": "1"`) {
		t.Fatal("managed history membership retained", state, e)
	}
	var pending int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_erasure_work WHERE completed_at IS NULL`).Scan(&pending); e != nil || pending != 0 {
		t.Fatal(pending, e)
	}
}

func TestUATaskWellsTaskOpenRejectsLostMember(t *testing.T) {
	p, r, ctx := equipmentFixture(t)
	ctx, tasks, results := uaSourceSetup(t, p, r, ctx)
	receipt := equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(equipmentRegister(1))))
	page, e := results.List(ctx, domain.UAResultQuery{View: "self"})
	if e != nil || len(page.Items) != 1 {
		t.Fatal(page, e)
	}
	task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(780), Visibility: "personal", Title: "Состав", DueDate: "2026-11-20", WellIDs: []int64{1, 2}, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	linked, e := tasks.Command(ctx, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(781), ExpectedRevision: 1, Action: "link", ResultToken: page.Items[0].ResultToken})
	if e != nil {
		t.Fatal(e)
	}
	token := linked.Task.Links[0].Result.OpenToken
	if _, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token}); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM well WHERE id=2`); e != nil {
		t.Fatal(e)
	}
	_, e = results.Open(ctx, domain.UAOpenInput{OpenToken: token})
	rbacReadErrorKind(t, e, domain.Missing)
	if _, e = r.ReadPassportReceipt(ctx, equipmentPolicy, receipt.ID); e != nil {
		t.Fatal("independent exact source lost", e)
	}
}

func TestUATaskWellsOneOutcomePerCommand(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	now := time.Now().UTC()
	tasks, e := service.NewUATasks(r, uaIngestOptions(&now, domain.UAIngestLimits{}))
	if e != nil {
		t.Fatal(e)
	}
	origin, e := usage.ValidateRequestOrigin(ctx, token, uaReq(790), "ua_tasks.create")
	if e != nil {
		t.Fatal(e)
	}
	in := domain.UATaskCreate{RequestID: uaReq(791), Visibility: "personal", Title: "Один исход", DueDate: "2026-11-20", WellIDs: []int64{1, 2}, WellsInput: true}
	out, e := tasks.Create(domain.WithUARequestOrigin(ctx, origin), in)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Create(domain.WithUARequestOrigin(ctx, origin), in); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var commands, events, outcomes int
	if e = p.QueryRow(ctx, `SELECT(SELECT count(*)FROM ua_task_command WHERE task_id=$1),(SELECT count(*)FROM ua_task_event WHERE task_id=$1),(SELECT count(*)FROM ua_capture_outbox WHERE source_kind='task_command')`, out.Task.ID).Scan(&commands, &events, &outcomes); e != nil || commands != 1 || events != 1 || outcomes != 1 {
		t.Fatal(commands, events, outcomes, e)
	}
}
