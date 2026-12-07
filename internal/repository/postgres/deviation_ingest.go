package postgres

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func insertSetpoints(ctx context.Context, tx pgx.Tx, w domain.TelemetryWrite) error {
	has := false
	for _, p := range w.Points {
		has = has || len(p.Setpoints) > 0
	}
	if !has {
		return nil
	}
	var ready bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('telemetry_setpoint') IS NOT NULL`).Scan(&ready); e != nil {
		return e
	}
	if !ready {
		return domain.NewError(domain.Unavailable, "setpoint_history_unavailable")
	}
	for _, p := range w.Points {
		if len(p.Setpoints) == 0 {
			continue
		}
		if !strings.HasPrefix(p.WellID, "pulse:") {
			return domain.NewError(domain.Invalid, "setpoint_identity_required")
		}
		well, e := strconv.ParseInt(strings.TrimPrefix(p.WellID, "pulse:"), 10, 64)
		if e != nil {
			return e
		}
		for field, value := range p.Setpoints {
			q := sqlBuilder.Insert("telemetry_setpoint").Columns("source_id", "profile_version", "well_id", "field_id", "valid_from", "value", "quality").Values(w.SourceID, w.ProfileVersion, well, field, p.Timestamp, value, p.Quality).Suffix("ON CONFLICT(source_id,well_id,field_id,valid_from) DO NOTHING")
			tag, e := execute(ctx, tx, q)
			if e != nil {
				return e
			}
			if tag.RowsAffected() == 0 {
				var equal bool
				var previous int
				if e = tx.QueryRow(ctx, `SELECT value IS NOT DISTINCT FROM $5::float8 AND quality=$6,profile_version FROM telemetry_setpoint WHERE source_id=$1 AND well_id=$2 AND field_id=$3 AND valid_from=$4 FOR SHARE`, w.SourceID, well, field, p.Timestamp, value, p.Quality).Scan(&equal, &previous); e != nil {
					return e
				}
				if equal && previous != w.ProfileVersion {
					equal, e = compatibleSourceFieldProfilesTx(ctx, tx, w.SourceID, field, previous, w.ProfileVersion)
					if e != nil {
						return e
					}
				}
				if !equal {
					return domain.NewError(domain.Duplicate, "setpoint_history_conflict")
				}
			}
		}
	}
	return nil
}
