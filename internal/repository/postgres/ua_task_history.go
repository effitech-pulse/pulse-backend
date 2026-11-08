package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaSaveTaskEvent(ctx context.Context, tx pgx.Tx, actor int64, action, reason string, before *domain.UATask, after domain.UATask, now time.Time) error {
	var previous []byte
	var e error
	if before != nil {
		previous, e = json.Marshal(domain.UATaskSnapshot(*before))
		if e != nil {
			return e
		}
	}
	next, e := json.Marshal(domain.UATaskSnapshot(after))
	if e != nil {
		return e
	}
	var why *string
	if reason != "" {
		why = &reason
	}
	_, e = tx.Exec(ctx, `INSERT INTO ua_task_event(task_id,revision,actor_id,action,reason,before_state,after_state,recorded_at)VALUES($1,$2,$3,$4,$5,$6::jsonb,$7::jsonb,$8)`, after.ID, after.Revision, actor, action, why, previous, next, now)
	return e
}
func (r *Repository) ListTasks(ctx context.Context, s domain.UAScope, q domain.UATaskQuery) (out domain.UATaskPage, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	out.Items = []domain.UATask{}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	v, e := r.uaTaskFrame(ctx, tx, s, nil, false)
	if e != nil {
		return out, e
	}
	if q.View == "self" && v.Authorization.Require(domain.UATasksSelf) != nil || q.View == "manager" && v.Authorization.Require(domain.UAWorkEmployeeRead) != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if q.View == "manager" && q.EmployeeID != nil {
		if e = uaTaskEmployeeGrant(ctx, tx, s, v.Authorization, *q.EmployeeID, domain.UAWorkEmployeeRead); e != nil {
			return out, e
		}
	}
	query := sqlBuilder.Select("t.task_id").From("ua_task t").Where(uaTaskPredicate(v.Authorization, s, "t"))
	if q.View == "self" {
		query = query.Where(sq.Eq{"t.assignee_id": *s.Principal.AccountID})
	} else {
		query = query.Where(sq.Eq{"t.visibility": "managed"})
		if q.EmployeeID != nil {
			query = query.Where(sq.Eq{"t.assignee_id": *q.EmployeeID})
		}
	}
	if q.Status != "" {
		query = query.Where(sq.Eq{"t.status": q.Status})
	}
	if q.Due == "overdue" {
		query = query.Where(sq.Eq{"t.status": []string{"assigned", "in_progress"}}).Where(sq.Lt{"t.due_date": uaNow(s).In(time.FixedZone("Europe/Moscow", 10800)).Format("2006-01-02")})
	}
	if q.AfterID > 0 {
		query = query.Where(sq.Expr("(t.due_date,t.task_id)>(?::date,?)", q.AfterDate, q.AfterID))
	}
	query = query.OrderBy("t.due_date", "t.task_id").Limit(uint64(q.Limit + 1))
	ids, e := list[struct {
		ID int64 `json:"task_id"`
	}](ctx, tx, query)
	if e != nil {
		return out, e
	}
	more := len(ids) > q.Limit
	if more {
		ids = ids[:q.Limit]
	}
	for _, id := range ids {
		task, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id.ID, false)
		if e != nil {
			return out, e
		}
		out.Items = append(out.Items, task)
	}
	if more {
		last := out.Items[len(out.Items)-1]
		out.AfterID = last.ID
		out.AfterDate = last.DueDate
	}
	return out, tx.Commit(ctx)
}

