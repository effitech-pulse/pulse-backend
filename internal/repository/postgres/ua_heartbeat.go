package postgres

import (
	"context"
	"errors"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"
)

// Dedicated connection holds leadership across heartbeats; xact/data locks never wait on a graph lock.
func (r *Repository) WithUALeader(ctx context.Context, work func(context.Context) error) error {
	conn, e := r.pool.Acquire(ctx)
	if e != nil {
		return e
	}
	defer conn.Release()
	var locked bool
	if e = conn.QueryRow(ctx, `SELECT pg_try_advisory_lock(hashtextextended($1,0))`, "ua-maintenance:"+r.uaCapture.appScope+":"+r.uaCapture.cohortVersion).Scan(&locked); e != nil {
		return e
	}
	if !locked {
		return nil
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		_, _ = conn.Exec(cleanup, `SELECT pg_advisory_unlock(hashtextextended($1,0))`, "ua-maintenance:"+r.uaCapture.appScope+":"+r.uaCapture.cohortVersion)
	}()
	return work(ctx)
}
func (r *Repository) UAMaintenanceTick(ctx context.Context) error {
	return r.uaCollectorTick(ctx, true)
}
func (r *Repository) UACaptureHeartbeat(ctx context.Context) error {
	return r.uaCollectorTick(ctx, false)
}
func (r *Repository) uaCollectorTick(ctx context.Context, eligibility bool) (err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	app, role := r.uaCapture.appScope, r.uaCapture.producerRole
	defer func() { err = uaStoreError(err) }()
	now := r.uaClock()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		r.uaDegrade(now, true)
		return e
	}
	defer tx.Rollback(ctx)
	if e = r.uaLedgerGuardTx(ctx, tx); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return e
	}
	versions, e := r.standSeedProducerVersionsTx(ctx, tx)
	if e != nil {
		return e
	}
	if eligibility {
		if e = r.uaEligibilitySnapshotTx(ctx, tx, now); e != nil {
			r.uaCapture.mu.Lock()
			r.uaCapture.eligibilityGaps[now.Format("2006-01-02")] = true
			r.uaCapture.mu.Unlock()
			r.uaDegrade(now, false)
			return e
		}
	}
	for _, version := range versions {
		if e = r.uaCollectorContextTickTx(ctx, tx, app, version, role, now, eligibility); e != nil {
			return e
		}
	}
	if e = r.uaPersistDegradedTx(ctx, tx); e != nil {
		return e
	}

	return tx.Commit(ctx)
}

func (r *Repository) uaCollectorContextTickTx(ctx context.Context, tx pgx.Tx, app, cohort, role string, now time.Time, eligibility bool) error {
	enrolled, e := list[struct {
		ID int64 `json:"subject_id"`
	}](ctx, tx, sqlBuilder.Select("e.subject_id").From("ua_enrollment e").Where(sq.Eq{"e.app_scope": app, "e.cohort_version": cohort}).Where(r.uaEnrollmentContextPredicate("e")))
	if e != nil {
		return e
	}
	actorIDs := []int64{}
	for _, a := range enrolled {
		actorIDs = append(actorIDs, a.ID)
	}
	var process string
	var previous time.Time
	e = tx.QueryRow(ctx, `SELECT process_id,heartbeat_at FROM ua_collector_state WHERE app_scope=$1 AND cohort_version=$2 AND producer_role=$3 FOR UPDATE`, app, cohort, role).Scan(&process, &previous)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return e
	}
	restart := errors.Is(e, pgx.ErrNoRows) || process != r.uaCapture.processID
	gap := now.Sub(previous) > 120*time.Second

	if eligibility {
		var stale *time.Time
		if e = tx.QueryRow(ctx, `SELECT min(heartbeat_at)FROM ua_collector_state WHERE app_scope=$1 AND cohort_version=$2 AND heartbeat_at<$3 AND(producer_role<>'file_worker' OR $4)`, app, cohort, now.Add(-120*time.Second), r.uaCapture.sources.FileChecks).Scan(&stale); e != nil {
			return e
		}
		if stale != nil {
			if previous.IsZero() || stale.Before(previous) {
				previous = *stale
			}
			gap = true
		}
	}
	if restart || gap {
		from := previous.UTC()
		if previous.IsZero() || from.After(now) {
			from = now
		}
		cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
		if from.Before(cutoff) {
			from = cutoff
		}
		if _, e = tx.Exec(ctx, `INSERT INTO ua_coverage_day(day,cohort_id,policy_version,catalog_version,gate_complete,collector_complete,eligibility_complete,degraded,read_gap,eligibility_gap,heartbeat_at)SELECT d::date,e.cohort_id,a.policy_version,a.catalog_version,false,false,false,true,true,true,$3 FROM generate_series($1::date,$2::date,interval '1 day')d CROSS JOIN(SELECT DISTINCT cohort_id FROM ua_enrollment WHERE app_scope=$4 AND cohort_version=$5 AND subject_id=ANY($6::bigint[]))e CROSS JOIN ua_activation a WHERE a.id ON CONFLICT(day,cohort_id)DO UPDATE SET collector_complete=false,eligibility_complete=false,degraded=true,read_gap=true,eligibility_gap=true,heartbeat_at=EXCLUDED.heartbeat_at`, from.Format("2006-01-02"), now.Format("2006-01-02"), now, app, cohort, actorIDs); e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_coverage_day SET heartbeat_at=$1 WHERE day=$2::date AND cohort_id IN(SELECT cohort_id FROM ua_enrollment WHERE app_scope=$3 AND cohort_version=$4 AND subject_id=ANY($5::bigint[]))`, now, now.Format("2006-01-02"), app, cohort, actorIDs); e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_collector_state(app_scope,cohort_version,producer_role,process_id,heartbeat_at)VALUES($1,$2,$3,$4,$5)ON CONFLICT(app_scope,cohort_version,producer_role)DO UPDATE SET process_id=EXCLUDED.process_id,heartbeat_at=EXCLUDED.heartbeat_at`, app, cohort, role, r.uaCapture.processID, now); e != nil {
		return e
	}
	return nil
}
