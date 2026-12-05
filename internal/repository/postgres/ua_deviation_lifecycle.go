package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Related metadata is purged in explicit bounded steps; expert observations have
// no automatic age limit. An authored observation is removed on subject erasure.
func uaDeviationEraseTx(ctx context.Context, tx pgx.Tx, subject, remaining int64) (int64, error) {
	var observations, contexts bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('telemetry_observation')IS NOT NULL,to_regclass('deviation_context')IS NOT NULL`).Scan(&observations, &contexts); e != nil {
		return 0, e
	}
	steps := []struct{ table, predicate string }{}
	if observations {
		steps = append(steps, struct{ table, predicate string }{"ua_deviation_observation", `EXISTS(SELECT 1 FROM telemetry_observation o WHERE o.observation_id=t.observation_id AND o.author_id=$1)`}, struct{ table, predicate string }{"telemetry_observation", `author_id=$1 AND NOT EXISTS(SELECT 1 FROM ua_deviation_observation l WHERE l.observation_id=t.observation_id)`})
	}
	if contexts {
		steps = append(steps, struct{ table, predicate string }{"deviation_context", `actor_id=$1`})
	}
	changed := int64(0)
	for _, step := range steps {
		if changed == remaining {
			break
		}
		query := fmt.Sprintf(`DELETE FROM %s t WHERE ctid IN(SELECT t.ctid FROM %s t WHERE %s LIMIT $2)`, step.table, step.table, step.predicate)
		tag, e := tx.Exec(ctx, query, subject, remaining-changed)
		if e != nil {
			return changed, e
		}
		changed += tag.RowsAffected()
	}
	return changed, nil
}
func uaDeviationRetentionTx(ctx context.Context, tx pgx.Tx, now time.Time, remaining int64) (int64, error) {
	if remaining <= 0 {
		return 0, nil
	}
	var observations, contexts bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('ua_deviation_observation')IS NOT NULL,to_regclass('deviation_context')IS NOT NULL`).Scan(&observations, &contexts); e != nil {
		return 0, e
	}
	changed := int64(0)
	if observations {
		// Match existing UA terminal-task retention and prevent hidden unbounded cascades.
		tag, e := tx.Exec(ctx, `DELETE FROM ua_deviation_observation WHERE ctid IN(SELECT l.ctid FROM ua_deviation_observation l JOIN ua_task t ON t.task_id=l.task_id WHERE t.terminal_at<$1::timestamptz-interval '365 days' LIMIT $2)`, now, remaining)
		if e != nil {
			return changed, e
		}
		changed += tag.RowsAffected()
	}
	if contexts && changed < remaining {
		tag, e := tx.Exec(ctx, `DELETE FROM deviation_context WHERE ctid IN(SELECT ctid FROM deviation_context WHERE expires_at<=$1 LIMIT $2)`, now, remaining-changed)
		if e != nil {
			return changed, e
		}
		changed += tag.RowsAffected()
	}
	return changed, nil
}

// Only case → task is needed for scrubbing: it never reads pair/source data.
func uaLockDeviationErasureCasesTx(ctx context.Context, tx pgx.Tx, taskIDs []int64) error {
	if len(taskIDs) == 0 {
		return nil
	}
	var ready bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('ua_deviation_task')IS NOT NULL`).Scan(&ready); e != nil {
		return e
	}
	if !ready {
		return nil
	}
	_, e := tx.Exec(ctx, `SELECT 1 FROM ua_deviation_case c JOIN ua_deviation_task d USING(app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id) WHERE d.task_id=ANY($1::bigint[]) ORDER BY c.app_scope,c.cohort_version,c.well_id,c.measurement_field_id,c.setpoint_field_id FOR UPDATE OF c`, taskIDs)
	return e
}
