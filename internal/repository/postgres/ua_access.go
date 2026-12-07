package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

var _ service.UAAccessStore = (*Repository)(nil)

// uaAuthorityTx берёт только user→UA locks; graph lock здесь запрещён.
func (r *Repository) uaAuthorityTx(ctx context.Context, tx pgx.Tx, s domain.UAScope) (domain.UAAccessState, error) {
	return r.uaAuthorityValidatedTx(ctx, tx, s, true)
}

// uaAuthoritySnapshotTx is used exclusively by read-only repeatable-read reports.
func (r *Repository) uaAuthoritySnapshotTx(ctx context.Context, tx pgx.Tx, s domain.UAScope) (domain.UAAccessState, error) {
	return r.uaAuthorityValidatedTx(ctx, tx, s, false)
}
func (r *Repository) uaAuthorityValidatedTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, lock bool) (domain.UAAccessState, error) {
	var out domain.UAAccessState
	if e := r.uaLedgerGuardTx(ctx, tx); e != nil {
		return out, e
	}
	p := s.Principal
	current, ok := domain.CurrentPrincipal(ctx)
	if !ok || p.CompatibilityAuthority() || current.CompatibilityAuthority() || !domain.RBACEnforced(ctx) || !p.Authenticated || p.Mechanism != "session" || p.AccountID == nil || p.Authorization == nil || p.Authorization.AccountID != *p.AccountID || current.AccountID == nil || *current.AccountID != *p.AccountID || current.Authorization == nil || current.Authorization.Epoch != p.Authorization.Epoch {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if s.AppScope != "research" && s.AppScope != "cohort" || s.AppScope == "research" && s.CohortVersion != "" || s.AppScope == "cohort" && s.CohortVersion == "" {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if lock {
		if _, e := execute(ctx, tx, sqlBuilder.Select("id").From("auth_user").Where(sq.Eq{"id": *p.AccountID}).Suffix("FOR SHARE")); e != nil {
			return out, e
		}
	}
	a, e := authorization(ctx, tx, *p.AccountID)
	if e != nil {
		if isMissing(e) {
			return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
		}
		return out, e
	}
	if !a.Active || a.Epoch != p.Authorization.Epoch {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	if e = r.validateStandSeedUAContextTx(ctx, tx, s, a); e != nil {
		return out, e
	}
	out.Authorization = a
	var erased bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, *p.AccountID).Scan(&erased); e != nil {
		return out, e
	}
	if erased {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	act := &out.Activation
	suffix := ""
	if lock {
		suffix = " FOR SHARE"
	}
	if e = tx.QueryRow(ctx, `SELECT generation,tasks,self_history,collection,manager_usage,product,feedback,policy_approved,policy_version,catalog_version,restore_ready,ledger_watermark FROM ua_activation WHERE id`+suffix).Scan(&act.Generation, &act.Tasks, &act.SelfHistory, &act.Collection, &act.ManagerUsage, &act.Product, &act.Feedback, &act.PolicyApproved, &act.PolicyVersion, &act.CatalogVersion, &act.RestoreReady, &act.LedgerWatermark); e != nil {
		return out, e
	}
	if !act.RestoreReady {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	var cohort *string
	if e = tx.QueryRow(ctx, `SELECT (SELECT acknowledged_at FROM ua_policy_notice WHERE subject_id=$1 AND policy_version=$2),(SELECT cohort_id FROM ua_enrollment WHERE subject_id=$1 AND app_scope=$3 AND cohort_version=$4 AND enabled_from<=$5 AND(enabled_to IS NULL OR enabled_to>$5))`, *p.AccountID, s.PolicyVersion, s.AppScope, s.CohortVersion, uaNow(s)).Scan(&out.AcknowledgedAt, &cohort); e != nil {
		return out, e
	}
	out.Enrolled = cohort != nil
	if cohort != nil {
		out.CohortID = *cohort
	}
	if s.SessionDigest != "" {
		if s.SessionDigest != domain.CurrentUASessionDigest(ctx) || len(s.SessionDigest) != 64 {
			return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
		}
		var verified bool
		e = tx.QueryRow(ctx, `SELECT true FROM auth_session WHERE token_hash=$1 AND user_id=$2 AND authz_epoch=$3 AND expires_at>$4`+suffix, s.SessionDigest, *p.AccountID, a.Epoch, uaNow(s)).Scan(&verified)
		if errors.Is(e, pgx.ErrNoRows) {
			return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
		}
		if e != nil {
			return out, e
		}
		out.SessionVerified = verified
	}
	return out, nil
}
func (r *Repository) uaBegin(ctx context.Context) (pgx.Tx, error) {
	tx, e := r.pool.Begin(ctx)
	if e != nil {
		return nil, e
	}
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='3s'; SET LOCAL lock_timeout='1s'`); e != nil {
		tx.Rollback(ctx)
		return nil, e
	}
	return tx, nil
}
func uaStoreError(e error) error {
	if e == nil {
		return nil
	}
	var ua *domain.UAError
	if errors.As(e, &ua) {
		return e
	}
	return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
}
func (r *Repository) UAAccessState(ctx context.Context, s domain.UAScope) (out domain.UAAccessState, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if s.Principal.AccountID == nil {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	candidates, e := list[struct {
		ID int64 `json:"id"`
	}](ctx, tx, sqlBuilder.Select("subject_id AS id").From("ua_employee_grant").Where(sq.Eq{"viewer_id": *s.Principal.AccountID, "app_scope": s.AppScope, "cohort_version": s.CohortVersion, "revoked_at": nil}))
	if e != nil {
		return out, e
	}
	ids := []int64{*s.Principal.AccountID}
	for _, candidate := range candidates {
		ids = append(ids, candidate.ID)
	}
	if e = uaLockUsers(ctx, tx, ids); e != nil {
		return out, e
	}
	out, e = r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	// Only current exact grants whose subject auth scope still intersects are advertised.
	rows, e := tx.Query(ctx, `SELECT subject_id,permission,org_kind,ngdu_id,department_id FROM ua_employee_grant g WHERE viewer_id=$1 AND app_scope=$2 AND cohort_version=$3 AND revoked_at IS NULL AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=g.subject_id) ORDER BY subject_id,permission`, *s.Principal.AccountID, s.AppScope, s.CohortVersion)
	if e != nil {
		return out, e
	}
	type grant struct {
		id  int64
		p   domain.Permission
		org domain.OrganizationScope
	}
	var grants []grant
	for rows.Next() {
		var g grant
		if e = rows.Scan(&g.id, &g.p, &g.org.Kind, &g.org.NGDUID, &g.org.DepartmentID); e != nil {
			rows.Close()
			return out, e
		}
		grants = append(grants, g)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	for _, g := range grants {
		if out.Authorization.Require(g.p) != nil {
			continue
		}
		subject, e := authorization(ctx, tx, g.id)
		if e != nil {
			return out, e
		}
		allowed := subject.Active && uaOrgAllows(out.Authorization, subject, g.org)
		if !allowed && (g.p == domain.UAWorkEmployeeRead || g.p == domain.UATasksEmployeeManage) {
			q := sqlBuilder.Select("t.task_id").From("ua_task t").Where(sq.Eq{"t.assignee_id": g.id, "t.visibility": "managed"}).Where(uaTaskPredicate(out.Authorization, s, "t")).Where(uaGrantPredicate(*s.Principal.AccountID, g.p, s, "t")).Limit(1)
			raw, args, e := build(q)
			if e != nil {
				return out, e
			}
			var taskID int64
			e = tx.QueryRow(ctx, raw, args...).Scan(&taskID)
			if e == nil {
				allowed = true
			} else if !errors.Is(e, pgx.ErrNoRows) {
				return out, e
			}
		}
		if allowed {
			out.EmployeePermissions = append(out.EmployeePermissions, g.p)
		}
	}
	return out, tx.Commit(ctx)
}
func uaOrgAllows(viewer, subject domain.AuthorizationSnapshot, grant domain.OrganizationScope) bool {
	if viewer.Organization == nil || subject.Organization == nil {
		return false
	}
	return domain.UAOrganizationContains(*viewer.Organization, *subject.Organization) && domain.UAOrganizationContains(grant, *subject.Organization)
}
func (r *Repository) UAAcknowledgeNotice(ctx context.Context, s domain.UAScope, in domain.UANoticeInput) (out domain.UANoticeReceipt, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	v, e := r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	if !v.Activation.PolicyApproved || v.Activation.PolicyVersion != in.PolicyVersion || in.PolicyVersion != s.PolicyVersion {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	r.uaEligibilityHookTx(ctx, tx)
	_, e = execute(ctx, tx, sqlBuilder.Insert("ua_policy_notice").Columns("subject_id", "policy_version").Values(*s.Principal.AccountID, in.PolicyVersion).Suffix("ON CONFLICT DO NOTHING"))
	if e != nil {
		return out, e
	}
	var at time.Time
	if e = tx.QueryRow(ctx, `SELECT acknowledged_at FROM ua_policy_notice WHERE subject_id=$1 AND policy_version=$2`, *s.Principal.AccountID, in.PolicyVersion).Scan(&at); e != nil {
		return out, e
	}
	r.uaEligibilityHookTx(ctx, tx)
	out = domain.UANoticeReceipt{PolicyVersion: in.PolicyVersion, AcknowledgedAt: domain.UATimestamp(at)}
	return out, tx.Commit(ctx)
}
func (r *Repository) UAEmployeeAuthority(ctx context.Context, s domain.UAScope, in domain.UAEmployeeAccess) (out domain.UAEmployeeAuthority, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if s.Principal.AccountID == nil {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	// Both current user authorities precede grant/activation locks, in stable order.
	if e = uaLockUsers(ctx, tx, []int64{*s.Principal.AccountID, in.SubjectID}); e != nil {
		return out, e
	}
	state, e := r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	if !domain.UAManagerPermission(in.Permission) || state.Authorization.Require(in.Permission) != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	enabled := state.Activation.Tasks
	if in.Permission == domain.UAUsageEmployeeRead {
		enabled = state.Activation.ManagerUsage
	}
	if !enabled || !state.Activation.PolicyApproved || state.Activation.PolicyVersion != s.PolicyVersion || state.Activation.CatalogVersion != domain.UACatalogVersion {
		return out, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	var org domain.OrganizationScope
	e = tx.QueryRow(ctx, `SELECT org_kind,ngdu_id,department_id FROM ua_employee_grant WHERE viewer_id=$1 AND subject_id=$2 AND permission=$3 AND app_scope=$4 AND cohort_version=$5 AND revoked_at IS NULL FOR SHARE`, *s.Principal.AccountID, in.SubjectID, in.Permission, s.AppScope, s.CohortVersion).Scan(&org.Kind, &org.NGDUID, &org.DepartmentID)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return out, e
	}
	var erased bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, in.SubjectID).Scan(&erased); e != nil {
		return out, e
	}
	if erased {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	subject, e := authorization(ctx, tx, in.SubjectID)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return out, e
	}
	if (!subject.Active && !in.AllowInactive) || !uaOrgAllows(state.Authorization, subject, org) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	out = domain.UAEmployeeAuthority{SubjectID: in.SubjectID, Active: subject.Active, Organization: *subject.Organization}
	return out, tx.Commit(ctx)
}

// ValidateUAConfiguration не мигрирует БД и не включает gates.
func (r *Repository) ValidateUAConfiguration(ctx context.Context, p domain.UAPolicy) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	var present bool
	if e := r.pool.QueryRow(ctx, `SELECT to_regclass('ua_activation') IS NOT NULL`).Scan(&present); e != nil {
		return e
	}
	if !present {
		return nil
	}
	var enabled, approved bool
	var version, catalog string
	if e := r.pool.QueryRow(ctx, `SELECT tasks OR self_history OR collection OR manager_usage OR product OR feedback,policy_approved,policy_version,catalog_version FROM ua_activation WHERE id`).Scan(&enabled, &approved, &version, &catalog); e != nil {
		return e
	}
	if enabled && r.uaCapture.ledgerRequired {
		tx, e := r.uaBegin(ctx)
		if e != nil {
			return e
		}
		defer tx.Rollback(ctx)
		if e = r.uaLedgerGuardTx(ctx, tx); e != nil {
			return e
		}
	}
	if enabled && (!p.Approved || !approved || version != p.Version || catalog != domain.UACatalogVersion) {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return nil
}

// uaGrantFrame использует тот же graph→sorted users serializer, что Access.
func (r *Repository) uaGrantFrame(ctx context.Context, tx pgx.Tx, s domain.UAScope, in domain.UAGrantChange) (int64, domain.UAGrantPreview, error) {
	actor, ok := domain.UAOperator(ctx)
	if !ok {
		return 0, domain.UAGrantPreview{}, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if in.ViewerID <= 0 || in.SubjectID <= 0 || !domain.UAManagerPermission(in.Permission) || in.ExpectedRevision < 0 || in.AppScope != s.AppScope || in.CohortVersion != s.CohortVersion || in.AppScope != "research" && in.AppScope != "cohort" || in.AppScope == "research" && in.CohortVersion != "" || in.AppScope == "cohort" && in.CohortVersion == "" || !domain.UAOrganizationContains(in.Organization, in.Organization) {
		return 0, domain.UAGrantPreview{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	graph, e := lockAccessGraph(ctx, tx)
	if e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	if e = lockAccessUsers(ctx, tx, []int64{actor, in.ViewerID, in.SubjectID}); e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	var reserved bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_operator_command WHERE request_id=$1::uuid)`, in.RequestID).Scan(&reserved); e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	if reserved {
		return 0, domain.UAGrantPreview{}, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
	}

	var active bool
	if e = tx.QueryRow(ctx, `SELECT active FROM auth_user WHERE id=$1`, actor).Scan(&active); e != nil || !active {
		return 0, domain.UAGrantPreview{}, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	var approved, ready bool
	var version string
	var generation int64
	if e = tx.QueryRow(ctx, `SELECT policy_approved,policy_version,restore_ready,generation FROM ua_activation WHERE id FOR UPDATE`).Scan(&approved, &version, &ready, &generation); e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	if !ready || !approved || version != s.PolicyVersion {
		return 0, domain.UAGrantPreview{}, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	viewer, e := authorization(ctx, tx, in.ViewerID)
	if e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	subject, e := authorization(ctx, tx, in.SubjectID)
	if e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	var erased bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id IN($1,$2))`, in.ViewerID, in.SubjectID).Scan(&erased); e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	if erased || !in.Revoke && (!viewer.Active || !subject.Active || viewer.Require(in.Permission) != nil || !uaOrgAllows(viewer, subject, in.Organization)) {
		return 0, domain.UAGrantPreview{}, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	var revision int64
	e = tx.QueryRow(ctx, `SELECT revision FROM ua_employee_grant WHERE viewer_id=$1 AND subject_id=$2 AND permission=$3 AND app_scope=$4 AND cohort_version=$5 FOR UPDATE`, in.ViewerID, in.SubjectID, in.Permission, in.AppScope, in.CohortVersion).Scan(&revision)
	if e != nil && !errors.Is(e, pgx.ErrNoRows) {
		return 0, domain.UAGrantPreview{}, e
	}
	raw, e := json.Marshal(struct {
		Change                                                 domain.UAGrantChange
		Graph, ViewerEpoch, SubjectEpoch, Generation, Revision int64
		Policy                                                 string
	}{in, graph, viewer.Epoch, subject.Epoch, generation, revision, version})
	if e != nil {
		return 0, domain.UAGrantPreview{}, e
	}
	digest := sha256.Sum256(raw)
	return actor, domain.UAGrantPreview{Digest: hex.EncodeToString(digest[:]), Revision: revision}, nil
}
func (r *Repository) UAPreviewGrant(ctx context.Context, s domain.UAScope, in domain.UAGrantChange) (out domain.UAGrantPreview, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	_, out, e = r.uaGrantFrame(ctx, tx, s, in)
	if e != nil {
		return out, e
	}
	if out.Revision != in.ExpectedRevision {
		return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	return out, tx.Commit(ctx)
}
func (r *Repository) UAApplyGrant(ctx context.Context, s domain.UAScope, in domain.UAGrantChange, digest string) (out domain.UAGrantReceipt, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	actor, preview, e := r.uaGrantFrame(ctx, tx, s, in)
	if e != nil {
		return out, e
	}
	raw, e := json.Marshal(in)
	if e != nil {
		return out, e
	}
	fingerprint := sha256.Sum256(raw)
	var saved []byte
	var at time.Time
	e = tx.QueryRow(ctx, `SELECT fingerprint,revision,recorded_at FROM ua_admin_event WHERE request_id=$1::uuid`, in.RequestID).Scan(&saved, &out.Revision, &at)
	if e == nil {
		if !bytes.Equal(saved, fingerprint[:]) {
			return out, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
		}
		out.RequestID = in.RequestID
		out.RecordedAt = domain.UATimestamp(at)
		return out, tx.Commit(ctx)
	}
	if !errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if preview.Digest != digest || preview.Revision != in.ExpectedRevision {
		return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	var revoked *time.Time
	action := "grant"
	if in.Revoke {
		now := time.Now().UTC()
		revoked = &now
		action = "revoke"
	}
	r.uaEligibilityHookTx(ctx, tx)
	out.Revision = preview.Revision + 1
	_, e = tx.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind,ngdu_id,department_id,revision,revoked_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(viewer_id,subject_id,permission,app_scope,cohort_version) DO UPDATE SET org_kind=EXCLUDED.org_kind,ngdu_id=EXCLUDED.ngdu_id,department_id=EXCLUDED.department_id,revision=EXCLUDED.revision,revoked_at=EXCLUDED.revoked_at`, in.ViewerID, in.SubjectID, in.Permission, in.AppScope, in.CohortVersion, in.Organization.Kind, in.Organization.NGDUID, in.Organization.DepartmentID, out.Revision, revoked)
	if e != nil {
		return out, e
	}
	if e = bumpAccessUsers(ctx, tx, []int64{in.ViewerID}); e != nil {
		return out, e
	}
	if e = bumpAccessGraph(ctx, tx); e != nil {
		return out, e
	}
	e = tx.QueryRow(ctx, `INSERT INTO ua_admin_event(request_id,action,fingerprint,viewer_id,subject_id,permission,revision,operator_id) VALUES($1::uuid,$2,$3,$4,$5,$6,$7,$8) RETURNING recorded_at`, in.RequestID, action, fingerprint[:], in.ViewerID, in.SubjectID, in.Permission, out.Revision, actor).Scan(&at)
	if e != nil {
		return out, e
	}
	// Bounded auth audit contains only the explicit grant metadata, never usage/source content.
	audit, e := json.Marshal(struct {
		Action     string            `json:"action"`
		ViewerID   int64             `json:"viewer_id"`
		SubjectID  int64             `json:"subject_id"`
		Permission domain.Permission `json:"permission"`
		Revision   int64             `json:"revision"`
	}{action, in.ViewerID, in.SubjectID, in.Permission, out.Revision})
	if e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO auth_access_event(actor_id,actor_roles,before_state,after_state,request_id) VALUES($1,'[]'::jsonb,'{}'::jsonb,$2::jsonb,$3)`, actor, audit, in.RequestID); e != nil {
		return out, fmt.Errorf("UA grant auth audit: %w", e)
	}
	out.RequestID = in.RequestID
	out.RecordedAt = domain.UATimestamp(at)
	r.uaEligibilityHookTx(ctx, tx)
	return out, tx.Commit(ctx)
}

var _ service.UAGrantStore = (*Repository)(nil)

func uaLockUsers(ctx context.Context, tx pgx.Tx, ids []int64) error {
	_, e := list[struct {
		ID int64 `json:"id"`
	}](ctx, tx, sqlBuilder.Select("id").From("auth_user").Where(sq.Eq{"id": ids}).OrderBy("id").Suffix("FOR SHARE"))
	return e
}
