package postgres

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

var uaOriginTables = []struct{ table, actor string }{
	{"manual_check", "actor_account_id"}, {"review_event", "actor_account_id"}, {"well_event", "actor_account_id"}, {"equipment_passport_receipt", "owner_id"}, {"file_job", "actor_account_id"}, {"ua_task_command", "actor_id"},
}

func uaClearExpiredOriginsTx(ctx context.Context, tx pgx.Tx, cutoff time.Time, remaining int64) (int64, error) {
	return uaClearOriginsTx(ctx, tx, cutoff, 0, remaining)
}
func uaClearOriginsTx(ctx context.Context, tx pgx.Tx, cutoff time.Time, subject, remaining int64) (int64, error) {
	changed := int64(0)
	for _, t := range uaOriginTables {
		if changed >= remaining {
			break
		}
		query := fmt.Sprintf(`UPDATE %s SET ua_origin=NULL WHERE ctid IN(SELECT ctid FROM %s WHERE ua_origin IS NOT NULL AND(ua_origin_forget(ua_origin,$1,$2)OR($2>0 AND %s=$2)OR EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=%s))LIMIT $3)`, t.table, t.table, t.actor, t.actor)
		tag, e := tx.Exec(ctx, query, cutoff, subject, remaining-changed)
		if e != nil {
			return changed, e
		}
		changed += tag.RowsAffected()
	}
	return changed, nil
}
