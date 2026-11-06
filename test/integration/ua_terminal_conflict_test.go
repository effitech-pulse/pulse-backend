package integration

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// Each row is an explicit source rejection after current permission/scope checks,
// not a mapping from arbitrary HTTP status or uncertain transaction errors.
func TestUAKnownTerminalRevisionConflicts(t *testing.T) {
	for index, action := range []domain.UAActionID{"well_card.save_metadata", "well_card.archive", "well_card.restore", "reviews.save_check", "ua_tasks.start"} {
		t.Run(string(action), func(t *testing.T) {
			p, r, ctx, usage, _, now, _ := uaIngestFixture(t, domain.UAIngestLimits{})
			r.WithUASources(true, domain.UASourceCapabilities{Wells: true, PeriodChecks: true, Tasks: true})
			if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['wells.update','wells.archive','wells.restore','telemetry.read','checks.read','checks.run','checks.review'])k WHERE user_id=1 ON CONFLICT DO NOTHING`); e != nil {
				t.Fatal(e)
			}
			auth, e := r.Authorization(ctx, 1)
			if e != nil {
				t.Fatal(e)
			}
			actor := int64(1)
			ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authorization: &auth, Authenticated: true, Mechanism: "session"})
			access, e := service.NewUAAccess(r, uaIngestOptions(now, domain.UAIngestLimits{}))
			if e != nil {
				t.Fatal(e)
			}
			caps, e := access.Capabilities(ctx)
			if e != nil || caps.Collection.Token == nil {
				t.Fatal("current capability", e)
			}
			event := domain.UAIntentEvent{IntentID: uaReq(78000 + index), EventID: uaReq(78100 + index), ActionID: action, Stage: domain.UAUse}
			out, e := usage.Ingest(ctx, uaBatch(*caps.Collection.Token, event))
			if e != nil || len(out.Accepted) != 1 {
				t.Fatal("accepted legitimate origin", out, e)
			}
			origin, e := usage.ValidateRequestOrigin(ctx, *caps.Collection.Token, event.IntentID, action)
			if e != nil {
				t.Fatal(e)
			}
			originctx := domain.WithUARequestOrigin(ctx, origin)
			var reject func(context.Context, int) error
			switch action {
			case "well_card.save_metadata":
				reject = func(c context.Context, _ int) error {
					_, e := r.PatchWell(c, 1, domain.WellPatch{Revision: domain.Field[int64]{Present: true, Value: 99}, Responsible: domain.Field[string]{Present: true, Value: "must not persist"}})
					return e
				}
			case "well_card.archive", "well_card.restore":
				if action == "well_card.restore" {
					if _, e = p.Exec(ctx, `UPDATE well SET archived_at=now() WHERE id=1`); e != nil {
						t.Fatal(e)
					}
				}
				reject = func(c context.Context, _ int) error {
					revision := int64(99)
					_, e := r.SetWellArchive(c, 1, &revision, action == "well_card.archive", "must not persist")
					return e
				}
			case "reviews.save_check":
				_, e = r.SaveManualCheck(ctx, domain.ManualCheck{ID: "known-conflict-check", WellID: 1, RequestID: "known-conflict-source", Start: now.Add(-2 * time.Hour), End: now.Add(-time.Hour), CreatedAt: *now, PointsCount: 1, InputSHA256: "input", Result: domain.UploadResult{Verdict: "watch"}})
				if e != nil {
					t.Fatal(e)
				}
				target, e := r.ReviewTarget(ctx, "check", "known-conflict-check")
				if e != nil {
					t.Fatal(e)
				}
				reject = func(c context.Context, n int) error {
					_, e := r.CommitReview(c, target, domain.ReviewInput{RequestID: uaReq(78200 + n), Revision: 99, Status: "in_progress", Comment: "must not persist"}, domain.ReviewActor{ID: "user:1", Authenticated: true}, "synthetic-conflict", "")
					return e
				}
			case "ua_tasks.start":
				tasks, e := service.NewUATasks(r, uaIngestOptions(now, domain.UAIngestLimits{}))
				if e != nil {
					t.Fatal(e)
				}
				task, e := tasks.Create(ctx, domain.UATaskCreate{RequestID: uaReq(78300), Visibility: "personal", Title: "Synthetic known conflict", DueDate: now.AddDate(0, 0, 1).Format("2006-01-02")})
				if e != nil {
					t.Fatal(e)
				}
				reject = func(c context.Context, n int) error {
					_, e := tasks.Command(c, task.Task.ID, domain.UATaskCommand{RequestID: uaReq(78400 + n), ExpectedRevision: 99, Action: "start"})
					return e
				}
			}
			for _, request := range []int{1, 1, 2} {
				e = reject(originctx, request)
				var failure *domain.Error
				if !errors.As(e, &failure) || failure.Kind != domain.Duplicate {
					t.Fatalf("definitive stale revision changed response: %v", e)
				}
				if _, e = r.ReconcileUASources(ctx, 100); e != nil {
					t.Fatal(e)
				}
			}
			var uses, terminal, businessEvents, reviewStates int
			if e = p.QueryRow(ctx, `SELECT (SELECT count(*)FROM ua_intent WHERE intent_id=$1::uuid AND stage='use'),(SELECT count(*)FROM ua_outcome WHERE intent_id=$1::uuid AND subject_id=1 AND kind='error' AND code='conflict'),(SELECT count(*)FROM well_event)+(SELECT count(*)FROM review_event)+(SELECT count(*)FROM ua_task_command WHERE action='start'),(SELECT count(*)FROM case_review)`, event.IntentID).Scan(&uses, &terminal, &businessEvents, &reviewStates); e != nil {
				t.Fatal(e)
			}
			if uses != 1 || terminal != 1 || businessEvents != 0 || reviewStates != 0 {
				t.Fatalf("known409 error/use dedup or source rollback: %s use%d error%d business%d case_review%d", action, uses, terminal, businessEvents, reviewStates)
			}

			// All origins were genuinely admitted before gates/access/erasure changed.
			blocked := make([]context.Context, 3)
			blockedIDs := make([]string, 3)
			for i := range blocked {
				ev := event
				ev.IntentID, ev.EventID = uaReq(79000+index*10+i), uaReq(79100+index*10+i)
				admitted, err := usage.Ingest(ctx, uaBatch(*caps.Collection.Token, ev))
				if err != nil || len(admitted.Accepted) != 1 {
					t.Fatal("negative guard origin admission", admitted, err)
				}
				original, err := usage.ValidateRequestOrigin(ctx, *caps.Collection.Token, ev.IntentID, action)
				if err != nil {
					t.Fatal(err)
				}
				blocked[i], blockedIDs[i] = domain.WithUARequestOrigin(ctx, original), ev.IntentID
			}
			if _, e = p.Exec(ctx, `UPDATE ua_activation SET collection=false`); e != nil {
				t.Fatal(e)
			}
			_ = reject(blocked[0], 3)
			if _, e = p.Exec(ctx, `UPDATE ua_activation SET collection=true;DELETE FROM auth_role_permission WHERE permission_key IN('wells.update','wells.archive','wells.restore','checks.review','ua.tasks.self')`); e != nil {
				t.Fatal(e)
			}
			_ = reject(blocked[1], 4)
			if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['wells.update','wells.archive','wells.restore','checks.review','ua.tasks.self'])k WHERE user_id=1 ON CONFLICT DO NOTHING;INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark)VALUES(1,now(),now(),0)`); e != nil {
				t.Fatal(e)
			}
			_ = reject(blocked[2], 5)
			if _, e = r.ReconcileUASources(ctx, 100); e != nil {
				t.Fatal(e)
			}
			for i, id := range blockedIDs {
				var after int
				if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_outcome WHERE intent_id=$1::uuid`, id).Scan(&after); e != nil || after != 0 {
					t.Fatal(fmt.Sprint("closed gate/revoked/erased origin created analytics guard", i, " count", after), e)
				}
			}

		})
	}
}
