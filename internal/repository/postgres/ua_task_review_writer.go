package postgres

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaTrackSubmissionTx(ctx context.Context, tx pgx.Tx, before, next domain.UATask, action, reason string, actor int64, now time.Time) error {
	if next.Visibility != "managed" {
		return nil
	}
	if action == "reopen" {
		_, e := tx.Exec(ctx, `INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,task_revision,reason)SELECT s.submission_id,'withdrawn',$2,$3,$4,$5 FROM ua_task_submission s WHERE s.task_id=$1 AND NOT EXISTS(SELECT 1 FROM ua_task_submission_resolution r WHERE r.submission_id=s.submission_id)`, next.ID, actor, now, next.Revision, reason)
		return e
	}
	if action != "complete" || before.Status == "completed" {
		return nil
	}
	snapshot, e := taskSubmissionSnapshotTx(ctx, tx, next)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO ua_task_submission(task_id,attempt_no,attempt_number,completion_revision,submitted_at,submitted_by,assignee_id,snapshot)
 SELECT $1,COALESCE((SELECT max(attempt_no) FROM ua_task_submission WHERE task_id=$1),0)+1,
 CASE WHEN (SELECT count(*) FROM ua_task_event WHERE task_id=$1)=$2 AND NOT EXISTS(SELECT 1 FROM ua_task_event WHERE task_id=$1 AND COALESCE((after_state->>'erased')::boolean,false)) THEN (SELECT count(*) FROM ua_task_event WHERE task_id=$1 AND action='complete') ELSE NULL END,
 $2,$3,$4,$5,$6::jsonb`, next.ID, next.Revision, now, actor, next.AssigneeID, snapshot)
	return e
}

func (r *Repository) ReviewTask(ctx context.Context, s domain.UAScope, id int64, in domain.UATaskReviewCommand) (out domain.UATaskReviewResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	if id <= 0 || in.SubmissionID <= 0 || in.ExpectedRevision <= 0 || (in.Verdict != "accepted" && in.Verdict != "returned") {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	reason := ""
	if in.Reason != nil {
		reason = strings.TrimSpace(*in.Reason)
	}
	if in.Verdict == "returned" && (!domain.UATaskText(reason, 1, 1000) || reason == "") || in.Verdict == "accepted" && in.Reason != nil {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	ids, e := r.uaLockTaskParticipants(ctx, tx, s, id, nil)
	if e != nil {
		return out, e
	}
	// Read immutable provenance before sorted participant locks; a replay may refer
	// to an earlier assignee after a later reassignment.
	var frozenSubject *int64
	if e = tx.QueryRow(ctx, `SELECT assignee_id FROM ua_task_submission WHERE submission_id=$1 AND task_id=$2`, in.SubmissionID, id).Scan(&frozenSubject); e != nil {
		if e == pgx.ErrNoRows {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		return out, e
	}
	if frozenSubject != nil {
		ids = append(ids, *frozenSubject)
	}
	v, e := r.uaTaskFrame(ctx, tx, s, ids, true)
	if e != nil {
		return out, e
	}
	if e = lockDeviationTaskCase(ctx, tx, id); e != nil {
		return out, e
	}
	if e = lockModelTaskState(ctx, tx, id); e != nil {
		return out, e
	}
	t, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id, true)
	if e != nil {
		return out, e
	}
	actor := *s.Principal.AccountID
	var submittedBy, frozenAssignee *int64
	if e = tx.QueryRow(ctx, `SELECT submitted_by,assignee_id FROM ua_task_submission WHERE submission_id=$1 AND task_id=$2`, in.SubmissionID, id).Scan(&submittedBy, &frozenAssignee); e != nil {
		if e == pgx.ErrNoRows {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		return out, e
	}
	if submittedBy == nil || frozenAssignee == nil || actor == *submittedBy || actor == *frozenAssignee {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if e = uaRequireGrantTx(ctx, tx, s, v.Authorization, *frozenAssignee, domain.UATasksEmployeeManage); e != nil {
		return out, e
	}

	if !uaContainsID(ids, t.AssigneeID) {
		return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	if t.Visibility != "managed" || t.AssigneeID == actor {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if e = uaRequireGrantTx(ctx, tx, s, v.Authorization, t.AssigneeID, domain.UATasksEmployeeManage); e != nil {
		return out, e
	}
	if e = uaCommandLock(ctx, tx, actor, in.RequestID); e != nil {
		return out, e
	}
	fp := uaTaskFingerprint("review", id, in)
	receipt, replay, e := uaTaskReplay(ctx, tx, actor, in.RequestID, fp)
	if e != nil {
		return out, e
	}
	if !replay {
		if t.Revision != in.ExpectedRevision {
			return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
		}
		var valid bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_task_submission s WHERE s.submission_id=$1 AND s.task_id=$2 AND s.assignee_id=$3 AND NOT EXISTS(SELECT 1 FROM ua_task_submission_resolution r WHERE r.submission_id=s.submission_id))`, in.SubmissionID, id, t.AssigneeID).Scan(&valid); e != nil {
			return out, e
		}
		if !valid || t.Status != "completed" {
			return out, domain.UAErrorf(domain.Duplicate, "submission_conflict")
		}
		if in.Verdict == "returned" {
			modelReviews, e := r.modelSubmissionReturnTx(ctx, tx, v.Authorization, in.SubmissionID, id, true)
			if e != nil {
				return out, e
			}
			cmd := domain.UATaskCommand{Action: "reopen", DueDate: t.DueDate, Reason: reason}
			if e = r.deviationCommandTx(ctx, tx, s, v.Authorization, t, cmd); e != nil {
				return out, e
			}
			if t.SourceKind == domain.TaskSourceModelAlert {
				var conflict bool
				if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_task WHERE task_id<>$1 AND source_kind='model_alert' AND app_scope=$2 AND cohort_version=$3 AND source_cohort_version=$4 AND well_id=$5 AND status IN('assigned','in_progress') AND assignee_id IS NOT NULL)`, t.ID, t.AppScope, t.CohortVersion, t.SourceCohortVersion, t.WellID).Scan(&conflict); e != nil {
					return out, e
				}
				if conflict {
					return out, domain.UAErrorf(domain.Duplicate, "active_model_task_exists")
				}
			}
			a, e := r.uaTaskActions(ctx, tx, s, v.Authorization, t)
			if e != nil {
				return out, e
			}
			change, e := domain.TransitionUATask(t, cmd, a, uaNow(s))
			if e != nil {
				return out, e
			}
			if e = r.syncModelTaskReviewTx(ctx, tx, t, cmd, actor, uaNow(s)); e != nil {
				return out, e
			}
			next := change.Task
			if _, e = tx.Exec(ctx, `UPDATE ua_task SET revision=$2,status=$3,started_at=NULL,terminal_at=NULL,completion_kind=NULL,completion_note=NULL,completion_conclusion=NULL,updated_at=$4 WHERE task_id=$1`, id, next.Revision, next.Status, uaNow(s)); e != nil {
				return out, e
			}
			if next.SourceKind == domain.TaskSourceModelAlert {
				if _, e = tx.Exec(ctx, `UPDATE ua_model_task_state SET open_task_id=$5 WHERE app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND well_id=$4`, next.AppScope, next.CohortVersion, next.SourceCohortVersion, next.WellID, next.ID); e != nil {
					return out, e
				}
			}
			if e = reopenModelSubmissionTx(ctx, tx, t, modelReviews, actor, in.RequestID, reason, uaNow(s)); e != nil {
				return out, e
			}
			if e = uaSaveTaskEvent(ctx, tx, actor, "reopen", reason, &t, next, uaNow(s)); e != nil {
				return out, e
			}
			t = next
		}
		if _, e = tx.Exec(ctx, `INSERT INTO ua_task_submission_resolution(submission_id,kind,actor_id,recorded_at,reason,task_revision,request_id)VALUES($1,$2,$3,$4,NULLIF($5,''),$6,$7::uuid)`, in.SubmissionID, in.Verdict, actor, uaNow(s), reason, t.Revision, in.RequestID); e != nil {
			return out, e
		}
		action := "review_accept"
		if in.Verdict == "returned" {
			action = "review_return"
		}
		receipt, e = r.uaSaveTaskReceipt(ctx, tx, actor, in.RequestID, action, t, true, fp, uaNow(s))
		if e != nil {
			return out, e
		}
	}
	if e = r.uaProjectTask(ctx, tx, s, v.Authorization, &t); e != nil {
		return out, e
	}
	submission, e := r.uaReadSubmissionTx(ctx, tx, s, v.Authorization, in.SubmissionID)
	if e != nil {
		return out, e
	}
	return domain.UATaskReviewResult{Receipt: receipt, Task: t, Submission: submission, Replay: replay}, tx.Commit(ctx)
}
