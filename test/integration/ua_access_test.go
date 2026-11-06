package integration

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUAAccessAuthorityNoticeAndRestore(t *testing.T) {
	p := testDB(t)
	r := postgres.New(p)
	ctx := context.Background()
	id := rbacReadUser(t, p, "ua-viewer", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "ua.work.employee.read")
	auth, e := r.Authorization(ctx, id)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithRBACMode(domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &auth}), domain.RBACEnforce)
	policy := domain.UAPolicy{Approved: true, Version: "policy-v1", Purpose: "Задания и использование Pulse", ContactText: "Ответственный за данные организации: отдел поддержки", NoticeText: "Информация об использовании", EmployeeRecipients: []string{"Явно уполномоченный руководитель"}}
	s, e := service.NewUAAccess(r, service.UAOptions{AuthMode: "local", Policy: policy, Now: time.Now})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = s.Capabilities(ctx); e == nil {
		t.Fatal("restore guard bypassed")
	}
	// Explicit synthetic operator bootstrap: empty independently verified ledger watermark.
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,ledger_watermark=0`); e != nil {
		t.Fatal(e)
	}
	cap, e := s.Capabilities(ctx)
	if e != nil || cap.Tasks.Enabled || cap.Collection.Enabled {
		t.Fatal(cap, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET tasks=true,policy_version='policy-v1',policy_approved=true,cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	cap, e = s.Capabilities(ctx)
	if e != nil || cap.Tasks.Reason != "notice_required" {
		t.Fatal(cap, e)
	}
	input := domain.UANoticeInput{RequestID: "61bfb169-60cd-4b44-9d10-019dbb49072b", PolicyVersion: "policy-v1"}
	first, e := s.AcknowledgeNotice(ctx, input)
	if e != nil {
		t.Fatal(e)
	}
	second, e := s.AcknowledgeNotice(ctx, input)
	if e != nil || first != second {
		t.Fatal(first, second, e)
	}
	cap, e = s.Capabilities(ctx)
	if e != nil || !cap.Tasks.Enabled {
		t.Fatal(cap, e)
	}
	scope := domain.UAScope{Principal: domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &auth}, AppScope: "research", PolicyVersion: "policy-v1"}
	_, e = r.UAEmployeeAuthority(ctx, scope, domain.UAEmployeeAccess{SubjectID: 999999, Permission: domain.UAWorkEmployeeRead})
	rbacReadErrorKind(t, e, domain.Missing)
	// A role permission never substitutes an exact employee grant.
	admin := rbacManager(t, p)
	a, e := r.Authorization(ctx, admin)
	if e != nil {
		t.Fatal(e)
	}
	adminctx := domain.WithPrincipal(ctx, domain.Principal{AccountID: &admin, Authenticated: true, Mechanism: "session", Authorization: &a})
	_, e = r.UAEmployeeAuthority(adminctx, domain.UAScope{Principal: domain.Principal{AccountID: &admin, Authenticated: true, Mechanism: "session", Authorization: &a}, AppScope: "research"}, domain.UAEmployeeAccess{SubjectID: id, Permission: domain.UAWorkEmployeeRead})
	rbacReadErrorKind(t, e, domain.Forbidden)
	policy.Version = "policy-v2"
	s, e = service.NewUAAccess(r, service.UAOptions{AuthMode: "local", Policy: policy})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET policy_version='policy-v2'`); e != nil {
		t.Fatal(e)
	}
	cap, e = s.Capabilities(ctx)
	if e != nil || !cap.Notice.Required || cap.Tasks.Reason != "notice_required" {
		t.Fatal(cap, e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1`, id); e != nil {
		t.Fatal(e)
	}
	_, e = s.Capabilities(ctx)
	rbacReadErrorKind(t, e, domain.Unauthorized)
}

func TestUAAccessGrantPreviewApplyAndRevoke(t *testing.T) {
	p := testDB(t)
	r := postgres.New(p)
	ctx := context.Background()
	operator := rbacManager(t, p)
	viewer := rbacReadUser(t, p, "ua-manager", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.work.employee.read")
	subject := rbacReadUser(t, p, "ua-subject", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,policy_approved=true,policy_version='p1'`); e != nil {
		t.Fatal(e)
	}
	scope := domain.UAScope{AppScope: "research", PolicyVersion: "p1"}
	in := domain.UAGrantChange{RequestID: "cfa927c1-5391-40a3-a44e-12f4921da32d", ViewerID: viewer, SubjectID: subject, Permission: domain.UAWorkEmployeeRead, AppScope: "research", Organization: domain.OrganizationScope{Kind: "organization"}}
	if _, e := r.UAPreviewGrant(ctx, scope, in); e == nil {
		t.Fatal("app actor granted operator capability")
	}
	ctx = uaMaintenanceContext(t, p, r, ctx, operator)
	preview, e := r.UAPreviewGrant(ctx, scope, in)
	if e != nil {
		t.Fatal(e)
	}
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_employee_grant`).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
	receipt, e := r.UAApplyGrant(ctx, scope, in, preview.Digest)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := r.UAApplyGrant(ctx, scope, in, preview.Digest)
	if e != nil || replay != receipt {
		t.Fatal(replay, receipt, e)
	}
	auth, e := r.Authorization(ctx, viewer)
	if e != nil {
		t.Fatal(e)
	}
	if auth.Epoch != 2 {
		t.Fatal(auth.Epoch)
	}
	userctx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &viewer, Authenticated: true, Mechanism: "session", Authorization: &auth}), domain.RBACEnforce)
	userscope := domain.UAScope{Principal: domain.Principal{AccountID: &viewer, Authenticated: true, Mechanism: "session", Authorization: &auth}, AppScope: "research", PolicyVersion: "p1"}
	_, e = r.UAEmployeeAuthority(userctx, userscope, domain.UAEmployeeAccess{SubjectID: subject, Permission: domain.UAWorkEmployeeRead})
	rbacReadErrorKind(t, e, domain.Forbidden)
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET tasks=true,cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.UAEmployeeAuthority(userctx, userscope, domain.UAEmployeeAccess{SubjectID: subject, Permission: domain.UAWorkEmployeeRead}); e != nil {
		t.Fatal(e)
	}
	in.RequestID = "6827b69c-d394-4cc7-96cf-61f97e511a12"
	in.Revoke = true
	in.ExpectedRevision = 1
	preview, e = r.UAPreviewGrant(ctx, scope, in)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.UAApplyGrant(ctx, scope, in, preview.Digest); e != nil {
		t.Fatal(e)
	}
	_, e = r.UAEmployeeAuthority(userctx, userscope, domain.UAEmployeeAccess{SubjectID: subject, Permission: domain.UAWorkEmployeeRead})
	rbacReadErrorKind(t, e, domain.Unauthorized)
}

func TestUAAccessHTTPStrictAndPrivate(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), p, &fakeML{})
	a, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.Bootstrap(ctx, accountInput("admin", "admin")); e != nil {
		t.Fatal(e)
	}
	a.WithRBACMode(domain.RBACEnforce)
	app.http.Access = a
	app.http.Config.AuthMode = "local"
	app.http.UAAccess, e = service.NewUAAccess(app.store, service.UAOptions{AuthMode: "local"})
	if e != nil {
		t.Fatal(e)
	}
	h := app.Handler()
	cookie := loginCookie(t, h, "admin")
	authRequest(t, h, "GET", "/api/v1/ua/capabilities", "", nil, 401)
	authRequest(t, h, "GET", "/api/v1/ua/capabilities", "", cookie, 503)
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true`); e != nil {
		t.Fatal(e)
	}
	got := authRequest(t, h, "GET", "/api/v1/ua/capabilities", "", cookie, 200)
	if got.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cacheable UA response")
	}
	var cap domain.UACapabilities
	if e = json.Unmarshal(got.Body.Bytes(), &cap); e != nil || cap.Tasks.Enabled || cap.ManagerWork.Enabled || cap.Collection.Enabled || cap.Generation != "1" {
		t.Fatal(cap, e)
	}
	for _, tc := range []struct {
		body   string
		status int
		detail string
	}{
		{`{"request_id":"x","request_id":"y","policy_version":"v1"}`, 422, "invalid_request"},
		{`{"request_id":"x","policy_version":"v1","account_id":9007199254740993}`, 422, "invalid_request"},
		{strings.Repeat(" ", 16385), 413, "body_too_large"},
	} {
		got = authRequest(t, h, "PUT", "/api/v1/ua/notice", tc.body, cookie, tc.status)
		var wire struct{ Detail string }
		if e = json.Unmarshal(got.Body.Bytes(), &wire); e != nil || wire.Detail != tc.detail {
			t.Fatal(got.Body.String(), e)
		}
	}
	authRequest(t, h, "GET", "/api/v1/ua/policy?actor_id=1", "", cookie, 422)
	app.http.Config.AuthMode = "legacy"
	app.http.Access = nil
	authRequest(t, app.Handler(), "GET", "/api/v1/ua/capabilities", "", nil, 401)
}

