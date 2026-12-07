package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaEnrollment struct {
	SubjectID     int64  `json:"subject_id"`
	CohortID      string `json:"cohort_id"`
	AppScope      string `json:"app_scope"`
	CohortVersion string `json:"cohort_version"`
	Notice        bool   `json:"notice"`
}

func (r *Repository) uaClock() time.Time { return r.uaCapture.clock().UTC() }
func (r *Repository) uaEligibilitySnapshotTx(ctx context.Context, tx pgx.Tx, at time.Time) (err error) {
	if e := r.uaLedgerGuardTx(ctx, tx); e != nil {
		return e
	}
	frame, e := r.uaEligibilityFrameTx(ctx, tx)
	if e != nil {
		return e
	}
	defer func() {
		if err == nil {
			var after string
			after, err = r.uaEligibilityFrameTx(ctx, tx)
			if err == nil && after != frame {
				err = fmt.Errorf("UA eligibility inputs changed during snapshot")
			}
		}
	}()

	var activation domain.UAActivation
	if e := tx.QueryRow(ctx, `SELECT collection,policy_approved,policy_version,tasks,restore_ready FROM ua_activation WHERE id`).Scan(&activation.Collection, &activation.PolicyApproved, &activation.PolicyVersion, &activation.Tasks, &activation.RestoreReady); e != nil {
		return e
	}
	if !activation.RestoreReady {
		return nil
	}
	versions, e := r.standSeedProducerVersionsTx(ctx, tx)
	if e != nil {
		return e
	}
	enrolled, e := list[uaEnrollment](ctx, tx, sqlBuilder.Select("e.subject_id,e.cohort_id,e.app_scope,e.cohort_version").Column(sq.Expr(`EXISTS(SELECT 1 FROM ua_policy_notice n WHERE n.subject_id=e.subject_id AND n.policy_version=?) AS notice`, activation.PolicyVersion)).From("ua_enrollment e").Where(sq.Eq{"e.app_scope": r.uaCapture.appScope, "e.cohort_version": versions}).Where(r.uaEnrollmentContextPredicate("e")).Where(sq.Expr("e.enabled_from<=? AND (e.enabled_to IS NULL OR e.enabled_to>?)", at, at)).Where("NOT EXISTS(SELECT 1 FROM ua_subject_erasure x WHERE x.subject_id=e.subject_id)").OrderBy("e.subject_id").Limit(101))
	if e != nil {
		return e
	}
	if len(enrolled) > 100 {
		return fmt.Errorf("UA enrolled capacity exceeded")
	}
	if len(enrolled) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(enrolled))
	for _, v := range enrolled {
		ids = append(ids, v.SubjectID)
	}
	rows, e := list[authorizationRow](ctx, tx, authorizationQuery().Where(sq.Eq{"u.id": ids}))
	if e != nil {
		return e
	}
	auth := make(map[int64]domain.AuthorizationSnapshot, len(rows))
	for _, v := range rows {
		a := v.snapshot()
		auth[a.AccountID] = a
	}
	wells, e := list[domain.Well](ctx, tx, sqlBuilder.Select(wellColumns).From("well").Limit(10001))
	if e != nil {
		return e
	}
	if len(wells) > 10000 {
		return fmt.Errorf("UA visible object input bound exceeded")
	}
	members, e := list[struct {
		Version string `json:"cohort_version"`
		WellID  int64  `json:"well_id"`
	}](ctx, tx, sqlBuilder.Select("version AS cohort_version,well_id").From("app_cohort_member").Where(sq.Eq{"version": versions}).Limit(10001))
	if e != nil {
		return e
	}
	if len(members) > 10000 {
		return fmt.Errorf("UA cohort member bound exceeded")
	}
	memberSet := map[string]map[int64]bool{}
	for _, v := range members {
		if memberSet[v.Version] == nil {
			memberSet[v.Version] = map[int64]bool{}
		}
		memberSet[v.Version][v.WellID] = true
	}
	// Candidate grants are loaded once; the same current-authority intersection is used by employee reads.
	grants, e := list[uaEligibilityGrant](ctx, tx, sqlBuilder.Select("viewer_id,subject_id,app_scope,cohort_version,org_kind,ngdu_id,department_id").From("ua_employee_grant").Where(sq.Eq{"viewer_id": ids, "permission": domain.UATasksEmployeeManage, "app_scope": r.uaCapture.appScope, "cohort_version": versions, "revoked_at": nil}).Limit(10001))
	if e != nil {
		return e
	}
	if len(grants) > 10000 {
		return fmt.Errorf("UA grant bound exceeded")
	}
	missing := map[int64]bool{}
	for _, g := range grants {
		if _, ok := auth[g.SubjectID]; !ok {
			missing[g.SubjectID] = true
		}
	}
	if len(missing) > 1000 {
		return fmt.Errorf("UA grant input bound exceeded")
	}
	if len(missing) > 0 {
		ids := make([]int64, 0, len(missing))
		for id := range missing {
			ids = append(ids, id)
		}
		targets, e := list[authorizationRow](ctx, tx, authorizationQuery().Where(sq.Eq{"u.id": ids}))
		if e != nil {
			return e
		}
		for _, row := range targets {
			a := row.snapshot()
			auth[a.AccountID] = a
		}
	}
	fileReady, e := r.uaFileSourceReadyTx(ctx, tx)
	if e != nil {
		return e
	}
	insert := uaEligibilityInsert()
	inserted := 0
	cohorts := map[string]bool{}
	for _, v := range enrolled {
		a, ok := auth[v.SubjectID]
		if !ok {
			continue
		}
		if len(versions) > 1 && (!a.Active || a.Require() != nil) {
			continue
		}

		visible := false
		for _, w := range wells {
			if a.AllowsWell(w) && (v.AppScope == "research" || memberSet[v.CohortVersion][w.ID]) {
				visible = true
				break
			}
		}
		// The validated shared source frame and exact enrollment predicate already bind
		// this actor to its source; use current authorization over that exact member set.
		if len(versions) > 1 && !visible {
			continue
		}
		canManage := false
		for _, g := range grants {
			if g.ViewerID == v.SubjectID && g.AppScope == v.AppScope && g.CohortVersion == v.CohortVersion {
				target, ok := auth[g.SubjectID]
				if ok && target.Active && uaOrgAllows(a, target, domain.OrganizationScope{Kind: g.OrgKind, NGDUID: g.NGDUID, DepartmentID: g.DepartmentID}) {
					canManage = true
					break
				}
			}
		}
		caps := r.uaCapture.sources
		caps.FileChecks = false
		if p := r.uaCapture.filePolicy; p != nil && fileReady && slices.Contains(p.AllowedAccountIDs, v.SubjectID) && v.AppScope == "cohort" && v.CohortVersion == p.CohortVersion {
			for _, w := range wells {
				if a.AllowsWell(w) && w.Active && w.ArchivedAt == nil && memberSet[v.CohortVersion][w.ID] {
					for _, allowed := range p.AllowedInputs {
						if allowed.WellID == w.ID {
							caps.FileChecks = true
						}
					}
				}
			}
		}
		caps.Tasks = caps.Tasks && activation.Tasks
		in := domain.UAEligibilityInput{Authorization: a, Personal: r.uaCapture.personal, Enrolled: true, PolicyApproved: activation.PolicyApproved, Collection: activation.Collection, VisibleWell: visible, CanManageTasks: canManage, Sources: caps}
		var n int
		insert, n, e = uaAddEligibility(insert, at, v.CohortID, activation.PolicyVersion, v.AppScope, v.CohortVersion, in)
		if e != nil {
			return e
		}
		inserted += n
		gate := activation.Collection && activation.PolicyApproved && v.Notice
		if old, ok := cohorts[v.CohortID]; ok {
			cohorts[v.CohortID] = old && gate
		} else {
			cohorts[v.CohortID] = gate
		}
	}
	if inserted > 0 {
		if _, e = execute(ctx, tx, insert); e != nil {
			return e
		}
	}
	coverage := sqlBuilder.Insert("ua_coverage_day").Columns("day", "cohort_id", "policy_version", "catalog_version", "gate_complete", "collector_complete", "eligibility_complete")
	for cohort, gate := range cohorts {
		coverage = coverage.Values(at.Format("2006-01-02"), cohort, activation.PolicyVersion, domain.UACatalogVersion, gate, true, true)
	}
	coverage = coverage.Suffix(`ON CONFLICT(day,cohort_id)DO UPDATE SET gate_complete=ua_coverage_day.gate_complete AND EXCLUDED.gate_complete AND ua_coverage_day.policy_version=EXCLUDED.policy_version AND ua_coverage_day.catalog_version=EXCLUDED.catalog_version,eligibility_complete=ua_coverage_day.eligibility_complete AND NOT ua_coverage_day.eligibility_gap,collector_complete=ua_coverage_day.collector_complete AND NOT ua_coverage_day.degraded AND NOT ua_coverage_day.read_gap AND NOT ua_coverage_day.quota_gap`)
	if len(cohorts) > 0 {
		if _, e = execute(ctx, tx, coverage); e != nil {
			return e
		}
	}

	return nil
}

