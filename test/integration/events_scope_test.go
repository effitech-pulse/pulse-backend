package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestEventsACLBeforeLimitAndCurrentMetadata(t *testing.T) {
	p := testDB(t)
	eventsWell(t, p, 1, 1)
	eventsWell(t, p, 2, 2)
	eventsCheck(t, p, 1, "allowed")
	for i := 0; i < 130; i++ {
		eventsCheck(t, p, 2, "z"+strings.Repeat("x", i))
	}
	s := eventsService(t, p, nil, "research")
	ngdus := []int64{1}
	principal := domain.Principal{Role: "viewer", Authenticated: true, Mechanism: "legacy", Scope: domain.AccessScope{Funds: []string{"operational"}, NGDUs: &ngdus}}
	for _, role := range []string{"viewer", "technologist", "admin"} {
		principal.Role = role
		ctx := domain.WithPrincipal(context.Background(), domain.TrustedCompatibilityPrincipal(principal))
		page, e := s.List(ctx, domain.EventFilter{Limit: 25}, "")
		if e != nil {
			t.Fatal(e)
		}
		if role != "admin" && (len(page.Items) != 1 || page.HasMore) {
			t.Fatalf("ACL after limit %+v", page)
		}
		if role == "admin" && len(page.Items) != 25 {
			t.Fatal("admin scope")
		}
	}
	principal.Role = "viewer"
	ngdus = []int64{}
	ctx := domain.WithPrincipal(context.Background(), domain.TrustedCompatibilityPrincipal(principal))
	page, e := s.List(ctx, domain.EventFilter{}, "")
	if e != nil || len(page.Items) != 0 {
		t.Fatalf("empty scope %+v %v", page, e)
	}
	ngdus = []int64{1}
	ctx = domain.WithPrincipal(context.Background(), domain.TrustedCompatibilityPrincipal(principal))
	id, _ := service.EncodeEventID(domain.EventLocator{Source: "mc", Target: "allowed"})
	if _, e = s.Get(ctx, id); e != nil {
		t.Fatal(e)
	}
	eventsExec(t, p, `UPDATE well SET ngdu=2 WHERE id=1`)
	if _, e = s.Get(ctx, id); e == nil {
		t.Fatal("current rights revoke ignored")
	}
	well := int64(1)
	if _, e = s.List(ctx, domain.EventFilter{WellID: &well}, ""); e == nil {
		t.Fatal("direct denied well visible")
	}
}
func TestEventsCohortFence(t *testing.T) {
	p := testDB(t)
	for i := int64(1); i <= 101; i++ {
		eventsWell(t, p, i, 1)
	}
	r := postgres.New(p)
	captured := []domain.Well{}
	for i := int64(1); i <= 100; i++ {
		u := i
		captured = append(captured, domain.Well{ID: i, UnitekID: &u, ArmitsID: &u, Revision: 1})
	}
	if _, e := r.CaptureFund(context.Background(), standSeedCaptureInput(t, context.Background(), r, "events", captured)); e != nil {
		t.Fatal(e)
	}
	eventsCheck(t, p, 1, "inside")
	eventsCheck(t, p, 101, "outside")
	scope, e := service.NewFundScope(context.Background(), postgres.New(p), "events")
	if e != nil {
		t.Fatal(e)
	}
	s := eventsService(t, p, scope, "cohort")
	page, e := s.List(eventsAdmin(), domain.EventFilter{}, "")
	if e != nil || len(page.Items) != 1 {
		t.Fatalf("cohort %+v %v", page, e)
	}
	id, _ := service.EncodeEventID(domain.EventLocator{Source: "mc", Target: "outside"})
	if _, e = s.Get(eventsAdmin(), id); e == nil {
		t.Fatal("admin bypass cohort")
	}
	eventsExec(t, p, `ALTER TABLE app_cohort_member DISABLE TRIGGER app_cohort_member_immutable`)
	eventsExec(t, p, `DELETE FROM app_cohort_member WHERE well_id=100`)
	if _, e = s.List(eventsAdmin(), domain.EventFilter{}, ""); e == nil {
		t.Fatal("incomplete cohort admitted")
	}
}

