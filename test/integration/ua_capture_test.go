package integration

import (
	"context"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/jackc/pgx/v5/pgxpool"
)

func uaCaptureFixture(t *testing.T) (*pgxpool.Pool, *postgres.Repository, context.Context, *service.UAUsage, string) {
	t.Helper()
	p, r, ctx, usage, access, _, _ := uaIngestFixture(t, domain.UAIngestLimits{})
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['wells.update','ua.usage.self.read'])k WHERE user_id=1 ON CONFLICT DO NOTHING`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authorization: &a, Authenticated: true, Mechanism: "session"})
	caps, e := access.Capabilities(ctx)
	if e != nil {
		t.Fatal(e)
	}
	return p, r, ctx, usage, *caps.Collection.Token
}
func uaWellCapture(t *testing.T, r *postgres.Repository, ctx context.Context, usage *service.UAUsage, token string, n int, value string) {
	t.Helper()
	origin, e := usage.ValidateRequestOrigin(ctx, token, uaReq(n), "well_card.save_metadata")
	if e != nil {
		t.Fatal(e)
	}
	_, e = r.PatchWell(domain.WithUARequestOrigin(ctx, origin), 1, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: value}})
	if e != nil {
		t.Fatal(e)
	}
}
func TestUACaptureSavepointSourceRecoveryAndNoOp(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	if _, e := p.Exec(ctx, `CREATE FUNCTION ua_capture_fail() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic capture failure';END$$;CREATE TRIGGER ua_capture_fail BEFORE INSERT ON ua_capture_outbox FOR EACH ROW EXECUTE FUNCTION ua_capture_fail()`); e != nil {
		t.Fatal(e)
	}
	uaWellCapture(t, r, ctx, usage, token, 30001, "captured")
	var events, outcomes int
	if e := p.QueryRow(ctx, `SELECT (SELECT count(*)FROM well_event),(SELECT count(*)FROM ua_outcome)`).Scan(&events, &outcomes); e != nil || events != 1 || outcomes != 0 {
		t.Fatal(events, outcomes, e)
	}
	if _, e := p.Exec(ctx, `DROP TRIGGER ua_capture_fail ON ua_capture_outbox`); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var committed, noOp int
	if e := p.QueryRow(ctx, `SELECT count(*)FILTER(WHERE kind='committed'),count(*)FILTER(WHERE kind='no_op') FROM ua_outcome WHERE subject_id=1`).Scan(&committed, &noOp); e != nil || committed != 1 || noOp != 0 {
		t.Fatal(committed, noOp, e)
	}
	uaWellCapture(t, r, ctx, usage, token, 30002, "captured")
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	if e := p.QueryRow(ctx, `SELECT count(*)FILTER(WHERE kind='committed'),count(*)FILTER(WHERE kind='no_op') FROM ua_outcome WHERE subject_id=1`).Scan(&committed, &noOp); e != nil || committed != 1 || noOp != 1 {
		t.Fatal(committed, noOp, e)
	}
	if e := r.CaptureUAEligibility(ctx, time.Now().UTC()); e != nil {
		t.Fatal(e)
	}
	var complete bool
	if e := p.QueryRow(ctx, `SELECT collector_complete FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&complete); e != nil || complete {
		t.Fatal("fail-soft gap hidden", complete, e)
	}
}
func TestUACaptureSourceRollbackLeavesNoOutcome(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	origin, e := usage.ValidateRequestOrigin(ctx, token, uaReq(30003), "well_card.save_metadata")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `CREATE FUNCTION ua_source_fail() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic source failure';END$$;CREATE TRIGGER ua_source_fail BEFORE INSERT ON well_event FOR EACH ROW EXECUTE FUNCTION ua_source_fail()`); e != nil {
		t.Fatal(e)
	}
	_, e = r.PatchWell(domain.WithUARequestOrigin(ctx, origin), 1, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: "rollback"}})
	if e == nil {
		t.Fatal("source did not fail")
	}
	if _, e = r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var n int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_outcome`).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
}

func TestUACaptureQ1WaitingWorkerRetryAndOriginalActor(t *testing.T) {
	p, ctx, r, checks, prepared := fileJobSetup(t)
	if _, e := p.Exec(ctx, `WITH role AS(INSERT INTO auth_role(name)VALUES('UA Q1 source')RETURNING id),assigned AS(INSERT INTO auth_user_role(user_id,role_id)SELECT 1,id FROM role)INSERT INTO auth_role_permission(role_id,permission_key)SELECT id,k FROM role CROSS JOIN unnest(ARRAY['wells.read','filechecks.read','filechecks.run'])k`); e != nil {
		t.Fatal(e)
	}
	ctx, _, _ = uaSourceSetup(t, p, r, ctx)
	if _, e := p.Exec(ctx, `UPDATE ua_activation SET collection=true;INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES(1,'q1-original','cohort','q1-test','2000-01-01')`); e != nil {
		t.Fatal(e)
	}
	origin := domain.UARequestOrigin{SubjectID: 1, IntentID: uaReq(31001), ActionID: "checks.submit_file", AcceptedAt: time.Now().UTC().Add(-time.Second), CohortID: "q1-original", AppScope: "cohort", CohortVersion: "q1-test", PolicyVersion: "p1"}
	session := domain.WithUARequestOrigin(ctx, origin)
	job, e := r.AcceptFileJob(session, prepared)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = r.AcceptFileJob(session, prepared); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var waiting, committed int
	if e = p.QueryRow(ctx, `SELECT count(*)FILTER(WHERE kind='waiting'),count(*)FILTER(WHERE kind='committed') FROM ua_outcome WHERE subject_id=1 AND cohort_id='q1-original'`).Scan(&waiting, &committed); e != nil || waiting != 1 || committed != 0 {
		t.Fatal(waiting, committed, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_enrollment SET cohort_id='q1-current' WHERE subject_id=1`); e != nil {
		t.Fatal(e)
	}
	worker, e := service.NewFileJobWorker(r, checks, "11111111111111111111111111111111")
	if e != nil {
		t.Fatal(e)
	}
	msg := fileJobMessage(t, p, job.ID)
	for i := 0; i < 2; i++ {
		if e = worker.HandleDelivery(context.Background(), msg); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*)FILTER(WHERE kind='waiting'),count(*)FILTER(WHERE kind='committed') FROM ua_outcome WHERE subject_id=1 AND cohort_id='q1-original'`).Scan(&waiting, &committed); e != nil || waiting != 1 || committed != 1 {
		t.Fatal(waiting, committed, e)
	}
	var changed int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_outcome WHERE cohort_id='q1-current'`).Scan(&changed); e != nil || changed != 0 {
		t.Fatal(changed, e)
	}
}

