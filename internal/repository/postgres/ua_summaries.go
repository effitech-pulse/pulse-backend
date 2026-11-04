package postgres

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func (r *Repository) ReadUAUsage(ctx context.Context, s domain.UAScope, q domain.UAUsageQuery) (out domain.UAUsageSummary, err error) {
	if q.WindowDays != 7 && q.WindowDays != 28 && q.WindowDays != 90 {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	select {
	case r.uaCapture.reports <- struct{}{}:
		defer func() { <-r.uaCapture.reports }()
	default:
		return out, domain.UAErrorf(domain.Limited, "quota_exceeded")
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='3s';SET LOCAL lock_timeout='1s';SET LOCAL jit=off`); e != nil {
		return out, e
	}
	subject := *s.Principal.AccountID
	permission := domain.UAUsageSelfRead
	ids := []int64{subject}
	if q.EmployeeID != nil {
		subject = *q.EmployeeID
		ids = append(ids, subject)
		permission = domain.UAUsageEmployeeRead
	}
	if e = uaLockUsers(ctx, tx, ids); e != nil {
		return out, e
	}
	state, e := r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	if state.Authorization.Require(permission) != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	enabled := state.Activation.Collection
	if q.EmployeeID != nil {
		enabled = state.Activation.ManagerUsage
	}
	if !enabled || !state.Activation.PolicyApproved || state.Activation.PolicyVersion != s.PolicyVersion || state.Activation.CatalogVersion != domain.UACatalogVersion {
		return out, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	if q.EmployeeID != nil {
		var org domain.OrganizationScope
		e = tx.QueryRow(ctx, `SELECT org_kind,ngdu_id,department_id FROM ua_employee_grant WHERE viewer_id=$1 AND subject_id=$2 AND permission=$3 AND app_scope=$4 AND cohort_version=$5 AND revoked_at IS NULL FOR SHARE`, *s.Principal.AccountID, subject, permission, s.AppScope, s.CohortVersion).Scan(&org.Kind, &org.NGDUID, &org.DepartmentID)
		if errors.Is(e, pgx.ErrNoRows) {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		if e != nil {
			return out, e
		}
		var erased bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, subject).Scan(&erased); e != nil {
			return out, e
		}
		a, e := authorization(ctx, tx, subject)
		if isMissing(e) || erased {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		if e != nil {
			return out, e
		}
		if !a.Active || !uaOrgAllows(state.Authorization, a, org) {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
	}
	today := time.Date(s.Now.Year(), s.Now.Month(), s.Now.Day(), 0, 0, 0, 0, time.UTC)
	from := today.AddDate(0, 0, -q.WindowDays)
	out.Window = domain.UAWindow{Days: q.WindowDays, From: domain.UATimestamp(from), To: domain.UATimestamp(today), AsOf: domain.UATimestamp(today), Timezone: "UTC"}
	index := map[domain.UAFeature]int{}
	for _, feature := range domain.UAFeatures() {
		index[feature] = len(out.Features)
		out.Features = append(out.Features, domain.UAFeatureUsage{Feature: feature, Uses: "0", Outcomes: domain.NewUAOutcomeCounts()})
	}
	rows, e := tx.Query(ctx, `SELECT feature FROM ua_eligibility_day WHERE subject_id=$1 AND day>=($2::timestamptz AT TIME ZONE 'UTC')::date AND day<($3::timestamptz AT TIME ZONE 'UTC')::date AND app_scope=$4 AND cohort_version=$5 GROUP BY feature`, subject, from, today, s.AppScope, s.CohortVersion)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var feature domain.UAFeature
		if e = rows.Scan(&feature); e != nil {
			rows.Close()
			return out, e
		}
		if i, ok := index[feature]; ok {
			out.Features[i].Eligible = true
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	rows, e = tx.Query(ctx, `SELECT i.feature,count(*) FROM ua_intent i WHERE i.subject_id=$1 AND i.accepted_day>=($2::timestamptz AT TIME ZONE 'UTC')::date AND i.accepted_day<($3::timestamptz AT TIME ZONE 'UTC')::date AND i.accepted_at>=$2 AND i.accepted_at<$3 AND i.stage='use' AND i.app_scope=$4 AND i.cohort_version=$5 AND EXISTS(SELECT 1 FROM ua_eligibility_day e WHERE(e.day,e.subject_id,e.feature,e.cohort_id,e.app_scope,e.cohort_version)=(i.accepted_day,i.subject_id,i.feature,i.cohort_id,i.app_scope,i.cohort_version))GROUP BY i.feature`, subject, from, today, s.AppScope, s.CohortVersion)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var feature domain.UAFeature
		var n int64
		if e = rows.Scan(&feature, &n); e != nil {
			rows.Close()
			return out, e
		}
		if i, ok := index[feature]; ok {
			out.Features[i].Uses = strconv.FormatInt(n, 10)
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	rows, e = tx.Query(ctx, `SELECT feature,kind,count(*) FROM ua_outcome WHERE subject_id=$1 AND recorded_day>=($2::timestamptz AT TIME ZONE 'UTC')::date AND recorded_day<($3::timestamptz AT TIME ZONE 'UTC')::date AND recorded_at>=$2 AND recorded_at<$3 AND app_scope=$4 AND cohort_version=$5 AND kind NOT IN('waiting','unknown')GROUP BY feature,kind`, subject, from, today, s.AppScope, s.CohortVersion)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var feature domain.UAFeature
		var kind domain.UAOutcomeKind
		var n int64
		if e = rows.Scan(&feature, &kind, &n); e != nil {
			rows.Close()
			return out, e
		}
		if i, ok := index[feature]; ok {
			uaSetOutcomeCount(&out.Features[i].Outcomes, kind, n)
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	rows, e = tx.Query(ctx, `SELECT i.feature,CASE WHEN EXISTS(SELECT 1 FROM ua_outcome o WHERE(o.subject_id,o.intent_id)=(i.subject_id,i.intent_id) AND o.kind='waiting' AND o.recorded_at<$3)THEN 'waiting' ELSE 'unknown' END,count(*)FROM ua_intent i WHERE i.subject_id=$1 AND i.accepted_at>=$2 AND i.accepted_at<$3 AND i.accepted_day>=($2::timestamptz AT TIME ZONE 'UTC')::date AND i.accepted_day<($3::timestamptz AT TIME ZONE 'UTC')::date AND i.stage='use' AND i.app_scope=$4 AND i.cohort_version=$5 AND EXISTS(SELECT 1 FROM ua_eligibility_day e WHERE(e.day,e.subject_id,e.feature,e.cohort_id,e.app_scope,e.cohort_version)=(i.accepted_day,i.subject_id,i.feature,i.cohort_id,i.app_scope,i.cohort_version)) AND NOT EXISTS(SELECT 1 FROM ua_outcome o WHERE(o.subject_id,o.intent_id)=(i.subject_id,i.intent_id)AND o.kind NOT IN('waiting','unknown')AND o.recorded_at<$3)GROUP BY i.feature,2`, subject, from, today, s.AppScope, s.CohortVersion)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var feature domain.UAFeature
		var kind domain.UAOutcomeKind
		var n int64
		if e = rows.Scan(&feature, &kind, &n); e != nil {
			rows.Close()
			return out, e
		}
		if i, ok := index[feature]; ok {
			uaSetOutcomeCount(&out.Features[i].Outcomes, kind, n)
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	out.Coverage, e = r.uaUsageCoverageTx(ctx, tx, s, subject, from, today)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func uaSetOutcomeCount(v *domain.UAOutcomeCounts, kind domain.UAOutcomeKind, n int64) {
	s := strconv.FormatInt(n, 10)
	switch kind {
	case domain.UADisplaySuccess:
		v.DisplaySuccess = s
	case domain.UAExportGenerated:
		v.ExportGenerated = s
	case domain.UAPreviewReady:
		v.PreviewReady = s
	case domain.UACommitted:
		v.Committed = s
	case domain.UANoOp:
		v.NoOp = s
	case domain.UAOutcomeError:
		v.Error = s
	case domain.UACancelled:
		v.Cancelled = s
	case domain.UAWaiting:
		v.Waiting = s
	case domain.UAUnknown:
		v.Unknown = s
	}
}
func (r *Repository) uaUsageCoverageTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, subject int64, from, to time.Time) (out domain.UACoverage, err error) {
	out.Reasons = []string{}
	var started *string
	var days int
	var gate, collector, eligibility, erased bool
	err = tx.QueryRow(ctx, `WITH cohorts AS(SELECT cohort_id FROM ua_enrollment WHERE subject_id=$1 AND app_scope=$4 AND cohort_version=$5 UNION SELECT cohort_id FROM ua_eligibility_day WHERE subject_id=$1 AND day>=($2::timestamptz AT TIME ZONE 'UTC')::date AND day<($3::timestamptz AT TIME ZONE 'UTC')::date AND app_scope=$4 AND cohort_version=$5)SELECT min(c.day)::text,count(DISTINCT c.day),COALESCE(bool_and(c.gate_complete),false),COALESCE(bool_and(c.collector_complete AND NOT c.degraded AND NOT c.read_gap AND NOT c.quota_gap),false),COALESCE(bool_and(c.eligibility_complete AND NOT c.eligibility_gap),false),COALESCE(bool_or(c.erasure_revision>0),false)FROM ua_coverage_day c WHERE c.cohort_id IN(SELECT cohort_id FROM cohorts) AND c.day>=($2::timestamptz AT TIME ZONE 'UTC')::date AND c.day<($3::timestamptz AT TIME ZONE 'UTC')::date`, subject, from, to, s.AppScope, s.CohortVersion).Scan(&started, &days, &gate, &collector, &eligibility, &erased)
	if err != nil {
		return out, err
	}
	if started != nil {
		day, e := time.Parse("2006-01-02", *started)
		if e != nil {
			return out, e
		}
		v := domain.UATimestamp(day)
		out.StartedAt = &v
	}
	expected := int(to.Sub(from) / (24 * time.Hour))
	if days < expected {
		out.Reasons = append(out.Reasons, "not_collected")
	}
	if !gate {
		out.Reasons = append(out.Reasons, "gate_gap")
	}
	if !eligibility {
		out.Reasons = append(out.Reasons, "eligibility_gap")
	}
	if !collector {
		out.Reasons = append(out.Reasons, "collector_gap")
	}
	if erased {
		out.Reasons = append(out.Reasons, "erasure_revision")
	}
	out.RevisedAfterErasure = erased
	var cutoff *time.Time
	if err = tx.QueryRow(ctx, `SELECT cutoff_at FROM ua_activation WHERE id`).Scan(&cutoff); err != nil {
		return out, err
	}
	if cutoff != nil && cutoff.After(from) {
		out.Reasons = append(out.Reasons, "source_cutoff")
	}
	out.Complete = len(out.Reasons) == 0
	return out, nil
}
