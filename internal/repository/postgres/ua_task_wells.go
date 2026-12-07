package postgres

import (
	"context"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func uaLiteralSearch(s string) string {
	return "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s) + "%"
}
func (r *Repository) ListUATaskWells(ctx context.Context, s domain.UAScope, q domain.UATaskWellQuery) (out domain.UATaskWellPage, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	out.Items = []domain.UATaskWellOption{}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	subject := *s.Principal.AccountID
	if q.AssigneeID != nil {
		subject = *q.AssigneeID
	}
	frame, e := r.uaTaskFrame(ctx, tx, s, []int64{subject}, false)
	if e != nil {
		return out, e
	}
	if q.Visibility == "personal" {
		if frame.Authorization.Require(domain.UATasksSelf) != nil {
			return out, domain.UAErrorf(domain.Forbidden, "permission_required")
		}
	} else {
		if e = uaRequireGrantTx(ctx, tx, s, frame.Authorization, subject, domain.UATasksEmployeeManage); e != nil {
			return out, e
		}
	}
	if _, e = r.uaAssignment(ctx, tx, s, frame.Authorization, subject, nil); e != nil {
		return out, e
	}
	target, e := authorization(ctx, tx, subject)
	if e != nil {
		return out, e
	}
	if frame.Authorization.Require("wells.read") != nil || target.Require("wells.read") != nil {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	query := sqlBuilder.Select("w.id AS well_id", "w.well_number AS number", "n.name AS ngdu_name", "d.name AS department_name", "w.active", "w.archived_at IS NOT NULL AS archived").From("well w").LeftJoin("ngdu n ON n.id=w.ngdu").LeftJoin("department d ON d.id=w.department").Where(visibleWellPredicate(frame.Authorization, "w")).Where(visibleWellPredicate(target, "w")).Where(sq.Gt{"w.id": q.AfterID})
	if s.AppScope == "cohort" {
		query = query.Where(sq.Eq{"w.id": s.WellIDs})
	}
	if q.Search != "" {
		query = query.Where(sq.Expr(`(w.well_number ILIKE ? ESCAPE '\' OR w.id::text ILIKE ? ESCAPE '\')`, uaLiteralSearch(q.Search), uaLiteralSearch(q.Search)))
	}
	query = query.OrderBy("w.id").Limit(uint64(q.Limit + 1))
	rows, e := list[struct {
		WellID         int64   `json:"well_id"`
		Number         *string `json:"number"`
		NGDUName       *string `json:"ngdu_name"`
		DepartmentName *string `json:"department_name"`
		Active         bool    `json:"active"`
		Archived       bool    `json:"archived"`
	}](ctx, tx, query)
	if e != nil {
		return out, e
	}
	for _, w := range rows {
		out.Items = append(out.Items, domain.UATaskWellOption{WellID: w.WellID, Number: w.Number, NGDUName: w.NGDUName, DepartmentName: w.DepartmentName, Active: w.Active, Archived: w.Archived})
	}
	if len(out.Items) > q.Limit {
		out.Items = out.Items[:q.Limit]
		out.AfterID = out.Items[len(out.Items)-1].WellID
	}
	return out, tx.Commit(ctx)
}
