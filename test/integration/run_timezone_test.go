package integration

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func moscowRunDB(t *testing.T) *pgxpool.Pool {
	t.Helper()
	base := testDB(t)
	cfg := base.Config()
	cfg.ConnConfig.RuntimeParams["timezone"] = "Europe/Moscow"
	p, e := pgxpool.NewWithConfig(context.Background(), cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(p.Close)
	return p
}

func TestRunAdmissionMoscowPhysicalTimes(t *testing.T) {
	p := moscowRunDB(t)
	ctx := legacyResearchFixtureContext()
	r := postgres.New(p).WithExecutionProfile("legacy", "research")
	held, ok, e := r.Reserve(ctx)
	if e != nil || !ok {
		t.Fatal(e)
	}
	closed := false
	defer func() {
		if !closed {
			held.Close()
		}
	}()
	admission := held.(service.RunAdmissionLease)
	id, e := admission.Enqueue(ctx, "manual", "research", "")
	if e != nil {
		t.Fatal(e)
	}
	var difference float64
	if e = p.QueryRow(ctx, `SELECT extract(epoch FROM ((started_at AT TIME ZONE current_setting('TimeZone'))-enqueued_at)) FROM ml_run WHERE id=$1`, id).Scan(&difference); e != nil || math.Abs(difference) > 2 {
		t.Fatal("legacy enqueue timezone drift", difference, e)
	}
	if e = admission.StartQueued(ctx, id); e != nil {
		t.Fatal(e)
	}
	if e = held.Persist(ctx, id, domain.Snapshot{}); e != nil {
		t.Fatal(e)
	}
	assertPhysical := func(id int64, state string) {
		t.Helper()
		rows, e := r.MLRuns(ctx, 1)
		if e != nil || len(rows) != 1 || rows[0].ID != id || rows[0].State != state || rows[0].FinishedAt == nil {
			t.Fatal(rows, e)
		}
		started, e := time.Parse(time.RFC3339Nano, rows[0].StartedAt)
		if e != nil {
			t.Fatal("legacy start DTO lacks explicit zone", rows[0].StartedAt, e)
		}
		finished, e := time.Parse(time.RFC3339Nano, *rows[0].FinishedAt)
		if e != nil {
			t.Fatal("finished DTO lacks explicit zone", *rows[0].FinishedAt, e)
		}
		if elapsed := finished.Sub(started); elapsed < 0 || elapsed > 5*time.Second {
			t.Fatal("wrong physical duration", elapsed)
		}
		if rows[0].ExecutionStartedAt != nil {
			actual, e := time.Parse(time.RFC3339Nano, *rows[0].ExecutionStartedAt)
			if e != nil || finished.Before(actual) || finished.Sub(actual) > 5*time.Second {
				t.Fatal("new actual duration drift", rows[0], e)
			}
		}
	}
	assertPhysical(id, "success")
	id, e = admission.Enqueue(ctx, "manual", "research", "")
	if e != nil {
		t.Fatal(e)
	}
	if e = admission.StartQueued(ctx, id); e != nil {
		t.Fatal(e)
	}
	if e = held.Fail(ctx, id, "controlled"); e != nil {
		t.Fatal(e)
	}
	assertPhysical(id, "failed")
	id, e = admission.Enqueue(ctx, "manual", "research", "")
	if e != nil {
		t.Fatal(e)
	}
	held.Close()
	closed = true
	if e = r.ReconcileRuns(ctx); e != nil {
		t.Fatal(e)
	}
	assertPhysical(id, "failed")
}

func TestRunAdmissionMigrationMoscowLegacyBackfill(t *testing.T) {
	p := moscowRunDB(t)
	ctx := context.Background()
	if _, e := p.Exec(ctx, `INSERT INTO ml_run(status,trigger,started_at,finished_at)VALUES('done','legacy','2026-10-26 12:00:00','2026-10-26 12:01:00');ALTER TABLE ml_run DROP COLUMN enqueued_at,DROP COLUMN execution_started_at,DROP COLUMN failure_reason_code;DELETE FROM backend_schema_migration WHERE version IN (24,25)`); e != nil {
		t.Fatal(e)
	}
	if e := migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var enqueued, started time.Time
	if e := p.QueryRow(ctx, "SELECT enqueued_at,execution_started_at FROM ml_run WHERE trigger='legacy'").Scan(&enqueued, &started); e != nil || enqueued.UTC().Format(time.RFC3339) != "2026-10-26T09:00:00Z" || !started.Equal(enqueued) {
		t.Fatal(enqueued, started, e)
	}
}
