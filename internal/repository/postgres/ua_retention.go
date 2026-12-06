package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// Fixed SQL identifiers below belong to the maintenance implementation; only values are parameters.
// Child rows are removed first so cascades never hide an unbounded batch.
var uaRetentionDeletes = []struct{ table, predicate string }{
	{"ua_intent_delivery", `EXISTS(SELECT 1 FROM ua_intent i WHERE(i.subject_id,i.intent_id)=(t.subject_id,t.intent_id)AND i.accepted_at<$1)`},
	{"ua_intent", `accepted_at<$1 AND NOT EXISTS(SELECT 1 FROM ua_intent_delivery d WHERE(d.subject_id,d.intent_id)=(t.subject_id,t.intent_id))`},
	{"ua_outcome", `recorded_at<$1`},
	{"ua_eligibility_day", `day<($1::timestamptz AT TIME ZONE 'UTC')::date`},
	{"ua_coverage_day", `day<($1::timestamptz AT TIME ZONE 'UTC')::date`},
	{"ua_ingest_day", `day<($1::timestamptz AT TIME ZONE 'UTC')::date`},
	{"ua_ingest_rate", `minute_start<$3::timestamptz-interval '1 minute'`},
	{"ua_capture_outbox", `recorded_at<$1 OR origin_accepted_at<$1`},
	{"ua_source_fact", `source_recorded_at<$1`},
	{"employee_work_event", `occurred_at<$1 OR recorded_at<$1`},
	{"ua_collector_state", `heartbeat_at<$1`},
	{"ua_feedback_close", `closed_at<$3::timestamptz-interval '180 days' OR EXISTS(SELECT 1 FROM ua_feedback f WHERE f.feedback_id=t.feedback_id AND f.recorded_at<$3::timestamptz-interval '180 days')`},
	{"ua_feedback", `recorded_at<$3::timestamptz-interval '180 days' AND NOT EXISTS(SELECT 1 FROM ua_feedback_close c WHERE c.feedback_id=t.feedback_id)`},
	{"ua_task_submission_resolution", `EXISTS(SELECT 1 FROM ua_task_submission s JOIN ua_task x ON x.task_id=s.task_id WHERE s.submission_id=t.submission_id AND x.terminal_at<$3::timestamptz-interval '365 days')`},
	{"ua_task_submission", `EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.terminal_at<$3::timestamptz-interval '365 days') AND NOT EXISTS(SELECT 1 FROM ua_task_submission_resolution r WHERE r.submission_id=t.submission_id)`},
	{"ua_task_well", `EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.terminal_at<$3::timestamptz-interval '365 days')`},
	{"ua_task_result_link", `EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.terminal_at<$3::timestamptz-interval '365 days')`},
	{"ua_task_command", `EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.terminal_at<$3::timestamptz-interval '365 days')`},
	{"ua_task_event", `EXISTS(SELECT 1 FROM ua_task x WHERE x.task_id=t.task_id AND x.terminal_at<$3::timestamptz-interval '365 days')`},
	{"ua_task", `terminal_at<$3::timestamptz-interval '365 days' AND NOT EXISTS(SELECT 1 FROM ua_task_event e WHERE e.task_id=t.task_id)AND NOT EXISTS(SELECT 1 FROM ua_task_command c WHERE c.task_id=t.task_id)AND NOT EXISTS(SELECT 1 FROM ua_task_result_link l WHERE l.task_id=t.task_id)AND NOT EXISTS(SELECT 1 FROM ua_task_well w WHERE w.task_id=t.task_id)AND NOT EXISTS(SELECT 1 FROM ua_task_submission s WHERE s.task_id=t.task_id)`},
}

