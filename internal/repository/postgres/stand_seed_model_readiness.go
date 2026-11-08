package postgres

import (
	"context"
	"fmt"
)

// VerifyStandSeedReleasedInputHolds checks real persisted holds before live handoff.
func (r *Repository) VerifyStandSeedReleasedInputHolds(ctx context.Context, target string) error {
	if !standSeedUUID(target) {
		return fmt.Errorf("exact stand target required")
	}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "checks.run"); e != nil {
		return e
	}
	var pending bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_ingress.input_hold WHERE target_id=$1 AND released_at IS NULL)`, target).Scan(&pending); e != nil {
		return e
	}
	if pending {
		return fmt.Errorf("unresolved model input holds remain")
	}
	return tx.Commit(ctx)
}

// VerifyStandSeedLiveHandoff verifies the original completed receipt and current binding.
func (r *Repository) VerifyStandSeedLiveHandoff(ctx context.Context, target string) error {
	if !standSeedUUID(target) {
		return fmt.Errorf("exact stand target required")
	}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standCollectionAuthorityTx(ctx, tx); e != nil {
		return e
	}
	var valid bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_upstream_binding b JOIN telemetry_source s ON s.id=b.source_id JOIN stand_seed_operation o ON o.target_id=b.target_id AND o.operation_key='collection:backfill-to-live' WHERE b.target_id=$1 AND b.collection_mode='live' AND b.handoff_receipt IS NOT NULL AND o.state='completed' AND o.receipt=b.handoff_receipt AND s.config=b.source_config AND s.archived_at IS NULL AND s.config->>'status'='running')`, target).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return standSeedConflict()
	}
	return tx.Commit(ctx)
}
