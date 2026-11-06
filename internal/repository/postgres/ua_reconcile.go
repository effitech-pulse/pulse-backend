package postgres

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

const uaRecoverSources = `WITH sources AS (
 SELECT 'manual_check'::text source_kind,id::text source_key,0::bigint revision,'checks.submit_period'::text action,'committed'::text kind,source_recorded_at recorded_at,actor_account_id,ua_origin FROM manual_check WHERE actor_kind='personal' AND ua_origin IS NOT NULL
 UNION ALL SELECT 'well_event',well_id::text,revision,CASE kind WHEN 'archive' THEN 'well_card.archive' WHEN 'restore' THEN 'well_card.restore' ELSE 'well_card.save_metadata' END,CASE WHEN before_state::jsonb-'revision'=after_state::jsonb-'revision' THEN 'no_op' ELSE 'committed' END,source_recorded_at,actor_account_id,ua_origin FROM well_event WHERE actor_kind='personal' AND ua_origin IS NOT NULL
 UNION ALL SELECT 'review_event',kind||':'||target_id,revision,CASE kind WHEN 'alert' THEN 'reviews.save_alert' WHEN 'file_check' THEN 'reviews.save_file' ELSE 'reviews.save_check' END,CASE WHEN comment='' AND before_state::jsonb-'revision'-'updated_at'=after_state::jsonb-'revision'-'updated_at' THEN 'no_op' ELSE 'committed' END,source_recorded_at,actor_account_id,ua_origin FROM review_event WHERE actor_kind='personal' AND ua_origin IS NOT NULL
 UNION ALL SELECT 'passport_receipt',id::text,0,'equipment_passport.commit',CASE WHEN (payload->>'changed_count')::int=0 THEN 'no_op' ELSE 'committed' END,recorded_at,owner_id,ua_origin FROM equipment_passport_receipt WHERE ua_origin IS NOT NULL
 UNION ALL SELECT 'task_command',actor_id::text||':'||request_id::text,applied_revision,'ua_tasks.'||action,CASE WHEN changed THEN 'committed' ELSE 'no_op' END,recorded_at,actor_id,ua_origin FROM ua_task_command WHERE ua_origin IS NOT NULL
 UNION ALL SELECT 'file_job',id,0,'checks.submit_file','waiting',created_at,actor_account_id,ua_origin FROM file_job WHERE ua_actor_kind='personal' AND ua_origin IS NOT NULL
 UNION ALL SELECT 'file_job',id,0,'checks.submit_file',CASE WHEN state='succeeded' THEN 'committed' WHEN state IN('cancelled','expired','revoked') THEN 'cancelled' ELSE 'error' END,finished_at,actor_account_id,ua_origin FROM file_job WHERE ua_actor_kind='personal' AND ua_origin IS NOT NULL AND finished_at IS NOT NULL AND state IN('succeeded','failed','cancelled','expired','revoked')
 ) SELECT source_kind,source_key,revision,action,kind,recorded_at,actor_account_id,ua_origin FROM sources s
 WHERE recorded_at>=$1 AND recorded_at<=$2 AND recorded_at>=(SELECT cutoff_at FROM ua_activation WHERE id)
 AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=s.actor_account_id)
 AND NOT EXISTS(SELECT 1 FROM ua_capture_outbox o WHERE o.source_identity=s.source_kind||':'||s.source_key||':'||s.revision::text||':'||s.kind)
 AND NOT EXISTS(SELECT 1 FROM ua_outcome o WHERE o.source_identity=s.source_kind||':'||s.source_key||':'||s.revision::text||':'||s.kind)
 ORDER BY recorded_at,source_kind,source_key,revision LIMIT $3`

