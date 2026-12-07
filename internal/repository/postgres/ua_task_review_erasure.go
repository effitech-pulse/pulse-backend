package postgres

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// uaEraseTaskReviewTx сохраняет порядок попыток и неперсональный исход: erasure
// проверяющего не превращает уже принятое решение обратно в pending.
func uaEraseTaskReviewTx(ctx context.Context, tx pgx.Tx, subject, batch int64) (int64, error) {
	tag, e := tx.Exec(ctx, `UPDATE ua_task_submission_resolution SET actor_id=NULL,reason=NULL WHERE ctid IN(SELECT r.ctid FROM ua_task_submission_resolution r JOIN ua_task_submission s USING(submission_id) WHERE (r.actor_id=$1 OR ((s.assignee_id=$1 OR s.submitted_by=$1)AND r.reason IS NOT NULL))LIMIT $2)`, subject, batch)
	if e != nil {
		return 0, e
	}
	changed := tag.RowsAffected()
	if changed == batch {
		return changed, nil
	}
	tag, e = tx.Exec(ctx, `UPDATE ua_task_submission SET submitted_by=CASE WHEN submitted_by=$1 THEN NULL ELSE submitted_by END,assignee_id=CASE WHEN assignee_id=$1 THEN NULL ELSE assignee_id END,snapshot=jsonb_build_object('status','completed','assignee',NULL,'title','Участник удалён','description','','completion',NULL,'links','[]'::jsonb,'wells','[]'::jsonb,'erased',true) WHERE ctid IN(SELECT s.ctid FROM ua_task_submission s WHERE (s.submitted_by=$1 OR s.assignee_id=$1 OR s.task_id IN(SELECT task_id FROM ua_erasure_task WHERE subject_id=$1))AND(s.submitted_by=$1 OR s.assignee_id=$1 OR NOT COALESCE((s.snapshot->>'erased')::boolean,false))LIMIT $2)`, subject, batch-changed)
	if e != nil {
		return changed, e
	}
	return changed + tag.RowsAffected(), nil
}
