package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// StandBISnapshotRequest — доверенный операторский RO export, без HTTP surface.
type StandBISnapshotRequest struct {
	TargetID         string
	RecipeSHA256     string
	SessionSHA256    string
	RetainedSourceID string
	AsOf             time.Time
}

// StandBISnapshot содержит только безопасную identity и manifest; строки идут sink-ом.
type StandBISnapshot struct {
	Sources        map[string]string `json:"sources"`
	InputWindowEnd time.Time         `json:"input_window_end"`
	Format         string            `json:"format"`
	SchemaVersion  int               `json:"schema_version"`
	SnapshotID     string            `json:"snapshot_id"`
	TargetID       string            `json:"target_id"`
	RecipeSHA256   string            `json:"recipe_sha256"`
	CohortVersion  string            `json:"cohort_version"`
	CohortSHA256   string            `json:"cohort_sha256"`
	CatalogHash    string            `json:"catalog_hash"`
	AsOf           time.Time         `json:"as_of"`
	Start          time.Time         `json:"start"`
	End            time.Time         `json:"end"`
	Members        []StandBIMember   `json:"members"`
	Counts         map[string]int    `json:"counts"`
}
type StandBIMember struct {
	WellID   int64 `json:"well_id"`
	UnitekID int64 `json:"unitek_id"`
	ArmitsID int64 `json:"armits_id"`
}
type standBICount struct{ valid, marker, observed, unknown int }

var standBIUnits = map[string]string{"F_out": "Гц", "Ia": "А", "Ib": "А", "Ic": "А", "Ped_load": "%", "CosF": "", "R_izol": "кОм", "Motor_winding_temperature": "°C", "Pump_intake_pressure_kgs": "ат", "Annulus_pressure": "атм", "Vibration_X": "g", "Vibration_Y": "g", "Vibration_Z": "g", "I_disbalance": "%", "U_disbalance": "%", "DHS_state": "", "Pump_discharge_pressure": "ат", "Pump_intake_temperature": "°C", "Pump_discharge_flow": "м³/сут"}
var standBIHourly = map[string]bool{"F_out": true, "Ia": true, "Motor_winding_temperature": true, "Pump_intake_pressure_kgs": true, "Vibration_X": true, "R_izol": true}

func standBIValue(channel string, raw any) (*float64, string) {
	if raw == nil {
		return nil, "null_value"
	}
	value, ok := raw.(float64)
	if !ok || math.IsNaN(value) || math.IsInf(value, 0) {
		return nil, "nonfinite"
	}
	if channel == "R_izol" && value == 9999 {
		return nil, "invalid_marker"
	}
	return &value, "observed"
}
func standBIAuthority(ctx context.Context, tx pgx.Tx, digest string) error {
	var id, epoch int64
	e := tx.QueryRow(ctx, `SELECT s.user_id,s.authz_epoch FROM auth_session s JOIN auth_user u ON u.id=s.user_id WHERE s.token_hash=$1 AND s.expires_at>clock_timestamp() AND u.active AND u.authz_epoch=s.authz_epoch`, digest).Scan(&id, &epoch)
	if e != nil {
		return domain.NewError(domain.Forbidden, "stand_bi_session_required")
	}
	a, e := authorization(ctx, tx, id)
	if e != nil {
		return e
	}
	if !a.Active || a.Epoch != epoch || !a.FullApplicationScope() {
		return domain.NewError(domain.Forbidden, "stand_bi_full_scope_required")
	}
	return a.Require("analytics.read", "wells.read", "risks.read", "checks.read", "telemetry.read", "operating_reports.read", "equipment_passports.read", "work_records.read")
}

