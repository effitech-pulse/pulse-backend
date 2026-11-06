package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaOperatorReplayTx(ctx context.Context, tx pgx.Tx, action string, in, out any) (bool, error) {
	var previous string
	var fingerprint, receipt []byte
	e := tx.QueryRow(ctx, `SELECT action,fingerprint,receipt FROM ua_operator_command WHERE request_id=$1::uuid`, uaOperatorRequest(in)).Scan(&previous, &fingerprint, &receipt)
	if e == pgx.ErrNoRows {
		var used bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_admin_event WHERE request_id=$1::uuid)`, uaOperatorRequest(in)).Scan(&used); e != nil {
			return false, e
		}
		if used {
			return false, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
		}
		return false, nil
	}
	if e != nil {
		return false, e
	}
	raw, _ := json.Marshal(in)
	expected := sha256.Sum256(raw)
	if previous != action || !bytes.Equal(expected[:], fingerprint) {
		return false, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
	}
	if len(receipt) == 0 {
		return false, nil
	}
	return true, json.Unmarshal(receipt, out)
}
func uaOperatorRequest(in any) string {
	switch v := in.(type) {
	case domain.UAEraseSubjectInput:
		return v.RequestID
	case domain.UARestorePrepareInput:
		return v.RequestID
	case domain.UARestoreInput:
		return v.RequestID
	case domain.UARestoreOpenInput:
		return v.RequestID
	}
	return ""
}
func uaOperatorSaveTx(ctx context.Context, tx pgx.Tx, action string, in, out any, now time.Time) error {
	actor, _ := domain.UAOperator(ctx)
	raw, _ := json.Marshal(in)
	fp := sha256.Sum256(raw)
	receipt, _ := json.Marshal(out)
	_, e := tx.Exec(ctx, `INSERT INTO ua_operator_command(request_id,action,fingerprint,receipt,operator_id,recorded_at)VALUES($1::uuid,$2,$3,$4::jsonb,$5,$6)`, uaOperatorRequest(in), action, fp[:], receipt, actor, now)
	return e
}
func (r *Repository) PrepareUARestore(ctx context.Context, in domain.UARestorePrepareInput, now time.Time) (out domain.UARestoreReceipt, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	replay, e := uaOperatorReplayTx(ctx, tx, "restore_prepare", in, &out)
	if e != nil || replay {
		return out, e
	}
	generation, e := uaOperatorExpectedTx(ctx, tx, in.UAOperatorExpected)
	if e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_activation SET restore_ready=false,tasks=false,self_history=false,collection=false,manager_usage=false,product=false,feedback=false,generation=generation+1 WHERE id`); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_restore_checkpoint(id,restore_id,generation,policy_version,prepared_at)VALUES(true,$1::uuid,$2,$3,$4)ON CONFLICT(id)DO UPDATE SET restore_id=EXCLUDED.restore_id,generation=EXCLUDED.generation,policy_version=EXCLUDED.policy_version,ledger_sequence=0,ledger_digest='',proof_digest=NULL,reconcile_done=NULL,prepared_at=EXCLUDED.prepared_at`, in.RequestID, generation+1, in.ExpectedPolicy, now); e != nil {
		return out, e
	}
	out = domain.UARestoreReceipt{RequestID: in.RequestID, RestoreID: in.RequestID, Generation: generation + 1, RecordedAt: domain.UATimestamp(now)}
	if e = uaOperatorSaveTx(ctx, tx, "restore_prepare", in, out, now); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// ReadUALedgerCheckpoint returns independently applied evidence after validating
// the current maintenance authority; no DB locks survive the call.
func (r *Repository) ReadUALedgerCheckpoint(ctx context.Context) (out domain.UALedgerWatermark, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	e = tx.QueryRow(ctx, `SELECT ledger_watermark,ledger_digest FROM ua_activation WHERE id`).Scan(&out.Sequence, &out.Digest)
	return out, e
}

func uaRestoreFrameTx(ctx context.Context, tx pgx.Tx, in domain.UARestoreInput) (domain.UARestoreReceipt, error) {
	out := domain.UARestoreReceipt{RequestID: in.RequestID, RestoreID: in.RestoreID}
	generation, e := uaOperatorExpectedTx(ctx, tx, in.UAOperatorExpected)
	if e != nil {
		return out, e
	}
	var known domain.UALedgerWatermark
	if e = tx.QueryRow(ctx, `SELECT ledger_watermark,ledger_digest FROM ua_activation WHERE id`).Scan(&known.Sequence, &known.Digest); e != nil {
		return out, e
	}
	if in.ExpectedLedger.Sequence < known.Sequence || in.ExpectedLedger.Sequence == known.Sequence && in.ExpectedLedger.Digest != known.Digest {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	var restore, policy string
	var prepared time.Time
	var ready, gates bool
	e = tx.QueryRow(ctx, `SELECT c.restore_id::text,c.policy_version,c.prepared_at,c.ledger_sequence,c.ledger_digest,a.restore_ready,a.tasks OR a.self_history OR a.collection OR a.manager_usage OR a.product OR a.feedback FROM ua_restore_checkpoint c JOIN ua_activation a ON a.id=c.id WHERE c.id AND c.generation=$1 FOR UPDATE OF c`, generation).Scan(&restore, &policy, &prepared, &out.Applied.Sequence, &out.Applied.Digest, &ready, &gates)
	if e != nil || restore != in.RestoreID || policy != in.ExpectedPolicy || ready || gates {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	out.Generation = generation
	out.RecordedAt = domain.UATimestamp(prepared)
	return out, nil
}
func (r *Repository) ValidateUARestore(ctx context.Context, in domain.UARestoreInput) (out domain.UARestoreProgress, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	replay, e := uaOperatorReplayTx(ctx, tx, "restore_reconcile", in, &out)
	if e != nil {
		return out, e
	}
	if replay {
		out.Replay = true
		return out, nil
	}
	out.UARestoreReceipt, e = uaRestoreFrameTx(ctx, tx, in)
	if e != nil {
		return out, e
	}
	if terminal, done, err := uaRestoreTerminalTx(ctx, tx, in.ExpectedLedger); err != nil {
		return out, err
	} else if done {
		return terminal, nil
	}

	return out, nil
}

func uaRestoreTerminalTx(ctx context.Context, tx pgx.Tx, expected domain.UALedgerWatermark) (domain.UARestoreProgress, bool, error) {
	var raw []byte
	if e := tx.QueryRow(ctx, `SELECT reconcile_done FROM ua_restore_checkpoint WHERE id`).Scan(&raw); e != nil {
		return domain.UARestoreProgress{}, false, e
	}
	var terminal domain.UARestoreProgress
	if len(raw) > 0 && json.Unmarshal(raw, &terminal) == nil && terminal.Applied == expected {
		terminal.Replay = true
		return terminal, true, nil
	}
	return terminal, false, nil
}

func (r *Repository) ReconcileUARestore(ctx context.Context, in domain.UARestoreInput, now time.Time) (out domain.UARestoreProgress, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	// Serialize before replay without rejecting an exact receipt's older generation.
	if _, e = tx.Exec(ctx, `SELECT id FROM ua_activation WHERE id FOR UPDATE`); e != nil {
		return out, e
	}
	replay, e := uaOperatorReplayTx(ctx, tx, "restore_reconcile", in, &out)
	if e != nil || replay {
		return out, e
	}
	out.UARestoreReceipt, e = uaRestoreFrameTx(ctx, tx, in)
	if e != nil {
		return out, e
	}
	// Another explicitly requested batch may have completed while this request waited.
	if terminal, done, err := uaRestoreTerminalTx(ctx, tx, in.ExpectedLedger); err != nil {
		return out, err
	} else if done {
		return terminal, nil
	}
	if _, e = uaSweepTx(ctx, tx, now, 1000); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_restore_checkpoint SET ledger_sequence=$1,ledger_digest=$2,proof_digest=NULL,reconcile_done=CASE WHEN ledger_sequence=$1 AND ledger_digest=$2 THEN reconcile_done ELSE NULL END WHERE id`, in.ExpectedLedger.Sequence, in.ExpectedLedger.Digest); e != nil {
		return out, e
	}
	out.Applied = in.ExpectedLedger
	if out.Remaining, e = uaRemainingTTLTx(ctx, tx, now); e != nil {
		return out, e
	}
	if out.Remaining == 0 {
		raw, _ := json.Marshal(out)
		if _, e = tx.Exec(ctx, `UPDATE ua_restore_checkpoint SET reconcile_done=$1::jsonb WHERE id AND reconcile_done IS NULL`, raw); e != nil {
			return out, e
		}
	}
	if e = uaOperatorSaveTx(ctx, tx, "restore_reconcile", in, out, now); e != nil {
		return out, e
	}
	if e = tx.Commit(ctx); e != nil {
		return out, e
	}
	r.uaPruneExpiredGaps(now)
	return out, nil
}
func uaRemainingTTLTx(ctx context.Context, tx pgx.Tx, now time.Time) (int64, error) {
	var remaining int64
	cutoff := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
	for _, step := range uaRetentionDeletes {
		var count int64
		query := `WITH bounds AS(SELECT $1::timestamptz cutoff,$2::bigint batch,$3::timestamptz now)SELECT count(*)FROM ` + step.table + ` t,bounds WHERE ` + step.predicate
		if e := tx.QueryRow(ctx, query, cutoff, 1000, now).Scan(&count); e != nil {
			return 0, e
		}
		remaining += count
	}
	for _, step := range uaOriginTables {
		var count int64
		if e := tx.QueryRow(ctx, `SELECT count(*)FROM `+step.table+` WHERE ua_origin IS NOT NULL AND(ua_origin_forget(ua_origin,$1,0)OR EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=`+step.actor+`))`, cutoff).Scan(&count); e != nil {
			return 0, e
		}
		remaining += count
	}
	var pending int64
	if e := tx.QueryRow(ctx, `SELECT count(*)FROM ua_erasure_work WHERE completed_at IS NULL`).Scan(&pending); e != nil {
		return 0, e
	}
	return remaining + pending, nil
}
func uaRestoreProof(out domain.UARestoreReceipt) string {
	raw, _ := json.Marshal(out)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}
