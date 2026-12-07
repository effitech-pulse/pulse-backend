package postgres

import (
	"context"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (r *Repository) ReadTaskSubmissions(ctx context.Context, s domain.UAScope, q domain.UATaskReviewQuery) (out domain.UATaskSubmissionPage, err error) {
	defer func() { err = uaStoreError(err) }()
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	frame, err := r.uaTaskFrame(ctx, tx, s, nil, false)
	if err != nil {
		return out, err
	}
	if _, err = r.uaLoadTask(ctx, tx, s, frame.Authorization, q.TaskID, false); err != nil {
		return out, err
	}
	query := sqlBuilder.Select("submission_id").From("ua_task_submission").Where(sq.Eq{"task_id": q.TaskID}).OrderBy("submission_id DESC").Limit(uint64(q.Limit + 1))
	if q.AfterID > 0 {
		query = query.Where(sq.Lt{"submission_id": q.AfterID})
	}
	rows, err := list[struct {
		ID int64 `json:"submission_id"`
	}](ctx, tx, query)
	if err != nil {
		return out, err
	}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		out.AfterID = rows[len(rows)-1].ID
	}
	out.Items = make([]domain.UATaskSubmission, 0, len(rows))
	for _, row := range rows {
		item, err := r.uaReadSubmissionTx(ctx, tx, s, frame.Authorization, row.ID)
		if err != nil {
			return out, err
		}
		out.Items = append(out.Items, item)
	}
	return out, tx.Commit(ctx)
}

func (r *Repository) ReadTaskReviewQueue(ctx context.Context, s domain.UAScope, q domain.UATaskReviewQuery) (out domain.UATaskReviewQueue, err error) {
	defer func() { err = uaStoreError(err) }()
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	frame, err := r.uaTaskFrame(ctx, tx, s, nil, false)
	if err != nil {
		return out, err
	}
	a := frame.Authorization
	if err = a.Require(domain.UAWorkEmployeeRead, domain.UATasksEmployeeManage); err != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if q.EmployeeID != nil {
		for _, permission := range []domain.Permission{domain.UAWorkEmployeeRead, domain.UATasksEmployeeManage} {
			if err = uaRequireGrantTx(ctx, tx, s, a, *q.EmployeeID, permission); err != nil {
				return out, err
			}
		}
	}
	actor := *s.Principal.AccountID
	query := sqlBuilder.Select("u.submission_id", "t.task_id", "t.title", "t.revision", "t.due_date::text", "u.submitted_at").
		From("ua_task_submission u").Join("ua_task t ON t.task_id=u.task_id AND t.assignee_id=u.assignee_id").
		Join("auth_user subject ON subject.id=u.assignee_id AND subject.active").
		Where(uaTaskPredicate(a, s, "t")).Where(uaGrantPredicate(actor, domain.UATasksEmployeeManage, s, "t")).
		Where(sq.Eq{"t.visibility": "managed", "t.status": "completed"}).
		Where(sq.NotEq{"u.submitted_by": actor, "u.assignee_id": actor}).
		Where("NOT EXISTS(SELECT 1 FROM ua_task_submission_resolution x WHERE x.submission_id=u.submission_id)").
		OrderBy("u.submitted_at ASC", "u.submission_id ASC").Limit(uint64(q.Limit + 1))
	// Check the employee's current organisation before keyset pagination, even
	// when the task still belongs to a previous department.
	switch org := a.Organization; {
	case org == nil:
		query = query.Where("FALSE")
	case org.Kind == "organization":
		query = query.Where("subject.organization_scope->>'kind' IN ('organization','ngdu','department')")
	case org.Kind == "ngdu":
		query = query.Where(sq.Expr("subject.organization_scope->>'ngdu_id'=?::bigint::text", *org.NGDUID))
	case org.Kind == "department":
		query = query.Where(sq.Expr("subject.organization_scope->>'ngdu_id'=?::bigint::text AND subject.organization_scope->>'department_id'=?::bigint::text", *org.NGDUID, *org.DepartmentID))
	default:
		query = query.Where("FALSE")
	}
	for _, permission := range []domain.Permission{domain.UAWorkEmployeeRead, domain.UATasksEmployeeManage} {
		query = query.Where(sq.Expr(`EXISTS(SELECT 1 FROM ua_employee_grant g WHERE g.viewer_id=? AND g.subject_id=u.assignee_id AND g.permission=? AND g.app_scope=? AND g.cohort_version=? AND g.revoked_at IS NULL AND (g.org_kind='organization' OR (g.ngdu_id::text=subject.organization_scope->>'ngdu_id' AND (g.org_kind='ngdu' OR g.department_id::text=subject.organization_scope->>'department_id'))))`, actor, permission, s.AppScope, s.CohortVersion))
	}
	if q.EmployeeID != nil {
		query = query.Where(sq.Eq{"u.assignee_id": *q.EmployeeID})
	}
	if q.AfterID > 0 {
		query = query.Where(sq.Expr("(u.submitted_at,u.submission_id)>(?::timestamptz,?)", q.AfterDate, q.AfterID))
	}
	type candidate struct {
		ID          int64 `json:"submission_id"`
		TaskID      int64 `json:"task_id"`
		Revision    int64
		Title       string
		DueDate     string    `json:"due_date"`
		SubmittedAt time.Time `json:"submitted_at"`
	}
	rows, err := list[candidate](ctx, tx, query)
	if err != nil {
		return out, err
	}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		last := rows[len(rows)-1]
		out.AfterID = last.ID
		out.AfterDate = domain.UATimestamp(last.SubmittedAt)
	}
	out.AsOf = domain.UATimestamp(uaNow(s))
	out.Items = make([]domain.UATaskReviewQueueItem, 0, len(rows))
	for _, row := range rows {
		item, err := r.uaReadSubmissionTx(ctx, tx, s, a, row.ID)
		if err != nil {
			return out, err
		}
		if item.Actions.Accept || item.Actions.Return {
			out.Items = append(out.Items, domain.UATaskReviewQueueItem{TaskID: row.TaskID, TaskRevision: row.Revision, Title: row.Title, DueDate: row.DueDate, Submission: item})
		}
	}
	return out, tx.Commit(ctx)
}
