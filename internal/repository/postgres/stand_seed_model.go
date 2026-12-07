package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (r *Repository) StandSeedModelCheckpoint(ctx context.Context, target string, well int64) (domain.StandSeedModelCheckpoint, bool, error) {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return domain.StandSeedModelCheckpoint{}, false, e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return domain.StandSeedModelCheckpoint{}, false, e
	}
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT receipt FROM stand_seed_model_checkpoint WHERE target_id=$1 AND well_id=$2`, target, well).Scan(&raw)
	if errors.Is(e, pgx.ErrNoRows) {
		return domain.StandSeedModelCheckpoint{}, false, nil
	}
	if e != nil {
		return domain.StandSeedModelCheckpoint{}, false, e
	}
	var cp domain.StandSeedModelCheckpoint
	if e = json.Unmarshal(raw, &cp); e != nil {
		return cp, false, e
	}
	return cp, true, tx.Commit(ctx)
}

// SaveStandSeedModelCheckpoint never updates the first receipt. Current actual
// check ownership/digest/request is required before recording a computed outcome.
func (r *Repository) SaveStandSeedModelCheckpoint(ctx context.Context, target string, cp domain.StandSeedModelCheckpoint) error {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return e
	}
	if !standSeedUUID(cp.RequestID) || cp.Outcome.AppWellID <= 0 {
		return standSeedConflict()
	}
	var member bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM app_cohort_member WHERE version='stand-fleet-v1' AND well_id=$1)`, cp.Outcome.AppWellID).Scan(&member); e != nil || !member {
		return standSeedConflict()
	}
	if cp.ManualCheckID != "" {
		var same bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM manual_check WHERE id=$1 AND well_id=$2 AND request_id=$3 AND input_sha256=$4)`, cp.ManualCheckID, cp.Outcome.AppWellID, cp.RequestID, cp.InputSHA256).Scan(&same); e != nil || !same {
			return standSeedConflict()
		}
	} else if cp.Outcome.Result != nil || cp.Outcome.ReasonCode == "" || (cp.Outcome.Status != "archived" && cp.Outcome.Status != "inactive" && cp.Outcome.Status != "error" && cp.Outcome.Status != "insufficient") {
		return standSeedConflict()
	}
	// No-compute outcomes still have a real immutable descriptor commitment.
	hash := cp.InputSHA256
	if hash == "" {
		hash, e = standSeedHash(cp.Outcome)
		if e != nil {
			return e
		}
	}
	raw, e := json.Marshal(cp)
	if e != nil || len(raw) > 256<<10 {
		return fmt.Errorf("bounded model checkpoint required")
	}
	if _, e = execute(ctx, tx, sqlBuilder.Insert("stand_seed_model_checkpoint").Columns("target_id", "well_id", "request_id", "input_sha256", "receipt").Values(target, cp.Outcome.AppWellID, cp.RequestID, hash, raw).Suffix("ON CONFLICT DO NOTHING")); e != nil {
		return e
	}
	var same bool
	if e = tx.QueryRow(ctx, `SELECT request_id=$3 AND input_sha256=$4 AND receipt=$5::jsonb FROM stand_seed_model_checkpoint WHERE target_id=$1 AND well_id=$2`, target, cp.Outcome.AppWellID, cp.RequestID, hash, raw).Scan(&same); e != nil || !same {
		return standSeedConflict()
	}
	return tx.Commit(ctx)
}

// BeginStandSeedInputHold precedes raw capture and protects only this owned new well.
func (r *Repository) BeginStandSeedInputHold(ctx context.Context, target, id string, well int64, start, end time.Time) error {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return e
	}
	var planned bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_manifest m JOIN stand_seed_object o ON o.target_id=m.target_id AND o.kind='well' AND o.object_id=$2 WHERE m.target_id=$1 AND (m.plan->'config'->>'t0')::timestamptz=$3)`, target, well, end).Scan(&planned); e != nil {
		return e
	}
	if !planned || !standSeedUUID(id) || end.Sub(start) != 60*24*time.Hour {
		return standSeedConflict()
	}
	if _, e = execute(ctx, tx, sqlBuilder.Insert("stand_seed_ingress.input_hold").Columns("target_id", "hold_id", "well_id", "start_at", "end_at").Values(target, id, well, start, end).Suffix("ON CONFLICT DO NOTHING")); e != nil {
		return e
	}
	var same bool
	if e = tx.QueryRow(ctx, `SELECT well_id=$3 AND start_at=$4 AND end_at=$5 FROM stand_seed_ingress.input_hold WHERE target_id=$1 AND hold_id=$2`, target, id, well, start, end).Scan(&same); e != nil || !same {
		return standSeedConflict()
	}
	return tx.Commit(ctx)
}

