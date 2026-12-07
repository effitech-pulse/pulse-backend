package postgres

import (
	"bytes"
	"context"
	"encoding/json"
	"sort"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// ImportSyntheticWorkEvents атомарно принимает проверенную демонстрационную пачку.
func (r *Repository) ImportSyntheticWorkEvents(ctx context.Context, expectedDatabase string, scope domain.UAScope, events []domain.EmployeeWorkEventV1, now time.Time) (out domain.WorkEventImportResult, err error) {
	defer func() { err = uaStoreError(err) }()
	if expectedDatabase == "" || len(events) == 0 || len(events) > 1000 || now.IsZero() || scope.AppScope != "research" && scope.AppScope != "cohort" || scope.AppScope == "research" && scope.CohortVersion != "" || scope.AppScope == "cohort" && scope.CohortVersion == "" {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = lockAccessGraph(ctx, tx); e != nil {
		return out, e
	}
	ids := make([]int64, 0, len(events)+1)
	operator, _ := domain.UAOperator(ctx)
	ids = append(ids, operator)
	for _, event := range events {
		ids = append(ids, event.ActorAccountID)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	if e = lockAccessUsers(ctx, tx, ids); e != nil {
		return out, e
	}
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	if r.uaOperatorProfile.Database != expectedDatabase {
		return out, domain.UAErrorf(domain.Forbidden, "test_database_required")
	}
	if e = r.uaLedgerGuardTx(ctx, tx); e != nil {
		return out, e
	}
	var active bool
	if e = tx.QueryRow(ctx, `SELECT restore_ready AND policy_approved AND policy_version=$1 FROM ua_activation WHERE id FOR SHARE`, scope.PolicyVersion).Scan(&active); e != nil {
		return out, e
	}
	if !active {
		return out, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	for _, event := range events {
		event.PayloadHash = domain.WorkEventFingerprint(event)
		if event.SourceID != "demo-work-journal" || event.EventID == "" || len(event.EventID) > 160 || event.ObjectID == "" || len(event.ObjectID) > 500 || event.ActorAccountID <= 0 || event.ActorKind != "personal" || event.OccurredAt.IsZero() || event.OccurredAt.After(now) || event.OccurredAt.Before(now.AddDate(0, 0, -90)) {
			return out, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		switch event.Action {
		case "create", "start", "complete", "cancel", "reopen", "reassign", "edit", "link", "unlink":
		default:
			return out, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		var raw []byte
		e = tx.QueryRow(ctx, `SELECT organization_scope FROM auth_user u WHERE id=$1 AND active AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=u.id)`, event.ActorAccountID).Scan(&raw)
		if e != nil {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		var org domain.OrganizationScope
		if e = json.Unmarshal(raw, &org); e != nil {
			return out, e
		}
		if org.Kind != "organization" && org.Kind != "ngdu" && org.Kind != "department" {
			return out, domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		q := sqlBuilder.Insert("employee_work_event").Columns("source_id", "event_id", "occurred_at", "recorded_at", "actor_account_id", "actor_kind", "action", "object_id", "app_scope", "cohort_version", "org_kind", "ngdu_id", "department_id", "payload_hash", "synthetic").Values(event.SourceID, event.EventID, event.OccurredAt, now, event.ActorAccountID, event.ActorKind, event.Action, event.ObjectID, scope.AppScope, scope.CohortVersion, org.Kind, org.NGDUID, org.DepartmentID, event.PayloadHash[:], true).Suffix("ON CONFLICT(source_id,event_id) DO NOTHING")
		sql, args, e := build(q)
		if e != nil {
			return out, e
		}
		tag, e := tx.Exec(ctx, sql, args...)
		if e != nil {
			return out, e
		}
		if tag.RowsAffected() == 1 {
			out.Inserted++
			continue
		}
		var hash []byte
		var appScope, cohort string
		query := sqlBuilder.Select("payload_hash", "app_scope", "cohort_version").From("employee_work_event").Where(sq.Eq{"source_id": event.SourceID, "event_id": event.EventID})
		sql, args, e = build(query)
		if e != nil {
			return out, e
		}
		if e = tx.QueryRow(ctx, sql, args...).Scan(&hash, &appScope, &cohort); e != nil {
			return out, e
		}
		if !bytes.Equal(hash, event.PayloadHash[:]) || appScope != scope.AppScope || cohort != scope.CohortVersion {
			return domain.WorkEventImportResult{}, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
		}
		out.Duplicates++
	}
	if e = tx.Commit(ctx); e != nil {
		return domain.WorkEventImportResult{}, e
	}
	return out, nil
}
