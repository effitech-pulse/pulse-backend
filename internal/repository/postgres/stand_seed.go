package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func standSeedConflict() error {
	return domain.NewError(domain.Duplicate, "stand_seed_commitment_conflict")
}
func standSeedUUID(s string) bool {
	id, e := uuid.Parse(s)
	return e == nil && id != uuid.Nil && id.String() == s
}
func standSeedTx(ctx context.Context, r *Repository) (pgx.Tx, error) {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.Serializable})
	if e != nil {
		return nil, e
	}
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='5s'; SET LOCAL lock_timeout='2s'`); e != nil {
		tx.Rollback(ctx)
		return nil, e
	}
	return tx, nil
}

// RegisterStandSeedManifest не обновляет уже существующий immutable план.
func (r *Repository) RegisterStandSeedManifest(ctx context.Context, target string, p domain.StandSeedPlan) error {
	if !standSeedUUID(target) {
		return domain.NewError(domain.Invalid, "invalid_seed_target")
	}
	canonical, e := service.PlanStandSeed(p.Config)
	if e != nil {
		return e
	}
	if !reflect.DeepEqual(canonical, p) {
		return standSeedConflict()
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return e
	}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = execute(ctx, tx, sqlBuilder.Insert("stand_seed_manifest").Columns("target_id", "dataset_version", "fingerprint", "plan").Values(target, p.Config.DatasetVersion, p.Fingerprint, raw).Suffix("ON CONFLICT DO NOTHING")); e != nil {
		return e
	}
	var same bool
	if e = tx.QueryRow(ctx, `SELECT fingerprint=$2 AND plan=$3::jsonb FROM stand_seed_manifest WHERE target_id=$1 FOR SHARE`, target, p.Fingerprint, raw).Scan(&same); e != nil {
		return e
	}
	if !same {
		return standSeedConflict()
	}
	return tx.Commit(ctx)
}
func loadStandSeedOperationTx(ctx context.Context, tx pgx.Tx, target, key string) (domain.StandSeedOperation, error) {
	op := domain.StandSeedOperation{TargetID: target, Key: key}
	var raw, receipt []byte
	e := tx.QueryRow(ctx, `SELECT request,commitment,state,receipt FROM stand_seed_operation WHERE target_id=$1 AND operation_key=$2 FOR UPDATE`, target, key).Scan(&raw, &op.Commitment, &op.State, &receipt)
	if e != nil {
		return op, e
	}
	if e = json.Unmarshal(raw, &op.Request); e != nil {
		return op, e
	}
	if receipt != nil {
		op.Receipt = &domain.StandSeedReceipt{}
		e = json.Unmarshal(receipt, op.Receipt)
	}
	return op, e
}
func (r *Repository) BeginStandSeedOperation(ctx context.Context, target, key string, request domain.StandSeedRequest, commitment string) (domain.StandSeedOperation, error) {
	var zero domain.StandSeedOperation
	if !standSeedUUID(target) || !standSeedUUID(request.RequestID) || key == "" || len(key) > 200 || request.ExpectedRevision < 0 {
		return zero, domain.NewError(domain.Invalid, "invalid_seed_operation")
	}
	hash, e := domain.StandSeedRequestCommitment(request)
	if e != nil || hash != commitment {
		return zero, standSeedConflict()
	}
	raw, e := json.Marshal(request)
	if e != nil {
		return zero, e
	}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return zero, e
	}
	defer tx.Rollback(ctx)
	if _, e = execute(ctx, tx, sqlBuilder.Insert("stand_seed_operation").Columns("target_id", "operation_key", "request_id", "commitment", "request").Values(target, key, request.RequestID, commitment, raw).Suffix("ON CONFLICT DO NOTHING")); e != nil {
		return zero, e
	}
	op, e := loadStandSeedOperationTx(ctx, tx, target, key)
	if e != nil {
		return zero, e
	}
	if op.Commitment != commitment || op.Request.RequestID != request.RequestID {
		return zero, standSeedConflict()
	}
	if e = tx.Commit(ctx); e != nil {
		return zero, e
	}
	return op, nil
}
func checkStandSeedOperation(saved, provided domain.StandSeedOperation) error {
	a, e := domain.StandSeedRequestCommitment(provided.Request)
	if e != nil || saved.TargetID != provided.TargetID || saved.Key != provided.Key || saved.Commitment != provided.Commitment || a != saved.Commitment {
		return standSeedConflict()
	}
	return nil
}

// completeStandSeedOperationTx коммитит все object mappings и исходный receipt одной транзакцией.
func completeStandSeedOperationTx(ctx context.Context, tx pgx.Tx, op domain.StandSeedOperation, receipt domain.StandSeedReceipt) error {
	saved, e := loadStandSeedOperationTx(ctx, tx, op.TargetID, op.Key)
	if e != nil {
		return e
	}
	if e = checkStandSeedOperation(saved, op); e != nil {
		return e
	}
	raw, e := json.Marshal(receipt)
	if e != nil {
		return e
	}
	if saved.State == "completed" {
		var same bool
		if e = tx.QueryRow(ctx, `SELECT receipt=$3::jsonb FROM stand_seed_operation WHERE target_id=$1 AND operation_key=$2`, op.TargetID, op.Key, raw).Scan(&same); e != nil {
			return e
		}
		if !same {
			return standSeedConflict()
		}
		return nil
	}
	if !standSeedUUID(receipt.ReceiptID) || !json.Valid(receipt.Payload) {
		return domain.NewError(domain.Invalid, "invalid_seed_receipt")
	}
	for _, v := range receipt.Objects {
		if v.Kind == "" || v.Key == "" || v.ObjectID <= 0 || v.OriginalRevision < 0 || !domain.ValidFileSHA256("sha256:"+v.OriginalSHA256) {
			return domain.NewError(domain.Invalid, "invalid_seed_object")
		}
		if _, e = execute(ctx, tx, sqlBuilder.Insert("stand_seed_object").Columns("target_id", "kind", "object_key", "object_id", "original_sha256", "original_revision", "operation_key").Values(op.TargetID, v.Kind, v.Key, v.ObjectID, v.OriginalSHA256, v.OriginalRevision, op.Key)); e != nil {
			return translate(e)
		}
	}
	tag, e := execute(ctx, tx, sqlBuilder.Update("stand_seed_operation").Set("state", "completed").Set("receipt", raw).Where(sq.Eq{"target_id": op.TargetID, "operation_key": op.Key, "state": "pending", "commitment": op.Commitment}))
	if e != nil {
		return e
	}
	if tag.RowsAffected() != 1 {
		return standSeedConflict()
	}
	return nil
}
func (r *Repository) CompleteStandSeedOperation(ctx context.Context, op domain.StandSeedOperation, receipt domain.StandSeedReceipt) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = completeStandSeedOperationTx(ctx, tx, op, receipt); e != nil {
		return fmt.Errorf("complete seed operation: %w", e)
	}
	return tx.Commit(ctx)
}