func (r *Repository) SweepUA(ctx context.Context, now time.Time, batchSize int) (out domain.UASweepProgress, err error) {
	if batchSize < 1 || batchSize > 1000 || now.IsZero() {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if _, ok := domain.UAOperator(ctx); !ok {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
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
	out, e = uaSweepTx(ctx, tx, now, batchSize)
	if e != nil {
		return out, e
	}
	if e = tx.Commit(ctx); e != nil {
		return out, e
	}
	r.uaPruneExpiredGaps(now)
	return out, nil
}

// uaSweepTx shares the bounded maintenance batch with restore receipt atomicity.
// Its caller validates current operator authority and owns commit/rollback.
func uaSweepTx(ctx context.Context, tx pgx.Tx, now time.Time, batchSize int) (out domain.UASweepProgress, err error) {
	var e error
	if _, e = tx.Exec(ctx, `SET LOCAL pulse.ua_maintenance=on`); e != nil {
		return out, e
	}
	var locked bool
	if e = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(74019328,7)`).Scan(&locked); e != nil {
		return out, e
	}
	if !locked {
		return out, domain.UAErrorf(domain.Duplicate, "maintenance_busy")
	}
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return out, e
	}
	cutoff := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
	// Work is processed only after independent ledger durability was acknowledged.
	var subject int64
	e = tx.QueryRow(ctx, `SELECT subject_id FROM ua_erasure_work WHERE ledger_sequence>0 AND completed_at IS NULL ORDER BY requested_at,subject_id LIMIT 1 FOR UPDATE`).Scan(&subject)
	if e != nil && e != pgx.ErrNoRows {
		return out, e
	}
	if e == nil {
		n, e := uaEraseBatchTx(ctx, tx, subject, now, int64(batchSize))
		if e != nil {
			return out, e
		}
		out.Changed += n
		if n == 0 {
			if _, e = tx.Exec(ctx, `UPDATE ua_erasure_work SET completed_at=$2 WHERE subject_id=$1`, subject, now); e != nil {
				return out, e
			}
		}
	}
	if out.Changed < int64(batchSize) {
		n, e := uaDeviationRetentionTx(ctx, tx, now, int64(batchSize)-out.Changed)
		if e != nil {
			return out, e
		}
		out.Changed += n
	}
	for _, step := range uaRetentionDeletes {
		remaining := int64(batchSize) - out.Changed
		if remaining == 0 {
			break
		}
		// Use all three typed arguments in every statement, including predicates that only need one.
		sql := fmt.Sprintf(`WITH bounds AS(SELECT $1::timestamptz cutoff,$2::bigint batch,$3::timestamptz now)DELETE FROM %s t WHERE ctid IN(SELECT t.ctid FROM %s t,bounds WHERE %s LIMIT $2)`, step.table, step.table, step.predicate)
		tag, e := tx.Exec(ctx, sql, cutoff, remaining, now.UTC())
		if e != nil {
			return out, e
		}
		out.Changed += tag.RowsAffected()
	}
	if out.Changed < int64(batchSize) {
		n, e := uaClearExpiredOriginsTx(ctx, tx, cutoff, int64(batchSize)-out.Changed)
		if e != nil {
			return out, e
		}
		out.Changed += n
	}
	out.More = out.Changed == int64(batchSize)
	if !out.More {
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_erasure_work WHERE ledger_sequence>0 AND completed_at IS NULL)`).Scan(&out.More); e != nil {
			return out, e
		}
	}
	if e = tx.QueryRow(ctx, `SELECT count(*)FROM ua_erasure_work WHERE ledger_sequence=0`).Scan(&out.PendingLedger); e != nil {
		return out, e
	}
	return out, nil
}

func (r *Repository) uaPruneExpiredGaps(now time.Time) {
	cutoff := time.Date(now.UTC().Year(), now.UTC().Month(), now.UTC().Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
	// Prune only expired process-local gap state; retained conservative flags are never healed.
	r.uaCapture.mu.Lock()
	defer r.uaCapture.mu.Unlock()
	day := cutoff.Format("2006-01-02")
	for k := range r.uaCapture.degraded {
		if k < day {
			delete(r.uaCapture.degraded, k)
		}
	}
	for k := range r.uaCapture.eligibilityGaps {
		if k < day {
			delete(r.uaCapture.eligibilityGaps, k)
		}
	}
	for k := range r.uaCapture.originGaps {
		if k.Day < day {
			delete(r.uaCapture.originGaps, k)
		}
	}
}

// CountUAMaintenance is an operator-only dry-run; it never returns user content.
func (r *Repository) CountUAMaintenance(ctx context.Context, now time.Time) (int64, error) {
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return 0, e
	}
	defer tx.Rollback(ctx)
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return 0, e
	}
	return uaRemainingTTLTx(ctx, tx, now)
}
