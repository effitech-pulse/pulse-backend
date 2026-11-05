package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUAProductFeedbackHTTPWireAndCurrentAuthority(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), p, &fakeML{})
	access, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	admin, e := access.Bootstrap(ctx, accountInput("admin", "admin"))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.product.read','ua.feedback.submit'])k WHERE user_id=$1 ON CONFLICT DO NOTHING;`, admin.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,product=true,feedback=true,policy_approved=true,policy_version='p1',cutoff_at=now();INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES(1,'pilot','research','','2000-01-01')`); e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	opts := uaIngestOptions(&now, domain.UAIngestLimits{})
	app.http.UAAccess, e = service.NewUAAccess(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	app.http.UAUsage, e = service.NewUAUsage(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	access.WithRBACMode(domain.RBACEnforce)
	app.http.Access = access
	app.http.Config.AuthMode = "local"
	h := app.Handler()
	cookie := loginCookie(t, h, "admin")
	product := authRequest(t, h, "GET", "/api/v1/ua/product", "", cookie, 200)
	var report domain.UAProductReport
	if e = json.Unmarshal(product.Body.Bytes(), &report); e != nil || report.Window.Days != 28 || len(report.Features) != 8 || report.Features[0].State != "insufficient" || product.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("product wire", e)
	}
	for _, query := range []string{"org=1", "employee_id=1", "from=2026-01-01", "as_of=2026-11-04", "action=wells.export", "filter=x", "export=true", "cohort=foreign", "window_days=7&window_days=28", "window_days=8"} {
		authRequest(t, h, "GET", "/api/v1/ua/product?"+query, "", cookie, 422)
	}
	authRequest(t, h, "GET", "/api/v1/ua/product/export", "", cookie, 404)
	authRequest(t, h, "GET", "/api/v1/ua/product", `{"employee_id":"1"}`, cookie, 422)
	in := uaFeedbackInput(900)
	raw, _ := json.Marshal(in)
	first := authRequest(t, h, "POST", "/api/v1/ua/feedback", string(raw), cookie, 201)
	replay := authRequest(t, h, "POST", "/api/v1/ua/feedback", string(raw), cookie, 200)
	if first.Body.String() != replay.Body.String() {
		t.Fatal("replay receipt changed")
	}
	in.Description = "Изменённый текст"
	changed, _ := json.Marshal(in)
	authRequest(t, h, "POST", "/api/v1/ua/feedback", string(changed), cookie, 409)
	for _, key := range []string{"task_id", "well_id", "event_id", "employee_id"} {
		authRequest(t, h, "POST", "/api/v1/ua/feedback", strings.TrimSuffix(string(raw), "}")+`,"`+key+`":"1"}`, cookie, 422)
	}
	in = uaFeedbackInput(901)
	in.AllowContact = true
	missing, _ := json.Marshal(in)
	authRequest(t, h, "POST", "/api/v1/ua/feedback", string(missing), cookie, 422)
	contact := "Явно указанный контакт"
	in.ContactText = &contact
	body, _ := json.Marshal(in)
	created := authRequest(t, h, "POST", "/api/v1/ua/feedback", string(body), cookie, 201)
	var receipt domain.UAFeedbackReceipt
	if e = json.Unmarshal(created.Body.Bytes(), &receipt); e != nil {
		t.Fatal(e)
	}
	page := authRequest(t, h, "GET", "/api/v1/ua/product/feedback?limit=1", "", cookie, 200)
	var list domain.UAFeedbackPage
	if e = json.Unmarshal(page.Body.Bytes(), &list); e != nil || len(list.Items) != 1 || list.Items[0].Contact == nil || list.NextCursor == nil {
		t.Fatal("feedback wire/page", e)
	}
	authRequest(t, h, "GET", "/api/v1/ua/product/feedback?limit=1&cursor="+*list.NextCursor, "", cookie, 200)
	authRequest(t, h, "GET", "/api/v1/ua/product/feedback?limit=2&cursor="+*list.NextCursor, "", cookie, 422)
	authRequest(t, h, "GET", "/api/v1/ua/product/feedback?employee_id=1", "", cookie, 422)
	closePath := fmt.Sprintf("/api/v1/ua/product/feedback/%d/close", receipt.FeedbackID)
	closeBody := fmt.Sprintf(`{"request_id":%q}`, uaReq(64900))
	closed := authRequest(t, h, "POST", closePath, closeBody, cookie, 200)
	again := authRequest(t, h, "POST", closePath, closeBody, cookie, 200)
	if closed.Body.String() != again.Body.String() {
		t.Fatal("close receipt changed")
	}
	page = authRequest(t, h, "GET", "/api/v1/ua/product/feedback", "", cookie, 200)
	if strings.Contains(page.Body.String(), contact) {
		t.Fatal("closed contact on wire")
	}
	authRequest(t, h, "POST", "/api/v1/ua/product/feedback/999999/close", closeBody, cookie, 404)
	if _, e = p.Exec(ctx, `UPDATE ua_feedback SET cohort_id='foreign' WHERE feedback_id=$1`, receipt.FeedbackID); e != nil {
		t.Fatal(e)
	}
	authRequest(t, h, "POST", closePath, closeBody, cookie, 503) // ambiguous internal cohort never selects viewer enrollment
	if _, e = p.Exec(ctx, `UPDATE ua_feedback SET cohort_id='pilot',app_scope='cohort',cohort_version='foreign' WHERE feedback_id=$1`, receipt.FeedbackID); e != nil {
		t.Fatal(e)
	}
	authRequest(t, h, "POST", closePath, closeBody, cookie, 404) // valid current mapping, inaccessible prior feedback ID
	if _, e = p.Exec(ctx, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	authRequest(t, h, "POST", "/api/v1/ua/feedback", string(raw), cookie, 401)
	authRequest(t, h, "POST", closePath, closeBody, cookie, 401)
	authRequest(t, h, "GET", "/api/v1/ua/product", "", cookie, 401)
}
