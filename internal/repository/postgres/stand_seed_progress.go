package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func standCollectionAuthorityTx(ctx context.Context, tx pgx.Tx) error {
	kind, auth, e := beginExecutionTx(ctx, tx, "integrations.collect", domain.ExecutionSystemCollect)
	if e != nil {
		return e
	}
	current, e := executionAuthorityTx(ctx, tx, kind, auth, "integrations.collect", domain.ExecutionSystemCollect)
	if e != nil {
		return e
	}
	if !current.FullApplicationScope() {
		return domain.NewError(domain.Forbidden, "access_revoked")
	}
	return nil
}
func standSeedProgressTx(ctx context.Context, tx pgx.Tx, target string) (out domain.StandSeedCollectionProgress, err error) {
	if !standSeedUUID(target) {
		return out, fmt.Errorf("exact stand target required")
	}
	if err = standCollectionAuthorityTx(ctx, tx); err != nil {
		return out, err
	}
	if err = tx.QueryRow(ctx, `SELECT source_id,collection_mode FROM stand_seed_upstream_binding WHERE target_id=$1 FOR UPDATE`, target).Scan(&out.SourceID, &out.CollectionMode); err != nil {
		return out, err
	}
	b, e := standUpstreamBindingTx(ctx, tx, out.SourceID)
	if e != nil {
		return out, e
	}
	if b == nil || b.TargetID != target {
		return out, standSeedConflict()
	}
	err = tx.QueryRow(ctx, `SELECT t.last_measured,s.committed_until,s.committed_until>=s.seed_cutoff,
 (SELECT coalesce(sum(accepted),0) FROM telemetry_collection_log WHERE source_id=t.id),
 EXISTS(SELECT 1 FROM stand_seed_ingress.live_measurement m JOIN stand_seed_ingress.member sm ON sm.target_id=m.target_id AND sm.well_id=m.well_id JOIN well w ON w.id=m.well_id WHERE m.target_id=s.target_id AND m.recipe_hash=s.recipe_hash AND m.measured_at>t.last_measured AND m.measured_at<=s.committed_until AND w.active AND w.archived_at IS NULL AND w.unitek_id=sm.unitek_id AND w.armits_id=sm.armits_id)
 FROM telemetry_source t JOIN stand_seed_ingress.live_state s ON s.target_id=$1 AND s.recipe_hash=$3 WHERE t.id=$2`, target, out.SourceID, b.RecipeSHA256).Scan(&out.Cursor, &out.AvailableUntil, &out.HistoryReady, &out.Accepted, &out.Backlog)
	return out, err
}
func (r *Repository) StandSeedCollectionProgress(ctx context.Context, target string) (domain.StandSeedCollectionProgress, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := r.pool.Begin(ctx)
	if e != nil {
		return domain.StandSeedCollectionProgress{}, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL lock_timeout='2s'`); e != nil {
		return domain.StandSeedCollectionProgress{}, e
	}
	out, e := standSeedProgressTx(ctx, tx, target)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// HandoffStandSeedCollection is an explicit CAS receipt. It never mutates source profile/config.
func (r *Repository) HandoffStandSeedCollection(ctx context.Context, target string, expected domain.StandSeedCollectionProgress) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := r.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL lock_timeout='2s';`); e != nil {
		return e
	}
	if e = standCollectionAuthorityTx(ctx, tx); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stand-seed:'||$1::text,0))`, target); e != nil {
		return e
	}
	var source string
	if e = tx.QueryRow(ctx, `SELECT source_id FROM stand_seed_upstream_binding WHERE target_id=$1`, target).Scan(&source); e != nil {
		return e
	}
	if e = tx.QueryRow(ctx, `SELECT id FROM telemetry_source WHERE id=$1 FOR UPDATE`, source).Scan(&source); e != nil {
		return e
	}
	current, e := standSeedProgressTx(ctx, tx, target)
	if e != nil {
		return e
	}
	if current.SourceID != expected.SourceID || current.Cursor == nil || expected.Cursor == nil || expected.CollectionMode != "backfill" || !expected.HistoryReady || expected.Backlog {
		return standSeedConflict()
	}
	if current.CollectionMode == "backfill" && (!current.Cursor.Equal(*expected.Cursor) || !current.AvailableUntil.Equal(expected.AvailableUntil) || current.Accepted != expected.Accepted || !current.HistoryReady || current.Backlog) {
		return standSeedConflict()
	}
	if current.CollectionMode == "live" && (current.Cursor.Before(*expected.Cursor) || current.AvailableUntil.Before(expected.AvailableUntil) || current.Accepted < expected.Accepted) {
		return standSeedConflict()
	}

	// Exact repeated handoff returns the original immutable receipt; no new source bump.
	payload := struct {
		Target    string    `json:"target_id"`
		Source    string    `json:"source_id"`
		Cursor    time.Time `json:"cursor"`
		Published time.Time `json:"published"`
		Accepted  int64     `json:"accepted"`
	}{target, expected.SourceID, *expected.Cursor, expected.AvailableUntil, expected.Accepted}
	raw, e := json.Marshal(payload)
	if e != nil {
		return e
	}
	key := "collection:backfill-to-live"
	request := domain.StandSeedRequest{RequestID: uuid.NewSHA1(uuid.NameSpaceOID, append([]byte(key+":"), raw...)).String(), Body: raw}
	hash, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		return e
	}
	reqRaw, _ := json.Marshal(request)
	op := domain.StandSeedOperation{TargetID: target, Key: key, Request: request, Commitment: hash}
	receipt := domain.StandSeedReceipt{ReceiptID: uuid.NewSHA1(uuid.NameSpaceOID, []byte("stand-handoff:"+hash)).String(), Payload: raw}
	receiptRaw, _ := json.Marshal(receipt)
	if current.CollectionMode == "live" {
		var same bool
		if e = tx.QueryRow(ctx, `SELECT handoff_receipt=$2::jsonb FROM stand_seed_upstream_binding WHERE target_id=$1`, target, receiptRaw).Scan(&same); e != nil || !same {
			return standSeedConflict()
		}
		if e = completeStandSeedOperationTx(ctx, tx, op, receipt); e != nil {
			return e
		}
		return tx.Commit(ctx)
	}
	if expected.CollectionMode != "backfill" {
		return standSeedConflict()
	}
	if _, e = tx.Exec(ctx, `INSERT INTO stand_seed_operation(target_id,operation_key,request_id,commitment,request)VALUES($1,$2,$3,$4,$5)`, target, key, request.RequestID, hash, reqRaw); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE stand_seed_upstream_binding SET collection_mode='live',handoff_receipt=$2 WHERE target_id=$1 AND collection_mode='backfill'`, target, receiptRaw); e != nil {
		return e
	}
	if e = completeStandSeedOperationTx(ctx, tx, op, receipt); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