func (r *Repository) VerifyUARestore(ctx context.Context, in domain.UARestoreInput, now time.Time) (out domain.UARestoreProof, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	replay, e := uaOperatorReplayTx(ctx, tx, "verify", in, &out)
	if e != nil || replay {
		return out, e
	}
	out.UARestoreReceipt, e = uaRestoreFrameTx(ctx, tx, in)
	if e != nil {
		return out, e
	}
	if out.Applied != in.ExpectedLedger {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	if out.Remaining, e = uaRemainingTTLTx(ctx, tx, now); e != nil {
		return out, e
	}
	if out.Remaining != 0 {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	// Request UUID does not affect a proof; the checkpoint binds all other persisted facts.
	proofReceipt := out.UARestoreReceipt
	proofReceipt.RequestID = ""
	out.Digest = uaRestoreProof(proofReceipt)
	if _, e = tx.Exec(ctx, `UPDATE ua_restore_checkpoint SET proof_digest=$1 WHERE id`, out.Digest); e != nil {
		return out, e
	}
	if e = uaOperatorSaveTx(ctx, tx, "verify", in, out, now); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func (r *Repository) OpenUARestore(ctx context.Context, in domain.UARestoreOpenInput, now time.Time) (out domain.UARestoreReceipt, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	replay, e := uaOperatorReplayTx(ctx, tx, "restore_open", in, &out)
	if e != nil || replay {
		return out, e
	}
	out, e = uaRestoreFrameTx(ctx, tx, in.UARestoreInput)
	if e != nil {
		return out, e
	}
	if out.Applied != in.ExpectedLedger {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	var proof *string
	if e = tx.QueryRow(ctx, `SELECT proof_digest FROM ua_restore_checkpoint WHERE id`).Scan(&proof); e != nil {
		return out, e
	}
	bound := out
	bound.RequestID = ""
	if proof == nil || *proof != in.VerifyDigest || *proof != uaRestoreProof(bound) {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	remaining, e := uaRemainingTTLTx(ctx, tx, now)
	if e != nil {
		return out, e
	}
	if remaining != 0 {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_activation SET restore_ready=true,ledger_watermark=$1,ledger_digest=$2,generation=generation+1 WHERE id AND NOT(tasks OR self_history OR collection OR manager_usage OR product OR feedback)`, in.ExpectedLedger.Sequence, in.ExpectedLedger.Digest); e != nil {
		return out, e
	}
	out.Generation++
	out.Ready = true
	out.RecordedAt = domain.UATimestamp(now)
	if e = uaOperatorSaveTx(ctx, tx, "restore_open", in, out, now); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