func TestEventsTimeoutRollsBackReadTransaction(t *testing.T) {
	p := testDB(t)
	eventsWell(t, p, 1, 1)
	eventsCheck(t, p, 1, "timeout")
	s := eventsService(t, p, nil, "research")
	tx, e := p.Begin(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	defer tx.Rollback(context.Background())
	if _, e = tx.Exec(context.Background(), `LOCK TABLE manual_check IN ACCESS EXCLUSIVE MODE`); e != nil {
		t.Fatal(e)
	}
	start := time.Now()
	_, e = s.List(eventsAdmin(), domain.EventFilter{}, "")
	if e == nil || time.Since(start) > 5*time.Second {
		t.Fatalf("statement timeout duration=%v err=%v", time.Since(start), e)
	}
	if e = tx.Rollback(context.Background()); e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(eventsAdmin(), time.Second)
	defer cancel()
	page, e := s.List(ctx, domain.EventFilter{}, "")
	if e != nil || len(page.Items) != 1 {
		t.Fatalf("transaction leaked: %+v %v", page, e)
	}
}

func TestEventsReviewBindingUsesOnlyPrimaryTarget(t *testing.T) {
	p := testDB(t)
	eventsWell(t, p, 1, 1)
	eventsWell(t, p, 2, 2)
	for _, id := range []string{"linked", "mismatched"} {
		eventsCheck(t, p, 1, id)
		eventsExec(t, p, `INSERT INTO case_review(kind,target_id,check_id,well_id,state,revision) VALUES('check',$1,$1,CASE WHEN $1='mismatched' THEN 2 END,'{}',1)`, id)
		eventsExec(t, p, `INSERT INTO review_event(kind,target_id,revision,request_id,fingerprint,created_at,actor,comment,before_state,after_state) VALUES('check',$1,1,$1,'fingerprint',$2,'{"id":"user:41","authenticated":"true"}','secret comment','{}','{"status":"future","conclusion":"future"}')`, id, eventsAt)
	}
	s := eventsService(t, p, nil, "research")
	page, e := s.List(eventsAdmin(), domain.EventFilter{Types: []string{"review.check.recorded.v1"}}, "")
	if e != nil || len(page.Items) != 1 || page.Items[0].Target.Target != "linked" {
		t.Fatalf("binding %+v %v", page, e)
	}
	v := page.Items[0]
	if v.Actor.Kind != "unknown" || v.Outcome.ReviewStatus == nil || *v.Outcome.ReviewStatus != "unknown" || v.Outcome.Conclusion == nil || *v.Outcome.Conclusion != "unknown" {
		t.Fatalf("normalization %+v", v)
	}
	id, _ := service.EncodeEventID(domain.EventLocator{Source: "review.check", Target: "mismatched", Revision: 1})
	if _, e = s.Get(eventsAdmin(), id); e == nil {
		t.Fatal("mismatched well exposed")
	}
	// A NULL alert app binding remains hidden even to research admin.
	eventsExec(t, p, `INSERT INTO ml_run(id,started_at,status,trigger) OVERRIDING SYSTEM VALUE VALUES(1,now(),'done','manual')`)
	eventsExec(t, p, `INSERT INTO ml_alert(id,run_id,ml_well_id,risk,status) OVERRIDING SYSTEM VALUE VALUES(42,1,1,0,'new')`)
	eventsExec(t, p, `INSERT INTO case_review(kind,target_id,alert_id,state,revision) VALUES('alert','42',42,'{}',1)`)
	eventsExec(t, p, `INSERT INTO review_event(kind,target_id,revision,request_id,fingerprint,created_at,actor,comment,before_state,after_state) VALUES('alert','42',1,'a','f',now(),'{}','','{}','{}')`)
	id, _ = service.EncodeEventID(domain.EventLocator{Source: "review.alert", Target: "42", Revision: 1})
	if _, e = s.Get(eventsAdmin(), id); e == nil {
		t.Fatal("unlinked alert exposed")
	}
}

func TestEventsRBACSourcesAreIntersectedBeforePaginationAndDetail(t *testing.T) {
	pool := testDB(t)
	eventsWell(t, pool, 1, 1)
	eventsWell(t, pool, 2, 2)
	eventsCheck(t, pool, 1, "check-allowed")
	eventsCheck(t, pool, 2, "check-other")
	eventsExec(t, pool, `INSERT INTO well_event(well_id,revision,created_at,kind,actor,reason,before_state,after_state) VALUES (1,1,now(),'metadata','{}','fixture','{}','{}')`)
	store := postgres.New(pool)
	s := eventsService(t, pool, nil, "research")
	checks := rbacReadUser(t, pool, "events-checks", `{"kind":"ngdu","ngdu_id":1,"department_id":null}`, "wells.read", "checks.read")
	lifecycle := rbacReadUser(t, pool, "events-lifecycle", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "wells.history.read")
	checkCtx := reviewActor(t, store, checks)
	lifeCtx := reviewActor(t, store, lifecycle)
	page, e := s.List(checkCtx, domain.EventFilter{Limit: 1}, "")
	if e != nil || len(page.Items) != 1 || page.Items[0].EventType != "manual_check.saved.v1" || page.Items[0].Well.ID != 1 || page.HasMore {
		t.Fatalf("check-only %+v %v", page, e)
	}
	other, e := s.List(lifeCtx, domain.EventFilter{}, "")
	if e != nil || len(other.Items) != 1 || other.Items[0].EventType != "well.metadata_changed.v1" {
		t.Fatalf("lifecycle-only %+v %v", other, e)
	}
	if _, e := s.Get(lifeCtx, page.Items[0].EventID); e == nil {
		t.Fatal("lifecycle permission leaked check detail")
	}
	if _, e := s.Get(checkCtx, other.Items[0].EventID); e == nil {
		t.Fatal("check permission leaked lifecycle detail")
	}
	filtered, e := s.List(checkCtx, domain.EventFilter{Types: []string{"well.metadata_changed.v1"}}, "")
	if e != nil || len(filtered.Items) != 0 {
		t.Fatal("type filter escaped source capability", filtered, e)
	}
	eventsExec(t, pool, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1`, checks)
	if _, e := s.List(checkCtx, domain.EventFilter{}, ""); e == nil {
		t.Fatal("stale current account authorization admitted")
	}
}
