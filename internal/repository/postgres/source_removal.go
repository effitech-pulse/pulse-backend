package postgres

import (
	"context"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// RemoveSource сериализует tombstone с ClaimSource и сохраняет lineage.
func (r *Repository) RemoveSource(ctx context.Context, id string, expected int) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := r.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	for _, permission := range []domain.Permission{"integrations.update", "integrations.status"} {
		a, e := currentScopeAuthorization(ctx, tx, permission)
		if e != nil {
			return e
		}
		if !a.FullApplicationScope() {
			return domain.NewError(domain.Forbidden, "full application scope required")
		}
	}
	var revision int
	var archived, held bool
	e = tx.QueryRow(ctx, `SELECT (config->>'profile_version')::int,archived_at IS NOT NULL,lease_until>clock_timestamp() OR EXISTS(SELECT 1 FROM collection_job_source_hold WHERE source_id=telemetry_source.id) FROM telemetry_source WHERE id=$1 FOR UPDATE`, id).Scan(&revision, &archived, &held)
	if e == pgx.ErrNoRows {
		return domain.NewError(domain.Missing, "Источник не найден")
	}
	if e != nil {
		return e
	}
	if archived {
		if revision == expected+1 {
			return tx.Commit(ctx)
		}
		return domain.NewError(domain.Duplicate, "source_revision_conflict")
	}
	if revision != expected || held {
		return domain.NewError(domain.Duplicate, "source_revision_conflict_or_busy")
	}
	var actor *int64
	if p, ok := domain.CurrentPrincipal(ctx); ok {
		actor = p.AccountID
	}
	q := sqlBuilder.Update("telemetry_source").Set("archived_at", sq.Expr("clock_timestamp()")).Set("archived_by", actor).Set("config", sq.Expr("jsonb_set(jsonb_set(config,'{profile_version}',to_jsonb(?::int)),'{status}','\"paused\"'::jsonb)", revision+1)).Set("writer_generation", sq.Expr("writer_generation+1")).Where(sq.Eq{"id": id})
	if _, e = execute(ctx, tx, q); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO telemetry_source_profile(source_id,version,config) SELECT id,$2,config FROM telemetry_source WHERE id=$1`, id, revision+1); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
