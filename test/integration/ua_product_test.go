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

func uaProductFixture(t *testing.T) (*pgxpool.Pool, *postgres.Repository, context.Context, *service.UAUsage, time.Time) {
	t.Helper()
	p, r, ctx, _, _ := uaCaptureFixture(t)
	today := time.Now().UTC().Truncate(24 * time.Hour)
	now := today.Add(12 * time.Hour)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,'ua.product.read' FROM auth_user_role WHERE user_id=1 ON CONFLICT DO NOTHING;UPDATE ua_activation SET product=true`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authorization: &a, Authenticated: true, Mechanism: "session"})
	for i := 0; i < 4; i++ {
		actor := rbacReadUser(t, p, "product-actor-"+string(rune('a'+i)), `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read")
		if _, e = p.Exec(ctx, `INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES($1,'pilot','research','','2000-01-01')`, actor); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_eligibility_day(day,subject_id,feature,cohort_id,reason,policy_version,catalog_version,epoch,fingerprint)SELECT d::date,e.subject_id,f,'pilot','available','p1','ua-catalog-v1',1,decode(repeat('aa',32),'hex') FROM generate_series($1::timestamptz-interval '90 days',$1::timestamptz-interval '1 day',interval '1 day')d CROSS JOIN ua_enrollment e CROSS JOIN unnest(ARRAY['wells','well_card','telemetry','risks','checks','reviews','equipment_passport','ua_tasks'])f`, today); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_coverage_day(day,cohort_id,policy_version,catalog_version,gate_complete,collector_complete,eligibility_complete)SELECT d::date,'pilot','p1','ua-catalog-v1',true,true,true FROM generate_series($1::timestamptz-interval '90 days',$1::timestamptz-interval '1 day',interval '1 day')d`, today); e != nil {
		t.Fatal(e)
	}
	usage, e := service.NewUAUsage(r, uaIngestOptions(&now, domain.UAIngestLimits{}))
	if e != nil {
		t.Fatal(e)
	}
	return p, r, ctx, usage, today
}
func uaProductSeedUses(t *testing.T, p *pgxpool.Pool, at time.Time, authors int) {
	t.Helper()
	if _, e := p.Exec(context.Background(), `INSERT INTO ua_intent(subject_id,intent_id,event_id,feature,action,catalog_version,stage,accepted_at,accepted_day,cohort_id,fingerprint,session_digest,authz_epoch,policy_version,activation_generation,app_scope,cohort_version)SELECT subject_id,gen_random_uuid(),gen_random_uuid(),'wells','wells.apply_query','ua-catalog-v1','use',$1,($1::timestamptz AT TIME ZONE 'UTC')::date,'pilot',decode(repeat('aa',32),'hex'),repeat('a',64),1,'p1',1,'research','' FROM ua_enrollment ORDER BY subject_id LIMIT $2`, at, authors); e != nil {
		t.Fatal(e)
	}
}
func TestUAProductPGCountsBandsOrderAndNoWrites(t *testing.T) {
	p, r, ctx, usage, today := uaProductFixture(t)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -1), 5)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -10), 4)
	scope := domain.UAScope{Principal: mustUAPrincipal(t, ctx), AppScope: "research", PolicyVersion: "p1", Now: today.Add(12 * time.Hour), SessionDigest: domain.CurrentUASessionDigest(ctx)}
	f, e := r.ReadUAProductFamily(ctx, scope, today)
	if e != nil {
		t.Fatal(e)
	}
	if f.Windows[0].Features[0].UseCount.Raw.Count != 5 || f.Windows[1].Features[0].UseCount.Raw.Count != 9 || f.TimeBands[0].UseCount[0][0] != 15 {
		t.Fatal("repeat-author timeband lost")
	}
	a, e := usage.Product(ctx, 28)
	if e != nil {
		t.Fatal(e)
	}
	if a.Features[0].State != "measured" || a.Features[0].UseCount.Value == nil || *a.Features[0].UseCount.Value != "9" {
		t.Fatal("expected masked family28")
	}
	for _, days := range []int{7, 90} {
		if _, e = usage.Product(ctx, days); e != nil {
			t.Fatal(e)
		}
	}
	b, e := usage.Product(ctx, 0)
	if e != nil {
		t.Fatal(e)
	}
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	if string(x) != string(y) {
		t.Fatal("query order changed mask")
	}
	for _, key := range []string{"subject_id", "actor_id", "intent_id", "Raw", "Contributors", "TimeBands", "Ready"} {
		if strings.Contains(string(x), `"`+key+`"`) {
			t.Fatal("private wire field", key)
		}
	}
}
func mustUAPrincipal(t *testing.T, ctx context.Context) domain.Principal {
	t.Helper()
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok {
		t.Fatal("missing principal")
	}
	return p
}
func TestUAProductPGSmallCellGapAndAmbiguousCohort(t *testing.T) {
	p, _, ctx, usage, today := uaProductFixture(t)
	for _, authors := range []int{0, 4, 5} {
		if _, e := p.Exec(ctx, `DELETE FROM ua_intent`); e != nil {
			t.Fatal(e)
		}
		uaProductSeedUses(t, p, today.AddDate(0, 0, -1), authors)
		v, e := usage.Product(ctx, 28)
		if e != nil {
			t.Fatal(e)
		}
		want := "low_use"
		if authors == 5 {
			want = "measured"
		}
		if v.Features[0].State != want {
			t.Fatal(authors, v.Features[0].State)
		}
		if authors < 5 && (v.Features[0].UseCount.Value != nil || v.Features[0].Outcomes != nil || v.Features[0].UseShare != nil) {
			t.Fatal("low use leaked")
		}
	}
	if _, e := p.Exec(ctx, `UPDATE ua_coverage_day SET collector_complete=false`); e != nil {
		t.Fatal(e)
	}
	v, e := usage.Product(ctx, 28)
	if e != nil || v.Features[0].State != "insufficient" {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_enrollment SET cohort_id='other' WHERE subject_id=2`); e != nil {
		t.Fatal(e)
	}
	_, e = usage.Product(ctx, 28)
	var ue *domain.UAError
	if !errors.As(e, &ue) || ue.Kind != domain.Unavailable {
		t.Fatal("ambiguous cohort not503", e)
	}
}

func TestUAProductPGRecordedOutcomesFeedbackAndRetainedAuthors(t *testing.T) {
	p, r, ctx, usage, today := uaProductFixture(t)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -1), 5)
	if _, e := p.Exec(ctx, `INSERT INTO ua_outcome(source_identity,action,subject_id,cohort_id,feature,kind,recorded_at,recorded_day,app_scope,cohort_version)SELECT 'product-success-'||subject_id,'wells.apply_query',subject_id,'pilot','wells','display_success',$1,($1::timestamptz AT TIME ZONE 'UTC')::date,'research','' FROM ua_enrollment UNION ALL SELECT 'product-error','wells.apply_query',1,'pilot','wells','error',$1,($1::timestamptz AT TIME ZONE 'UTC')::date,'research',''`, today.AddDate(0, 0, -1)); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET feedback=true;INSERT INTO auth_role_permission SELECT role_id,'ua.feedback.submit' FROM auth_user_role WHERE user_id=1 ON CONFLICT DO NOTHING`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	principal := mustUAPrincipal(t, ctx)
	principal.Authorization = &a
	ctx = domain.WithPrincipal(ctx, principal)
	if _, e = usage.SubmitFeedback(ctx, uaFeedbackInput(500)); e != nil {
		t.Fatal(e)
	}
	// Current-day feedback is visible as an explicit message but outside full-day counts.
	if _, e = p.Exec(ctx, `UPDATE ua_feedback SET recorded_at=$1`, today.AddDate(0, 0, -1)); e != nil {
		t.Fatal(e)
	}
	v, e := usage.Product(ctx, 28)
	if e != nil {
		t.Fatal(e)
	}
	f := v.Features[0]
	if f.Outcomes == nil || f.Outcomes.DisplaySuccess.Value == nil || *f.Outcomes.DisplaySuccess.Value != "5" || f.Outcomes.Error.Value != nil || f.Outcomes.Error.State != domain.UAProductSuppressed || f.FeedbackCounts.Missing.Value != nil {
		t.Fatal("independent contributors/feedback masks", f)
	}
	page, e := usage.ListFeedback(ctx, domain.UAFeedbackQuery{Limit: 25})
	if e != nil || len(page.Items) != 1 {
		t.Fatal("masked feedback text became unreadable", e)
	}
	// Ending current enrollment cannot drop retained eligibility/use/outcome authors.
	if _, e = p.Exec(ctx, `UPDATE ua_enrollment SET enabled_to=$1`, today); e != nil {
		t.Fatal(e)
	}
	v, e = usage.Product(ctx, 28)
	if e != nil || v.Features[0].UseCount.Value == nil || *v.Features[0].UseCount.Value != "5" {
		t.Fatal("historical subject dropped with current enrollment", e)
	}
	// Old text stays readable for180d, but adds no subject to90d bitset universe.
	if _, e = p.Exec(ctx, `INSERT INTO ua_feedback(actor_id,request_id,category,feature,description,recorded_at,fingerprint,cohort_id,app_scope,cohort_version)VALUES(9001,gen_random_uuid(),'missing','wells','Synthetic old feedback',$1,decode(repeat('aa',32),'hex'),'pilot','research','')`, today.AddDate(0, 0, -100)); e != nil {
		t.Fatal(e)
	}
	scope := domain.UAScope{Principal: mustUAPrincipal(t, ctx), AppScope: "research", PolicyVersion: "p1", Now: today.Add(12 * time.Hour), SessionDigest: domain.CurrentUASessionDigest(ctx)}
	family, e := r.ReadUAProductFamily(ctx, scope, today)
	if e != nil || family.SubjectCount != 5 {
		t.Fatal("text180d extended bitset90d", family.SubjectCount, e)
	}
	page, e = usage.ListFeedback(ctx, domain.UAFeedbackQuery{Limit: 25})
	if e != nil || len(page.Items) != 2 {
		t.Fatal("retained text", e)
	}
}

func TestUAProductPGConcurrentReadersAreReadOnly(t *testing.T) {
	p, _, ctx, usage, today := uaProductFixture(t)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -1), 5)
	snapshot := func() string {
		var digest string
		if e := p.QueryRow(ctx, `SELECT md5(concat((SELECT jsonb_agg(to_jsonb(t)ORDER BY day,subject_id,feature)::text FROM ua_eligibility_day t),(SELECT jsonb_agg(to_jsonb(t)ORDER BY subject_id,intent_id)::text FROM ua_intent t),(SELECT jsonb_agg(to_jsonb(t)ORDER BY day,cohort_id)::text FROM ua_coverage_day t),(SELECT jsonb_agg(to_jsonb(t)ORDER BY id)::text FROM ua_activation t),(SELECT jsonb_agg(to_jsonb(t)ORDER BY id)::text FROM ua_capture_outbox t)))`).Scan(&digest); e != nil {
			t.Fatal(e)
		}
		return digest
	}
	before := snapshot()
	expected, e := usage.Product(ctx, 28)
	if e != nil {
		t.Fatal(e)
	}
	want, _ := json.Marshal(expected)
	errors := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, e := usage.Product(ctx, 28)
			if e == nil {
				raw, _ := json.Marshal(v)
				if string(raw) != string(want) {
					e = fmt.Errorf("concurrent mask changed")
				}
			}
			errors <- e
		}()
	}
	wg.Wait()
	close(errors)
	for e := range errors {
		if e != nil {
			t.Fatal(e)
		}
	}
	if snapshot() != before {
		t.Fatal("GET changed persisted usage/coverage/activation/capture rows")
	}
}
