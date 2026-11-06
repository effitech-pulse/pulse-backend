package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func uaIngestOptions(now *time.Time, limits domain.UAIngestLimits) service.UAOptions {
	return service.UAOptions{AuthMode: "local", CursorKey: bytes.Repeat([]byte{'k'}, 32), Now: func() time.Time { return *now }, IngestLimits: limits, Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Данные работы", EmployeeRecipients: []string{"Уполномоченный руководитель"}}}
}
func uaIngestFixture(t *testing.T, limits domain.UAIngestLimits) (*pgxpool.Pool, *postgres.Repository, context.Context, *service.UAUsage, *service.UAAccess, *time.Time, string) {
	t.Helper()
	p, r, ctx := equipmentFixture(t)
	ctx, _, _ = uaSourceSetup(t, p, r, ctx)
	now := time.Now().UTC().Truncate(time.Microsecond)
	digest := strings.Repeat("a", 64)
	if _, e := p.Exec(ctx, `INSERT INTO auth_session(token_hash,user_id,authz_epoch,expires_at)SELECT $1,1,authz_epoch,'2040-01-01' FROM auth_user WHERE id=1`, digest); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET collection=true;INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES(1,'pilot','research','','2000-01-01')`); e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithUASessionDigest(ctx, digest)
	opts := uaIngestOptions(&now, limits)
	usage, e := service.NewUAUsage(r, opts)
	if e != nil {
		t.Fatal(e)
	}
	access, e := service.NewUAAccess(r, opts)
	if e != nil {
		t.Fatal(e)
	}
	caps, e := access.Capabilities(ctx)
	if e != nil || caps.Collection.Token == nil || !caps.Collection.Enabled {
		t.Fatal(caps.Collection, e)
	}
	return p, r, ctx, usage, access, &now, *caps.Collection.Token
}
func uaIntent(n int) domain.UAIntentEvent {
	return domain.UAIntentEvent{EventID: uaReq(10000 + n), IntentID: uaReq(20000 + n), ActionID: "wells.apply_query", Stage: domain.UAUse}
}
func uaBatch(token string, events ...domain.UAIntentEvent) domain.UAIntentBatch {
	return domain.UAIntentBatch{CatalogVersion: domain.UACatalogVersion, CollectionToken: token, Events: events}
}
func uaIntentCount(t *testing.T, p *pgxpool.Pool, want int) {
	t.Helper()
	var n int
	if e := p.QueryRow(context.Background(), `SELECT count(*) FROM ua_intent`).Scan(&n); e != nil || n != want {
		t.Fatal(n, want, e)
	}
}
func TestUAIngestDedupPartialAndCurrentFences(t *testing.T) {
	p, r, ctx, usage, access, _, token := uaIngestFixture(t, domain.UAIngestLimits{})
	event := uaIntent(1)
	invalid := uaIntent(2)
	invalid.ActionID = "telemetry.raw_url"
	out, e := usage.Ingest(ctx, uaBatch(token, event, invalid))
	if e != nil || len(out.Accepted) != 1 || out.Accepted[0].Replay || len(out.Rejected) != 1 || out.Rejected[0].Code != "invalid_action" {
		t.Fatal(out, e)
	}
	uaIntentCount(t, p, 1)
	out, e = usage.Ingest(ctx, uaBatch(token, event, invalid))
	if e != nil || len(out.Accepted) != 1 || !out.Accepted[0].Replay || out.Rejected[0].Code != "invalid_action" {
		t.Fatal(out, e)
	}
	uaIntentCount(t, p, 1)
	changed := event
	changed.ActionID = "wells.open_card"
	if _, e = usage.Ingest(ctx, uaBatch(token, changed)); e == nil {
		t.Fatal("changed fingerprint")
	}
	// Current gates and notice are checked before any accepted identity lookup.
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET collection=false`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Ingest(ctx, uaBatch(token, changed)); e == nil {
		t.Fatal("off replay")
	} else {
		var ue *domain.UAError
		if !errors.As(e, &ue) || ue.Detail != "collection_off" {
			t.Fatal(e)
		}
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET collection=true;DELETE FROM ua_policy_notice WHERE subject_id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Ingest(ctx, uaBatch(token, event)); e == nil {
		t.Fatal("notice replay")
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_session(token_hash,user_id,authz_epoch,expires_at)SELECT $1,1,authz_epoch,'2040-01-01' FROM auth_user WHERE id=1`, strings.Repeat("b", 64)); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES(1,'p1')`); e != nil {
		t.Fatal(e)
	}
	secondctx := domain.WithUASessionDigest(ctx, strings.Repeat("b", 64))
	caps, e := access.Capabilities(secondctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Ingest(secondctx, uaBatch(*caps.Collection.Token, event)); e == nil {
		t.Fatal("new session replay")
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Ingest(ctx, uaBatch(token, event)); e == nil {
		t.Fatal("old epoch replay")
	}
	_ = r
	uaIntentCount(t, p, 1)
}
func TestUAIngestAliasAndInvalidFloodBound(t *testing.T) {
	p, _, ctx, usage, _, _, token := uaIngestFixture(t, domain.UAIngestLimits{})
	event := uaIntent(100)
	if _, e := usage.Ingest(ctx, uaBatch(token, event)); e != nil {
		t.Fatal(e)
	}
	alias := event
	alias.EventID = uaReq(90001)
	out, e := usage.Ingest(ctx, uaBatch(token, alias))
	if e != nil || !out.Accepted[0].Replay {
		t.Fatal(out, e)
	}
	for batch := 0; batch < 10; batch++ {
		var items []domain.UAIntentEvent
		for i := 0; i < 20; i++ {
			v := event
			v.EventID = uaReq(91000 + batch*20 + i)
			items = append(items, v)
		}
		out, e = usage.Ingest(ctx, uaBatch(token, items...))
		if e != nil || len(out.Accepted) != 0 || len(out.Rejected) != 20 {
			t.Fatal(out, e)
		}
	}
	for batch := 0; batch < 10; batch++ {
		var items []domain.UAIntentEvent
		for i := 0; i < 20; i++ {
			v := uaIntent(1000 + batch*20 + i)
			v.ActionID = "arbitrary.event"
			items = append(items, v)
		}
		out, e = usage.Ingest(ctx, uaBatch(token, items...))
		if e != nil || len(out.Rejected) != 20 || out.Rejected[0].Code != "invalid_action" {
			t.Fatal(out, e)
		}
	}
	var identities, deliveries, intents int
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM ua_intent),(SELECT count(*) FROM ua_intent_delivery),(SELECT count(*) FROM ua_intent)`).Scan(&identities, &deliveries, &intents); e != nil || identities != 1 || deliveries != 2 || intents != 1 {
		t.Fatal(identities, deliveries, intents, e)
	}
	var gap bool
	if e = p.QueryRow(ctx, `SELECT quota_gap FROM ua_coverage_day WHERE cohort_id='pilot'`).Scan(&gap); e != nil || !gap {
		t.Fatal(gap, e)
	}
}

func TestUAIngestDailyQuotaStableAcrossMidnight(t *testing.T) {
	p, _, ctx, usage, access, now, _ := uaIngestFixture(t, domain.UAIngestLimits{AccountEventsPerDay: 2})
	*now = time.Date(2026, 11, 4, 23, 59, 50, 0, time.UTC)
	caps, e := access.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	token := *caps.Collection.Token
	out, e := usage.Ingest(ctx, uaBatch(token, uaIntent(301), uaIntent(302), uaIntent(303)))
	if e != nil || len(out.Accepted) != 2 || len(out.Rejected) != 1 {
		t.Fatal(out, e)
	}
	// Same accepted identity remains replayable despite event quota saturation.
	out, e = usage.Ingest(ctx, uaBatch(token, uaIntent(301)))
	if e != nil || !out.Accepted[0].Replay {
		t.Fatal(out, e)
	}
	*now = now.Add(20 * time.Second)
	out, e = usage.Ingest(ctx, uaBatch(token, uaIntent(303)))
	if e != nil || len(out.Rejected) != 1 || out.Rejected[0].Code != "quota_exceeded" {
		t.Fatal(out, e)
	}
	caps, e = access.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	out, e = usage.Ingest(ctx, uaBatch(*caps.Collection.Token, uaIntent(303)))
	if e != nil || len(out.Accepted) != 1 || out.Accepted[0].Replay {
		t.Fatal(out, e)
	}
	var acceptedAt time.Time
	var day string
	if e = p.QueryRow(ctx, `SELECT accepted_at,accepted_day::text FROM ua_intent WHERE intent_id=$1`, uaIntent(303).IntentID).Scan(&acceptedAt, &day); e != nil || !acceptedAt.Equal(*now) || day != "2026-11-05" {
		t.Fatal(acceptedAt, day, e)
	}
	uaIntentCount(t, p, 3)
}
func TestUAIngestHardDailyBounds(t *testing.T) {
	for _, subject := range []int64{0, 1} {
		t.Run(map[int64]string{0: "app100001", 1: "account2001"}[subject], func(t *testing.T) {
			p, _, ctx, usage, _, now, token := uaIngestFixture(t, domain.UAIngestLimits{})
			n := 100000
			if subject == 1 {
				n = 2000
			}
			if _, e := p.Exec(ctx, `INSERT INTO ua_ingest_day(day,subject_id,accepted_count,exhausted)VALUES($1::date,$2,$3,true)`, now.Format("2006-01-02"), subject, n); e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 10; i++ {
				out, e := usage.Ingest(ctx, uaBatch(token, uaIntent(400+i)))
				if e != nil || len(out.Rejected) != 1 || out.Rejected[0].Code != "quota_exceeded" {
					t.Fatal(out, e)
				}
			}
			uaIntentCount(t, p, 0)
			var after, deliveries int
			if e := p.QueryRow(ctx, `SELECT accepted_count,(SELECT count(*) FROM ua_intent_delivery)FROM ua_ingest_day WHERE day=$1::date AND subject_id=$2`, now.Format("2006-01-02"), subject).Scan(&after, &deliveries); e != nil || after != n || deliveries != 0 {
				t.Fatal(after, deliveries, e)
			}
		})
	}
}
func TestUAIngestMinuteLimitBeforeReplay(t *testing.T) {
	p, _, ctx, usage, _, now, token := uaIngestFixture(t, domain.UAIngestLimits{AccountPostsPerMinute: 1})
	event := uaIntent(500)
	if _, e := usage.Ingest(ctx, uaBatch(token, event)); e != nil {
		t.Fatal(e)
	}
	if _, e := usage.Ingest(ctx, uaBatch(token, event)); e == nil {
		t.Fatal("minute replay quota bypass")
	} else {
		var limited *domain.UARateLimitError
		if !errors.As(e, &limited) || limited.RetryAfterSeconds < 1 || limited.RetryAfterSeconds > 60 {
			t.Fatal(e)
		}
	}
	uaIntentCount(t, p, 1)
	*now = now.Add(time.Minute)
	out, e := usage.Ingest(ctx, uaBatch(token, event))
	if e != nil || !out.Accepted[0].Replay {
		t.Fatal(out, e)
	}
	var rate int
	if e = p.QueryRow(ctx, `SELECT post_count FROM ua_ingest_rate WHERE subject_id=1`).Scan(&rate); e != nil || rate != 1 {
		t.Fatal(rate, e)
	}
}
func TestUAIngestHeaderFirstOriginImmutableAndAccountIsolation(t *testing.T) {
	p, r, ctx, usage, access, _, token := uaIngestFixture(t, domain.UAIngestLimits{})
	intent := uaIntent(600)
	origin, e := usage.ValidateRequestOrigin(ctx, token, intent.IntentID, intent.ActionID)
	if e != nil || origin.CohortID != "pilot" {
		t.Fatal(origin, e)
	}
	out, e := usage.Ingest(ctx, uaBatch(token, intent))
	if e != nil || len(out.Accepted) != 1 || !out.Accepted[0].Replay || len(out.Origins) != 1 || !out.Origins[0].AcceptedAt.Equal(origin.AcceptedAt) {
		t.Fatal(out, e)
	}
	// New cohort/token doesn't rewrite the original accepted origin on retry.
	if _, e = p.Exec(ctx, `UPDATE ua_enrollment SET cohort_id='pilot-next' WHERE subject_id=1`); e != nil {
		t.Fatal(e)
	}
	caps, e := access.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	out, e = usage.Ingest(ctx, uaBatch(*caps.Collection.Token, intent))
	if e != nil || len(out.Origins) != 1 || out.Origins[0].CohortID != "pilot" {
		t.Fatal(out, e)
	}
	other := rbacReadUser(t, p, "ua-ingest-other", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read")
	a, e := r.Authorization(ctx, other)
	if e != nil {
		t.Fatal(e)
	}
	digest := strings.Repeat("c", 64)
	if _, e = p.Exec(ctx, `INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES($1,'pilot-next','research','','2000-01-01')`, other); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, other); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_session(token_hash,user_id,authz_epoch,expires_at)VALUES($1,$2,$3,'2040-01-01')`, digest, other, a.Epoch); e != nil {
		t.Fatal(e)
	}
	otherctx := domain.WithUASessionDigest(domain.WithPrincipal(ctx, domain.Principal{AccountID: &other, Authenticated: true, Mechanism: "session", Authorization: &a}), digest)
	caps, e = access.Capabilities(otherctx)
	if e != nil {
		t.Fatal(e)
	}
	out, e = usage.Ingest(otherctx, uaBatch(*caps.Collection.Token, intent))
	if e != nil || len(out.Accepted) != 1 || len(out.Origins) != 1 || out.Accepted[0].Replay || out.Origins[0].SubjectID != other {
		t.Fatal(out, e)
	}
	uaIntentCount(t, p, 2)
}

func TestUATokenGenerationSessionRevocationAndUnknownEnvelope(t *testing.T) {
	p, _, ctx, usage, access, now, token := uaIngestFixture(t, domain.UAIngestLimits{})
	event := uaIntent(700)
	if _, e := usage.Ingest(ctx, uaBatch(token, event)); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET generation=generation+1`); e != nil {
		t.Fatal(e)
	}
	if _, e := usage.Ingest(ctx, uaBatch(token, event)); e == nil {
		t.Fatal("old generation replay")
	}
	caps, e := access.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	token = *caps.Collection.Token
	if _, e = usage.Ingest(domain.WithSystemPrincipal(ctx), uaBatch(token, event)); e == nil {
		t.Fatal("system collection")
	}
	bad := uaBatch(token, uaIntent(701))
	bad.CatalogVersion = "unknown"
	if _, e = usage.Ingest(ctx, bad); e == nil {
		t.Fatal("unknown catalogue")
	}
	bad = uaBatch(token, uaIntent(701))
	bad.Events[0].EventID = "bad-uuid"
	if _, e = usage.Ingest(ctx, bad); e == nil {
		t.Fatal("invalid UUID")
	}
	var items []domain.UAIntentEvent
	for i := 0; i < 21; i++ {
		items = append(items, uaIntent(710+i))
	}
	if _, e = usage.Ingest(ctx, uaBatch(token, items...)); e == nil {
		t.Fatal("batch21")
	}
	uaIntentCount(t, p, 1)
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET policy_version='p2'`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Ingest(ctx, uaBatch(token, event)); e == nil {
		t.Fatal("old policy replay")
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET policy_version='p1'`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_session WHERE token_hash=$1`, strings.Repeat("a", 64)); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.Ingest(ctx, uaBatch(token, event)); e == nil {
		t.Fatal("logout still accepted")
	}
	*now = now.Add(15 * time.Minute)
	if _, e = usage.Ingest(ctx, uaBatch(token, event)); e == nil {
		t.Fatal("expired token")
	}
	uaIntentCount(t, p, 1)
}

func TestUAIngestHTTPRealSessionAndPrimaryTaskIsolation(t *testing.T) {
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
	if _, e = p.Exec(ctx, `INSERT INTO well(ngdu,department)VALUES(0,0)`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.tasks.self','ua.usage.self.read'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, admin.ID); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,tasks=true,collection=true,policy_approved=true,policy_version='p1',cutoff_at=now();INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES(1,'p1');INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES(1,'pilot','research','','2000-01-01')`); e != nil {
		t.Fatal(e)
	}
	now := time.Now().UTC()
	opts := uaIngestOptions(&now, domain.UAIngestLimits{AccountPostsPerMinute: 4})
	app.http.UAAccess, e = service.NewUAAccess(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	app.http.UAUsage, e = service.NewUAUsage(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	app.http.UATasks, e = service.NewUATasks(app.store, opts)
	if e != nil {
		t.Fatal(e)
	}
	access.WithRBACMode(domain.RBACEnforce)
	app.http.Access = access
	app.http.Config.AuthMode = "local"
	h := app.Handler()
	cookie := loginCookie(t, h, "admin")
	capsResponse := authRequest(t, h, "GET", "/api/v1/ua/capabilities", "", cookie, 200)
	var caps domain.UACapabilities
	if e = json.Unmarshal(capsResponse.Body.Bytes(), &caps); e != nil || caps.Collection.Token == nil {
		t.Fatal("missing collection token", e)
	}
	token := *caps.Collection.Token
	summary := authRequest(t, h, "GET", "/api/v1/ua/usage/self?window_days=7", "", cookie, 200)
	var actual domain.UAUsageSummary
	if e = json.Unmarshal(summary.Body.Bytes(), &actual); e != nil || actual.Window.Days != 7 || len(actual.Features) != 8 || summary.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("summary wire", e)
	}
	authRequest(t, h, "GET", "/api/v1/ua/usage/self?window_days=1", "", cookie, 422)
	authRequest(t, h, "GET", "/api/v1/ua/usage/self?from=2026-01-01", "", cookie, 422)
	authRequest(t, h, "GET", "/api/v1/ua/usage/self?window_days=7&window_days=7", "", cookie, 422)
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_read_fail() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic read capture failure';END$$;CREATE TRIGGER ua_read_fail BEFORE INSERT ON ua_capture_outbox FOR EACH ROW EXECUTE FUNCTION ua_read_fail()`); e != nil {
		t.Fatal(e)
	}
	headerRequest := httptest.NewRequest("GET", "/api/v1/wells", nil)
	headerRequest.Header.Set("X-Pulse-UA-Intent", uaReq(803))
	headerRequest.Header.Set("X-Pulse-UA-Token", token)
	headerRequest.AddCookie(cookie)
	headerResponse := httptest.NewRecorder()
	h.ServeHTTP(headerResponse, headerRequest)
	if headerResponse.Code != 200 {
		t.Fatal("primary read", headerResponse.Code)
	}
	exportRequest := httptest.NewRequest("GET", "/api/v1/wells/export", nil)
	exportRequest.Header.Set("X-Pulse-UA-Intent", uaReq(804))
	exportRequest.Header.Set("X-Pulse-UA-Token", token)
	exportRequest.AddCookie(cookie)
	exportResponse := httptest.NewRecorder()
	h.ServeHTTP(exportResponse, exportRequest)
	if exportResponse.Code != 200 || exportResponse.Body.Len() == 0 || exportResponse.Header().Get("Content-Disposition") == "" {
		t.Fatal("optional capture blocked prepared export", exportResponse.Code)
	}
	uaIntentCount(t, p, 2)
	if _, e = p.Exec(ctx, `DROP TRIGGER ua_read_fail ON ua_capture_outbox`); e != nil {
		t.Fatal(e)
	}
	if _, e = app.store.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var readOutcomes int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_outcome`).Scan(&readOutcomes); e != nil || readOutcomes != 0 {
		t.Fatal("fabricated read recovery", readOutcomes, e)
	}
	if e = app.store.CaptureUAEligibility(ctx, now); e != nil {
		t.Fatal(e)
	}
	var readGap bool
	if e = p.QueryRow(ctx, `SELECT read_gap FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&readGap); e != nil || !readGap {
		t.Fatal("read capture failure hidden", readGap, e)
	}
	body, _ := json.Marshal(uaBatch(token, uaIntent(800)))
	response := authRequest(t, h, "POST", "/api/v1/ua/intents", string(body), cookie, 200)
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("private response cache")
	}
	authRequest(t, h, "POST", "/api/v1/ua/intents", string(body), cookie, 200)
	limited := authRequest(t, h, "POST", "/api/v1/ua/intents", string(body), cookie, 429)
	if limited.Header().Get("Retry-After") == "" {
		t.Fatal("missing Retry-After")
	}
	authRequest(t, h, "POST", "/api/v1/ua/intents", strings.Repeat(" ", 16385), cookie, 413)
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET collection=false`); e != nil {
		t.Fatal(e)
	}
	primary := fmt.Sprintf(`{"request_id":%q,"visibility":"personal","title":"Сбор выключен","description":"","due_date":"2026-11-05","well_id":null}`, uaReq(801))
	req := httptest.NewRequest("POST", "/api/v1/ua/tasks", strings.NewReader(primary))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Pulse-UA-Intent", uaReq(802))
	req.Header.Set("X-Pulse-UA-Token", "forged")
	req.AddCookie(cookie)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != 201 {
		t.Fatal("optional UA failure blocked primary task", w.Code)
	}
	var history int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_task_event`).Scan(&history); e != nil || history != 1 {
		t.Fatal(history, e)
	}
	uaIntentCount(t, p, 3)
	if _, e = p.Exec(ctx, `UPDATE auth_user SET role='viewer' WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	access.WithRBACMode(domain.RBACCompat)
	authRequest(t, h, "POST", "/api/v1/ua/intents", string(body), cookie, 401)
}

func TestUAIngestConcurrentIdentityQuotaAndRollback(t *testing.T) {
	p, _, ctx, usage, _, _, token := uaIngestFixture(t, domain.UAIngestLimits{AccountEventsPerDay: 3})
	type result struct {
		out domain.UAIngestResult
		err error
	}
	run := func(events []domain.UAIntentEvent) []result {
		start := make(chan struct{})
		done := make(chan result, len(events))
		for _, event := range events {
			go func(event domain.UAIntentEvent) {
				<-start
				out, e := usage.Ingest(ctx, uaBatch(token, event))
				done <- result{out, e}
			}(event)
		}
		close(start)
		results := make([]result, 0, len(events))
		for range events {
			results = append(results, <-done)
		}
		return results
	}
	event := uaIntent(900)
	fresh, replays := 0, 0
	for _, res := range run([]domain.UAIntentEvent{event, event}) {
		if res.err != nil || len(res.out.Accepted) != 1 {
			t.Fatal(res)
		}
		if res.out.Accepted[0].Replay {
			replays++
		} else {
			fresh++
		}
	}
	if fresh != 1 || replays != 1 {
		t.Fatal(fresh, replays)
	}
	changed := event
	changed.ActionID = "wells.open_card"
	if _, e := usage.Ingest(ctx, uaBatch(token, uaIntent(901), changed)); e == nil {
		t.Fatal("conflicting batch committed")
	}
	uaIntentCount(t, p, 1)
	var quota, posts int
	if e := p.QueryRow(ctx, `SELECT accepted_count FROM ua_ingest_day WHERE subject_id=1`).Scan(&quota); e != nil || quota != 1 {
		t.Fatal(quota, e)
	}
	if e := p.QueryRow(ctx, `SELECT post_count FROM ua_ingest_rate WHERE subject_id=1`).Scan(&posts); e != nil || posts != 3 {
		t.Fatal(posts, e)
	}
	events := []domain.UAIntentEvent{}
	for i := 0; i < 12; i++ {
		events = append(events, uaIntent(910+i))
	}
	accepted, rejected := 0, 0
	// Twelve concurrent deliveries cross the remaining quota on the 4CPU/8GiB synthetic DB.
	for i := 0; i < len(events); i += 12 {
		for _, res := range run(events[i : i+12]) {
			if res.err != nil {
				t.Fatal(res.err)
			}
			accepted += len(res.out.Accepted)
			rejected += len(res.out.Rejected)
		}
	}
	if accepted != 2 || rejected != 10 {
		t.Fatal(accepted, rejected)
	}
	uaIntentCount(t, p, 3)
	var deliveries int
	if e := p.QueryRow(ctx, `SELECT count(*)FROM ua_intent_delivery`).Scan(&deliveries); e != nil || deliveries != 3 {
		t.Fatal(deliveries, e)
	}
	if e := p.QueryRow(ctx, `SELECT accepted_count FROM ua_ingest_day WHERE subject_id=1`).Scan(&quota); e != nil || quota != 3 {
		t.Fatal(quota, e)
	}
}

func TestUAIngestSQLFailureRollsBackEveryFact(t *testing.T) {
	p, _, ctx, usage, _, _, token := uaIngestFixture(t, domain.UAIngestLimits{})
	if _, e := p.Exec(ctx, `CREATE FUNCTION ua_test_fail_delivery() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic failure';END$$;CREATE TRIGGER ua_test_fail_delivery BEFORE INSERT ON ua_intent_delivery FOR EACH ROW EXECUTE FUNCTION ua_test_fail_delivery()`); e != nil {
		t.Fatal(e)
	}
	if _, e := usage.Ingest(ctx, uaBatch(token, uaIntent(950))); e == nil {
		t.Fatal("failed delivery accepted")
	}
	uaIntentCount(t, p, 0)
	for _, table := range []string{"ua_intent_delivery", "ua_ingest_day", "ua_ingest_rate"} {
		var n int
		if e := p.QueryRow(ctx, `SELECT count(*) FROM `+table).Scan(&n); e != nil || n != 0 {
			t.Fatal(table, n, e)
		}
	}
}