type uaEligibilityGrant struct {
	ViewerID      int64  `json:"viewer_id"`
	SubjectID     int64  `json:"subject_id"`
	AppScope      string `json:"app_scope"`
	CohortVersion string `json:"cohort_version"`
	OrgKind       string `json:"org_kind"`
	NGDUID        *int64 `json:"ngdu_id"`
	DepartmentID  *int64 `json:"department_id"`
}

func uaEligibilityInsert() sq.InsertBuilder {
	return sqlBuilder.Insert("ua_eligibility_day").Columns("day", "subject_id", "feature", "cohort_id", "reason", "policy_version", "catalog_version", "epoch", "fingerprint", "app_scope", "cohort_version").Suffix("ON CONFLICT DO NOTHING")
}
func uaAddEligibility(q sq.InsertBuilder, at time.Time, cohort, policy, appScope, cohortVersion string, in domain.UAEligibilityInput) (sq.InsertBuilder, int, error) {
	raw, e := json.Marshal(in)
	if e != nil {
		return q, 0, e
	}
	fp := sha256.Sum256(raw)
	n := 0
	for _, v := range domain.EvaluateUAEligibility(in) {
		if v.Available {
			q = q.Values(at.UTC().Format("2006-01-02"), in.Authorization.AccountID, v.Feature, cohort, v.Reason, policy, domain.UACatalogVersion, in.Authorization.Epoch, fp[:], appScope, cohortVersion)
			n++
		}
	}
	return q, n, nil
}
func (r *Repository) uaSaveEligibilityTx(ctx context.Context, tx pgx.Tx, at time.Time, cohort, policy, appScope, cohortVersion string, in domain.UAEligibilityInput) error {
	q, n, e := uaAddEligibility(uaEligibilityInsert(), at, cohort, policy, appScope, cohortVersion, in)
	if e != nil || n == 0 {
		return e
	}
	_, e = execute(ctx, tx, q)
	return e
}
func (r *Repository) uaEligibilityHookTx(ctx context.Context, tx pgx.Tx) {
	at := r.uaClock()
	if !r.uaOptionalTx(ctx, tx, at, false, func() error { return r.uaEligibilitySnapshotTx(ctx, tx, at) }) {
		r.uaCapture.mu.Lock()
		r.uaCapture.eligibilityGaps[at.Format("2006-01-02")] = true
		r.uaCapture.mu.Unlock()
	}
}
func (r *Repository) CaptureUAEligibility(ctx context.Context, day time.Time) (err error) {
	now := r.uaClock()
	if day.UTC().Format("2006-01-02") != now.Format("2006-01-02") {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return uaStoreError(e)
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL jit=off`); e != nil {
		return uaStoreError(e)
	}
	if e = r.uaEligibilitySnapshotTx(ctx, tx, now); e != nil {
		r.uaDegrade(now, false)
		return uaStoreError(e)
	}
	if e = r.uaPersistDegradedTx(ctx, tx); e != nil {
		return uaStoreError(e)
	}
	return uaStoreError(tx.Commit(ctx))
}
func (r *Repository) uaPersistDegradedTx(ctx context.Context, tx pgx.Tx) error {
	versions, e := r.standSeedProducerVersionsTx(ctx, tx)
	if e != nil {
		return e
	}
	actors, e := list[struct {
		ID int64 `json:"subject_id"`
	}](ctx, tx, sqlBuilder.Select("e.subject_id").From("ua_enrollment e").Where(sq.Eq{"e.app_scope": r.uaCapture.appScope, "e.cohort_version": versions}).Where(r.uaEnrollmentContextPredicate("e")))
	if e != nil {
		return e
	}
	actorIDs := []int64{}
	for _, a := range actors {
		actorIDs = append(actorIDs, a.ID)
	}
	r.uaCapture.mu.Lock()
	cutoff := r.uaClock().AddDate(0, 0, -90).Format("2006-01-02")
	for day := range r.uaCapture.degraded {
		if day < cutoff {
			delete(r.uaCapture.degraded, day)
		}
	}
	for day := range r.uaCapture.eligibilityGaps {
		if day < cutoff {
			delete(r.uaCapture.eligibilityGaps, day)
		}
	}
	for key := range r.uaCapture.originGaps {
		if key.Day < cutoff {
			delete(r.uaCapture.originGaps, key)
		}
	}
	origins := make(map[uaOriginGapKey]uaOriginGapFlags, len(r.uaCapture.originGaps))
	for k, v := range r.uaCapture.originGaps {
		origins[k] = v
	}
	flags := make(map[string]bool, len(r.uaCapture.degraded))
	for k, v := range r.uaCapture.degraded {
		flags[k] = v
	}
	eligibility := make(map[string]bool, len(r.uaCapture.eligibilityGaps))
	for k, v := range r.uaCapture.eligibilityGaps {
		eligibility[k] = v
	}
	r.uaCapture.mu.Unlock()
	for key, flags := range origins {
		if _, e := tx.Exec(ctx, `INSERT INTO ua_coverage_day(day,cohort_id,policy_version,catalog_version,gate_complete,collector_complete,eligibility_complete,degraded,read_gap)VALUES($1::date,$2,$3,$4,$5,false,false,true,$6)ON CONFLICT(day,cohort_id)DO UPDATE SET collector_complete=false,degraded=true,read_gap=ua_coverage_day.read_gap OR EXCLUDED.read_gap,gate_complete=ua_coverage_day.gate_complete AND $5`, key.Day, key.Cohort, key.Policy, domain.UACatalogVersion, !flags.Gate, flags.Read); e != nil {
			return e
		}
	}
	for day := range eligibility {
		if _, e := tx.Exec(ctx, `UPDATE ua_coverage_day SET eligibility_gap=true,eligibility_complete=false WHERE day=$1::date AND cohort_id IN(SELECT cohort_id FROM ua_enrollment WHERE app_scope=$2 AND cohort_version=ANY($3::text[]) AND subject_id=ANY($4::bigint[]))`, day, r.uaCapture.appScope, versions, actorIDs); e != nil {
			return e
		}
	}
	for day, read := range flags {
		if _, e := tx.Exec(ctx, `UPDATE ua_coverage_day SET degraded=true,collector_complete=false,read_gap=read_gap OR $2 WHERE day=$1::date AND cohort_id IN(SELECT cohort_id FROM ua_enrollment WHERE app_scope=$3 AND cohort_version=ANY($4::text[]) AND subject_id=ANY($5::bigint[]))`, day, read, r.uaCapture.appScope, versions, actorIDs); e != nil {
			return e
		}
	}
	return nil
}

func (r *Repository) uaIngestEligibilityTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, v domain.UAAccessState) (map[domain.UAFeature]bool, error) {
	visible := false
	q := sqlBuilder.Select("1").From("well w").Where(visibleWellPredicate(v.Authorization, "w"))
	if s.AppScope == "cohort" {
		q = q.Where(sq.Eq{"w.id": s.WellIDs})
	}
	query, args, e := build(sqlBuilder.Select().Column(sq.Expr("EXISTS(?)", q)))
	if e != nil {
		return nil, e
	}
	if e = tx.QueryRow(ctx, query, args...).Scan(&visible); e != nil {
		return nil, e
	}
	caps := r.uaCapture.sources
	caps.Tasks = caps.Tasks && v.Activation.Tasks
	caps.FileChecks = false
	if p := r.uaCapture.filePolicy; p != nil && r.uaCapture.sources.FileChecks && slices.Contains(p.AllowedAccountIDs, *s.Principal.AccountID) && s.AppScope == "cohort" && s.CohortVersion == p.CohortVersion {
		ready, e := r.uaFileSourceReadyTx(ctx, tx)
		if e != nil {
			return nil, e
		}
		allowed := make([]int64, 0, len(p.AllowedInputs))
		for _, v := range p.AllowedInputs {
			allowed = append(allowed, v.WellID)
		}
		q := sqlBuilder.Select("1").From("well w").Where(visibleWellPredicate(v.Authorization, "w")).Where(sq.Eq{"w.id": allowed, "w.active": true, "w.archived_at": nil}).Where(sq.Eq{"w.id": s.WellIDs})
		query, args, e := build(sqlBuilder.Select().Column(sq.Expr("EXISTS(?)", q)))
		if e != nil {
			return nil, e
		}
		var object bool
		if e = tx.QueryRow(ctx, query, args...).Scan(&object); e != nil {
			return nil, e
		}
		caps.FileChecks = ready && object
	}
	manage := false
	if v.Authorization.Require(domain.UATasksEmployeeManage) == nil {
		grants, e := list[uaEligibilityGrant](ctx, tx, sqlBuilder.Select("viewer_id,subject_id,app_scope,cohort_version,org_kind,ngdu_id,department_id").From("ua_employee_grant").Where(sq.Eq{"viewer_id": *s.Principal.AccountID, "permission": domain.UATasksEmployeeManage, "app_scope": s.AppScope, "cohort_version": s.CohortVersion, "revoked_at": nil}).Limit(1001))
		if e != nil {
			return nil, e
		}
		if len(grants) > 1000 {
			return nil, fmt.Errorf("UA grant bound exceeded")
		}
		if len(grants) > 0 {
			ids := make([]int64, 0, len(grants))
			for _, g := range grants {
				ids = append(ids, g.SubjectID)
			}
			rows, e := list[authorizationRow](ctx, tx, authorizationQuery().Where(sq.Eq{"u.id": ids}))
			if e != nil {
				return nil, e
			}
			for _, row := range rows {
				a := row.snapshot()
				for _, g := range grants {
					if a.AccountID == g.SubjectID && a.Active && uaOrgAllows(v.Authorization, a, domain.OrganizationScope{Kind: g.OrgKind, NGDUID: g.NGDUID, DepartmentID: g.DepartmentID}) {
						manage = true
					}
				}
			}
		}
	}
	in := domain.UAEligibilityInput{Authorization: v.Authorization, Personal: true, Enrolled: v.Enrolled, PolicyApproved: v.Activation.PolicyApproved, Collection: v.Activation.Collection, VisibleWell: visible, CanManageTasks: manage, Sources: caps}
	if e = r.uaSaveEligibilityTx(ctx, tx, uaNow(s), v.CohortID, s.PolicyVersion, s.AppScope, s.CohortVersion, in); e != nil {
		return nil, e
	}
	out := map[domain.UAFeature]bool{}
	for _, item := range domain.EvaluateUAEligibility(in) {
		out[item.Feature] = item.Available
	}
	return out, nil
}

func (r *Repository) uaFileSourceReadyTx(ctx context.Context, tx pgx.Tx) (bool, error) {
	p := r.uaCapture.filePolicy
	if p == nil || !r.uaCapture.sources.FileChecks {
		return false, nil
	}
	var ready bool
	e := tx.QueryRow(ctx, `SELECT current_schema()=$1 AND EXISTS(SELECT 1 FROM file_job_pilot_guard WHERE id AND run_id=$2 AND manifest_sha256=$3 AND synthetic_only)AND EXISTS(SELECT 1 FROM app_cohort WHERE version=$4 AND manifest_sha256=$5)`, p.TestSchema, p.RunID, p.ManifestSHA256, p.CohortVersion, p.CohortManifestSHA256).Scan(&ready)
	return ready, e
}

// Mutating source transactions retain their isolation; a changed input frame rolls
// back only the optional snapshot and records an honest gap rather than a hybrid day.
func (r *Repository) uaEligibilityFrameTx(ctx context.Context, tx pgx.Tx) (string, error) {
	versions, e := r.standSeedProducerVersionsTx(ctx, tx)
	if e != nil {
		return "", e
	}
	var frame string
	e = tx.QueryRow(ctx, `SELECT md5(jsonb_build_array(
 (SELECT revision FROM auth_rbac_state WHERE id),
 (SELECT md5(string_agg(id::text||':'||revision::text,',' ORDER BY id))FROM(SELECT id,revision FROM well ORDER BY id LIMIT 10001)w),
 (SELECT md5(string_agg(well_id::text||':'||revision::text,',' ORDER BY version,well_id))FROM app_cohort_member WHERE version=ANY($1::text[])),
 (SELECT generation FROM ua_activation WHERE id),
 (SELECT md5(string_agg(subject_id::text||':'||revision::text,',' ORDER BY subject_id))FROM ua_enrollment WHERE app_scope=$2 AND cohort_version=ANY($1::text[])),
 (SELECT md5(string_agg(n.subject_id::text||':'||n.policy_version||':'||n.acknowledged_at::text,',' ORDER BY n.subject_id,n.policy_version))FROM ua_policy_notice n JOIN ua_enrollment e ON e.subject_id=n.subject_id WHERE e.app_scope=$2 AND e.cohort_version=ANY($1::text[])),
 (SELECT row_to_json(g)::text FROM file_job_pilot_guard g WHERE id),
 (SELECT md5(string_agg(to_jsonb(g)::text,',' ORDER BY app_scope,cohort_version,viewer_id,subject_id,permission))FROM ua_employee_grant g WHERE app_scope=$2 AND cohort_version=ANY($1::text[])),
 (SELECT md5(string_agg(to_jsonb(b)::text,',' ORDER BY actor_id)) FROM stand_seed_context_binding b WHERE active_version=$3)
 )::text)`, versions, r.uaCapture.appScope, r.uaCapture.cohortVersion).Scan(&frame)
	return frame, e
}