func (r *Repository) ReconcileUASources(ctx context.Context, limit int) (out domain.UAReconcileProgress, err error) {
	if limit < 1 || limit > 100 {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return out, e
	}
	if e = r.uaLedgerGuardTx(ctx, tx); e != nil {
		return out, e
	}
	now := r.uaClock()
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
	var enabled bool
	if e = tx.QueryRow(ctx, `SELECT collection AND policy_approved AND restore_ready FROM ua_activation WHERE id`).Scan(&enabled); e != nil {
		return out, e
	}
	if !enabled {
		return out, tx.Commit(ctx)
	}
	rows, e := tx.Query(ctx, uaRecoverSources, cutoff, now, limit)
	if e != nil {
		return out, e
	}
	var recovered []domain.UASourceCapture
	for rows.Next() {
		var v domain.UASourceCapture
		var raw []byte
		var actor int64
		if e = rows.Scan(&v.SourceKind, &v.SourceKey, &v.Revision, &v.Action, &v.Kind, &v.RecordedAt, &actor, &raw); e != nil {
			rows.Close()
			return out, e
		}
		v.ActorAccountID = &actor
		v.ActorKind = "personal"
		v.Origin = uaReadOrigin(raw, &actor, v.Action)
		recovered = append(recovered, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	for _, v := range recovered {
		if e = r.captureUAOutcomeTx(ctx, tx, v); e != nil {
			return out, e
		}
		out.Recovered++
	}
	claimed, e := tx.Query(ctx, `UPDATE ua_capture_outbox SET status='leased',lease_until=$1+interval '30 seconds',attempt_count=attempt_count+1 WHERE id IN(SELECT id FROM ua_capture_outbox WHERE next_attempt_at<=$1 AND(status='pending' OR status='leased' AND lease_until<=$1)ORDER BY id FOR UPDATE SKIP LOCKED LIMIT $2) RETURNING id,source_identity,action,outcome_kind,outcome_code,recorded_at,intent_id::text,subject_id,cohort_id,origin_accepted_at,attempt_count,app_scope,cohort_version,source_actor_id,policy_version`, now, limit)
	if e != nil {
		return out, e
	}
	type item struct {
		id                              int64
		identity                        string
		action                          domain.UAActionID
		kind                            domain.UAOutcomeKind
		code                            *string
		at                              time.Time
		intent                          *string
		subject                         *int64
		cohort                          *string
		accepted                        *time.Time
		attempt                         int
		appScope, cohortVersion, policy string
		sourceActor                     *int64
	}
	var items []item
	for claimed.Next() {
		var v item
		if e = claimed.Scan(&v.id, &v.identity, &v.action, &v.kind, &v.code, &v.at, &v.intent, &v.subject, &v.cohort, &v.accepted, &v.attempt, &v.appScope, &v.cohortVersion, &v.sourceActor, &v.policy); e != nil {
			claimed.Close()
			return out, e
		}
		items = append(items, v)
	}
	e = claimed.Err()
	claimed.Close()
	if e != nil {
		return out, e
	}
	for _, v := range items {
		out.Claimed++
		var erased bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1 OR subject_id=$2)`, v.subject, v.sourceActor).Scan(&erased); e != nil {
			return out, e
		}
		if erased {
			if _, e = tx.Exec(ctx, `DELETE FROM ua_capture_outbox WHERE id=$1`, v.id); e != nil {
				return out, e
			}
			out.Expired++
			continue
		}
		if v.at.Before(cutoff) {
			if _, e = tx.Exec(ctx, `UPDATE ua_capture_outbox SET status='expired',lease_until=NULL,subject_id=NULL,cohort_id=NULL,intent_id=NULL,origin_accepted_at=NULL WHERE id=$1`, v.id); e != nil {
				return out, e
			}
			out.Expired++
			continue
		}
		if v.accepted == nil || v.accepted.Before(cutoff) {
			v.subject = nil
			v.cohort = nil
			v.intent = nil
			v.kind = domain.UAUnknown
		}
		feature, e := domain.UAActionFeature(v.action, domain.UAUse)
		if e != nil {
			return out, e
		}
		if _, e = tx.Exec(ctx, `SAVEPOINT ua_project_item`); e != nil {
			return out, e
		}
		_, e = tx.Exec(ctx, `INSERT INTO ua_outcome(source_identity,action,intent_id,subject_id,cohort_id,feature,kind,code,recorded_at,recorded_day,app_scope,cohort_version,source_actor_id)VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10::date,$11,$12,$13)ON CONFLICT(source_identity,action,kind)DO NOTHING`, v.identity, v.action, v.intent, v.subject, v.cohort, feature, v.kind, v.code, v.at, v.at.UTC().Format("2006-01-02"), v.appScope, v.cohortVersion, v.sourceActor)
		if e != nil {
			r.uaDegrade(v.at, false)
			if v.cohort != nil {
				r.uaDegradeOrigin(v.at, &domain.UAOutcomeOrigin{CohortID: *v.cohort, PolicyVersion: v.policy, AppScope: v.appScope, CohortVersion: v.cohortVersion}, false, false)
			}
			if _, e = tx.Exec(ctx, `ROLLBACK TO SAVEPOINT ua_project_item`); e != nil {
				return out, e
			}
			delay := []time.Duration{time.Second, 5 * time.Second, 30 * time.Second, 120 * time.Second, 600 * time.Second}[min(v.attempt-1, 4)]
			if _, e = tx.Exec(ctx, `UPDATE ua_capture_outbox SET status='pending',lease_until=NULL,next_attempt_at=$2 WHERE id=$1`, v.id, now.Add(delay)); e != nil {
				return out, e
			}
			if _, e = tx.Exec(ctx, `RELEASE SAVEPOINT ua_project_item`); e != nil {
				return out, e
			}
			continue
		}
		if v.subject != nil && v.kind != domain.UAWaiting {
			if _, e = tx.Exec(ctx, `UPDATE ua_intent SET disposition='resolved' WHERE subject_id=$1 AND intent_id=$2 AND accepted_at>=$3`, v.subject, v.intent, cutoff); e != nil {
				return out, e
			}
		}
		if _, e = tx.Exec(ctx, `UPDATE ua_capture_outbox SET status='processed',lease_until=NULL WHERE id=$1`, v.id); e != nil {
			return out, e
		}
		if _, e = tx.Exec(ctx, `RELEASE SAVEPOINT ua_project_item`); e != nil {
			return out, e
		}
		out.Projected++
	}
	if e = r.uaPersistDegradedTx(ctx, tx); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
