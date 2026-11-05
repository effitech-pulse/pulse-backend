package integration

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

func uaFeedbackFixture(t *testing.T) (*pgxpool.Pool, *postgres.Repository, context.Context, *service.UAUsage) {
	t.Helper()
	p, r, ctx, usage, _ := uaProductFixture(t)
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET feedback=true;INSERT INTO auth_role_permission SELECT role_id,'ua.feedback.submit' FROM auth_user_role WHERE user_id=1 ON CONFLICT DO NOTHING`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authorization: &a, Authenticated: true, Mechanism: "session"})
	return p, r, ctx, usage
}
func uaFeedbackInput(n int) domain.UAFeedbackInput {
	return domain.UAFeedbackInput{RequestID: uaReq(60000 + n), Category: "missing", Feature: "wells", Description: "Явное предложение"}
}
func TestUAFeedbackPGReplayContactCloseAndStandaloneAuthor(t *testing.T) {
	p, r, ctx, usage := uaFeedbackFixture(t)
	in := uaFeedbackInput(1)
	discard := "не сохранять"
	in.ContactText = &discard
	receipt, e := usage.SubmitFeedback(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	replay, e := usage.SubmitFeedback(ctx, in)
	if e != nil || !replay.Replay || replay.FeedbackID != receipt.FeedbackID {
		t.Fatal(replay, e)
	}
	changed := in
	changed.Description = "Другой текст"
	if _, e = usage.SubmitFeedback(ctx, changed); e == nil {
		t.Fatal("changed payload replay")
	}
	contact := "Связь через согласованный адрес"
	in = uaFeedbackInput(2)
	in.AllowContact = true
	in.ContactText = &contact
	personal, e := usage.SubmitFeedback(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	page, e := usage.ListFeedback(ctx, domain.UAFeedbackQuery{Limit: 25})
	if e != nil || len(page.Items) != 2 || page.Items[0].Contact == nil || page.Items[0].Contact.ContactText != contact || page.Items[1].Contact != nil {
		t.Fatal("explicit contact semantics", e)
	}
	raw, _ := json.Marshal(page)
	for _, key := range []string{"actor_id", "request_id", "subject_id", "cohort_id"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatal("feedback identity leaked", key)
		}
	}
	closed, e := usage.CloseFeedback(ctx, personal.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(61001)})
	if e != nil {
		t.Fatal(e)
	}
	again, e := usage.CloseFeedback(ctx, personal.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(61002)})
	if e != nil || again != closed {
		t.Fatal("close changed receipt", e)
	}
	if _, e = usage.CloseFeedback(ctx, receipt.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(61001)}); e == nil {
		t.Fatal("close request cross-target replay")
	}
	for n := 0; n < 100; n++ {
		if v, e := usage.CloseFeedback(ctx, personal.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(62000 + n)}); e != nil || v != closed {
			t.Fatal("close no-op", e)
		}
	}
	var closeRows int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_feedback_close`).Scan(&closeRows); e != nil || closeRows != 1 {
		t.Fatal("close aliases grew", closeRows, e)
	}
	// An unreserved no-op request may later be the first close of another message.
	if _, e = usage.CloseFeedback(ctx, receipt.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(62000)}); e != nil {
		t.Fatal("nonpersisted no-op UUID was reserved", e)
	}
	var wiped bool
	if e = p.QueryRow(ctx, `SELECT contact_text IS NULL AND display_name IS NULL FROM ua_feedback WHERE feedback_id=$1`, personal.FeedbackID).Scan(&wiped); e != nil || !wiped {
		t.Fatal("contact not erased", e)
	}
	actor := rbacReadUser(t, p, "standalone-feedback", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.feedback.submit")
	a, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	sender := domain.WithUASessionDigest(domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authorization: &a, Authenticated: true, Mechanism: "session"}), "")
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET collection=false;DELETE FROM ua_policy_notice`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.SubmitFeedback(sender, uaFeedbackInput(3)); e != nil {
		t.Fatal("feedback inherited collection/enrollment/notice", e)
	}
	var facts int
	if e = p.QueryRow(ctx, `SELECT(SELECT count(*)FROM ua_eligibility_day WHERE subject_id=$1)+(SELECT count(*)FROM ua_intent WHERE subject_id=$1)`, actor).Scan(&facts); e != nil || facts != 0 {
		t.Fatal("feedback became use/eligibility", facts, e)
	}
}
func TestUAFeedbackPGDailyQuotaConcurrentAndCapacityReplay(t *testing.T) {
	p, _, ctx, usage := uaFeedbackFixture(t)
	var wg sync.WaitGroup
	results := make(chan error, 12)
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func(n int) { defer wg.Done(); _, e := usage.SubmitFeedback(ctx, uaFeedbackInput(100+n)); results <- e }(i)
	}
	wg.Wait()
	close(results)
	accepted, limited := 0, 0
	for e := range results {
		if e == nil {
			accepted++
		} else {
			var ue *domain.UAError
			if errors.As(e, &ue) && ue.Kind == domain.Limited {
				limited++
			} else {
				t.Fatal(e)
			}
		}
	}
	if accepted != 10 || limited != 2 {
		t.Fatal(accepted, limited)
	}
	// Existing authorised replay succeeds before NEW insertion admission, even after an invalid oversized fixture.
	var request string
	if e := p.QueryRow(ctx, `SELECT request_id::text FROM ua_feedback ORDER BY feedback_id LIMIT 1`).Scan(&request); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `WITH users AS(INSERT INTO auth_user(login,name,password_hash,role,scope)SELECT 'capacity-'||n,'Synthetic','unused','viewer','{"funds":["operational"]}' FROM generate_series(1,96)n RETURNING id)INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)SELECT id,'pilot','research','','2000-01-01' FROM users`); e != nil {
		t.Fatal(e)
	}
	in := uaFeedbackInput(0)
	in.RequestID = request
	if v, e := usage.SubmitFeedback(ctx, in); e != nil || !v.Replay {
		t.Fatal("replay ran capacity admission", e)
	}
	if _, e := usage.Product(ctx, 28); e == nil {
		t.Fatal("universe101 did not fail503")
	}
}

func TestUAFeedbackPGNewAuthorCapacityAndCurrentReplayBarriers(t *testing.T) {
	p, r, ctx, usage := uaFeedbackFixture(t)
	receipt, e := usage.SubmitFeedback(ctx, uaFeedbackInput(700))
	if e != nil {
		t.Fatal(e)
	}
	closed, e := usage.CloseFeedback(ctx, receipt.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(64700)})
	if e != nil {
		t.Fatal(e)
	}
	// Exactly100 current+retained subjects; a101st standalone sender is not autoenrolled.
	if _, e = p.Exec(ctx, `WITH users AS(INSERT INTO auth_user(login,name,password_hash,role,scope)SELECT 'bound-'||n,'Synthetic','unused','viewer','{"funds":["operational"]}' FROM generate_series(1,95)n RETURNING id)INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)SELECT id,'pilot','research','','2000-01-01' FROM users`); e != nil {
		t.Fatal(e)
	}
	actor := rbacReadUser(t, p, "capacity-feedback", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.feedback.submit")
	a, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	sender := domain.WithUASessionDigest(domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authorization: &a, Authenticated: true, Mechanism: "session"}), "")
	_, e = usage.SubmitFeedback(sender, uaFeedbackInput(701))
	var ue *domain.UAError
	if !errors.As(e, &ue) || ue.Kind != domain.Unavailable {
		t.Fatal("new subject bypassed100", e)
	}
	var rows int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_feedback WHERE actor_id=$1`, actor).Scan(&rows); e != nil || rows != 0 {
		t.Fatal("rejected author persisted", rows, e)
	}
	// Capacity does not invalidate the original actor's authorised receipt.
	if v, e := usage.SubmitFeedback(ctx, uaFeedbackInput(700)); e != nil || !v.Replay {
		t.Fatal("capacity blocked replay", e)
	}
	if v, e := usage.CloseFeedback(ctx, receipt.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(64700)}); e != nil || v != closed {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark)VALUES(1,now(),now(),1)`); e != nil {
		t.Fatal(e)
	}
	if _, e = usage.SubmitFeedback(ctx, uaFeedbackInput(700)); !errors.As(e, &ue) || ue.Kind != domain.Unauthorized {
		t.Fatal("tombstone replay", e)
	}
	if _, e = usage.CloseFeedback(ctx, receipt.FeedbackID, domain.UAFeedbackCloseInput{RequestID: uaReq(64700)}); !errors.As(e, &ue) || ue.Kind != domain.Unauthorized {
		t.Fatal("tombstone close replay", e)
	}
}