func TestUACaptureTenRowReceiptIsOneOutcomeAndReplay(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO well(ngdu,department)SELECT 0,0 FROM generate_series(1,8)`); e != nil {
		t.Fatal(e)
	}
	rows := []domain.PassportMutation{}
	for id := domain.PassportID(1); id <= 10; id++ {
		rows = append(rows, equipmentRegister(id))
	}
	preview := equipmentPreview(t, r, ctx, equipmentRows(rows...))
	origin, e := usage.ValidateRequestOrigin(ctx, token, uaReq(32001), "equipment_passport.commit")
	if e != nil {
		t.Fatal(e)
	}
	input := domain.PassportCommitInput{PreviewID: preview.ID, Digest: preview.Digest, AcknowledgeWarnings: true, IdempotencyKey: uaReq(32002)}
	for i := 0; i < 2; i++ {
		if _, e = r.CommitPassport(domain.WithUARequestOrigin(ctx, origin), equipmentPolicy, input, "2026-10-24"); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var outcomes, events int
	if e = p.QueryRow(ctx, `SELECT(SELECT count(*)FROM ua_outcome WHERE kind='committed' AND subject_id=1),(SELECT count(*)FROM equipment_passport_event)`).Scan(&outcomes, &events); e != nil || outcomes != 1 || events != 10 {
		t.Fatal(outcomes, events, e)
	}
}

func TestUALateOriginalDayUnknownAndErasure(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	uaWellCapture(t, r, ctx, usage, token, 33001, "late")
	today := time.Now().UTC().Truncate(24 * time.Hour)
	day1, day3 := today.AddDate(0, 0, -3), today.AddDate(0, 0, -1)
	// Synthetic durable-source lane fixture: no source operation's real deadline is extended.
	if _, e := p.Exec(ctx, `UPDATE ua_intent SET accepted_at=$1,accepted_day=($1::timestamptz AT TIME ZONE 'UTC')::date`, day1); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_capture_outbox SET recorded_at=$2,origin_accepted_at=$1`, day1, day3); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_enrollment SET cohort_id='later-cohort' WHERE subject_id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var accepted, recorded time.Time
	var cohort string
	if e := p.QueryRow(ctx, `SELECT i.accepted_day,o.recorded_day,o.cohort_id FROM ua_intent i JOIN ua_outcome o USING(subject_id,intent_id)`).Scan(&accepted, &recorded, &cohort); e != nil || !accepted.Equal(day1) || !recorded.Equal(day3) || cohort != "pilot" {
		t.Fatal(accepted, recorded, cohort, e)
	}
	if _, e := p.Exec(ctx, `UPDATE ua_enrollment SET cohort_id='pilot' WHERE subject_id=1`); e != nil {
		t.Fatal(e)
	}
	uaWellCapture(t, r, ctx, usage, token, 33002, "unknown")
	if _, e := p.Exec(ctx, `UPDATE ua_capture_outbox SET origin_accepted_at=$1 WHERE status='pending'`, today.AddDate(0, 0, -91)); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var unknown int
	if e := p.QueryRow(ctx, `SELECT count(*)FROM ua_outcome WHERE kind='unknown' AND subject_id IS NULL AND cohort_id IS NULL AND source_actor_id=1`).Scan(&unknown); e != nil || unknown != 1 {
		t.Fatal(unknown, e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark)VALUES(1,now(),now(),1);DELETE FROM ua_outcome;DELETE FROM ua_capture_outbox`); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM ua_outcome`).Scan(&n); e != nil || n != 0 {
		t.Fatal("erased source resurrected", n, e)
	}
}

