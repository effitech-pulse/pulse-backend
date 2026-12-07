package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// runAdmissionReceiptHook is private. Nil preserves every legacy enqueue path.
type runAdmissionReceiptHook interface {
	Existing(context.Context, pgx.Tx) (int64, bool, error)
	Record(context.Context, pgx.Tx, int64) error
}
type standSeedRunAdmissionHook struct {
	op        domain.StandSeedOperation
	admission domain.StandSeedRunAdmission
	version   string
}

func (h *standSeedRunAdmissionHook) Existing(ctx context.Context, tx pgx.Tx) (int64, bool, error) {
	p, e := standSeedPlanTx(ctx, tx, h.op.TargetID)
	if e != nil {
		return 0, false, e
	}
	saved, e := loadStandSeedOperationTx(ctx, tx, h.op.TargetID, h.op.Key)
	if e != nil {
		return 0, false, e
	}
	if e = checkStandSeedOperation(saved, h.op); e != nil {
		return 0, false, e
	}
	if e = json.Unmarshal(saved.Request.Body, &h.admission); e != nil {
		return 0, false, e
	}
	a := h.admission
	pkey := "model-publication/" + strconv.Itoa(a.Publication.Attempt)
	principal, ok := domain.CurrentPrincipal(ctx)
	if !ok || principal.AccountID == nil || *principal.AccountID != a.ActorAccountID || h.version != "stand-fleet-v1" || a.Publication.Attempt < 1 || a.Publication.Attempt > 10 || !standDomainDigest(a.Publication.SnapshotSHA256) || h.op.Key != "model-admission/"+strconv.Itoa(a.Publication.Attempt) || saved.Request.RequestID != service.DevOperationID(domain.DevSeedPlan{Fingerprint: p.Fingerprint}, h.op.Key) {
		return 0, false, standSeedConflict()
	}
	parent, e := loadStandSeedOperationTx(ctx, tx, h.op.TargetID, pkey)
	if e != nil {
		return 0, false, e
	}
	var publication domain.StandSeedPublicationAttempt
	if e = json.Unmarshal(parent.Request.Body, &publication); e != nil {
		return 0, false, e
	}
	if parent.Request.RequestID != a.PublicationRequestID || parent.Request.RequestID != service.DevOperationID(domain.DevSeedPlan{Fingerprint: p.Fingerprint}, pkey) || publication != a.Publication {
		return 0, false, standSeedConflict()
	}
	if a.Publication.Attempt == 1 && a.Publication.PreviousFailedRunID != 0 || a.Publication.Attempt > 1 && a.Publication.PreviousFailedRunID <= 0 {
		return 0, false, standSeedConflict()
	}
	if a.Publication.PreviousFailedRunID > 0 {
		var failed bool
		if e = tx.QueryRow(ctx, `SELECT status='error' AND trigger='stand_seed' AND profile='cohort' AND cohort_version=$2 FROM ml_run WHERE id=$1 FOR SHARE`, a.Publication.PreviousFailedRunID, h.version).Scan(&failed); e != nil || !failed {
			return 0, false, standSeedConflict()
		}
		prior, e := loadStandSeedOperationTx(ctx, tx, h.op.TargetID, "model-admission/"+strconv.Itoa(a.Publication.Attempt-1))
		if e != nil {
			return 0, false, e
		}
		var receipt domain.StandSeedRunAdmissionReceipt
		if prior.State != "completed" || prior.Receipt == nil || json.Unmarshal(prior.Receipt.Payload, &receipt) != nil || receipt.RunID != a.Publication.PreviousFailedRunID || receipt.Admission.Publication.SnapshotSHA256 != a.Publication.SnapshotSHA256 {
			return 0, false, standSeedConflict()
		}
	}
	if saved.State == "completed" {
		if saved.Receipt == nil {
			return 0, false, standSeedConflict()
		}
		var receipt domain.StandSeedRunAdmissionReceipt
		if e = json.Unmarshal(saved.Receipt.Payload, &receipt); e != nil {
			return 0, false, e
		}
		expected := domain.StandSeedRunAdmissionReceipt{TargetID: h.op.TargetID, RequestID: h.op.Request.RequestID, Admission: a, RunID: receipt.RunID, CohortVersion: h.version}
		if receipt.RunID <= 0 || !reflect.DeepEqual(receipt, expected) {
			return 0, false, standSeedConflict()
		}
		if _, e = runAuthorityTx(ctx, tx, receipt.RunID); e != nil {
			return 0, false, e
		}
		return receipt.RunID, true, nil
	}
	return 0, false, nil
}
func (h *standSeedRunAdmissionHook) Record(ctx context.Context, tx pgx.Tx, id int64) error {
	raw, e := json.Marshal(domain.StandSeedRunAdmissionReceipt{TargetID: h.op.TargetID, RequestID: h.op.Request.RequestID, Admission: h.admission, RunID: id, CohortVersion: h.version})
	if e != nil {
		return e
	}
	return completeStandSeedOperationTx(ctx, tx, h.op, domain.StandSeedReceipt{ReceiptID: h.op.Request.RequestID, Payload: raw})
}
func standDomainDigest(v string) bool { return domain.ValidFileSHA256("sha256:" + v) }

// EnqueueStandSeed reuses the normal enqueue transaction with an atomic original
// journal→run mapping. No truncated identity or ml_run.trigger lookup is needed.
func (l *lease) EnqueueStandSeed(ctx context.Context, op domain.StandSeedOperation, version string) (int64, error) {
	if version != "stand-fleet-v1" {
		return 0, fmt.Errorf("stand publication requires aggregate1100")
	}
	return l.insertRunWithReceipt(ctx, "stand_seed", "cohort", &version, true, &standSeedRunAdmissionHook{op: op, version: version})
}

// StandSeedPublicationRunState reads a mapped original run under current authority.
func (r *Repository) StandSeedPublicationRunState(ctx context.Context, id int64) (string, error) {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return "", e
	}
	defer tx.Rollback(ctx)
	if e = standSeedRequireFullTx(ctx, tx, "runs.start"); e != nil {
		return "", e
	}
	var status string
	if e = tx.QueryRow(ctx, `SELECT status FROM ml_run WHERE id=$1 AND trigger='stand_seed' AND profile='cohort' AND cohort_version='stand-fleet-v1'`, id).Scan(&status); e != nil {
		return "", e
	}
	return status, tx.Commit(ctx)
}
