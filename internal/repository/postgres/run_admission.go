package postgres

import (
	"context"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

const runStateSQL = "CASE status WHEN 'done' THEN 'success' WHEN 'error' THEN 'failed' ELSE status END AS state"

func safeRunFailure(message string) string {
	for _, code := range []string{"access_revoked", "process_interrupted"} {
		if strings.Contains(message, code) {
			return code
		}
	}
	return "run_failed"
}
func interruptRunsTx(ctx context.Context, tx pgx.Tx) error {
	_, e := execute(ctx, tx, sqlBuilder.Update("ml_run").Set("status", "error").Set("finished_at", sq.Expr("now() AT TIME ZONE 'UTC'")).Set("error", "Предыдущий процесс прогона был остановлен").Set("failure_reason_code", "process_interrupted").Where(sq.Eq{"status": []string{"queued", "running"}}).Where("NOT EXISTS(SELECT 1 FROM cohort_job WHERE cohort_job.run_id=ml_run.id)"))
	return e
}

// ReconcileRuns завершает только orphan попытки под общим physical run lock.
func (r *Repository) ReconcileRuns(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	held, ok, e := r.Reserve(ctx)
	if e != nil || !ok {
		return e
	}
	defer held.Close()
	tx, e := held.(*lease).conn.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = interruptRunsTx(ctx, tx); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func (l *lease) StartQueued(ctx context.Context, id int64) error {
	tx, e := l.conn.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = runAuthorityTx(ctx, tx, id); e != nil {
		return e
	}
	tag, e := execute(ctx, tx, sqlBuilder.Update("ml_run").Set("status", "running").Set("execution_started_at", sq.Expr("clock_timestamp()")).Where(sq.Eq{"id": id, "status": "queued"}))
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return domain.NewError(domain.Duplicate, "run_not_queued")
	}
	return tx.Commit(ctx)
}
