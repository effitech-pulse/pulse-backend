package postgres

import (
	"context"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaTaskMemberFilter(ngdu *int64, search string) sq.Sqlizer {
	q := sqlBuilder.Select("1").From("ua_task_well bm").Join("well bw ON bw.id=bm.well_id").Where(sq.Expr("bm.task_id=t.task_id"))
	if ngdu != nil {
		q = q.Where(sq.Expr("bw.ngdu=?::bigint", *ngdu))
	}
	if search != "" {
		q = q.Where(sq.Expr(`(bw.well_number ILIKE ? ESCAPE '\' OR bw.id::text ILIKE ? ESCAPE '\')`, uaLiteralSearch(search), uaLiteralSearch(search)))
	}
	return sq.Expr("EXISTS(?)", q)
}

func uaTaskViewPredicate(a domain.AuthorizationSnapshot, s domain.UAScope, view string, employee *int64) sq.Sqlizer {
	q := sq.And{uaTaskPredicate(a, s, "t")}
	if view == "self" {
		q = append(q, sq.Eq{"t.assignee_id": *s.Principal.AccountID})
	} else {
		q = append(q, sq.Eq{"t.visibility": "managed"})
		if employee != nil {
			q = append(q, sq.Eq{"t.assignee_id": *employee})
		}
	}
	return q
}
func (r *Repository) uaTaskReadFrame(ctx context.Context, tx pgx.Tx, s domain.UAScope, view string, employee *int64) (domain.UAAccessState, error) {
	v, e := r.uaTaskFrame(ctx, tx, s, nil, false)
	if e != nil {
		return v, e
	}
	if view == "self" && v.Authorization.Require(domain.UATasksSelf) != nil || view == "manager" && v.Authorization.Require(domain.UAWorkEmployeeRead) != nil {
		return v, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if view == "manager" && employee != nil {
		if e = uaTaskEmployeeGrant(ctx, tx, s, v.Authorization, *employee, domain.UAWorkEmployeeRead); e != nil {
			return v, e
		}
	}
	return v, nil
}
func (r *Repository) ListUATaskNGDUs(ctx context.Context, s domain.UAScope, q domain.UATaskNGDUQuery) (out domain.UATaskNGDUPage, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	out.Items = []domain.UATaskNGDUOption{}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	v, e := r.uaTaskReadFrame(ctx, tx, s, q.View, q.EmployeeID)
	if e != nil {
		return out, e
	}
	query := uaTaskNGDUSelect(v.Authorization, s, q)
	rows, e := list[struct {
		ID   int64   `json:"ngdu_id"`
		Name *string `json:"name"`
	}](ctx, tx, query)
	if e != nil {
		return out, e
	}
	for _, row := range rows {
		out.Items = append(out.Items, domain.UATaskNGDUOption{NGDUID: row.ID, Name: row.Name})
	}
	if len(out.Items) > q.Limit {
		out.Items = out.Items[:q.Limit]
		id := out.Items[len(out.Items)-1].NGDUID
		out.AfterID = &id
	}
	return out, tx.Commit(ctx)
}
func uaTaskNGDUSelect(a domain.AuthorizationSnapshot, s domain.UAScope, q domain.UATaskNGDUQuery) sq.SelectBuilder {
	query := sqlBuilder.Select("DISTINCT w.ngdu AS ngdu_id", "n.name").From("ua_task t").Join("ua_task_well m ON m.task_id=t.task_id").Join("well w ON w.id=m.well_id").LeftJoin("ngdu n ON n.id=w.ngdu").Where(uaTaskViewPredicate(a, s, q.View, q.EmployeeID))
	if q.AfterID != nil {
		query = query.Where(sq.Expr("w.ngdu>?::bigint", *q.AfterID))
	}
	if q.Search != "" {
		query = query.Where(sq.Expr(`(n.name ILIKE ? ESCAPE '\' OR w.ngdu::text ILIKE ? ESCAPE '\')`, uaLiteralSearch(q.Search), uaLiteralSearch(q.Search)))
	}
	return query.OrderBy("w.ngdu").Limit(uint64(q.Limit + 1))
}
