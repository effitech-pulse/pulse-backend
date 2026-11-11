package postgres

import (
	"context"
	"fmt"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// StandTelemetryDailyFlow читает только суточный канал из данных демостенда.
func (r *Repository) StandTelemetryDailyFlow(ctx context.Context, id int64) (time.Time, time.Time, []domain.DailyFlowSourceRow, error) {
	const cohortVersion = "pulse-vps-synthetic-300-v1"
	const channel = "Flowrate for previously day"
	const timezone = "Europe/Moscow"
	var start, end time.Time

	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return start, end, nil, fmt.Errorf("begin stand daily telemetry read: %w", err)
	}
	defer tx.Rollback(ctx)

	member := sq.Select("1").From("app_cohort_member").
		Where(sq.Eq{"version": cohortVersion, "well_id": id})
	// Конец манифеста исключающий. Измерение за сутки до границы
	// относится к предыдущему дню, поэтому календарная граница сдвинута на два дня.
	query, args, err := build(sqlBuilder.Select().
		Column(sq.Expr("((passport ->> 'start')::timestamptz AT TIME ZONE ?)::date", timezone)).
		Column(sq.Expr("((passport ->> 'end')::timestamptz AT TIME ZONE ?)::date - 2", timezone)).
		From("demo_seed_manifest").
		Where("current_database() = ? AND current_schema() = ?", "pulse_vps_stage", "pulse_stand").
		Where(sq.Eq{"fingerprint": domain.StandTelemetryManifestSHA256}).
		Where("passport ->> 'synthetic' = 'true'").
		Where(sq.Expr("EXISTS (?)", member)))
	if err != nil {
		return start, end, nil, err
	}
	if err = tx.QueryRow(ctx, query, args...).Scan(&start, &end); err != nil {
		return start, end, nil, fmt.Errorf("read stand daily telemetry guard: %w", err)
	}

	samples := sq.Select().From("telemetry_measurement").
		Where(sq.Eq{"well_id": "pulse:" + strconv.FormatInt(id, 10), "source_id": domain.StandTelemetryDatasetVersion, "quality": "synthetic"}).
		Where("jsonb_typeof(values -> ?) = 'number'", channel).
		Where("(values -> ?) BETWEEN '0'::jsonb AND '300'::jsonb", channel)
	// Значение относится к предыдущему дню. Фильтруем по исходному timestamp для индекса скважины.
	query, args, err = build(samples.Options("DISTINCT ON (day)").
		Column(sq.Expr("(measured_at AT TIME ZONE ?)::date - 1 AS day", timezone)).
		Column(sq.Expr("round((values -> ?)::numeric * 100)::bigint", channel)).
		Where("measured_at >= (?::date::timestamp AT TIME ZONE ?)", end.AddDate(0, 0, -88), timezone).
		Where("measured_at < (?::date::timestamp AT TIME ZONE ?)", end.AddDate(0, 0, 2), timezone).
		OrderBy("day", "measured_at DESC"))
	if err != nil {
		return start, end, nil, err
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return start, end, nil, fmt.Errorf("read stand daily telemetry: %w", err)
	}
	defer rows.Close()
	var out []domain.DailyFlowSourceRow
	for rows.Next() {
		var day time.Time
		var actual int64
		if err = rows.Scan(&day, &actual); err != nil {
			return start, end, nil, fmt.Errorf("scan stand daily telemetry: %w", err)
		}
		out = append(out, domain.DailyFlowSourceRow{Date: day.Format(time.DateOnly), ActualHundredths: &actual, RecordState: "present"})
	}
	if err = rows.Err(); err != nil {
		return start, end, nil, fmt.Errorf("iterate stand daily telemetry: %w", err)
	}
	if err = tx.Commit(ctx); err != nil {
		return start, end, nil, fmt.Errorf("finish stand daily telemetry read: %w", err)
	}
	return start, end, out, nil
}
