package postgres

import (
	"context"
	"encoding/json"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// retainSourceCollisions runs only after successful legacy publication and in
// its transaction/fence. The merged table/counters keep first-writer semantics.
func retainSourceCollisions(ctx context.Context, tx pgx.Tx, w domain.TelemetryWrite) error {
	if w.SourceID == "manual" || len(w.Points) == 0 {
		return nil
	}
	unique := make([]domain.Measurement, 0, len(w.Points))
	seen := map[legacyTelemetryKey]bool{}
	for _, point := range w.Points {
		key := legacyKey(point)
		if seen[key] {
			continue
		}
		seen[key] = true
		if len(point.Values) > 0 {
			unique = append(unique, point)
		}
	}
	if len(unique) == 0 {
		return nil
	}
	var ready bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('telemetry_source_collision')IS NOT NULL`).Scan(&ready); e != nil {
		return e
	}
	for start := 0; start < len(unique); start += 512 {
		end := min(start+512, len(unique))
		batch := unique[start:end]
		args := make([]any, 0, len(batch)*4)
		for _, point := range batch {
			raw, e := json.Marshal(point.Values)
			if e != nil {
				return e
			}
			args = append(args, point.WellID, point.Timestamp, raw, point.Quality)
		}
		slots := strings.TrimSuffix(strings.Repeat("(?::text,?::timestamptz,?::jsonb,?::text),", len(batch)), ",")
		prefix := sq.Expr("WITH incoming(well_id,measured_at,values,quality) AS(VALUES "+slots+")", args...)
		collision := sqlBuilder.Select().From("incoming i").Join("telemetry_measurement m ON m.well_id=i.well_id AND m.measured_at=i.measured_at").Where(sq.NotEq{"m.source_id": w.SourceID}).Where("m.collection_provenance IS NULL")
		if !ready {
			query := sqlBuilder.Select().Column(sq.Expr("EXISTS(?)", collision.Column("1"))).PrefixExpr(prefix)
			raw, values, e := build(query)
			if e != nil {
				return e
			}
			var has bool
			if e = tx.QueryRow(ctx, raw, values...).Scan(&has); e != nil {
				return e
			}
			if has {
				return domain.NewError(domain.Unavailable, "source_collision_storage_unavailable")
			}
			continue
		}
		selectRows := collision.Column(sq.Expr("?::text", w.SourceID)).Column("i.well_id").Column("i.measured_at").Column("i.values").Column("i.quality").Column(sq.Expr("?::integer", w.ProfileVersion))
		q := sqlBuilder.Insert("telemetry_source_collision").Columns("source_id", "well_id", "measured_at", "values", "quality", "profile_version").Select(selectRows).PrefixExpr(prefix).Suffix("ON CONFLICT(source_id,well_id,measured_at) DO NOTHING")
		if _, e := execute(ctx, tx, q); e != nil {
			return e
		}
	}
	return nil
}
