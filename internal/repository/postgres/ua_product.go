package postgres

import (
	"context"
	"math/bits"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// Both report reads and feedback admission use the same server-owned fixed cohort evidence.
const uaProductEvidence = `SELECT cohort_id,subject_id FROM ua_enrollment WHERE app_scope=$1 AND cohort_version=$2 AND enabled_from<=$4 AND(enabled_to IS NULL OR enabled_to>$4)
 UNION SELECT cohort_id,subject_id FROM ua_eligibility_day WHERE app_scope=$1 AND cohort_version=$2 AND day>=($3::timestamptz AT TIME ZONE 'UTC')::date AND day<=($4::timestamptz AT TIME ZONE 'UTC')::date
 UNION SELECT cohort_id,subject_id FROM ua_intent WHERE app_scope=$1 AND cohort_version=$2 AND accepted_at>=$3 AND accepted_at<=$4
 UNION SELECT cohort_id,subject_id FROM ua_outcome WHERE app_scope=$1 AND cohort_version=$2 AND recorded_at>=$3 AND recorded_at<=$4 AND subject_id IS NOT NULL
 UNION SELECT cohort_id,actor_id FROM ua_feedback WHERE app_scope=$1 AND cohort_version=$2 AND recorded_at>=$3 AND recorded_at<=$4 AND actor_id IS NOT NULL`

func uaFixedProductCohortTx(ctx context.Context, tx pgx.Tx, s domain.UAScope) (string, error) {
	now := uaNow(s)
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
	rows, e := tx.Query(ctx, `WITH evidence AS(`+uaProductEvidence+`)SELECT DISTINCT cohort_id FROM evidence e WHERE NOT EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=e.subject_id)ORDER BY cohort_id LIMIT 2`, s.AppScope, s.CohortVersion, cutoff, now)
	if e != nil {
		return "", e
	}
	defer rows.Close()
	var cohort string
	n := 0
	for rows.Next() {
		if e = rows.Scan(&cohort); e != nil {
			return "", e
		}
		n++
	}
	if e = rows.Err(); e != nil {
		return "", e
	}
	if n != 1 || len(cohort) == 0 || len(cohort) > 120 {
		return "", domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return cohort, nil
}
func uaProductUniverseTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, cohort string) ([]int64, error) {
	now := uaNow(s)
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
	rows, e := tx.Query(ctx, `WITH evidence AS(`+uaProductEvidence+`)SELECT DISTINCT subject_id FROM evidence e WHERE cohort_id=$5 AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=e.subject_id)ORDER BY subject_id LIMIT 101`, s.AppScope, s.CohortVersion, cutoff, now, cohort)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	ids := []int64{}
	for rows.Next() {
		var id int64
		if e = rows.Scan(&id); e != nil {
			return nil, e
		}
		ids = append(ids, id)
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	if len(ids) > domain.UAProductMaxSubjects {
		return nil, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return ids, nil
}
func (r *Repository) uaProductFrameTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, snapshot bool) (domain.UAAccessState, error) {
	var v domain.UAAccessState
	var e error
	if snapshot {
		v, e = r.uaAuthoritySnapshotTx(ctx, tx, s)
	} else {
		v, e = r.uaAuthorityTx(ctx, tx, s)
	}
	if e != nil {
		return v, e
	}
	if v.Authorization.Require(domain.UAProductRead) != nil {
		return v, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if !v.Activation.Product || !v.Activation.PolicyApproved || v.Activation.PolicyVersion != s.PolicyVersion || v.Activation.CatalogVersion != domain.UACatalogVersion {
		return v, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	if s.Generation != 0 && s.Generation != v.Activation.Generation {
		return v, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
	}
	return v, nil
}

func (r *Repository) ReadUAProductFamily(ctx context.Context, s domain.UAScope, asOf time.Time) (out domain.UAProductFamily, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	now := uaNow(s)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	if asOf != today {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	select {
	case r.uaCapture.reports <- struct{}{}:
		defer func() { <-r.uaCapture.reports }()
	default:
		return out, domain.UAErrorf(domain.Limited, "quota_exceeded")
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='3s';SET LOCAL lock_timeout='1s';SET LOCAL jit=off`); e != nil {
		return out, e
	}
	state, e := r.uaProductFrameTx(ctx, tx, s, true)
	if e != nil {
		return out, e
	}
	cohort, e := uaFixedProductCohortTx(ctx, tx, s)
	if e != nil {
		return out, e
	}
	subjects, e := uaProductUniverseTx(ctx, tx, s, cohort)
	if e != nil {
		return out, e
	}
	out.AsOf = asOf
	out.SubjectCount = uint8(len(subjects))
	mapping := make(map[int64]int, len(subjects))
	for i, id := range subjects {
		mapping[id] = i
	}
	coverages, e := uaProductCoveragesTx(ctx, tx, s, cohort, asOf)
	if e != nil {
		return out, e
	}
	availability, e := r.uaProductAvailabilityTx(ctx, tx, s, state.Activation)
	if e != nil {
		return out, e
	}
	for w, days := range []int{7, 28, 90} {
		out.Windows[w].Days = days
		out.Windows[w].Coverage = coverages[w]
		for i, feature := range domain.UAFeatures() {
			v := &out.Windows[w].Features[i]
			v.Feature = feature
			v.Availability = "unavailable"
			if availability[i] {
				v.Availability = "available"
			}
			v.Coverage = coverages[w]
		}
	}
	rows, e := tx.Query(ctx, uaProductAggregates, s.AppScope, s.CohortVersion, cohort, asOf.AddDate(0, 0, -90), asOf)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var feature domain.UAFeature
		var metric string
		var actor int64
		var band int
		var n int64
		if e = rows.Scan(&feature, &metric, &actor, &band, &n); e != nil {
			rows.Close()
			return out, e
		}
		idx, ok := mapping[actor]
		if !ok {
			rows.Close()
			return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
		}
		if e = uaProductAdd(&out, feature, metric, idx, band, n); e != nil {
			rows.Close()
			return out, e
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	for w := range out.Windows {
		window := &out.Windows[w]
		for i := range window.Features {
			v := &window.Features[i]
			v.Eligible.Raw.Count = int64(uaProductCount(v.Eligible.Raw.Contributors))
			v.ActiveUsers.Raw.Count = int64(uaProductCount(v.ActiveUsers.Raw.Contributors))
			for b := 0; b < 2; b++ {
				window.Eligible.Raw.Contributors[b] |= v.Eligible.Raw.Contributors[b]
				window.Active.Raw.Contributors[b] |= v.ActiveUsers.Raw.Contributors[b]
			}
		}
		window.Eligible.Raw.Count = int64(uaProductCount(window.Eligible.Raw.Contributors))
		window.Active.Raw.Count = int64(uaProductCount(window.Active.Raw.Contributors))
	}
	if e = domain.ValidateUAProductFamily(out); e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}
func uaProductCount(v domain.UAContributorBitset) int {
	return bits.OnesCount64(v[0]) + bits.OnesCount64(v[1])
}
func uaProductAdd(f *domain.UAProductFamily, feature domain.UAFeature, metric string, actor, band int, n int64) error {
	idx := -1
	for i, v := range domain.UAFeatures() {
		if v == feature {
			idx = i
			break
		}
	}
	if idx < 0 || band < 0 || band > 2 || actor < 0 || actor >= 100 || n < 1 {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	for w := band; w < 3; w++ {
		v := &f.Windows[w].Features[idx]
		var cell *domain.UAProductCell
		switch metric {
		case "eligible":
			cell = &v.Eligible
		case "use":
			cell = &v.UseCount
			v.ActiveUsers.Raw.Contributors[actor/64] |= uint64(1) << uint(actor%64)
		default:
			cell = uaProductEventCell(v, metric)
		}
		if cell == nil {
			return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
		}
		cell.Raw.Contributors[actor/64] |= uint64(1) << uint(actor%64)
		if metric != "eligible" {
			if n > int64(^uint64(0)>>1)-cell.Raw.Count {
				return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
			}
			cell.Raw.Count += n
		}
	}
	if band > 0 && metric != "eligible" {
		b := uaProductEventBands(&f.TimeBands[idx], metric)
		if b == nil {
			return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
		}
		b[band-1][actor/64] |= uint64(1) << uint(actor%64)
	}
	return nil
}
func uaProductEventCell(v *domain.UAProductFeatureCells, k string) *domain.UAProductCell {
	switch k {
	case "display_success":
		return &v.Outcomes.DisplaySuccess
	case "export_generated":
		return &v.Outcomes.ExportGenerated
	case "preview_ready":
		return &v.Outcomes.PreviewReady
	case "committed":
		return &v.Outcomes.Committed
	case "no_op":
		return &v.Outcomes.NoOp
	case "error":
		return &v.Outcomes.Error
	case "cancelled":
		return &v.Outcomes.Cancelled
	case "waiting":
		return &v.Outcomes.Waiting
	case "unknown":
		return &v.Outcomes.Unknown
	case "feedback_missing":
		return &v.Feedback.Missing
	case "feedback_difficult":
		return &v.Feedback.Difficult
	case "feedback_remove":
		return &v.Feedback.Remove
	}
	return nil
}
func uaProductEventBands(v *domain.UAProductFeatureBands, k string) *domain.UAContributorBands {
	switch k {
	case "use":
		return &v.UseCount
	case "display_success":
		return &v.Outcomes.DisplaySuccess
	case "export_generated":
		return &v.Outcomes.ExportGenerated
	case "preview_ready":
		return &v.Outcomes.PreviewReady
	case "committed":
		return &v.Outcomes.Committed
	case "no_op":
		return &v.Outcomes.NoOp
	case "error":
		return &v.Outcomes.Error
	case "cancelled":
		return &v.Outcomes.Cancelled
	case "waiting":
		return &v.Outcomes.Waiting
	case "unknown":
		return &v.Outcomes.Unknown
	case "feedback_missing":
		return &v.Feedback.Missing
	case "feedback_difficult":
		return &v.Feedback.Difficult
	case "feedback_remove":
		return &v.Feedback.Remove
	}
	return nil
}

const uaProductAggregates = `WITH events AS(
 SELECT feature,'eligible'::text metric,subject_id,(day::timestamp AT TIME ZONE 'UTC')at FROM ua_eligibility_day WHERE app_scope=$1 AND cohort_version=$2 AND cohort_id=$3 AND day>=($4::timestamptz AT TIME ZONE 'UTC')::date AND day<($5::timestamptz AT TIME ZONE 'UTC')::date
 UNION ALL SELECT feature,'use',subject_id,accepted_at FROM ua_intent i WHERE app_scope=$1 AND cohort_version=$2 AND cohort_id=$3 AND stage='use' AND accepted_at>=$4 AND accepted_at<$5 AND accepted_day>=($4::timestamptz AT TIME ZONE 'UTC')::date AND accepted_day<($5::timestamptz AT TIME ZONE 'UTC')::date AND EXISTS(SELECT 1 FROM ua_eligibility_day e WHERE(e.day,e.subject_id,e.feature,e.cohort_id,e.app_scope,e.cohort_version)=(i.accepted_day,i.subject_id,i.feature,i.cohort_id,i.app_scope,i.cohort_version))
 UNION ALL SELECT feature,kind,subject_id,recorded_at FROM ua_outcome WHERE app_scope=$1 AND cohort_version=$2 AND cohort_id=$3 AND recorded_at>=$4 AND recorded_at<$5 AND recorded_day>=($4::timestamptz AT TIME ZONE 'UTC')::date AND recorded_day<($5::timestamptz AT TIME ZONE 'UTC')::date AND kind NOT IN('waiting','unknown')AND subject_id IS NOT NULL
 UNION ALL SELECT i.feature,CASE WHEN EXISTS(SELECT 1 FROM ua_outcome o WHERE(o.subject_id,o.intent_id)=(i.subject_id,i.intent_id)AND o.kind='waiting' AND o.recorded_at<$5)THEN 'waiting' ELSE 'unknown' END,i.subject_id,i.accepted_at FROM ua_intent i WHERE i.app_scope=$1 AND i.cohort_version=$2 AND i.cohort_id=$3 AND i.stage='use' AND i.accepted_at>=$4 AND i.accepted_at<$5 AND i.accepted_day>=($4::timestamptz AT TIME ZONE 'UTC')::date AND i.accepted_day<($5::timestamptz AT TIME ZONE 'UTC')::date AND EXISTS(SELECT 1 FROM ua_eligibility_day e WHERE(e.day,e.subject_id,e.feature,e.cohort_id,e.app_scope,e.cohort_version)=(i.accepted_day,i.subject_id,i.feature,i.cohort_id,i.app_scope,i.cohort_version))AND NOT EXISTS(SELECT 1 FROM ua_outcome o WHERE(o.subject_id,o.intent_id)=(i.subject_id,i.intent_id)AND o.kind NOT IN('waiting','unknown')AND o.recorded_at<$5)
 UNION ALL SELECT feature,'feedback_'||category,actor_id,recorded_at FROM ua_feedback WHERE app_scope=$1 AND cohort_version=$2 AND cohort_id=$3 AND recorded_at>=$4 AND recorded_at<$5 AND actor_id IS NOT NULL AND feature<>'new_feature'
 )SELECT feature,metric,subject_id,CASE WHEN at>=$5::timestamptz-interval '7 days' THEN 0 WHEN at>=$5::timestamptz-interval '28 days' THEN 1 ELSE 2 END band,count(*)FROM events e WHERE NOT EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=e.subject_id)GROUP BY feature,metric,subject_id,band`

func uaProductCoveragesTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, cohort string, asOf time.Time) (out [3]domain.UAProductCoverage, err error) {
	type dayFlags struct {
		day                                  time.Time
		gate, collector, eligibility, erased bool
	}
	var cutoff *time.Time
	if err = tx.QueryRow(ctx, `SELECT cutoff_at FROM ua_activation WHERE id`).Scan(&cutoff); err != nil {
		return out, err
	}
	rows, e := tx.Query(ctx, `SELECT day::text,gate_complete AND policy_version=$4 AND catalog_version=$5,collector_complete AND NOT degraded AND NOT read_gap AND NOT quota_gap,eligibility_complete AND NOT eligibility_gap,erasure_revision>0 FROM ua_coverage_day WHERE cohort_id=$1 AND day>=($2::timestamptz AT TIME ZONE 'UTC')::date AND day<($3::timestamptz AT TIME ZONE 'UTC')::date ORDER BY day`, cohort, asOf.AddDate(0, 0, -90), asOf, s.PolicyVersion, domain.UACatalogVersion)
	if e != nil {
		return out, e
	}
	days := make([]dayFlags, 0, 90)
	for rows.Next() {
		var date string
		var d dayFlags
		if e = rows.Scan(&date, &d.gate, &d.collector, &d.eligibility, &d.erased); e != nil {
			rows.Close()
			return out, e
		}
		d.day, e = time.Parse("2006-01-02", date)
		if e != nil {
			rows.Close()
			return out, e
		}
		days = append(days, d)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	if len(days) > 90 {
		return out, domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	for i, n := range []int{7, 28, 90} {
		v := &out[i]
		v.Reasons = []string{}
		gate, collector, eligibility := true, true, true
		count := 0
		from := asOf.AddDate(0, 0, -n)
		if len(days) > 0 {
			at := days[0].day
			v.StartedAt = &at
		}
		for _, d := range days {
			if d.day.Before(from) {
				continue
			}
			count++
			gate = gate && d.gate
			collector = collector && d.collector
			eligibility = eligibility && d.eligibility
			v.RevisedAfterErasure = v.RevisedAfterErasure || d.erased
		}
		if count < n {
			v.Reasons = append(v.Reasons, "not_collected")
		}
		if !gate {
			v.Reasons = append(v.Reasons, "gate_gap")
		}
		if !eligibility {
			v.Reasons = append(v.Reasons, "eligibility_gap")
		}
		if !collector {
			v.Reasons = append(v.Reasons, "collector_gap")
		}
		if cutoff == nil || cutoff.After(from) {
			v.Reasons = append(v.Reasons, "source_cutoff")
		}
		v.Complete = len(v.Reasons) == 0
		if v.RevisedAfterErasure {
			v.Reasons = append(v.Reasons, "erasure_revision")
		}
	}
	return out, nil
}
func (r *Repository) uaProductAvailabilityTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.UAActivation) (out [8]bool, err error) {
	var visible bool
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM well w WHERE $1='research' OR EXISTS(SELECT 1 FROM app_cohort_member m WHERE m.version=$2 AND m.well_id=w.id))`, s.AppScope, s.CohortVersion).Scan(&visible); err != nil {
		return out, err
	}
	file, e := r.uaFileSourceReadyTx(ctx, tx)
	if e != nil {
		return out, e
	}
	caps := r.uaCapture.sources
	out = [8]bool{visible && caps.Wells, visible && caps.Wells, visible && caps.Telemetry, visible && caps.Risks, visible && (caps.PeriodChecks || file), visible && (caps.PeriodChecks || caps.Risks || file), visible && caps.EquipmentPassport, caps.Tasks && a.Tasks}
	return out, nil
}
