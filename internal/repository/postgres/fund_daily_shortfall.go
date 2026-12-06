package postgres

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// ReadFundDailySnapshot связывает authority, фонд и mutable источники одним RR снимком.
func (r *Repository) ReadFundDailySnapshot(ctx context.Context, in service.FundDailyRead) (service.FundDailySnapshot, error) {
	out := service.FundDailySnapshot{Wells: []domain.Well{}, Departments: []domain.FundDailyDepartment{}, Actuals: map[int64][]domain.DailyFlowSourceRow{}, Captures: map[int64]service.StandSeedDailyCapture{}}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='4s'`); e != nil {
		return out, e
	}
	a, e := fundDailyAuthority(ctx, tx)
	if e != nil {
		return out, e
	}
	var wells []domain.Well
	if in.CohortVersion != "" {
		var c domain.Cohort
		c, wells, e = readFundTx(ctx, tx, in.CohortVersion, false)
		if e != nil {
			return out, e
		}
		if in.Profile != nil && (c.Version != in.Profile.CohortVersion || c.ManifestSHA256 != in.Profile.CohortManifestSHA256 || c.ExpectedCount != len(in.Profile.Members)) {
			return out, fmt.Errorf("daily cohort profile changed")
		}
	} else if in.DepartmentID != nil {
		wells, e = list[domain.Well](ctx, tx, sqlBuilder.Select(wellColumns).From("well").Where(visibleWellPredicate(a, "")).Where(sq.Eq{"department": *in.DepartmentID}).OrderBy("id").Limit(10001))
		if e != nil {
			return out, e
		}
		if len(wells) > 10000 {
			return out, fmt.Errorf("daily fund limit exceeded")
		}
	}
	// Options describe the complete authorized fund. Only selected well rows are capped.
	optionsQuery := sqlBuilder.Select("w.department AS id", "NULLIF(d.name,'') AS name").Distinct().From("well w").LeftJoin("department d ON d.id=w.department").Where(visibleWellPredicate(a, "w")).OrderBy("w.department")
	if in.CohortVersion != "" {
		optionsQuery = optionsQuery.Where(sq.Expr("w.id IN (?)", sqlBuilder.Select("well_id").From("app_cohort_member").Where(sq.Eq{"version": in.CohortVersion})))
	}
	options, e := list[struct {
		ID   int64   `json:"id"`
		Name *string `json:"name"`
	}](ctx, tx, optionsQuery)
	if e != nil {
		return out, e
	}
	for _, option := range options {
		out.Departments = append(out.Departments, domain.FundDailyDepartment{ID: strconv.FormatInt(option.ID, 10), Name: option.Name})
	}

	if in.Profile != nil {
		members := map[int64]domain.DailyFlowMember{}
		for _, m := range in.Profile.Members {
			if _, ok := members[m.WellID]; ok {
				return out, fmt.Errorf("duplicate daily member")
			}
			members[m.WellID] = m
		}
		for _, w := range wells {
			if !a.AllowsWell(w) {
				continue
			}
			m, ok := members[w.ID]
			if !ok || w.UnitekID == nil || w.ArmitsID == nil || *w.UnitekID != m.UnitekID || *w.ArmitsID != m.ArmitsID {
				return out, fmt.Errorf("daily binding changed")
			}
		}
	}
	for _, w := range wells {
		if !a.AllowsWell(w) {
			continue
		}
		if in.DepartmentID != nil && w.Department == *in.DepartmentID {
			out.Wells = append(out.Wells, w)
		}
	}
	if len(out.Wells) > 10000 {
		return out, fmt.Errorf("daily fund limit exceeded")
	}
	raw, e := json.Marshal(struct {
		Authority   domain.AuthorizationSnapshot
		Wells       []domain.Well
		Departments []domain.FundDailyDepartment
	}{a, out.Wells, out.Departments})
	if e != nil {
		return out, e
	}
	sum := sha256.Sum256(raw)
	out.Guard = hex.EncodeToString(sum[:])
	if !in.MetadataOnly && len(out.Wells) > 0 {
		selected := make([]int64, 0, len(out.Wells))
		for _, w := range out.Wells {
			selected = append(selected, w.ID)
		}
		if in.Telemetry {
			out.SeedStart, out.Last, out.Actuals, e = fundTelemetryTx(ctx, tx, selected)
			if e != nil {
				return out, e
			}
		}
		if in.TargetID != "" {
			owned := map[int64]bool{}
			for _, id := range in.OwnedIDs {
				owned[id] = true
			}
			captureIDs := []int64{}
			for _, id := range selected {
				if owned[id] {
					captureIDs = append(captureIDs, id)
				}
			}
			if len(captureIDs) > 0 {
				out.Captures, e = fundCapturesTx(ctx, tx, in.TargetID, in.Recipe, captureIDs)
				if e != nil {
					return out, e
				}
			}
		}
	}
	return out, tx.Commit(ctx)
}
func fundDailyAuthority(ctx context.Context, tx pgx.Tx) (domain.AuthorizationSnapshot, error) {
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || !p.Authenticated || p.Authorization == nil {
		return domain.AuthorizationSnapshot{}, domain.NewError(domain.Unauthorized, "session_expired")
	}
	a := *p.Authorization
	if p.AccountID != nil {
		var e error
		a, e = authorization(ctx, tx, *p.AccountID)
		if e != nil {
			return a, e
		}
		if !a.Active || a.Epoch != p.Authorization.Epoch {
			return a, domain.NewError(domain.Unauthorized, "session_expired")
		}
		if hash := domain.FundDailySessionHash(ctx); hash != "" {
			var valid bool
			session := sqlBuilder.Select("1").From("auth_session").Where(sq.Eq{"token_hash": hash, "user_id": a.AccountID, "authz_epoch": a.Epoch}).Where("expires_at>clock_timestamp()")
			query, args, err := build(sqlBuilder.Select().Column(sq.Expr("EXISTS (?)", session)))
			if err != nil {
				return a, err
			}
			e = tx.QueryRow(ctx, query, args...).Scan(&valid)
			if e != nil {
				return a, e
			}
			if !valid {
				return a, domain.NewError(domain.Unauthorized, "session_expired")
			}
		}
	}
	return a, a.Require("wells.read", "telemetry.read")
}
func fundCapturesTx(ctx context.Context, tx pgx.Tx, target, recipe string, ids []int64) (map[int64]service.StandSeedDailyCapture, error) {
	out := map[int64]service.StandSeedDailyCapture{}
	record, e := one[struct {
		Plan json.RawMessage `json:"plan"`
	}](ctx, tx, sqlBuilder.Select("plan").From("stand_seed_manifest").Where(sq.Eq{"target_id": target}))
	if e != nil {
		return nil, e
	}
	var plan domain.StandSeedPlan
	if e = json.Unmarshal(record.Plan, &plan); e != nil {
		return nil, e
	}
	members := make(map[string]domain.StandSeedMember, len(plan.Members))
	for _, m := range plan.Members {
		members[m.Number] = m
	}
	query, args, e := build(sqlBuilder.Select("s.object_id,o.receipt->'payload',s.original_sha256,w.object_key").From("stand_seed_object s").Join("stand_seed_operation o ON o.target_id=s.target_id AND o.operation_key=s.operation_key AND o.state='completed'").Join("stand_seed_object w ON w.target_id=s.target_id AND w.kind='well' AND w.object_key=s.object_key AND w.object_id=s.object_id").Where(sq.Eq{"s.target_id": target, "s.kind": "daily_flow", "s.object_id": ids}).Where("o.operation_key='daily-capture/'||s.object_key"))
	if e != nil {
		return nil, e
	}
	rows, e := tx.Query(ctx, query, args...)
	if e != nil {
		return nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var raw []byte
		var sha, number string
		if e = rows.Scan(&id, &raw, &sha, &number); e != nil {
			return nil, e
		}
		var c service.StandSeedDailyCapture
		if e = json.Unmarshal(raw, &c); e != nil {
			return nil, e
		}
		hash, err := standSeedHash(c)
		if err != nil || hash != sha || c.WellID != id || c.TargetID != target || c.RecipeSHA256 != recipe || c.Number != number {
			return nil, standSeedConflict()
		}
		if _, ok := out[c.WellID]; ok {
			return nil, standSeedConflict()
		}
		member, ok := members[c.Number]
		if !ok {
			return nil, standSeedConflict()
		}
		memberPlan := plan
		memberPlan.Members = []domain.StandSeedMember{member}
		if e = service.ValidateStandSeedDailyCapture(memberPlan, c); e != nil {
			return nil, e
		}
		out[c.WellID] = c
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	if len(out) != len(ids) {
		return nil, fmt.Errorf("incomplete daily captures")
	}
	return out, nil
}
func fundTelemetryTx(ctx context.Context, tx pgx.Tx, ids []int64) (time.Time, time.Time, map[int64][]domain.DailyFlowSourceRow, error) {
	var start, end time.Time
	out := map[int64][]domain.DailyFlowSourceRow{}
	guardSQL, guardArgs, e := build(sqlBuilder.Select().Column(sq.Expr("((passport->>'start')::timestamptz AT TIME ZONE ?)::date", "Europe/Moscow")).Column(sq.Expr("((passport->>'end')::timestamptz AT TIME ZONE ?)::date-2", "Europe/Moscow")).From("demo_seed_manifest").Where("current_database()=? AND current_schema()=?", "pulse_vps_stage", "pulse_stand").Where(sq.Eq{"fingerprint": domain.StandTelemetryManifestSHA256}).Where("passport->>'synthetic'='true'"))
	if e != nil {
		return start, end, nil, e
	}
	e = tx.QueryRow(ctx, guardSQL, guardArgs...).Scan(&start, &end)
	if e != nil {
		return start, end, nil, e
	}
	members, e := list[struct {
		ID int64 `json:"well_id"`
	}](ctx, tx, sqlBuilder.Select("well_id").From("app_cohort_member").Where(sq.Eq{"version": "pulse-vps-synthetic-300-v1", "well_id": ids}))
	if e != nil {
		return start, end, nil, e
	}
	if len(members) != len(ids) {
		return start, end, nil, fmt.Errorf("incomplete telemetry membership")
	}
	pulseIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		pulseIDs = append(pulseIDs, "pulse:"+strconv.FormatInt(id, 10))
	}
	const channel = "Flowrate for previously day"
	query, args, e := build(sqlBuilder.Select().Options("DISTINCT ON (well_id, day)").Column("well_id").Column(sq.Expr("(measured_at AT TIME ZONE ?)::date-1 AS day", "Europe/Moscow")).Column(sq.Expr("round((values -> ?)::numeric*100)::bigint", channel)).From("telemetry_measurement").Where(sq.Eq{"well_id": pulseIDs, "source_id": domain.StandTelemetryDatasetVersion, "quality": "synthetic"}).Where("jsonb_typeof(values -> ?)='number'", channel).Where("(values -> ?) BETWEEN '0'::jsonb AND '300'::jsonb", channel).Where("measured_at >= (?::date::timestamp AT TIME ZONE ?)", end.AddDate(0, 0, -88), "Europe/Moscow").Where("measured_at < (?::date::timestamp AT TIME ZONE ?)", end.AddDate(0, 0, 2), "Europe/Moscow").OrderBy("well_id", "day", "measured_at DESC"))
	if e != nil {
		return start, end, nil, e
	}
	rows, e := tx.Query(ctx, query, args...)
	if e != nil {
		return start, end, nil, e
	}
	defer rows.Close()
	for rows.Next() {
		var pulseID string
		var day time.Time
		var actual int64
		if e = rows.Scan(&pulseID, &day, &actual); e != nil {
			return start, end, nil, e
		}
		id, err := strconv.ParseInt(pulseID[len("pulse:"):], 10, 64)
		if err != nil {
			return start, end, nil, err
		}
		out[id] = append(out[id], domain.DailyFlowSourceRow{Date: day.Format(time.DateOnly), ActualHundredths: &actual, RecordState: "present"})
	}
	return start, end, out, rows.Err()
}
