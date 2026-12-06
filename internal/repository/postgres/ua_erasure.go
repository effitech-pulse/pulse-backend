package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaOperatorExpectedTx(ctx context.Context, tx pgx.Tx, in domain.UAOperatorExpected) (int64, error) {
	var generation int64
	var policy string
	if e := tx.QueryRow(ctx, `SELECT generation,policy_version FROM ua_activation WHERE id FOR UPDATE`).Scan(&generation, &policy); e != nil {
		return 0, e
	}
	if generation != in.ExpectedGeneration || policy != in.ExpectedPolicy {
		return 0, domain.UAErrorf(domain.Duplicate, "stale_revision")
	}
	return generation, nil
}
func (r *Repository) BeginUAErase(ctx context.Context, in domain.UAEraseSubjectInput, now time.Time) (out domain.UAEraseReceipt, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = lockAccessGraph(ctx, tx); e != nil {
		return out, e
	}
	actor, _ := domain.UAOperator(ctx)
	if e = lockAccessUsers(ctx, tx, []int64{actor, in.SubjectID}); e != nil {
		return out, e
	}
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	replay, e := uaOperatorReplayTx(ctx, tx, "erase", in, &out)
	if e != nil {
		return out, e
	}
	if replay {
		out.Replay = true
		return out, nil
	}
	var subject int64
	var original string
	var saved []byte
	encoded, _ := json.Marshal(in)
	fingerprint := sha256.Sum256(encoded)
	e = tx.QueryRow(ctx, `SELECT subject_id,request_id::text,fingerprint FROM ua_erasure_work WHERE subject_id=$1 OR request_id=$2::uuid`, in.SubjectID, in.RequestID).Scan(&subject, &original, &saved)
	if e == nil {
		if subject != in.SubjectID || original != in.RequestID || !bytes.Equal(saved, fingerprint[:]) {
			return out, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
		}
		e = tx.QueryRow(ctx, `SELECT generation FROM ua_activation WHERE id`).Scan(&out.Generation)
		out.RequestID = in.RequestID
		return out, e
	}
	if e != pgx.ErrNoRows {
		return out, e
	}
	generation, e := uaOperatorExpectedTx(ctx, tx, in.UAOperatorExpected)
	if e != nil {
		return out, e
	}
	if in.SubjectID == actor {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	var exists bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM auth_user WHERE id=$1)`, in.SubjectID).Scan(&exists); e != nil {
		return out, e
	}
	if !exists {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark)VALUES($1,$2,$2,0)ON CONFLICT(subject_id)DO NOTHING`, in.SubjectID, now); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_erasure_work(subject_id,request_id,requested_at,fingerprint)VALUES($1,$2::uuid,$3,$4)`, in.SubjectID, in.RequestID, now, fingerprint[:]); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1`, in.SubjectID); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_enrollment SET enabled_to=GREATEST(enabled_from,$2)WHERE subject_id=$1 AND(enabled_to IS NULL OR enabled_to>$2)`, in.SubjectID, now); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_employee_grant SET revoked_at=$2,revision=revision+1 WHERE(viewer_id=$1 OR subject_id=$1)AND revoked_at IS NULL`, in.SubjectID, now); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_activation SET generation=generation+1 WHERE id`); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_coverage_day SET erasure_revision=erasure_revision+1 WHERE day>=($1::timestamptz AT TIME ZONE 'UTC')::date-90`, now); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_operator_command(request_id,action,fingerprint,receipt,operator_id,recorded_at)VALUES($1::uuid,'erase',$2,NULL,$3,$4)`, in.RequestID, fingerprint[:], actor, now); e != nil {
		return out, e
	}
	out = domain.UAEraseReceipt{RequestID: in.RequestID, Generation: generation + 1}
	return out, tx.Commit(ctx)
}

// ApplyUADeletion replays independently durable entries even into a pre-erasure backup.
func (r *Repository) ApplyUADeletion(ctx context.Context, entry domain.UADeletionEntry, w domain.UALedgerWatermark, now time.Time) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = lockAccessGraph(ctx, tx); e != nil {
		return e
	}
	actor, _ := domain.UAOperator(ctx)
	if e = lockAccessUsers(ctx, tx, []int64{actor, entry.SubjectID}); e != nil {
		return e
	}
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_subject_erasure(subject_id,requested_at,effective_at,applied_watermark)VALUES($1,$2,$3,$4)ON CONFLICT(subject_id)DO UPDATE SET applied_watermark=GREATEST(ua_subject_erasure.applied_watermark,EXCLUDED.applied_watermark)`, entry.SubjectID, entry.RequestedAt, now, w.Sequence); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_erasure_work(subject_id,request_id,requested_at,ledger_sequence,ledger_digest)VALUES($1,$2::uuid,$3,$4,$5)ON CONFLICT(subject_id)DO UPDATE SET ledger_sequence=EXCLUDED.ledger_sequence,ledger_digest=EXCLUDED.ledger_digest`, entry.SubjectID, entry.RequestID, entry.RequestedAt, w.Sequence, w.Digest); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_erasure_task(subject_id,task_id)SELECT $1,t.task_id FROM ua_task t WHERE t.visibility='managed' AND(t.creator_id=$1 OR t.assignee_id=$1 OR EXISTS(SELECT 1 FROM ua_task_event e WHERE e.task_id=t.task_id AND(e.actor_id=$1 OR e.before_state->'assignee'->>'account_id'=$1::text OR e.after_state->'assignee'->>'account_id'=$1::text))OR EXISTS(SELECT 1 FROM ua_task_result_link l WHERE l.task_id=t.task_id AND l.actor_account_id=$1)OR EXISTS(SELECT 1 FROM ua_task_submission s WHERE s.task_id=t.task_id AND(s.submitted_by=$1 OR s.assignee_id=$1)))ON CONFLICT DO NOTHING`, entry.SubjectID); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1 AND EXISTS(SELECT 1 FROM ua_erasure_work WHERE subject_id=$1 AND completed_at IS NULL)`, entry.SubjectID); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

var uaErasureDeletes = []struct{ table, predicate string }{
	{"ua_intent_delivery", `subject_id=$1`}, {"ua_intent", `subject_id=$1 AND NOT EXISTS(SELECT 1 FROM ua_intent_delivery d WHERE d.subject_id=$1)`},
	{"ua_outcome", `subject_id=$1 OR source_actor_id=$1`}, {"ua_capture_outbox", `subject_id=$1 OR source_actor_id=$1`},
	{"ua_eligibility_day", `subject_id=$1`}, {"ua_source_fact", `actor_account_id=$1`},
	{"employee_work_event", `actor_account_id=$1`},
	{"ua_feedback_close", `actor_id=$1 OR EXISTS(SELECT 1 FROM ua_feedback f WHERE f.feedback_id=t.feedback_id AND f.actor_id=$1)`},
	{"ua_feedback", `actor_id=$1 AND NOT EXISTS(SELECT 1 FROM ua_feedback_close c WHERE c.feedback_id=t.feedback_id)`},
	{"ua_policy_notice", `subject_id=$1`}, {"ua_employee_grant", `viewer_id=$1 OR subject_id=$1`}, {"ua_enrollment", `subject_id=$1`},
	{"ua_ingest_day", `subject_id=$1`}, {"ua_ingest_rate", `subject_id=$1`},
	{"ua_task_well", `EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.visibility='personal' AND(x.creator_id=$1 OR x.assignee_id=$1))`},
	{"ua_task_result_link", `actor_account_id=$1 OR EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.visibility='personal' AND(x.creator_id=$1 OR x.assignee_id=$1))`},
	{"ua_task_command", `actor_id=$1 OR EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.visibility='personal' AND(x.creator_id=$1 OR x.assignee_id=$1))`},
	{"ua_task_event", `EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.visibility='personal' AND(x.creator_id=$1 OR x.assignee_id=$1))`},
	{"ua_task", `visibility='personal' AND(creator_id=$1 OR assignee_id=$1)AND NOT EXISTS(SELECT 1 FROM ua_task_event e WHERE e.task_id=t.task_id)AND NOT EXISTS(SELECT 1 FROM ua_task_command c WHERE c.task_id=t.task_id)AND NOT EXISTS(SELECT 1 FROM ua_task_result_link l WHERE l.task_id=t.task_id)AND NOT EXISTS(SELECT 1 FROM ua_task_well w WHERE w.task_id=t.task_id)`},
	{"ua_admin_event", `viewer_id=$1 OR subject_id=$1 OR operator_id=$1`},
}

func uaEraseBatchTx(ctx context.Context, tx pgx.Tx, subject int64, now time.Time, batch int64) (int64, error) {
	changed, e := uaEraseTaskReviewTx(ctx, tx, subject, batch)
	if e != nil || changed == batch {
		return changed, e
	}
	n, e := uaDeviationEraseTx(ctx, tx, subject, batch-changed)
	changed += n
	if e != nil {
		return changed, e
	}
	if changed == batch {
		return changed, nil
	}
	if tag, e := tx.Exec(ctx, `UPDATE ua_model_task_state SET open_task_id=NULL WHERE ctid IN(SELECT s.ctid FROM ua_model_task_state s JOIN ua_task t ON t.task_id=s.open_task_id WHERE t.assignee_id=$1 ORDER BY s.app_scope,s.cohort_version,s.source_cohort_version,s.well_id LIMIT $2 FOR UPDATE OF s)`, subject, batch-changed); e != nil {
		return changed, e
	} else {
		changed += tag.RowsAffected()
		if changed == batch {
			return changed, nil
		}
	}
	for _, step := range uaErasureDeletes {
		if changed == batch {
			return changed, nil
		}
		query := fmt.Sprintf(`DELETE FROM %s t WHERE ctid IN(SELECT t.ctid FROM %s t WHERE %s LIMIT $2)`, step.table, step.table, step.predicate)
		tag, e := tx.Exec(ctx, query, subject, batch-changed)
		if e != nil {
			return changed, e
		}
		changed += tag.RowsAffected()
	}
	if changed == batch {
		return changed, nil
	}
	// All authored/subject-containing snapshots lose free text when provenance is inseparable.
	tag, e := tx.Exec(ctx, `UPDATE ua_task_event e SET actor_kind=CASE WHEN actor_id=$1 THEN 'unknown' ELSE actor_kind END,actor_id=CASE WHEN actor_id=$1 THEN NULL ELSE actor_id END,reason=NULL,before_state=CASE WHEN before_state IS NULL THEN NULL ELSE jsonb_build_object('status',before_state->'status','due_date',before_state->'due_date','assignee',NULL,'title','Участник удалён','description','','well_id',NULL,'wells','[]'::jsonb,'wells_unavailable',true,'completion',NULL,'links','[]'::jsonb,'erased',true)END,after_state=jsonb_build_object('status',after_state->'status','due_date',after_state->'due_date','assignee',NULL,'title','Участник удалён','description','','well_id',NULL,'wells','[]'::jsonb,'wells_unavailable',true,'completion',NULL,'links','[]'::jsonb,'erased',true)WHERE ctid IN(SELECT ctid FROM ua_task_event WHERE task_id IN(SELECT task_id FROM ua_erasure_task WHERE subject_id=$1)AND(actor_id=$1 OR NOT COALESCE((after_state->>'erased')::boolean,false))LIMIT $2)`, subject, batch-changed)
	if e != nil {
		return changed, e
	}
	changed += tag.RowsAffected()
	if changed == batch {
		return changed, nil
	}
	// Freeze this bounded target set, then acquire its deviation cases before
	// UPDATE obtains task tuple locks. Maintenance never locks source/pair afterward.
	candidates, e := list[struct{ ID int64 }](ctx, tx, sqlBuilder.Select("task_id AS id").From("ua_task").Where(sq.Eq{"visibility": "managed"}).Where(sq.Expr("task_id IN(SELECT task_id FROM ua_erasure_task WHERE subject_id=?)", subject)).Where(sq.Or{sq.Eq{"creator_id": subject}, sq.Eq{"assignee_id": subject}, sq.NotEq{"title": "Участник удалён"}, sq.NotEq{"description": ""}, sq.NotEq{"completion_note": nil}}).OrderBy("task_id").Limit(uint64(batch-changed)))
	if e != nil {
		return changed, e
	}
	ids := make([]int64, len(candidates))
	for i, task := range candidates {
		ids[i] = task.ID
	}
	if e = uaLockDeviationErasureCasesTx(ctx, tx, ids); e != nil {
		return changed, e
	}
	tag, e = tx.Exec(ctx, `UPDATE ua_task SET creator_id=CASE WHEN creator_id=$1 THEN NULL ELSE creator_id END,assignee_id=CASE WHEN assignee_id=$1 THEN NULL ELSE assignee_id END,title='Участник удалён',description='',completion_note=NULL,completion_conclusion=NULL WHERE task_id=ANY($2::bigint[])`, subject, ids)
	if e != nil {
		return changed, e
	}
	changed += tag.RowsAffected()
	if changed == batch {
		return changed, nil
	}
	cutoff := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
	n, e = uaClearOriginsTx(ctx, tx, cutoff, subject, batch-changed)
	if e != nil {
		return changed, e
	}
	changed += n
	if changed == 0 {
		tag, e := tx.Exec(ctx, `DELETE FROM ua_erasure_task WHERE ctid IN(SELECT ctid FROM ua_erasure_task WHERE subject_id=$1 LIMIT $2)`, subject, batch)
		if e != nil {
			return changed, e
		}
		changed += tag.RowsAffected()
	}
	return changed, e
}
func (r *Repository) RecordUAErase(ctx context.Context, in domain.UAEraseSubjectInput, out domain.UAEraseReceipt, now time.Time) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return e
	}
	raw, _ := json.Marshal(in)
	fingerprint := sha256.Sum256(raw)
	receipt, _ := json.Marshal(out)
	actor, _ := domain.UAOperator(ctx)
	_, e = tx.Exec(ctx, `INSERT INTO ua_operator_command(request_id,action,fingerprint,receipt,operator_id,recorded_at)VALUES($1::uuid,'erase',$2,$3::jsonb,$4,$5)ON CONFLICT(request_id)DO UPDATE SET receipt=EXCLUDED.receipt WHERE ua_operator_command.action='erase'AND ua_operator_command.fingerprint=EXCLUDED.fingerprint`, in.RequestID, fingerprint[:], receipt, actor, now)
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_admin_event(request_id,action,fingerprint,subject_id,revision,operator_id,recorded_at)VALUES($1::uuid,'erase',$2,$3,$4,$5,$6)ON CONFLICT(request_id)DO NOTHING`, in.RequestID, fingerprint[:], in.SubjectID, out.Generation, actor, now); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

// AdvanceUALedger is called with the independent ledger pinned; it never opens restore gates.
func (r *Repository) AdvanceUALedger(ctx context.Context, w domain.UALedgerWatermark) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return e
	}
	var pending bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_erasure_work WHERE ledger_sequence=0)`).Scan(&pending); e != nil {
		return e
	}
	if pending {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	updated, e := tx.Exec(ctx, `UPDATE ua_activation SET ledger_watermark=$1,ledger_digest=$2 WHERE id AND (ledger_watermark<$1 OR ledger_watermark=$1 AND ledger_digest=$2)`, w.Sequence, w.Digest)
	if e != nil {
		return e
	}
	if updated.RowsAffected() != 1 {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return tx.Commit(ctx)
}