func TestUAAccessSubjectAuthoritySerializesWithOrgChange(t *testing.T) {
	p := testDB(t)
	r := postgres.New(p)
	ctx := context.Background()
	viewer := rbacReadUser(t, p, "ua-lock-viewer", `{"kind":"ngdu","ngdu_id":1,"department_id":null}`, "ua.work.employee.read")
	subject := rbacReadUser(t, p, "ua-lock-subject", `{"kind":"ngdu","ngdu_id":1,"department_id":null}`)
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,tasks=true,policy_approved=true,policy_version='p1',cutoff_at=now()`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind,ngdu_id) VALUES($1,$2,'ua.work.employee.read','research','','ngdu',1)`, viewer, subject); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, viewer)
	if e != nil {
		t.Fatal(e)
	}
	principal := domain.Principal{AccountID: &viewer, Authenticated: true, Mechanism: "session", Authorization: &a}
	ctx = domain.WithRBACMode(domain.WithPrincipal(ctx, principal), domain.RBACEnforce)
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `UPDATE auth_user SET organization_scope='{"kind":"ngdu","ngdu_id":2,"department_id":null}' WHERE id=$1`, subject); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() {
		_, e := r.UAEmployeeAuthority(ctx, domain.UAScope{Principal: principal, AppScope: "research", PolicyVersion: "p1"}, domain.UAEmployeeAccess{SubjectID: subject, Permission: domain.UAWorkEmployeeRead})
		done <- e
	}()
	var blocker int
	if e = tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker); e != nil {
		t.Fatal(e)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		select {
		case e = <-done:
			t.Fatalf("read bypassed uncommitted subject authority mutation: %v", e)
		default:
		}
		var waiting bool
		if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity a WHERE $1=ANY(pg_blocking_pids(a.pid)))`, blocker).Scan(&waiting); e != nil {
			t.Fatal(e)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("UA did not acquire subject authority lock")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	e = <-done
	rbacReadErrorKind(t, e, domain.Missing)
}
