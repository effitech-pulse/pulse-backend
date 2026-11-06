package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// ValidateUAOperatorProfile is called only after command bootstrap validates its protected profile.
// The same actual DB/profile/account facts are checked again on every execution transaction.
func (r *Repository) ValidateUAOperatorProfile(ctx context.Context, p domain.UAOperatorDBProfile) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if p.Database == "" || p.Schema == "" || p.Role == "" || p.AppRole == "" || p.Role == p.AppRole || p.AccountID <= 0 {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = uaOperatorProfileTx(ctx, tx, p); e != nil {
		return e
	}
	if e = tx.Commit(ctx); e != nil {
		return e
	}
	r.uaOperatorProfile = &p
	return nil
}
func uaOperatorProfileTx(ctx context.Context, tx pgx.Tx, p domain.UAOperatorDBProfile) error {
	var valid bool
	e := tx.QueryRow(ctx, `SELECT current_database()=$1 AND current_schema()=$2 AND session_user::text=$3 AND current_user::text=$3 AND $3<>$4 AND EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$4 AND NOT rolsuper)AND NOT has_function_privilege($4,'ua_maintenance_authority()','EXECUTE')AND NOT pg_has_role($4,$3,'MEMBER')AND has_function_privilege(session_user,'ua_maintenance_authority()','EXECUTE')AND EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=28)`, p.Database, p.Schema, p.Role, p.AppRole).Scan(&valid)
	if e != nil {
		return e
	}
	if !valid {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	a, e := authorization(ctx, tx, p.AccountID)
	if e != nil {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if !a.Active || a.Require("access.manage_global") != nil {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	var erased bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, p.AccountID).Scan(&erased); e != nil {
		return e
	}
	if erased {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	return nil
}
func (r *Repository) uaOperatorAuthorityTx(ctx context.Context, tx pgx.Tx) error {
	actor, ok := domain.UAOperator(ctx)
	if !ok || r.uaOperatorProfile == nil || actor != r.uaOperatorProfile.AccountID {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if _, e := tx.Exec(ctx, `SELECT id FROM auth_user WHERE id=$1 FOR SHARE`, actor); e != nil {
		return e
	}
	return uaOperatorProfileTx(ctx, tx, *r.uaOperatorProfile)
}
