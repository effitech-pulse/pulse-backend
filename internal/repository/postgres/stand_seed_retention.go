package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func standSeedRetentionTargetTx(ctx context.Context, tx pgx.Tx, target string) (*domain.StandSeedBinding, []byte, error) {
	if !standSeedUUID(target) {
		return nil, nil, fmt.Errorf("exact retention target required")
	}
	if e := standCollectionAuthorityTx(ctx, tx); e != nil {
		return nil, nil, e
	}
	if _, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stand-seed:'||$1::text,0))`, target); e != nil {
		return nil, nil, e
	}
	var source string
	if e := tx.QueryRow(ctx, `SELECT source_id FROM stand_seed_upstream_binding WHERE target_id=$1`, target).Scan(&source); e != nil {
		return nil, nil, e
	}
	if e := tx.QueryRow(ctx, `SELECT id FROM telemetry_source WHERE id=$1 FOR UPDATE`, source).Scan(&source); e != nil {
		return nil, nil, e
	}
	var receipt []byte
	if e := tx.QueryRow(ctx, `SELECT retention_receipt FROM stand_seed_upstream_binding WHERE target_id=$1 FOR UPDATE`, target).Scan(&receipt); e != nil {
		return nil, nil, e
	}
	b, e := standUpstreamBindingTx(ctx, tx, source)
	if e != nil {
		return nil, nil, e
	}
	if b == nil || b.TargetID != target {
		return nil, nil, standSeedConflict()
	}
	return b, receipt, nil
}