// ReadStandSeedBISnapshot держит один REPEATABLE READ READ ONLY snapshot.
// Callback обязан записывать bounded строки; не хранит всё содержимое в памяти.
func (r *Repository) ReadStandSeedBISnapshot(ctx context.Context, in StandBISnapshotRequest, sink func(string, json.RawMessage) error) (StandBISnapshot, error) {
	out := StandBISnapshot{Format: "stand-bi-v1", SchemaVersion: 1, SnapshotID: uuid.NewString(), TargetID: in.TargetID, RecipeSHA256: in.RecipeSHA256, CohortVersion: "stand-fleet-v1", AsOf: in.AsOf.UTC(), Start: in.AsOf.UTC().Truncate(24*time.Hour).AddDate(0, 0, -90), End: in.AsOf.UTC().Truncate(24 * time.Hour), Counts: map[string]int{}}
	if !standSeedUUID(in.TargetID) || len(in.RecipeSHA256) != 64 || len(in.SessionSHA256) != 64 || in.AsOf.IsZero() || in.AsOf.After(time.Now()) || sink == nil {
		return out, fmt.Errorf("invalid stand BI request")
	}
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SET LOCAL statement_timeout='45s'; SET LOCAL lock_timeout='2s'; SET LOCAL TIME ZONE 'UTC'`); e != nil {
		return out, e
	}
	var database, schema string
	var captured time.Time
	if e = tx.QueryRow(ctx, `SELECT current_database(),current_schema(),transaction_timestamp()`).Scan(&database, &schema, &captured); e != nil {
		return out, e
	}
	if database != "pulse_dev" || schema != "dev_stand" {
		return out, fmt.Errorf("stand BI target mismatch")
	}
	// as_of is the actual app MVCC read wall clock, never the frozen recipe T0.
	if captured.Sub(in.AsOf) > 5*time.Minute || in.AsOf.Sub(captured) > time.Minute {
		return out, fmt.Errorf("actual export as-of required")
	}
	out.AsOf = captured.UTC()
	out.End = out.AsOf.Truncate(24 * time.Hour)
	out.Start = out.End.AddDate(0, 0, -90)
	if e = standBIAuthority(ctx, tx, in.SessionSHA256); e != nil {
		return out, e
	}
	cohort, wells, e := readFundTx(ctx, tx, "stand-fleet-v1", false)
	if e != nil {
		return out, e
	}
	if cohort.ExpectedCount != 1100 {
		return out, fmt.Errorf("stand BI exact1100 required")
	}
	out.CohortSHA256 = cohort.ManifestSHA256
	var oldHash, activeHash, recipe, source string
	var epoch, cutoff time.Time
	var rolling bool
	if e = tx.QueryRow(ctx, `SELECT b.source_sha256,b.active_sha256,u.binding->>'recipe_sha256',u.source_id,(u.binding->>'epoch')::timestamptz,(u.binding->>'t0')::timestamptz-interval '24 hours',u.retention_receipt IS NOT NULL,(u.binding->>'t0')::timestamptz FROM stand_seed_source_binding b JOIN stand_seed_upstream_binding u USING(target_id) WHERE b.target_id=$1 AND b.active_version='stand-fleet-v1' AND b.source_version='dev100-v1'`, in.TargetID).Scan(&oldHash, &activeHash, &recipe, &source, &epoch, &cutoff, &rolling, &out.InputWindowEnd); e != nil {
		return out, e
	}
	out.Sources = map[string]string{"owned": source, "retained": in.RetainedSourceID}
	if rolling {
		cutoff = out.AsOf.Add(-24 * time.Hour)
	}
	if activeHash != cohort.ManifestSHA256 || recipe != in.RecipeSHA256 {
		return out, fmt.Errorf("stand BI binding mismatch")
	}
	old, oldWells, e := readFundTx(ctx, tx, "dev100-v1", false)
	if e != nil {
		return out, e
	}
	if old.ManifestSHA256 != oldHash || len(oldWells) != 100 {
		return out, fmt.Errorf("retained source mismatch")
	}
	retained := map[int64]bool{}
	for _, w := range oldWells {
		retained[w.ID] = true
	}
	var oldConfig domain.TelemetrySource
	var raw []byte
	if e = tx.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id=$1`, in.RetainedSourceID).Scan(&raw); e != nil {
		return out, e
	}
	if e = json.Unmarshal(raw, &oldConfig); e != nil {
		return out, e
	}
	for _, w := range wells {
		if w.UnitekID == nil || w.ArmitsID == nil {
			return out, fmt.Errorf("missing external binding")
		}
		out.Members = append(out.Members, StandBIMember{w.ID, *w.UnitekID, *w.ArmitsID})
	}
	canonicalMembers := make([]map[string]int64, 0, len(out.Members))
	for _, m := range out.Members {
		canonicalMembers = append(canonicalMembers, map[string]int64{"well_id": m.WellID, "unitek_id": m.UnitekID, "armits_id": m.ArmitsID})
	}
	out.CatalogHash, e = standSeedHash(canonicalMembers)
	if e != nil {
		return out, e
	}
	results, e := readStandBIResultsTx(ctx, tx, out.AsOf)
	if e != nil {
		return out, e
	}
	for _, w := range wells {
		// Resolve names once per well; all rows share the same catalog snapshot.
		var ngdu, department string
		if e = tx.QueryRow(ctx, `SELECT n.name,d.name FROM ngdu n CROSS JOIN department d WHERE n.id=$1 AND d.id=$2`, w.NGDU, w.Department).Scan(&ngdu, &department); e != nil {
			return out, e
		}
		put := func(name string, fields map[string]any) error {
			fields["well_id"] = w.ID
			fields["well_number"] = w.WellNumber
			fields["ngdu_name"] = ngdu
			fields["department_name"] = department
			fields["snapshot_id"] = out.SnapshotID
			fields["as_of"] = out.AsOf
			if _, ok := fields["provenance"]; !ok {
				fields["provenance"] = "saved_operational"
			}
			b, e := json.Marshal(fields)
			if e != nil {
				return e
			}
			if len(b) > 16384 {
				return fmt.Errorf("stand BI row bound")
			}
			if e = sink(name, b); e == nil {
				out.Counts[name]++
			}
			return e
		}

		// ID, timestamp and verdict always describe the same saved result.
		result, ok := results[w.ID]
		if !ok {
			result = standBIResult{Verdict: "unscored", Provenance: "saved_operational"}
		}
		if e = put("well_risk_latest", map[string]any{"verdict": result.Verdict, "last_check_at": result.CreatedAt, "check_id": result.ID, "provenance": result.Provenance}); e != nil {
			return out, e
		}
		counts := map[string]*standBICount{}
		expected := standBIDayGrid(out.Start, out.End, epoch, cutoff)
		hourlySeen := map[string]bool{}

		key := "pulse:" + strconv.FormatInt(w.ID, 10)
		src := source
		if retained[w.ID] {
			src = in.RetainedSourceID
			if oldConfig.WellIdentity == "" {
				key = strconv.FormatInt(*w.UnitekID, 10)
			}
		}
		rows, e := tx.Query(ctx, `SELECT measured_at,values FROM telemetry_measurement WHERE well_id=$1 AND source_id=$2 AND measured_at>=$3 AND measured_at<$4 AND (stand_seed_target_id=$5::uuid OR $6) ORDER BY measured_at`, key, src, out.Start, out.End, in.TargetID, retained[w.ID])
		if e != nil {
			return out, e
		}
		var latest *time.Time
		observedAny := false
		for rows.Next() {
			var at time.Time
			var values map[string]any
			if e = rows.Scan(&at, &raw); e != nil {
				rows.Close()
				return out, e
			}
			if e = json.Unmarshal(raw, &values); e != nil {
				rows.Close()
				return out, e
			}
			at = at.UTC()
			latest = &at
			// Historical minute rows may still be retained; expected hourly grid never counts them twice.
			onGrid := !at.Before(epoch) && at.Equal(at.Truncate(time.Minute)) && (!at.Before(cutoff) || at.Sub(epoch)%time.Hour == 0)
			for channel, unit := range standBIUnits {
				value, quality := standBIValue(channel, values[channel])
				if quality == "observed" {
					observedAny = true
				}
				ck := at.Format(time.DateOnly) + "/" + channel
				c := counts[ck]
				if c == nil {
					c = &standBICount{}
					counts[ck] = c
				}
				if onGrid && quality == "observed" {
					c.valid++
				}
				if onGrid && quality == "invalid_marker" {
					c.marker++
				}
				if onGrid {
					if channel == "R_izol" && quality == "null_value" {
						c.unknown++
					}
					c.observed++
				}
				bucket := at.Truncate(time.Hour)
				if standBIHourly[channel] && !hourlySeen[bucket.Format(time.RFC3339)+channel] && !bucket.Before(out.End.AddDate(0, 0, -7)) {
					hourlySeen[bucket.Format(time.RFC3339)+channel] = true
					var event any = at
					if e = put("telemetry_hourly", map[string]any{"param": channel, "unit": unit, "bucket_start": bucket, "bucket_end": bucket.Add(time.Hour), "event_at": event, "value": value, "quality": quality, "aggregation": "sampled_hourly", "origin": "stand_seed_v1"}); e != nil {
						rows.Close()
						return out, e
					}
				}
			}
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return out, e
		}

		if e = put("wells_registry", map[string]any{"active": w.Active, "archived_at": w.ArchivedAt, "ngdu": w.NGDU, "department": w.Department, "fund_type": w.FundType, "telemetry_loaded": observedAny}); e != nil {
			return out, e
		}
		for day, n := range expected {
			for channel, unit := range standBIUnits {
				c := counts[day+"/"+channel]
				if c == nil {
					c = &standBICount{}
				}
				if !retained[w.ID] && c.observed > n {
					return out, fmt.Errorf("grid count overflow")
				}
				fields := map[string]any{"day": day, "channel": channel, "unit": unit, "valid_observed": c.valid, "expected_grid": n, "missing_count": n - c.valid - c.marker, "invalid_marker_count": c.marker}
				if c.unknown > 0 {
					fields["missing_count"] = nil
					fields["invalid_marker_count"] = nil
				}
				if retained[w.ID] {
					fields["valid_observed"] = nil
					fields["expected_grid"] = nil
					fields["missing_count"] = nil
					fields["invalid_marker_count"] = nil
				}
				if e = put("telemetry_coverage_daily", fields); e != nil {
					return out, e
				}
			}
		}
		for at := out.End.AddDate(0, 0, -7); at.Before(out.End); at = at.Add(time.Hour) {
			for channel := range standBIHourly {
				if !hourlySeen[at.Format(time.RFC3339)+channel] {
					if e = put("telemetry_hourly", map[string]any{"param": channel, "unit": standBIUnits[channel], "bucket_start": at, "bucket_end": at.Add(time.Hour), "event_at": nil, "value": nil, "quality": "missing_sample", "aggregation": "sampled_hourly", "origin": "stand_seed_v1"}); e != nil {
						return out, e
					}
				}
			}
		}
		if e = tx.QueryRow(ctx, `SELECT max(measured_at) FROM telemetry_measurement WHERE well_id=$1 AND source_id=$2 AND measured_at<$3`, key, src, out.AsOf).Scan(&latest); e != nil {
			return out, e
		}
		var lag any
		if latest != nil {
			lag = out.AsOf.Sub(*latest).Minutes()
		}
		if e = put("telemetry_freshness", map[string]any{"last_measured_at": latest, "source_lag_minutes": lag, "publication_lag_minutes": 0}); e != nil {
			return out, e
		}
		flow := map[string]domain.DailyFlowSourceRow{}
		if !retained[w.ID] {
			capture, e := ReadStandSeedDailyFlowTx(ctx, tx, in.TargetID, w.ID, in.RecipeSHA256)
			if e != nil {
				return out, e
			}
			for _, r := range capture.Rows {
				flow[r.Date] = r
			}
		}
		msk := time.FixedZone("Europe/Moscow", 10800)
		local := out.AsOf.In(msk)
		closed := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, msk)
		for i := 90; i > 0; i-- {
			day := closed.AddDate(0, 0, -i).Format(time.DateOnly)
			r := flow[day]
			var actual, exp any
			if r.ActualHundredths != nil {
				actual = float64(*r.ActualHundredths) / 100
			}
			if r.ExpectedHundredths != nil {
				exp = float64(*r.ExpectedHundredths) / 100
			}
			if e = put("daily_flow", map[string]any{"day": day, "actual_m3": actual, "expected_m3": exp}); e != nil {
				return out, e
			}
		}
		queries := []struct{ name, sql string }{
			{"equipment_current", `SELECT i.id AS installation_id,c.model,i.slot AS category,i.installed_on,(($2::timestamptz AT TIME ZONE 'Europe/Moscow')::date-i.installed_on) AS age_days,true AS is_current FROM equipment_passport p JOIN equipment_passport_installation i ON i.passport_id=p.id AND i.status='current' JOIN equipment_passport_component c ON c.id=i.component_id WHERE p.well_id=$1`},
			{"work_history", `SELECT id AS work_id,completed_on::timestamptz AS performed_at,kind AS work_type,kind='replacement' AS is_replacement,false AS is_voided FROM work_record WHERE well_id=$1 AND state='recorded' AND completed_on>=$2::date-90 AND completed_on<$2::date`},
			{"operating_daily", `SELECT (day AT TIME ZONE 'Europe/Moscow')::date AS day,i.state,SUM(EXTRACT(EPOCH FROM (LEAST(COALESCE(i.effective_to,$2),day+interval '1 day',$2)-GREATEST(i.effective_from,day)))/3600) AS duration_hours FROM operating_interval i CROSS JOIN LATERAL generate_series((date_trunc('day',GREATEST(i.effective_from,$2::timestamptz-interval '90 days') AT TIME ZONE 'Europe/Moscow') AT TIME ZONE 'Europe/Moscow'),$2::timestamptz-interval '1 day',interval '1 day') day WHERE i.well_id=$1 AND i.validity='recorded' AND i.effective_from<$2 AND COALESCE(i.effective_to,$2)>day GROUP BY day,i.state HAVING SUM(EXTRACT(EPOCH FROM (LEAST(COALESCE(i.effective_to,$2),day+interval '1 day',$2)-GREATEST(i.effective_from,day))))>0`},
		}
		for _, q := range queries {
			until := out.AsOf
			if q.name == "operating_daily" {
				until = closed
			}
			rr, e := tx.Query(ctx, `SELECT row_to_json(q) FROM (`+q.sql+`) q`, w.ID, until)
			if e != nil {
				return out, e
			}
			for rr.Next() {
				var data []byte
				var fields map[string]any
				if e = rr.Scan(&data); e == nil {
					e = json.Unmarshal(data, &fields)
				}
				if e == nil {
					e = put(q.name, fields)
				}
				if e != nil {
					rr.Close()
					return out, e
				}
			}
			e = rr.Err()
			rr.Close()
			if e != nil {
				return out, e
			}
		}
	}
	if e = standBIAuthority(ctx, tx, in.SessionSHA256); e != nil {
		return out, e
	}
	if e = tx.Commit(ctx); e != nil {
		return out, e
	}
	// Fresh authorization after the data snapshot: revocation cannot hide behind RR.
	guard, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if e != nil {
		return out, e
	}
	defer guard.Rollback(ctx)
	if e = standBIAuthority(ctx, guard, in.SessionSHA256); e != nil {
		return out, e
	}
	return out, guard.Commit(ctx)
}

