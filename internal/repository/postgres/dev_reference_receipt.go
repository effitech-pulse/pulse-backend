package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	sq "github.com/Masterminds/squirrel"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// CompleteDevReferenceOperation фиксирует audit и receipt подтверждённого результата
// maintenance вместе. Само переименование выполняет существующий UpdateReference;
// pending receipt позволяет подтвердить его результат после неизвестного исхода.
func (r *Repository) CompleteDevReferenceOperation(ctx context.Context, dataset string, op domain.DevSeedOperation, receipt []byte) error {
	if !json.Valid(receipt) {
		return fmt.Errorf("invalid reference receipt")
	}
	tx, e := r.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	a, e := currentScopeAuthorization(ctx, tx, "references.update")
	if e != nil {
		return e
	}
	if !a.FullApplicationScope() || a.AccountID != 1 {
		return domain.NewError(domain.Forbidden, "reference maintenance actor required")
	}
	var state string
	if e = tx.QueryRow(ctx, `SELECT state FROM dev_seed_operation WHERE dataset_version=$1 AND operation_key=$2 AND request_id=$3 FOR UPDATE`, dataset, op.Key, op.RequestID).Scan(&state); e != nil {
		return e
	}
	if state == "completed" {
		return tx.Commit(ctx)
	}
	if state != "pending" {
		return fmt.Errorf("reference operation not pending")
	}
	if _, e = execute(ctx, tx, sqlBuilder.Insert("action_log").Columns("actor", "method", "path", "status_code").Values("user:"+strconv.FormatInt(a.AccountID, 10), "MAINT", "devseed/reference-names/"+op.RequestID, 200)); e != nil {
		return e
	}
	if _, e = execute(ctx, tx, sqlBuilder.Update("dev_seed_operation").Set("state", "completed").Set("receipt", receipt).Set("updated_at", sq.Expr("clock_timestamp()")).Where(sq.Eq{"dataset_version": dataset, "operation_key": op.Key, "request_id": op.RequestID, "state": "pending"})); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