func TestUACaptureReviewNoOpAndReplay(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['checks.read','checks.run','checks.review','telemetry.read'])k WHERE user_id=1 ON CONFLICT DO NOTHING`); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &id, Authorization: &a, Authenticated: true, Mechanism: "session"})
	_, e = r.SaveManualCheck(ctx, domain.ManualCheck{ID: "ua-review", WellID: 1, RequestID: "ua-review-source", Start: time.Now().Add(-time.Hour), End: time.Now(), CreatedAt: time.Now(), PointsCount: 1, InputSHA256: "fixture", Result: domain.UploadResult{Verdict: "watch"}})
	if e != nil {
		t.Fatal(e)
	}
	reviews := service.NewReviews(r).WithCatalog(r)
	for i := 0; i < 2; i++ {
		origin, e := usage.ValidateRequestOrigin(ctx, token, uaReq(34001+i), "reviews.save_check")
		if e != nil {
			t.Fatal(e)
		}
		in := domain.ReviewInput{RequestID: uaReq(34011 + i), Revision: int64(i), Status: "in_progress", Owner: "Технолог"}
		for replay := 0; replay < 2; replay++ {
			if _, e = reviews.Update(domain.WithUARequestOrigin(ctx, origin), "check", "ua-review", &id, in, domain.ReviewActor{ID: "user:1", Authenticated: true}); e != nil {
				t.Fatal(e)
			}
		}
	}
	if _, e = r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var committed, noOp int
	if e = p.QueryRow(ctx, `SELECT count(*)FILTER(WHERE kind='committed'),count(*)FILTER(WHERE kind='no_op')FROM ua_outcome WHERE action='reviews.save_check' AND subject_id=1`).Scan(&committed, &noOp); e != nil || committed != 1 || noOp != 1 {
		t.Fatal(committed, noOp, e)
	}
}

func TestUACaptureConcurrentClaimsRetryBackoffAndReadGap(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	uaWellCapture(t, r, ctx, usage, token, 35001, "retry")
	if _, e := p.Exec(ctx, `UPDATE ua_enrollment SET cohort_id='current-cohort' WHERE subject_id=1`); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `CREATE FUNCTION ua_projection_fail() RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'synthetic projection failure';END$$;CREATE TRIGGER ua_projection_fail BEFORE INSERT ON ua_outcome FOR EACH ROW EXECUTE FUNCTION ua_projection_fail()`); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var originalComplete bool
	if e := p.QueryRow(ctx, `SELECT collector_complete FROM ua_coverage_day WHERE cohort_id='pilot' ORDER BY day DESC LIMIT 1`).Scan(&originalComplete); e != nil || originalComplete {
		t.Fatal("original cohort failure hidden", originalComplete, e)
	}
	var attempt int
	var next time.Time
	var status string
	if e := p.QueryRow(ctx, `SELECT attempt_count,next_attempt_at,status FROM ua_capture_outbox`).Scan(&attempt, &next, &status); e != nil || attempt != 1 || status != "pending" || !next.After(time.Now().Add(-time.Second)) {
		t.Fatal(attempt, status, e)
	}
	if _, e := p.Exec(ctx, `DROP TRIGGER ua_projection_fail ON ua_outcome;UPDATE ua_capture_outbox SET next_attempt_at=now()-interval '1 second'`); e != nil {
		t.Fatal(e)
	}
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { _, e := r.ReconcileUASources(ctx, 100); errs <- e }()
	}
	for i := 0; i < 2; i++ {
		if e := <-errs; e != nil {
			t.Fatal(e)
		}
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT count(*)FROM ua_outcome WHERE kind='committed'`).Scan(&n); e != nil || n != 1 {
		t.Fatal(n, e)
	}
}

func TestUALateMissingRawRetainedEvidenceAndMissingOrigin(t *testing.T) {
	p, r, ctx, usage, token := uaCaptureFixture(t)
	uaWellCapture(t, r, ctx, usage, token, 38001, "retained source evidence")
	if _, e := p.Exec(ctx, `DELETE FROM ua_intent`); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	if _, e := r.PatchWell(ctx, 1, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: "no collection origin"}}); e != nil {
		t.Fatal(e)
	}
	if _, e := r.ReconcileUASources(ctx, 100); e != nil {
		t.Fatal(e)
	}
	var personal, unknown, raw int
	if e := p.QueryRow(ctx, `SELECT count(*)FILTER(WHERE subject_id=1 AND kind='committed'),count(*)FILTER(WHERE subject_id IS NULL AND cohort_id IS NULL AND kind='unknown'),(SELECT count(*)FROM ua_intent) FROM ua_outcome`).Scan(&personal, &unknown, &raw); e != nil || personal != 1 || unknown != 1 || raw != 0 {
		t.Fatal("source reconstruction invented attribution/use", personal, unknown, raw, e)
	}
}