// ApproveStandSeedRetention binds one separately approved policy operation to one target/recipe.
func (r *Repository) ApproveStandSeedRetention(ctx context.Context, op domain.StandSeedOperation, policy domain.StandSeedRetentionPolicy) error {
	if op.TargetID != policy.TargetID || op.Key != "retention:stand-retention-v1" || policy.Policy != "stand-retention-v1" {
		return standSeedConflict()
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	kind, auth, e := beginExecutionTx(ctx, tx, "integrations.update", domain.ExecutionSystemCollect)
	if e != nil {
		return e
	}
	a, e := executionAuthorityTx(ctx, tx, kind, auth, "integrations.update", domain.ExecutionSystemCollect)
	if e != nil {
		return e
	}
	if !a.FullApplicationScope() {
		return domain.NewError(domain.Forbidden, "access_revoked")
	}
	b, existing, e := standSeedRetentionTargetTx(ctx, tx, op.TargetID)
	if e != nil {
		return e
	}
	if b.RecipeSHA256 != policy.RecipeSHA256 {
		return standSeedConflict()
	}
	saved, e := loadStandSeedOperationTx(ctx, tx, op.TargetID, op.Key)
	if e != nil {
		return e
	}
	if e = checkStandSeedOperation(saved, op); e != nil {
		return e
	}
	body, e := json.Marshal(policy)
	if e != nil {
		return e
	}
	var same bool
	if e = tx.QueryRow(ctx, `SELECT request->'body'=$3::jsonb FROM stand_seed_operation WHERE target_id=$1 AND operation_key=$2`, op.TargetID, op.Key, body).Scan(&same); e != nil || !same {
		return standSeedConflict()
	}
	receipt := domain.StandSeedReceipt{ReceiptID: op.Request.RequestID, Payload: body}
	raw, e := json.Marshal(receipt)
	if e != nil {
		return e
	}
	if existing != nil {
		var same bool
		if e = tx.QueryRow(ctx, `SELECT retention_receipt=$2::jsonb FROM stand_seed_upstream_binding WHERE target_id=$1`, op.TargetID, raw).Scan(&same); e != nil || !same {
			return standSeedConflict()
		}
	}
	if e = completeStandSeedOperationTx(ctx, tx, op, receipt); e != nil {
		return e
	}
	if existing == nil {
		if _, e = tx.Exec(ctx, `UPDATE stand_seed_upstream_binding SET retention_receipt=$2 WHERE target_id=$1 AND retention_receipt IS NULL`, op.TargetID, raw); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}

type standRetentionPoint struct {
	values                map[string]*float64
	quality, source, hash string
	target, recipe        *string
	ack                   *time.Time
	ackHash               *string
	exists                bool
}

func standRetentionHash(b domain.StandSeedBinding, well int64, at time.Time, p standRetentionPoint) bool {
	if !p.exists || p.quality != "" {
		return false
	}
	if v := p.values["R_izol"]; v != nil && *v == 9999 {
		return false
	}
	digest, e := domain.StandSeedContentSHA256(b.TargetID, b.RecipeSHA256, well, at, p.values, p.quality)
	return e == nil && digest == p.hash
}
func standRetentionPointTx(ctx context.Context, tx pgx.Tx, b domain.StandSeedBinding, well int64, at time.Time, upstream bool) (p standRetentionPoint, err error) {
	var raw []byte
	if upstream {
		err = tx.QueryRow(ctx, `SELECT values,quality,content_sha256 FROM stand_seed_ingress.live_measurement WHERE target_id=$1 AND recipe_hash=$2 AND well_id=$3 AND measured_at=$4 FOR UPDATE`, b.TargetID, b.RecipeSHA256, well, at).Scan(&raw, &p.quality, &p.hash)
		if err == nil {
			ackErr := tx.QueryRow(ctx, `SELECT acknowledged_at,encode(acknowledged_content_sha256,'hex') FROM stand_seed_ingress.measurement_ack WHERE target_id=$1 AND well_id=$2 AND measured_at=$3 FOR SHARE`, b.TargetID, well, at).Scan(&p.ack, &p.ackHash)
			if ackErr != nil && ackErr != pgx.ErrNoRows {
				return p, ackErr
			}
		}
	} else {
		var hash *string
		var provenance []byte
		err = tx.QueryRow(ctx, `SELECT values,quality,source_id,stand_seed_target_id::text,stand_seed_recipe_sha256,stand_seed_content_sha256,collection_provenance FROM telemetry_measurement WHERE well_id=$1 AND measured_at=$2 FOR UPDATE`, "pulse:"+strconv.FormatInt(well, 10), at).Scan(&raw, &p.quality, &p.source, &p.target, &p.recipe, &hash, &provenance)
		if hash != nil {
			p.hash = *hash
		}
		if provenance != nil {
			p.source = ""
		}
	}
	if err == pgx.ErrNoRows {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	p.exists = true
	if err = json.Unmarshal(raw, &p.values); err != nil {
		return p, err
	}
	return p, nil
}

// RetainStandSeed deletes at most limit exact keys, after independent current-content proof.
// Source/target/recipe identity, input holds and acknowledgement never come from the caller.
func (r *Repository) RetainStandSeed(ctx context.Context, target string, limit int) (out domain.StandSeedRetentionReport, err error) {
	out.Status = "disabled"
	defer func() {
		if err != nil {
			out.OperationalDeleted = 0
			out.UpstreamDeleted = 0
			out.Status = "failed"
		}
	}()
	if limit < 1 || limit > 1000 {
		return out, fmt.Errorf("retention limit must be1..1000")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	b, receipt, e := standSeedRetentionTargetTx(ctx, tx, target)
	if e != nil {
		return out, e
	}
	if receipt == nil {
		return out, tx.Commit(ctx)
	}
	policy := domain.StandSeedRetentionPolicy{TargetID: target, RecipeSHA256: b.RecipeSHA256, Policy: "stand-retention-v1"}
	body, _ := json.Marshal(policy)
	var approved bool
	if e = tx.QueryRow(ctx, `SELECT state='completed' AND receipt=$2::jsonb AND request->'body'=$3::jsonb FROM stand_seed_operation WHERE target_id=$1 AND operation_key='retention:stand-retention-v1' FOR SHARE`, target, receipt, body).Scan(&approved); e != nil || !approved {
		return out, standSeedConflict()
	}
	out.Status = "active"
	var serverNow time.Time
	if e = tx.QueryRow(ctx, `SELECT date_trunc('minute',clock_timestamp())`).Scan(&serverNow); e != nil {
		return out, e
	}
	// Limit each index-ordered branch before UNION so work never materializes the whole history.
	rows, e := tx.Query(ctx, `WITH bounds AS (SELECT s.epoch,s.committed_until,t.last_measured,$5::timestamptz AS now FROM stand_seed_ingress.live_state s JOIN telemetry_source t ON t.id=$3 WHERE s.target_id=$1 AND s.recipe_hash=$2),
 upstream AS MATERIALIZED(SELECT u.well_id,u.measured_at FROM stand_seed_ingress.live_measurement u CROSS JOIN bounds b WHERE u.target_id=$1 AND u.recipe_hash=$2 AND u.measured_at<=b.committed_until AND u.measured_at<=b.last_measured AND ((u.measured_at<b.now-interval '24 hours' AND mod(extract(epoch FROM u.measured_at-b.epoch)::numeric,3600)<>0) OR u.measured_at<b.now-interval '2160 hours') ORDER BY u.measured_at,u.well_id LIMIT $4),
 operational AS MATERIALIZED(SELECT substring(m.well_id FROM 7)::bigint AS well_id,m.measured_at FROM telemetry_measurement m CROSS JOIN bounds b WHERE m.stand_seed_target_id=$1 AND m.stand_seed_recipe_sha256=$2 AND m.source_id=$3 AND m.well_id ~ '^pulse:[1-9][0-9]*$' AND m.measured_at<=b.committed_until AND m.measured_at<=b.last_measured AND ((m.measured_at<b.now-interval '24 hours' AND mod(extract(epoch FROM m.measured_at-b.epoch)::numeric,3600)<>0) OR m.measured_at<b.now-interval '2160 hours') ORDER BY m.measured_at,m.well_id LIMIT $4)
 SELECT well_id,measured_at FROM(SELECT * FROM upstream UNION SELECT * FROM operational)q ORDER BY measured_at,well_id LIMIT $4`, target, b.RecipeSHA256, b.SourceID, limit, serverNow)
	if e != nil {
		return out, e
	}
	type key struct {
		well int64
		at   time.Time
	}
	keys := []key{}
	for rows.Next() {
		var k key
		if e = rows.Scan(&k.well, &k.at); e != nil {
			rows.Close()
			return out, e
		}
		keys = append(keys, k)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return out, e
	}
	members := map[int64]bool{}
	for _, m := range b.Members {
		members[m.WellID] = true
	}
	for _, k := range keys {
		if !members[k.well] || !domain.StandSeedRetentionEligible(k.at, b.Epoch, serverNow) {
			out.Conflicts++
			continue
		}
		var held bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_ingress.input_hold WHERE target_id=$1 AND well_id=$2 AND released_at IS NULL AND start_at<=$3 AND end_at>$3)`, target, k.well, k.at).Scan(&held); e != nil {
			return out, e
		}
		if held {
			out.Held++
			continue
		}
		up, e := standRetentionPointTx(ctx, tx, *b, k.well, k.at, true)
		if e != nil {
			return out, e
		}
		op, e := standRetentionPointTx(ctx, tx, *b, k.well, k.at, false)
		if e != nil {
			return out, e
		}
		if up.exists && (!standRetentionHash(*b, k.well, k.at, up) || up.ack == nil || up.ackHash == nil || *up.ackHash != up.hash) {
			out.Conflicts++
			continue
		}
		if op.exists && (!standRetentionHash(*b, k.well, k.at, op) || op.target == nil || *op.target != target || op.recipe == nil || *op.recipe != b.RecipeSHA256 || op.source != b.SourceID) {
			out.Conflicts++
			continue
		}
		if up.exists && op.exists && (up.hash != op.hash || !equalJobJSON(up.values, op.values)) {
			out.Conflicts++
			continue
		}
		if op.exists {
			tag, e := tx.Exec(ctx, `DELETE FROM telemetry_measurement WHERE well_id=$1 AND measured_at=$2 AND source_id=$3 AND stand_seed_target_id=$4 AND stand_seed_recipe_sha256=$5 AND stand_seed_content_sha256=$6`, "pulse:"+strconv.FormatInt(k.well, 10), k.at, b.SourceID, target, b.RecipeSHA256, op.hash)
			if e != nil {
				return out, e
			}
			if tag.RowsAffected() != 1 {
				return out, standSeedConflict()
			}
			out.OperationalDeleted++
		}
		if up.exists {
			tag, e := tx.Exec(ctx, `DELETE FROM stand_seed_ingress.live_measurement WHERE target_id=$1 AND recipe_hash=$2 AND well_id=$3 AND measured_at=$4 AND content_sha256=$5 AND EXISTS(SELECT 1 FROM stand_seed_ingress.measurement_ack a WHERE a.target_id=live_measurement.target_id AND a.well_id=live_measurement.well_id AND a.measured_at=live_measurement.measured_at AND a.acknowledged_content_sha256=decode($5,'hex'))`, target, b.RecipeSHA256, k.well, k.at, up.hash)
			if e != nil {
				return out, e
			}
			if tag.RowsAffected() != 1 {
				return out, standSeedConflict()
			}
			out.UpstreamDeleted++
		}
	}
	if e = standCollectionAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	if e = tx.Commit(ctx); e != nil {
		return out, e
	}
	return out, nil
}