// uaTaskEmployeeGrant uses pinned managed task scope for inactive/moved assignees.
func uaTaskEmployeeGrant(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, id int64, p domain.Permission) error {
	var org domain.OrganizationScope
	e := tx.QueryRow(ctx, `SELECT org_kind,ngdu_id,department_id FROM ua_employee_grant WHERE viewer_id=$1 AND subject_id=$2 AND permission=$3 AND app_scope=$4 AND cohort_version=$5 AND revoked_at IS NULL FOR SHARE`, *s.Principal.AccountID, id, p, s.AppScope, s.CohortVersion).Scan(&org.Kind, &org.NGDUID, &org.DepartmentID)
	if errors.Is(e, pgx.ErrNoRows) {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return e
	}
	subject, e := authorization(ctx, tx, id)
	if e != nil {
		return e
	}
	if subject.Active && uaOrgAllows(a, subject, org) {
		return nil
	}
	q := sqlBuilder.Select("t.task_id").From("ua_task t").Where(sq.Eq{"t.assignee_id": id, "t.visibility": "managed"}).Where(uaTaskPredicate(a, s, "t")).Limit(1)
	raw, args, e := build(q)
	if e != nil {
		return e
	}
	var taskID int64
	e = tx.QueryRow(ctx, raw, args...).Scan(&taskID)
	if errors.Is(e, pgx.ErrNoRows) {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	return e
}

func (r *Repository) TaskHistory(ctx context.Context, s domain.UAScope, id int64, q domain.UAPageQuery) (out domain.UATaskHistoryPage, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	out.Items = []domain.UATaskHistoryEvent{}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	ids, e := r.uaLockTaskParticipants(ctx, tx, s, id, nil)
	if e != nil {
		return out, e
	}
	v, e := r.uaTaskFrame(ctx, tx, s, ids, false)
	if e != nil {
		return out, e
	}
	task, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id, false)
	if e != nil {
		return out, e
	}
	query := sqlBuilder.Select("event_id", "revision", "action", "recorded_at", "actor_id", "reason", "before_state", "after_state").From("ua_task_event").Where(sq.Eq{"task_id": id})
	if q.AfterID > 0 {
		query = query.Where(sq.Lt{"revision": q.AfterID})
	}
	query = query.OrderBy("revision DESC").Limit(uint64(q.Limit + 1))
	raw, args, e := build(query)
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, raw, args...)
	if e != nil {
		return out, e
	}
	type eventRow struct {
		event         domain.UATaskHistoryEvent
		actor         *int64
		before, after []byte
	}
	var events []eventRow
	for rows.Next() {
		var row eventRow
		var at time.Time
		if e = rows.Scan(&row.event.EventID, &row.event.TaskRevision, &row.event.Action, &at, &row.actor, &row.event.Reason, &row.before, &row.after); e != nil {
			rows.Close()
			return out, e
		}
		row.event.RecordedAt = domain.UATimestamp(at)
		events = append(events, row)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	more := len(events) > q.Limit
	if more {
		events = events[:q.Limit]
	}
	for _, row := range events {
		if row.before != nil {
			row.event.Before = &domain.UATaskHistoryState{}
			if e = uaReadTaskHistoryState(row.before, row.event.Before); e != nil {
				return out, e
			}
		}
		if e = uaReadTaskHistoryState(row.after, &row.event.After); e != nil {
			return out, e
		}
		if row.actor != nil {
			row.event.Actor, e = r.uaHistoryEmployee(ctx, tx, s, v.Authorization, *row.actor, task)
			if e != nil {
				return out, e
			}
		}
		for _, state := range []*domain.UATaskHistoryState{row.event.Before, &row.event.After} {
			if state == nil {
				continue
			}
			if state.Assignee != nil {
				state.Assignee, e = r.uaHistoryEmployee(ctx, tx, s, v.Authorization, state.Assignee.AccountID, task)
				if e != nil {
					return out, e
				}
			}
			if state.Wells == nil {
				state.Wells = []domain.UATaskWell{}
				if state.WellID != nil {
					state.Wells = append(state.Wells, domain.UATaskWell{WellID: *state.WellID})
				}
			}
			savedIDs := make([]int64, len(state.Wells))
			for i, w := range state.Wells {
				savedIDs[i] = w.WellID
			}
			allowed := map[int64]bool{}
			if len(savedIDs) > 0 && v.Authorization.Require("wells.read") == nil {
				query := sqlBuilder.Select("id").From("well").Where(sq.Eq{"id": savedIDs}).Where(visibleWellPredicate(v.Authorization, ""))
				if s.AppScope == "cohort" {
					query = query.Where(sq.Eq{"id": s.WellIDs})
				}
				found, err := list[struct {
					ID int64 `json:"id"`
				}](ctx, tx, query)
				if err != nil {
					return out, err
				}
				for _, w := range found {
					allowed[w.ID] = true
				}
			}
			permitted := make([]domain.UATaskWell, 0, len(state.Wells))
			for _, w := range state.Wells {
				if allowed[w.WellID] {
					permitted = append(permitted, w)
				} else {
					state.WellsUnavailable = true
				}
			}
			state.Wells = permitted
			state.WellID = nil
			if !state.WellsUnavailable && len(permitted) == 1 {
				id := permitted[0].WellID
				state.WellID = &id
			}
			// History stores local link IDs; source permissions are current for every read.
			for i := range state.Links {
				state.Links[i], e = r.redactUALinkTx(ctx, tx, s, id, state.Links[i].LinkID)
				if e != nil {
					return out, e
				}
			}
		}
		out.Items = append(out.Items, row.event)
	}
	if more {
		out.AfterID = out.Items[len(out.Items)-1].TaskRevision
	}
	return out, tx.Commit(ctx)
}
func (r *Repository) uaHistoryEmployee(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, id int64, task domain.UATask) (*domain.UAEmployee, error) {
	if id == *s.Principal.AccountID || id == task.AssigneeID || id == task.CreatorID {
		return uaEmployee(ctx, tx, id)
	}
	if a.Require(domain.UAWorkEmployeeRead) != nil {
		return nil, nil
	}
	if e := uaRequireGrantTx(ctx, tx, s, a, id, domain.UAWorkEmployeeRead); e != nil {
		return nil, nil
	}
	return uaEmployee(ctx, tx, id)
}
func (r *Repository) ListUAEmployees(ctx context.Context, s domain.UAScope, q domain.UAEmployeeQuery) (out domain.UAEmployeePage, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	out.Items = []domain.UAEmployee{}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	var v domain.UAAccessState
	if q.Purpose == "usage" {
		if s.Principal.AccountID == nil {
			return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
		}
		if e = uaLockUsers(ctx, tx, []int64{*s.Principal.AccountID}); e != nil {
			return out, e
		}
		v, e = r.uaAuthorityTx(ctx, tx, s)
		if e == nil && (!v.Activation.ManagerUsage || !v.Activation.PolicyApproved || v.Activation.PolicyVersion != s.PolicyVersion) {
			e = domain.UAErrorf(domain.Forbidden, "feature_off")
		}
		if e == nil && s.Generation != 0 && s.Generation != v.Activation.Generation {
			e = domain.UAErrorf(domain.Invalid, "cursor_restart_required")
		}
	} else {
		v, e = r.uaTaskFrame(ctx, tx, s, nil, false)
	}
	if e != nil {
		return out, e
	}
	permission := domain.UAWorkEmployeeRead
	if q.Purpose == "assign" {
		permission = domain.UATasksEmployeeManage
	} else if q.Purpose == "usage" {
		permission = domain.UAUsageEmployeeRead
	}
	if v.Authorization.Require(permission) != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	query := sqlBuilder.Select("u.id AS account_id", "u.name AS display_name", "u.active").From("auth_user u").Where(sq.Gt{"u.id": q.AfterID}).Where(sq.Expr(`NOT EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=u.id)`)).Where(sq.Expr(`EXISTS(SELECT 1 FROM ua_employee_grant g WHERE g.viewer_id=? AND g.subject_id=u.id AND g.permission=? AND g.app_scope=? AND g.cohort_version=? AND g.revoked_at IS NULL AND (g.org_kind='organization' OR (u.organization_scope->>'ngdu_id'=g.ngdu_id::text AND (g.org_kind='ngdu' OR u.organization_scope->>'department_id'=g.department_id::text))))`, *s.Principal.AccountID, permission, s.AppScope, s.CohortVersion))
	if v.Authorization.Organization == nil {
		return out, tx.Commit(ctx)
	}
	org := v.Authorization.Organization
	switch org.Kind {
	case "organization":
		query = query.Where(sq.Expr(`u.organization_scope->>'kind' IN('organization','ngdu','department')`))
	case "ngdu":
		query = query.Where(sq.Expr(`u.organization_scope->>'ngdu_id'=?`, fmt.Sprint(*org.NGDUID)))
	case "department":
		query = query.Where(sq.Expr(`u.organization_scope->>'ngdu_id'=? AND u.organization_scope->>'department_id'=?`, fmt.Sprint(*org.NGDUID), fmt.Sprint(*org.DepartmentID)))
	default:
		query = query.Where(sq.Expr("FALSE"))
	}
	if q.Purpose != "work" {
		query = query.Where(sq.Eq{"u.active": true})
	}
	if q.Search != "" {
		query = query.Where(sq.Expr(`(u.name ILIKE ? ESCAPE '\' OR u.id::text ILIKE ? ESCAPE '\')`, uaLiteralSearch(q.Search), uaLiteralSearch(q.Search)))
	}
	query = query.OrderBy("u.id").Limit(uint64(q.Limit + 1))
	rows, e := list[struct {
		AccountID   int64  `json:"account_id"`
		DisplayName string `json:"display_name"`
		Active      bool   `json:"active"`
	}](ctx, tx, query)
	for _, row := range rows {
		out.Items = append(out.Items, domain.UAEmployee{AccountID: row.AccountID, DisplayName: row.DisplayName, Active: row.Active})
	}
	if e != nil {
		return out, e
	}
	if len(out.Items) > q.Limit {
		out.Items = out.Items[:q.Limit]
		out.AfterID = out.Items[len(out.Items)-1].AccountID
	}
	return out, tx.Commit(ctx)
}

// uaReadTaskHistoryState сохраняет redaction старых erased snapshots без восстановления из current task.
func uaReadTaskHistoryState(raw []byte, state *domain.UATaskHistoryState) error {
	if e := json.Unmarshal(raw, state); e != nil {
		return e
	}
	var marker struct {
		Erased bool `json:"erased"`
	}
	if e := json.Unmarshal(raw, &marker); e != nil {
		return e
	}
	if marker.Erased {
		state.WellsUnavailable = true
	}
	return nil
}