func TestUAIngestAuthorizationDatabaseFailureIsNotLogout(t *testing.T) {
	p, _, ctx, usage, _, _, token := uaIngestFixture(t, domain.UAIngestLimits{})
	lock, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Rollback(ctx)
	if _, e = lock.Exec(ctx, `LOCK TABLE auth_group IN ACCESS EXCLUSIVE MODE`); e != nil {
		t.Fatal(e)
	}
	_, e = usage.Ingest(ctx, uaBatch(token, uaIntent(980)))
	var ue *domain.UAError
	if !errors.As(e, &ue) || ue.Kind != domain.Unavailable {
		t.Fatal("DB lock timeout must be unavailable", e)
	}
	if e = lock.Rollback(ctx); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_rbac_state`); e != nil {
		t.Fatal(e)
	}
	_, e = usage.Ingest(ctx, uaBatch(token, uaIntent(980)))
	if !errors.As(e, &ue) || ue.Kind != domain.Unauthorized {
		t.Fatal("missing authority must require login", e)
	}
	uaIntentCount(t, p, 0)
}

func TestUAIngestHeaderBudgetCapturesOrigin(t *testing.T) {
	p, _, ctx, usage, _, _, token := uaIngestFixture(t, domain.UAIngestLimits{})
	budget, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	event := uaIntent(990)
	started := time.Now()
	origin, e := usage.ValidateRequestOrigin(budget, token, event.IntentID, event.ActionID)
	elapsed := time.Since(started)
	t.Logf("successful header capture elapsed_ms=%.3f", float64(elapsed)/float64(time.Millisecond))
	if e != nil || origin.IntentID != event.IntentID || elapsed >= 100*time.Millisecond {
		t.Fatal("valid header must fit its bounded capture context", e)
	}
	uaIntentCount(t, p, 1)
}

func TestUAIngestHardMinuteBounds(t *testing.T) {
	for _, subject := range []int64{0, 1} {
		t.Run(fmt.Sprint(subject), func(t *testing.T) {
			p, _, ctx, usage, _, _, token := uaIngestFixture(t, domain.UAIngestLimits{})
			event := uaIntent(995)
			if _, e := usage.Ingest(ctx, uaBatch(token, event)); e != nil {
				t.Fatal(e)
			}
			cap := 60
			if subject == 0 {
				cap = 1000
			}
			if _, e := p.Exec(ctx, `UPDATE ua_ingest_rate SET post_count=$2 WHERE subject_id=$1`, subject, cap); e != nil {
				t.Fatal(e)
			}
			_, e := usage.Ingest(ctx, uaBatch(token, event))
			var limited *domain.UARateLimitError
			if !errors.As(e, &limited) || limited.RetryAfterSeconds < 1 || limited.RetryAfterSeconds > 60 {
				t.Fatal(e)
			}
			var count int
			if e = p.QueryRow(ctx, `SELECT post_count FROM ua_ingest_rate WHERE subject_id=$1`, subject).Scan(&count); e != nil || count != cap {
				t.Fatal(count, e)
			}
			uaIntentCount(t, p, 1)
		})
	}
}
