package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// uaReadSubmissionTx раскрывает только frozen ссылки после действующих проверок source ACL.
func (r *Repository) uaReadSubmissionTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, id int64) (out domain.UATaskSubmission, err error) {
	q := sqlBuilder.Select("s.submission_id", "s.task_id", "s.completion_revision", "s.attempt_number", "s.submitted_at", "s.submitted_by", "s.assignee_id", "s.snapshot", "x.kind", "x.recorded_at", "x.actor_id", "x.reason", "t.assignee_id", "t.status", "t.creator_id").From("ua_task_submission s").Join("ua_task t ON t.task_id=s.task_id").LeftJoin("ua_task_submission_resolution x ON x.submission_id=s.submission_id").Where(sq.Eq{"s.submission_id": id}).Where(uaTaskPredicate(a, s, "t"))
	raw, args, e := build(q)
	if e != nil {
		return out, e
	}
	var at time.Time
	var author, assignee *int64
	var currentAssignee *int64
	var snapshot []byte
	var kind, reason *string
	var resolved *time.Time
	var reviewer *int64
	var status string
	var creator *int64
	e = tx.QueryRow(ctx, raw, args...).Scan(&out.SubmissionID, &out.TaskID, &out.CompletionRevision, &out.AttemptNumber, &at, &author, &assignee, &snapshot, &kind, &resolved, &reviewer, &reason, &currentAssignee, &status, &creator)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return out, e
	}
	out.SubmittedAt = domain.UATimestamp(at)
	out.State = "pending"
	var saved domain.UATaskHistoryState
	if e = json.Unmarshal(snapshot, &saved); e != nil {
		return out, e
	}
	canReadText := true
	historicalIDs := make([]int64, 0, len(saved.Wells))
	for _, well := range saved.Wells {
		historicalIDs = append(historicalIDs, well.WellID)
	}
	if len(historicalIDs) == 0 && saved.WellID != nil {
		historicalIDs = append(historicalIDs, *saved.WellID)
	}
	if len(historicalIDs) > 0 {
		if a.Require("wells.read") != nil {
			canReadText = false
		} else {
			visible := sqlBuilder.Select("count(*)").From("well w").Where(sq.Eq{"w.id": historicalIDs}).Where(visibleWellPredicate(a, "w"))
			if s.AppScope == "cohort" {
				visible = visible.Where(sq.Eq{"w.id": s.WellIDs})
			}
			raw, args, e := build(visible)
			if e != nil {
				return out, e
			}
			var count int
			if e = tx.QueryRow(ctx, raw, args...).Scan(&count); e != nil {
				return out, e
			}
			canReadText = count == len(historicalIDs)
		}
	}
	out.Completion = saved.Completion
	out.Links = []domain.UAResultLink{}
	for _, link := range saved.Links {
		v, e := r.redactUALinkTx(ctx, tx, s, out.TaskID, link.LinkID)
		if e != nil {
			return out, e
		}
		out.Links = append(out.Links, v)
	}
	task := domain.UATask{ID: out.TaskID}
	if creator != nil {
		task.CreatorID = *creator
	}
	if currentAssignee != nil {
		task.AssigneeID = *currentAssignee
	}
	if author != nil {
		out.SubmittedBy, e = r.uaHistoryEmployee(ctx, tx, s, a, *author, task)
		if e != nil {
			return out, e
		}
	}
	if assignee != nil {
		out.Assignee, e = r.uaHistoryEmployee(ctx, tx, s, a, *assignee, task)
		if e != nil {
			return out, e
		}
	}
	if kind != nil {
		out.State = *kind
		out.Resolution = &domain.UATaskSubmissionResolution{Kind: *kind, RecordedAt: domain.UATimestamp(*resolved), Reason: reason}
		if reviewer != nil {
			out.Resolution.Actor, e = r.uaHistoryEmployee(ctx, tx, s, a, *reviewer, task)
			if e != nil {
				return out, e
			}
		}
	}
	if assignee != nil && *s.Principal.AccountID != *assignee {
		// Historical text follows the historical subject grant, never a new assignee's grant.
		if e = uaRequireGrantTx(ctx, tx, s, a, *assignee, domain.UAWorkEmployeeRead); e != nil {
			var ue *domain.UAError
			if !errors.As(e, &ue) {
				return out, e
			}
			out.Completion = nil
			out.Links = []domain.UAResultLink{}
			out.SubmittedBy = nil
			out.Assignee = nil
			if out.Resolution != nil {
				out.Resolution.Reason = nil
				out.Resolution.Actor = nil
			}
		}
	}
	if kind == nil && status == "completed" && currentAssignee != nil && assignee != nil && author != nil && *currentAssignee == *assignee && *s.Principal.AccountID != *assignee && *s.Principal.AccountID != *author {
		if e = uaRequireGrantTx(ctx, tx, s, a, *assignee, domain.UATasksEmployeeManage); e == nil {
			out.Actions = domain.UATaskSubmissionActions{Accept: true, Return: true}
			var blocked bool
			if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_task t JOIN ua_task o ON o.task_id<>t.task_id AND o.source_kind='model_alert' AND o.app_scope=t.app_scope AND o.cohort_version=t.cohort_version AND o.source_cohort_version=t.source_cohort_version AND o.well_id=t.well_id AND o.status IN('assigned','in_progress') AND o.assignee_id IS NOT NULL WHERE t.task_id=$1 AND t.source_kind='model_alert') OR EXISTS(SELECT 1 FROM ua_deviation_task d JOIN ua_deviation_case c USING(app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id) WHERE d.task_id=$1 AND c.open_task_id IS NOT NULL AND c.open_task_id<>$1)`, out.TaskID).Scan(&blocked); e != nil {
				return out, e
			}
			out.Actions.Return = !blocked
			if out.Actions.Return {
				if _, e = r.modelSubmissionReturnTx(ctx, tx, a, id, out.TaskID, false); e != nil {
					var ue *domain.UAError
					var de *domain.Error
					if !errors.As(e, &ue) && !errors.As(e, &de) {
						return out, e
					}
					out.Actions.Return = false
				}
			}
		} else {
			var ue *domain.UAError
			if !errors.As(e, &ue) {
				return out, e
			}
		}
	}

	if !canReadText {
		out.Completion = nil
		if out.Resolution != nil {
			out.Resolution.Reason = nil
		}
	}
	return out, nil
}

func (r *Repository) uaProjectTaskReviewTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, t *domain.UATask) error {
	t.ResultReview = domain.UATaskResultReview{}
	if t.Visibility != "managed" {
		return nil
	}
	if e := tx.QueryRow(ctx, `SELECT max(s.submission_id),max(s.submission_id) FILTER(WHERE x.submission_id IS NULL) FROM ua_task_submission s LEFT JOIN ua_task_submission_resolution x ON x.submission_id=s.submission_id WHERE s.task_id=$1`, t.ID).Scan(&t.ResultReview.LatestSubmissionID, &t.ResultReview.PendingSubmissionID); e != nil {
		return e
	}
	if t.ResultReview.PendingSubmissionID != nil && t.Status == "completed" && t.AssigneeID != *s.Principal.AccountID {
		var author, assignee *int64
		if e := tx.QueryRow(ctx, `SELECT submitted_by,assignee_id FROM ua_task_submission WHERE submission_id=$1`, *t.ResultReview.PendingSubmissionID).Scan(&author, &assignee); e != nil {
			return e
		}
		if author != nil && assignee != nil && *author != *s.Principal.AccountID && *assignee == t.AssigneeID {
			e := uaRequireGrantTx(ctx, tx, s, a, *assignee, domain.UATasksEmployeeManage)
			if e == nil {
				t.ResultReview.CanReview = true
			} else {
				var ue *domain.UAError
				if !errors.As(e, &ue) {
					return e
				}
			}
		}
	}
	return nil
}