// StandSeedCapturedTelemetry reads actual attributed operational rows, never the
// recipe generator. Wrong or mixed attribution is a conflict, not filtered away.
func (r *Repository) StandSeedCapturedTelemetry(ctx context.Context, target string, well int64, start, end time.Time) (domain.TelemetryResult, error) {
	out := domain.TelemetryResult{}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return out, e
	}
	var source, recipe string
	if e = tx.QueryRow(ctx, `SELECT source_id,binding->>'recipe_sha256' FROM stand_seed_upstream_binding WHERE target_id=$1`, target).Scan(&source, &recipe); e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, `SELECT measured_at,values,quality,source_id,stand_seed_target_id::text,stand_seed_recipe_sha256,stand_seed_content_sha256 FROM telemetry_measurement WHERE well_id=$1 AND measured_at>=$2 AND measured_at<$3 ORDER BY measured_at LIMIT 10001`, "pulse:"+strconv.FormatInt(well, 10), start, end)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	for rows.Next() {
		var p domain.Measurement
		var raw []byte
		var s, t, h, contentHash *string
		if e = rows.Scan(&p.Timestamp, &raw, &p.Quality, &s, &t, &h, &contentHash); e != nil {
			return out, e
		}
		if s == nil || t == nil || h == nil || *s != source || *t != target || *h != recipe {
			return out, standSeedConflict()
		}
		if len(out.Points) == 10000 {
			return out, domain.NewError(domain.Limited, "stand_capture_row_limit")
		}
		if e = json.Unmarshal(raw, &p.Values); e != nil {
			return out, e
		}
		actualHash, hashErr := domain.StandSeedContentSHA256(target, recipe, well, p.Timestamp, p.Values, p.Quality)
		if hashErr != nil || contentHash == nil || *contentHash != actualHash {
			return out, standSeedConflict()
		}
		p.WellID = "pulse:" + strconv.FormatInt(well, 10)
		out.Points = append(out.Points, p)
	}
	if e = rows.Err(); e != nil {
		return out, e
	}
	rows.Close()
	return out, tx.Commit(ctx)
}

// ReleaseStandSeedInputHold is called only after archive readback and completed
// capture operation. The SQL guard independently requires the same receipt/hash.
func (r *Repository) ReleaseStandSeedInputHold(ctx context.Context, target, id, hash string) error {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return e
	}
	if !domain.ValidFileSHA256(hash) {
		return standSeedConflict()
	}
	tag, e := tx.Exec(ctx, `UPDATE stand_seed_ingress.input_hold SET capture_sha256=$3,released_at=clock_timestamp() WHERE target_id=$1 AND hold_id=$2 AND released_at IS NULL`, target, id, strings.TrimPrefix(hash, "sha256:"))
	if e != nil {
		return e
	}
	if tag.RowsAffected() == 0 {
		var same bool
		if e = tx.QueryRow(ctx, `SELECT capture_sha256=$3 AND released_at IS NOT NULL FROM stand_seed_ingress.input_hold WHERE target_id=$1 AND hold_id=$2`, target, id, strings.TrimPrefix(hash, "sha256:")).Scan(&same); e != nil || !same {
			return standSeedConflict()
		}
	}
	return tx.Commit(ctx)
}

// StandSeedPublicationSnapshot returns the immutable saved actual snapshot.
func (r *Repository) StandSeedPublicationSnapshot(ctx context.Context, id int64) (domain.CohortSnapshot, error) {
	var out domain.CohortSnapshot
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "runs.start"); e != nil {
		return out, e
	}
	var raw []byte
	if e = tx.QueryRow(ctx, `SELECT snapshot FROM ml_run_snapshot WHERE run_id=$1`, id).Scan(&raw); e != nil {
		return out, e
	}
	if e = json.Unmarshal(raw, &out); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// StandSeedModelProgress reads only receipt identities/statuses in one current
// authorized snapshot. It never materializes1100 large model results per batch.
func (r *Repository) StandSeedModelProgress(ctx context.Context, target string) ([]domain.StandSeedModelProgressEntry, error) {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return nil, e
	}
	rows, e := tx.Query(ctx, `SELECT well_id,request_id::text,receipt->>'input_sha256',receipt->'outcome'->>'status' FROM stand_seed_model_checkpoint WHERE target_id=$1 ORDER BY well_id LIMIT 1101`, target)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := make([]domain.StandSeedModelProgressEntry, 0, 1100)
	for rows.Next() {
		var v domain.StandSeedModelProgressEntry
		if e = rows.Scan(&v.WellID, &v.RequestID, &v.InputSHA256, &v.Status); e != nil {
			return nil, e
		}
		out = append(out, v)
		if len(out) > 1100 {
			return nil, standSeedConflict()
		}
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	rows.Close()
	return out, tx.Commit(ctx)
}

// StandSeedModelCheckpoints freezes one authorized receipt read, bounded64MiB.
// Publication still revalidates actual saved checks and current write authority.
func (r *Repository) StandSeedModelCheckpoints(ctx context.Context, target string) ([]domain.StandSeedModelCheckpoint, error) {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return nil, e
	}
	rows, e := tx.Query(ctx, `SELECT receipt FROM stand_seed_model_checkpoint WHERE target_id=$1 ORDER BY well_id LIMIT 1101`, target)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := make([]domain.StandSeedModelCheckpoint, 0, 1100)
	total := 0
	for rows.Next() {
		var raw []byte
		if e = rows.Scan(&raw); e != nil {
			return nil, e
		}
		total += len(raw)
		if total > 64<<20 || len(out) == 1100 {
			return nil, domain.NewError(domain.Limited, "stand_result_snapshot_capacity")
		}
		var cp domain.StandSeedModelCheckpoint
		if e = json.Unmarshal(raw, &cp); e != nil {
			return nil, e
		}
		out = append(out, cp)
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	rows.Close()
	return out, tx.Commit(ctx)
}
