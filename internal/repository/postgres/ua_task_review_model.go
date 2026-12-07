package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// modelSubmissionCase фиксирует точную версию человеческого рассмотрения,
// закрытого исполнителем при сдаче. ML verdict/risk сюда не входят.
type modelSubmissionCase struct {
	AlertID  int64  `json:"alert_id"`
	Revision int64  `json:"revision"`
	ClosedBy *int64 `json:"closed_by"`
}
type modelSubmissionSnapshot struct {
	domain.UATaskHistoryState
	ModelCases []modelSubmissionCase `json:"model_cases,omitempty"`
}
type modelSubmissionReview struct {
	Pin   modelSubmissionCase
	State domain.ReviewState
}

func modelSubmissionReviewsTx(ctx context.Context, tx pgx.Tx, task int64, lock bool) ([]modelSubmissionReview, error) {
	q := sqlBuilder.Select("m.alert_id", "c.revision", "c.state", "e.actor_account_id").From("ua_model_task_alert m").Join("case_review c ON c.kind='alert' AND c.alert_id=m.alert_id").LeftJoin("review_event e ON e.kind=c.kind AND e.target_id=c.target_id AND e.revision=c.revision").Where(sq.Eq{"m.task_id": task}).OrderBy("m.alert_id")
	if lock {
		q = q.Suffix("FOR UPDATE OF c")
	}
	raw, args, e := build(q)
	if e != nil {
		return nil, e
	}
	rows, e := tx.Query(ctx, raw, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	out := []modelSubmissionReview{}
	for rows.Next() {
		var v modelSubmissionReview
		var state []byte
		if e = rows.Scan(&v.Pin.AlertID, &v.Pin.Revision, &state, &v.Pin.ClosedBy); e != nil {
			return nil, e
		}
		if e = json.Unmarshal(state, &v.State); e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

func taskSubmissionSnapshotTx(ctx context.Context, tx pgx.Tx, t domain.UATask) ([]byte, error) {
	snapshot := modelSubmissionSnapshot{UATaskHistoryState: domain.UATaskSnapshot(t)}
	if t.SourceKind == domain.TaskSourceModelAlert {
		reviews, e := modelSubmissionReviewsTx(ctx, tx, t.ID, false)
		if e != nil {
			return nil, e
		}
		for _, v := range reviews {
			snapshot.ModelCases = append(snapshot.ModelCases, v.Pin)
		}
	}
	return json.Marshal(snapshot)
}

// modelSubmissionReturnTx проверяет текущие полномочия обеих сторон и exact
// версии до записи. lock=false используется только для вычисления actions.
func (r *Repository) modelSubmissionReturnTx(ctx context.Context, tx pgx.Tx, a domain.AuthorizationSnapshot, submission, task int64, lock bool) ([]modelSubmissionReview, error) {
	var source domain.TaskSourceKind
	var well, assignee *int64
	var raw []byte
	if e := tx.QueryRow(ctx, `SELECT t.source_kind,t.well_id,t.assignee_id,u.snapshot FROM ua_task t JOIN ua_task_submission u ON u.task_id=t.task_id WHERE t.task_id=$1 AND u.submission_id=$2`, task, submission).Scan(&source, &well, &assignee, &raw); e != nil {
		return nil, e
	}
	if source != domain.TaskSourceModelAlert {
		return nil, nil
	}
	conflict := func() error { return domain.UAErrorf(domain.Duplicate, "review_conflict") }
	if well == nil || assignee == nil {
		return nil, conflict()
	}
	if a.Require("alerts.review") != nil {
		return nil, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	w, e := requireScopedWellTx(ctx, tx, "alerts.review", *well)
	if e != nil {
		return nil, e
	}
	owner, e := authorization(ctx, tx, *assignee)
	if e != nil {
		return nil, e
	}
	if !owner.Active || owner.Require(domain.UATasksSelf, "wells.read", "alerts.read", "alerts.review") != nil || !owner.AllowsWell(w) {
		return nil, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	var snapshot modelSubmissionSnapshot
	if e = json.Unmarshal(raw, &snapshot); e != nil {
		return nil, e
	}
	current, e := modelSubmissionReviewsTx(ctx, tx, task, lock)
	if e != nil {
		return nil, e
	}
	var linked int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM ua_model_task_alert WHERE task_id=$1`, task).Scan(&linked); e != nil {
		return nil, e
	}
	if linked == 0 || len(current) != linked || len(snapshot.ModelCases) != linked {
		return nil, conflict()
	}
	for i, v := range current {
		pin := snapshot.ModelCases[i]
		if v.Pin.AlertID != pin.AlertID || v.Pin.Revision != pin.Revision || v.State.Revision != pin.Revision || v.State.Status != "closed" || pin.ClosedBy == nil || *pin.ClosedBy != *assignee || v.Pin.ClosedBy == nil || *v.Pin.ClosedBy != *pin.ClosedBy {
			return nil, conflict()
		}
	}
	return current, nil
}

func reopenModelSubmissionTx(ctx context.Context, tx pgx.Tx, t domain.UATask, reviews []modelSubmissionReview, actor int64, request, reason string, now time.Time) error {
	person, e := uaEmployee(ctx, tx, actor)
	if e != nil {
		return e
	}
	if person == nil {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	who := domain.ReviewActor{ID: fmt.Sprint(actor), Name: person.DisplayName, Authenticated: true}
	for _, v := range reviews {
		if e := writeModelReview(ctx, tx, t, modelEpisodeReview{AlertID: v.Pin.AlertID, State: v.State}, "in_progress", "", reason, "task-return:"+request, who, "personal", &actor, now); e != nil {
			return e
		}
	}
	return nil
}
