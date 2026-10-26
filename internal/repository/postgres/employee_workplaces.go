package postgres

import (
	"context"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// WorkplaceOptions читает только справочные метаданные, независимо от области скважин.
func (r *Repository) WorkplaceOptions(ctx context.Context, actor int64) (out domain.WorkplaceOptions, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out = domain.WorkplaceOptions{NGDUs: []domain.Reference{}, Departments: []domain.Reference{}, Pairs: []domain.OrganizationPair{}}
	err = r.withPeople(ctx, actor, func(conn db) error {
		a, e := authorization(ctx, conn, actor)
		if e != nil {
			return e
		}
		if a.Require("users.create") != nil && a.Require("users.update") != nil {
			return domain.NewError(domain.Forbidden, "Недостаточно прав")
		}
		out.NGDUs, e = list[domain.Reference](ctx, conn, sqlBuilder.Select("id,name").From("ngdu").OrderBy("id"))
		if e != nil {
			return e
		}
		out.Departments, e = list[domain.Reference](ctx, conn, sqlBuilder.Select("id,name").From("department").OrderBy("id"))
		if e != nil {
			return e
		}
		out.Pairs, e = list[domain.OrganizationPair](ctx, conn, sqlBuilder.Select("DISTINCT w.ngdu AS ngdu_id,w.department AS department_id").From("well w").Join("ngdu n ON n.id=w.ngdu").Join("department d ON d.id=w.department").OrderBy("w.ngdu,w.department"))
		return e
	})
	return
}