// standBIDayGrid считает ожидаемые slots только после зарегистрированного epoch.
// Наблюдения не участвуют: разрыв связи не уменьшает denominator.
func standBIDayGrid(start, end, epoch, cutoff time.Time) map[string]int {
	result := map[string]int{}
	for day := start; day.Before(end); day = day.AddDate(0, 0, 1) {
		result[day.Format(time.DateOnly)] = 0
	}
	at := start
	if at.Before(epoch) {
		at = epoch
	}
	for ; at.Before(end); at = at.Add(time.Minute) {
		if !at.Before(cutoff) || at.Sub(epoch)%time.Hour == 0 {
			result[at.UTC().Format(time.DateOnly)]++
		}
	}
	return result
}

// standBILatestResultsSQL chooses one actual persisted record, never a cohort
// verdict combined with an unrelated manual-check timestamp. Manual checks do
// not mutate operational tier/alerts; this BI source is latest saved result only.
const standBILatestResultsSQL = `WITH cohort AS (
 SELECT (o->>'app_well_id')::bigint AS well_id,
 CASE WHEN o->>'status'='scored' THEN o->'result'->>'verdict' ELSE o->>'status' END AS verdict,
 s.snapshot_id AS result_id,s.created_at,'saved_cohort_snapshot'::text AS provenance,0 AS priority
 FROM (SELECT snapshot_id,snapshot,created_at FROM ml_run_snapshot
 WHERE cohort_version='stand-fleet-v1' AND created_at<=$1 ORDER BY created_at DESC,run_id DESC LIMIT 1) s
 CROSS JOIN LATERAL jsonb_array_elements(s.snapshot->'outcomes') o
), manual AS (
 SELECT DISTINCT ON (well_id) well_id,result->>'verdict' AS verdict,id AS result_id,
 created_at,'saved_manual_check'::text AS provenance,1 AS priority
 FROM manual_check WHERE created_at<=$1 ORDER BY well_id,created_at DESC,id DESC
), candidates AS (SELECT * FROM cohort UNION ALL SELECT * FROM manual)
SELECT DISTINCT ON (well_id) well_id,verdict,result_id,created_at,provenance
FROM candidates ORDER BY well_id,created_at DESC,priority DESC,result_id DESC`

type standBIResult struct {
	Verdict    string
	ID         *string
	CreatedAt  *time.Time
	Provenance string
}

func readStandBIResultsTx(ctx context.Context, tx pgx.Tx, asOf time.Time) (map[int64]standBIResult, error) {
	rows, err := tx.Query(ctx, standBILatestResultsSQL, asOf)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]standBIResult{}
	for rows.Next() {
		var id int64
		var result standBIResult
		if err = rows.Scan(&id, &result.Verdict, &result.ID, &result.CreatedAt, &result.Provenance); err != nil {
			return nil, err
		}
		out[id] = result
	}
	return out, rows.Err()
}
