package integration

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUATTLBoundedSweepAndReadCutoff(t *testing.T) {
	p, r, ctx, usage, today := uaProductFixture(t)
	old := today.AddDate(0, 0, -91)
	uaProductSeedUses(t, p, old, 5)
	uaProductSeedUses(t, p, today.AddDate(0, 0, -90), 5)
	uaProductSeedUses(t, p, today.Add(time.Hour), 5)
	report, e := usage.Product(ctx, 90)
	if e != nil {
		t.Fatal(e)
	}
	if report.Features[0].UseCount.Value == nil || *report.Features[0].UseCount.Value != "5" {
		t.Fatal("expired/current rows entered full-day report")
	}
	operator := uaMaintenanceContext(t, p, r, ctx, 1)
	if _, e = r.SweepUA(operator, today.Add(12*time.Hour), 1001); e == nil {
		t.Fatal("oversized batch")
	}
	total := int64(0)
	for i := 0; i < 100; i++ {
		progress, e := r.SweepUA(operator, today.Add(12*time.Hour), 2)
		if e != nil {
			t.Fatal(e)
		}
		if progress.Changed > 2 {
			t.Fatal("unbounded sweep", progress)
		}
		total += progress.Changed
		if !progress.More {
			break
		}
	}
	var retained int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_intent`).Scan(&retained); e != nil || retained != 10 {
		t.Fatal("retention boundary", retained, e)
	}
	if total < 5 {
		t.Fatal("nothing swept")
	}
}

func uaMaintenanceContext(t *testing.T, p *pgxpool.Pool, r *postgres.Repository, ctx context.Context, actor int64) context.Context {
	t.Helper()
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,'access.manage_global' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	var profile domain.UAOperatorDBProfile
	if e := p.QueryRow(ctx, `SELECT current_database(),current_schema(),session_user::text`).Scan(&profile.Database, &profile.Schema, &profile.Role); e != nil {
		t.Fatal(e)
	}
	profile.AppRole = "ua_app_" + profile.Schema
	var exists bool
	if e := p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1)`, profile.AppRole).Scan(&exists); e != nil {
		t.Fatal(e)
	}
	if !exists {
		quoted := pgx.Identifier{profile.AppRole}.Sanitize()
		if _, e := p.Exec(ctx, `CREATE ROLE `+quoted+` NOLOGIN`); e != nil {
			t.Fatal(e)
		}
		t.Cleanup(func() {
			_, _ = p.Exec(context.Background(), `DROP OWNED BY `+quoted)
			_, _ = p.Exec(context.Background(), `DROP ROLE `+quoted)
		})
	}
	profile.AccountID = actor
	if e := r.ValidateUAOperatorProfile(ctx, profile); e != nil {
		t.Fatal(e)
	}
	return domain.WithUAOperator(ctx, actor)
}

func TestUATTLFeedback180LatestTerminal365AndReopen(t *testing.T) {
	p, r, ctx, usage, today := uaProductFixture(t)
	now := today.Add(12 * time.Hour)
	opctx := uaMaintenanceContext(t, p, r, ctx, 2)
	rows, e := p.Query(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,status,title,description,due_date,org_kind,app_scope,cohort_version,terminal_at)VALUES(1,1,'personal','completed','Expired terminal','','2026-11-05','organization','research','',$1::timestamptz-interval '366 days'),(1,1,'personal','completed','Retained terminal','','2026-11-05','organization','research','',$1::timestamptz-interval '364 days'),(1,1,'personal','assigned','Reopened task','','2026-11-05','organization','research','',NULL),(1,1,'personal','completed','Latest terminal','','2026-11-05','organization','research','',$1::timestamptz-interval '1 day')RETURNING task_id`, now)
	if e != nil {
		t.Fatal(e)
	}
	ids := []int64{}
	for rows.Next() {
		var id int64
		if e = rows.Scan(&id); e != nil {
			t.Fatal(e)
		}
		ids = append(ids, id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task SET created_at=$1::timestamptz-interval '800 days'`, now); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_task_event(task_id,revision,actor_id,action,after_state,recorded_at)SELECT task_id,1,1,'complete','{"status":"completed"}',$1::timestamptz-interval '700 days' FROM ua_task`, now); e != nil {
		t.Fatal(e)
	}
	tasks, e := service.NewUATasks(r, uaIngestOptions(&now, domain.UAIngestLimits{}))
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tasks.Get(ctx, ids[0]); e == nil {
		t.Fatal("expired task readable before sweep")
	}
	for _, id := range ids[1:] {
		if _, e = tasks.Get(ctx, id); e != nil {
			t.Fatal("latest terminal/reopened cutoff", e)
		}
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_feedback(actor_id,request_id,category,feature,description,recorded_at,fingerprint,cohort_id)VALUES(1,gen_random_uuid(),'missing','wells','Expired synthetic feedback',$1::timestamptz-interval '181 days',decode(repeat('aa',32),'hex'),'pilot'),(1,gen_random_uuid(),'missing','wells','Retained synthetic feedback',$1::timestamptz-interval '179 days',decode(repeat('aa',32),'hex'),'pilot')`, now); e != nil {
		t.Fatal(e)
	}
	page, e := usage.ListFeedback(ctx, domain.UAFeedbackQuery{Limit: 25})
	if e != nil || len(page.Items) != 1 || page.Items[0].Description != "Retained synthetic feedback" {
		t.Fatal("feedback TTL before LIMIT", e)
	}
	for i := 0; i < 50; i++ {
		v, e := r.SweepUA(opctx, now, 3)
		if e != nil {
			t.Fatal(e)
		}
		if v.Changed > 3 {
			t.Fatal("cascade exceeded batch")
		}
		if !v.More {
			break
		}
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_task`).Scan(&count); e != nil || count != 3 {
		t.Fatal("task TTL did not use latest terminal", count, e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_feedback`).Scan(&count); e != nil || count != 1 {
		t.Fatal("feedback physical TTL", count, e)
	}
}
