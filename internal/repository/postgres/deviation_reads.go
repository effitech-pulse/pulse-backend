package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func deviationPairTx(ctx context.Context, tx pgx.Tx, id string) (domain.DeviationPair, error) {
	return deviationPairForUseTx(ctx, tx, id, true)
}

// deviationPairBindingsTx проверяет действующую связь источника и каналов для
// сохранённого основания. Изменение роли словаря не переписывает старый снимок.
func deviationPairBindingsTx(ctx context.Context, tx pgx.Tx, id string) (domain.DeviationPair, error) {
	return deviationPairForUseTx(ctx, tx, id, false)
}

func deviationPairForUseTx(ctx context.Context, tx pgx.Tx, id string, calculation bool) (domain.DeviationPair, error) {
	var p domain.DeviationPair
	var raw []byte
	if e := tx.QueryRow(ctx, `SELECT config FROM deviation_pair WHERE pair_id=$1 AND enabled FOR SHARE`, id).Scan(&raw); e != nil {
		return p, domain.OperatingError(domain.Missing, "not_found")
	}
	if e := json.Unmarshal(raw, &p); e != nil {
		return p, e
	}
	if p.PairID != id || p.SourceID == "" || p.MeasurementFieldID == "" || p.SetpointFieldID == "" || p.MaxAgeSeconds < 1 || p.MaxAgeSeconds > 86400 || p.MappingVersion == "" || p.Unit == "" || p.AbsoluteUnit == "" || p.MeasurementFieldID != p.SourceID+":"+p.MeasurementChannel || p.SetpointFieldID != p.SourceID+":"+p.SetpointChannel || (p.Direction != "above" && p.Direction != "below") {
		return p, domain.OperatingError(domain.Unavailable, "invalid_pair_configuration")
	}
	var sourceRaw []byte
	var source domain.TelemetrySource
	if e := tx.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id=$1 FOR SHARE`, p.SourceID).Scan(&sourceRaw); e != nil {
		return p, e
	}
	if e := json.Unmarshal(sourceRaw, &source); e != nil {
		return p, e
	}
	fact, set, running := false, false, false
	for _, m := range source.Mappings {
		options := domain.SourceMappingOptions(m)
		if m.Parameter == p.MeasurementChannel && (!calculation || (options.Type == "number" && options.Purpose == "measurement")) && m.Unit == p.Unit {
			fact = true
		}
		if m.Parameter == p.SetpointChannel && (!calculation || (options.Type == "number" && options.Purpose == "setpoint")) && m.Unit == p.SetpointUnit {
			set = true
		}
		if m.Parameter == p.RunningField && (!calculation || (options.Type == "number" && options.Purpose == "measurement")) {
			running = true
		}
	}
	if !fact || !set || !running {
		return p, domain.OperatingError(domain.Unavailable, "invalid_pair_configuration")
	}
	// Existing task snapshots stay immutable; new reports cannot use the
	// relative capability recorded by older Celsius configurations.
	if p.Unit == "°C" {
		p.RelativeAllowed = false
	}
	return p, nil
}
func (r *Repository) DeviationCatalog(ctx context.Context, p domain.OperatingPolicy) ([]domain.DeviationPair, error) {
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	a, _, e := operatingAuthority(ctx, tx)
	if e != nil {
		return nil, e
	}
	if !(a.FullApplicationScope() && a.Require("integrations.update") == nil) {
		for _, permission := range []domain.Permission{"operating_reports.read", "telemetry.read", "integrations.read"} {
			if e = a.Require(permission); e != nil {
				return nil, domain.OperatingError(domain.Forbidden, "permission_required")
			}
		}
	}
	rows, e := tx.Query(ctx, `SELECT pair_id FROM deviation_pair WHERE enabled ORDER BY pair_id LIMIT 101`)
	if e != nil {
		return nil, e
	}
	ids := []string{}
	for rows.Next() {
		var id string
		if e = rows.Scan(&id); e != nil {
			rows.Close()
			return nil, e
		}
		ids = append(ids, id)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	if len(ids) > 100 {
		return nil, domain.OperatingError(domain.Invalid, "report_too_large")
	}
	out := []domain.DeviationPair{}
	for _, id := range ids {
		pair, e := deviationPairTx(ctx, tx, id)
		if e != nil {
			var configErr *domain.PassportError
			if errors.As(e, &configErr) && configErr.Code == "invalid_pair_configuration" {
				continue
			}
			return nil, e
		}
		out = append(out, pair)
	}
	return out, tx.Commit(ctx)
}
func deviationInputTx(ctx context.Context, tx pgx.Tx, p domain.DeviationPair, well domain.PassportID, asOf time.Time) (domain.DeviationInput, string, error) {
	inputs, ids, e := deviationInputsTx(ctx, tx, p, []domain.OperatingWell{{WellID: well}}, asOf)
	return inputs[well], ids[well], e
}
func deviationContextValue(q domain.DeviationQuery, p domain.DeviationPair, well domain.PassportID, i domain.DeviationInput, id string, ev domain.DeviationEvaluation) domain.DeviationContext {
	unit := p.AbsoluteUnit
	if q.Mode == "percent" {
		unit = "%"
	}
	return domain.DeviationContext{WellID: well, PairID: p.PairID, SourceID: p.SourceID, MeasurementFieldID: p.MeasurementFieldID, SetpointFieldID: p.SetpointFieldID, MeasurementChannel: p.MeasurementChannel, SetpointChannel: p.SetpointChannel, MappingVersion: p.MappingVersion, MeasurementID: id, SetpointID: ev.Setpoint.ID, MeasuredAt: i.MeasuredAt, SetpointValidFrom: ev.Setpoint.ValidFrom, SetpointValidTo: ev.Setpoint.ValidTo, Quality: i.Quality, Fact: *i.Fact, Setpoint: *ev.Setpoint.Value, Difference: *ev.Difference, Unit: unit, MeasurementUnit: p.Unit, DifferenceUnit: unit, Query: q, GraphFrom: i.MeasuredAt.Add(-12 * time.Hour), GraphTo: i.MeasuredAt.Add(12 * time.Hour), Demo: p.Demo}
}
func deviationContextAccess(ctx context.Context, tx pgx.Tx, policy domain.OperatingPolicy, c domain.DeviationContext) error {
	a, _, e := operatingAuthority(ctx, tx, "operating_reports.read", "telemetry.read", "integrations.read")
	if e != nil {
		return e
	}
	return deviationContextAccessForAuthorization(ctx, tx, policy, a, c)
}
func deviationContextAccessForAuthorization(ctx context.Context, tx pgx.Tx, policy domain.OperatingPolicy, a domain.AuthorizationSnapshot, c domain.DeviationContext) error {
	for _, permission := range []domain.Permission{"operating_reports.read", "telemetry.read", "integrations.read"} {
		if e := a.Require(permission); e != nil {
			return domain.OperatingError(domain.Forbidden, "permission_required")
		}
	}
	if _, e := passportWells(ctx, tx, policy, a, []domain.PassportID{c.WellID}, false); e != nil {
		return e
	}
	p, e := deviationPairBindingsTx(ctx, tx, c.PairID)
	if e != nil {
		return e
	}
	if p.SourceID != c.SourceID || p.MeasurementFieldID != c.MeasurementFieldID || p.SetpointFieldID != c.SetpointFieldID || p.MeasurementChannel != c.MeasurementChannel || p.SetpointChannel != c.SetpointChannel {
		return domain.OperatingError(domain.Forbidden, "permission_required")
	}
	return nil
}
func resolveDeviationContext(ctx context.Context, tx pgx.Tx, policy domain.OperatingPolicy, token string) (domain.DeviationContext, error) {
	var c domain.DeviationContext
	principal, ok := domain.CurrentPrincipal(ctx)
	if !ok || principal.AccountID == nil {
		return c, domain.OperatingError(domain.Unauthorized, "personal_session_required")
	}
	var raw []byte
	if e := tx.QueryRow(ctx, `SELECT snapshot FROM deviation_context WHERE token=$1 AND actor_id=$2 AND app_scope=$3 AND cohort_version=$4 AND expires_at>now() FOR SHARE`, token, *principal.AccountID, policy.AppScope, policy.CohortVersion).Scan(&raw); e != nil {
		return c, domain.OperatingError(domain.Duplicate, "deviation_context_changed")
	}
	if e := json.Unmarshal(raw, &c); e != nil {
		return c, e
	}
	// Common order is pair → source → case → task. Acquire the pair without
	// reading/locking the source first: two creates must never upgrade SHARE to UPDATE.
	if _, e := tx.Exec(ctx, `SELECT pair_id FROM deviation_pair WHERE pair_id=$1 FOR SHARE`, c.PairID); e != nil {
		return c, e
	}
	if _, e := tx.Exec(ctx, `SELECT id FROM telemetry_source WHERE id=$1 FOR UPDATE`, c.SourceID); e != nil {
		return c, e
	}
	if e := deviationContextAccess(ctx, tx, policy, c); e != nil {
		return c, e
	}
	p, e := deviationPairTx(ctx, tx, c.PairID)
	if e != nil {
		return c, e
	}
	i, id, e := deviationInputTx(ctx, tx, p, c.WellID, c.Query.AsOf)
	if e != nil {
		return c, e
	}
	ev := domain.EvaluateDeviation(c.Query, p, i)
	if ev.Status != "deviation" {
		return c, domain.OperatingError(domain.Duplicate, "deviation_context_changed")
	}
	fresh := deviationContextValue(c.Query, p, c.WellID, i, id, ev)
	fresh.ViewID = c.ViewID
	fresh.CapturedAt = c.CapturedAt
	if operatingDigest(fresh) != operatingDigest(c) {
		return c, domain.OperatingError(domain.Duplicate, "deviation_context_changed")
	}
	return c, nil
}
func (r *Repository) ReadDeviationReport(ctx context.Context, policy domain.OperatingPolicy, q domain.DeviationQuery, wells []domain.OperatingWell) (domain.DeviationReport, error) {
	out := domain.DeviationReport{NormalizedQuery: q, Items: []domain.DeviationRow{}}
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	a, _, e := operatingAuthority(ctx, tx, "operating_reports.read", "telemetry.read", "integrations.read")
	if e != nil {
		return out, e
	}
	p, e := deviationPairTx(ctx, tx, q.PairID)
	if e != nil {
		return out, e
	}
	if q.Direction != p.Direction || (q.Mode == "percent" && !p.RelativeAllowed) || math.IsNaN(q.Threshold) || math.IsInf(q.Threshold, 0) {
		return out, domain.OperatingError(domain.Invalid, "validation_error")
	}
	// The service snapshot is ACL scoped; verify the entire supplied set again with one query.
	ids := []int64{}
	for _, w := range wells {
		ids = append(ids, int64(w.WellID))
	}
	if len(ids) > 0 {
		query := sqlBuilder.Select("count(*)").From("well w").Where(sq.Eq{"w.id": ids}).Where(visibleWellPredicate(a, "w"))
		if policy.AppScope == "cohort" {
			query = query.Where(sq.Expr("w.id IN (?)", sqlBuilder.Select("well_id").From("app_cohort_member").Where(sq.Eq{"version": policy.CohortVersion})))
		}
		raw, args, e := build(query)
		if e != nil {
			return out, e
		}
		var count int
		if e = tx.QueryRow(ctx, raw, args...).Scan(&count); e != nil {
			return out, e
		}
		if count != len(ids) {
			return out, domain.OperatingError(domain.Forbidden, "permission_required")
		}
	}
	inputs, identities, e := deviationInputsTx(ctx, tx, p, wells, q.AsOf)
	if e != nil {
		return out, e
	}
	for _, w := range wells {
		i, id := inputs[w.WellID], identities[w.WellID]
		ev := domain.EvaluateDeviation(q, p, i)
		row := domain.DeviationRow{WellID: w.WellID, WellNumber: w.WellNumber, DeviationEvaluation: ev}
		if ev.Status != "unavailable" {
			c := deviationContextValue(q, p, w.WellID, i, id, ev)
			row.Context = &c
		}
		if q.View == "deviations" && ev.Status != "deviation" {
			continue
		}
		out.Items = append(out.Items, row)
	}
	if q.Sort == "difference_desc" {
		slices.SortStableFunc(out.Items, func(a, b domain.DeviationRow) int {
			if a.Difference == nil {
				return 1
			}
			if b.Difference == nil {
				return -1
			}
			if *a.Difference > *b.Difference {
				return -1
			}
			if *a.Difference < *b.Difference {
				return 1
			}
			return 0
		})
	}
	out.ViewID = "sha256:" + operatingDigest(out)
	out.CapturedAt = time.Now().UTC().Truncate(time.Microsecond)
	for n := range out.Items {
		if out.Items[n].Context != nil {
			out.Items[n].Context.ViewID = out.ViewID
			out.Items[n].Context.CapturedAt = out.CapturedAt
		}
	}

	return out, tx.Commit(ctx)
}

func (r *Repository) SaveDeviationPair(ctx context.Context, p domain.DeviationPair) (domain.DeviationPair, error) {
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return p, e
	}
	defer tx.Rollback(ctx)
	a, _, e := operatingAuthority(ctx, tx, "integrations.update")
	if e != nil {
		return p, e
	}
	if !a.FullApplicationScope() {
		return p, domain.OperatingError(domain.Forbidden, "permission_required")
	}
	if p.Unit != p.SetpointUnit || (p.RelativeAllowed && p.Unit == "°C") || p.PairID == "" || len(p.PairID) > 100 || math.IsNaN(p.RunningThreshold) || math.IsInf(p.RunningThreshold, 0) {
		return p, domain.OperatingError(domain.Invalid, "validation_error")
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return p, e
	}
	// The upsert owns the pair before deviationPairTx reads its source, matching
	// context resolution and ordinary task commands (pair → source → case → task).
	if _, e = execute(ctx, tx, sqlBuilder.Insert("deviation_pair").Columns("pair_id", "source_id", "config").Values(p.PairID, p.SourceID, raw).Suffix("ON CONFLICT(pair_id) DO UPDATE SET source_id=EXCLUDED.source_id,config=EXCLUDED.config")); e != nil {
		return p, e
	}
	p, e = deviationPairTx(ctx, tx, p.PairID)
	if e != nil {
		var configErr *domain.PassportError
		if errors.As(e, &configErr) && configErr.Code == "invalid_pair_configuration" {
			return p, domain.OperatingError(domain.Invalid, "validation_error")
		}
		return p, e
	}
	return p, tx.Commit(ctx)
}

// Measurements from earlier software carry no source-profile ID. A channel reused
// with a different meaning therefore requires a new field key before comparison.
func compatibleDeviationHistory(ctx context.Context, tx pgx.Tx, pair domain.DeviationPair) (bool, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id=$1`, pair.SourceID).Scan(&raw); err != nil {
		return false, err
	}
	var current domain.TelemetrySource
	if err := json.Unmarshal(raw, &current); err != nil {
		return false, err
	}
	rows, err := tx.Query(ctx, `SELECT config FROM telemetry_source_profile WHERE source_id=$1 ORDER BY version LIMIT 1001`, pair.SourceID)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	keys := []string{pair.MeasurementChannel, pair.SetpointChannel, pair.RunningField}
	count := 0
	for rows.Next() {
		count++
		if count > 1000 {
			return false, domain.OperatingError(domain.Invalid, "report_too_large")
		}
		if err = rows.Scan(&raw); err != nil {
			return false, err
		}
		var profile domain.TelemetrySource
		if err = json.Unmarshal(raw, &profile); err != nil {
			return false, err
		}
		for _, key := range keys {
			existed := slices.ContainsFunc(profile.Mappings, func(mapping domain.Mapping) bool { return mapping.Parameter == key })
			if !existed {
				continue
			}
			// Publication metadata does not change the stored channel. Physical units,
			// conversion, channel role and source well/time bindings remain immutable.
			if !domain.SourceFieldHistoryCompatible(current, profile, key) {
				return false, nil
			}
		}
	}
	return true, rows.Err()
}

// deviationInputsTx читает весь разрешённый фонд bounded запросами до пагинации.
func deviationInputsTx(ctx context.Context, tx pgx.Tx, p domain.DeviationPair, wells []domain.OperatingWell, asOf time.Time) (map[domain.PassportID]domain.DeviationInput, map[domain.PassportID]string, error) {
	inputs := map[domain.PassportID]domain.DeviationInput{}
	identities := map[domain.PassportID]string{}
	ids := []int64{}
	wellKeys := []string{}
	for _, w := range wells {
		ids = append(ids, int64(w.WellID))
		wellKeys = append(wellKeys, "pulse:"+strconv.FormatInt(int64(w.WellID), 10))
	}
	if len(ids) == 0 {
		return inputs, identities, nil
	}
	compatible, err := compatibleDeviationHistory(ctx, tx, p)
	if err != nil {
		return nil, nil, err
	}
	if !compatible {
		for _, w := range wells {
			inputs[w.WellID] = domain.DeviationInput{MappingChanged: true}
		}
		return inputs, identities, nil
	}
	rows, e := tx.Query(ctx, `WITH facts AS (SELECT DISTINCT ON(well_id) well_id,measured_at,values,quality FROM telemetry_source_measurement WHERE source_id=$1 AND well_id=ANY($2::text[]) AND measured_at<=$3 AND jsonb_exists(values,$4) ORDER BY well_id,measured_at DESC)
 SELECT f.well_id,f.measured_at,f.values,f.quality,r.values,r.measured_at,r.quality,s.values,s.measured_at,s.quality FROM facts f LEFT JOIN LATERAL(SELECT values,measured_at,quality FROM telemetry_source_measurement WHERE source_id=$1 AND well_id=f.well_id AND measured_at<=f.measured_at AND jsonb_exists(values,$5) ORDER BY measured_at DESC LIMIT 1) r ON TRUE LEFT JOIN LATERAL(SELECT values,measured_at,quality FROM telemetry_source_measurement WHERE source_id=$1 AND well_id=f.well_id AND measured_at<=$3 AND jsonb_exists(values,$5) ORDER BY measured_at DESC LIMIT 1) s ON TRUE`, p.SourceID, wellKeys, asOf, p.MeasurementChannel, p.RunningField)
	if e != nil {
		return nil, nil, e
	}
	for rows.Next() {
		var well string
		var raw, runningRaw, sliceRaw []byte
		var runningQuality, sliceQuality *string
		var runningAt, sliceAt *time.Time
		var i domain.DeviationInput
		if e = rows.Scan(&well, &i.MeasuredAt, &raw, &i.Quality, &runningRaw, &runningAt, &runningQuality, &sliceRaw, &sliceAt, &sliceQuality); e != nil {
			rows.Close()
			return nil, nil, e
		}
		id, e := strconv.ParseInt(strings.TrimPrefix(well, "pulse:"), 10, 64)
		if e != nil {
			rows.Close()
			return nil, nil, e
		}
		values := map[string]*float64{}
		if e = json.Unmarshal(raw, &values); e != nil {
			rows.Close()
			return nil, nil, e
		}
		i.Fact = values[p.MeasurementChannel]
		runningValues := map[string]*float64{}
		if len(runningRaw) > 0 {
			if e = json.Unmarshal(runningRaw, &runningValues); e != nil {
				rows.Close()
				return nil, nil, e
			}
		}
		if running := runningValues[p.RunningField]; running != nil && runningQuality != nil && (*runningQuality == "" || *runningQuality == "good") && runningAt != nil && i.MeasuredAt.Sub(*runningAt) <= time.Duration(p.MaxAgeSeconds)*time.Second {
			b := *running > p.RunningThreshold
			i.Running = &b
		}
		// Confirm operation at both the fact and the requested slice. A later
		// unknown sample must not fall back to an older good frequency. Keep the
		// established stale_measurement reason when the fact itself has expired.
		if i.Running != nil && *i.Running && asOf.Sub(i.MeasuredAt) <= time.Duration(p.MaxAgeSeconds)*time.Second {
			sliceValues := map[string]*float64{}
			if len(sliceRaw) > 0 {
				if e = json.Unmarshal(sliceRaw, &sliceValues); e != nil {
					rows.Close()
					return nil, nil, e
				}
			}
			i.Running = nil
			if running := sliceValues[p.RunningField]; running != nil && sliceQuality != nil && (*sliceQuality == "" || *sliceQuality == "good") && sliceAt != nil && asOf.Sub(*sliceAt) <= time.Duration(p.MaxAgeSeconds)*time.Second {
				b := *running > p.RunningThreshold
				i.Running = &b
			}
		}
		inputs[domain.PassportID(id)] = i
		identities[domain.PassportID(id)] = fmt.Sprintf("%s/%d/%s", p.SourceID, id, i.MeasuredAt.UTC().Format(time.RFC3339Nano))
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, nil, e
	}
	// The effective setpoint is determined at the measurement time for each well.
	measuredWells := make([]int64, 0, len(inputs))
	measuredTimes := make([]time.Time, 0, len(inputs))
	for well, input := range inputs {
		measuredWells = append(measuredWells, int64(well))
		measuredTimes = append(measuredTimes, input.MeasuredAt)
	}
	rows, e = tx.Query(ctx, `
SELECT point.well_id, setting.id::text, setting.value, setting.valid_from,
       (SELECT next.valid_from FROM telemetry_setpoint AS next
        WHERE next.source_id=$1 AND next.well_id=point.well_id AND next.field_id=$2
          AND next.valid_from>setting.valid_from ORDER BY next.valid_from LIMIT 1), setting.quality
FROM unnest($3::bigint[], $4::timestamptz[]) AS point(well_id, measured_at)
CROSS JOIN LATERAL (
    SELECT s.id, s.value, s.valid_from, s.quality FROM telemetry_setpoint AS s
    WHERE s.source_id=$1 AND s.well_id=point.well_id AND s.field_id=$2 AND s.valid_from<=point.measured_at
    ORDER BY s.valid_from DESC LIMIT 1
) AS setting`, p.SourceID, p.SetpointChannel, measuredWells, measuredTimes)
	if e != nil {
		return nil, nil, e
	}
	for rows.Next() {
		var well int64
		var v domain.DeviationSetpoint
		if e = rows.Scan(&well, &v.ID, &v.Value, &v.ValidFrom, &v.ValidTo, &v.Quality); e != nil {
			rows.Close()
			return nil, nil, e
		}
		id := domain.PassportID(well)
		i := inputs[id]
		i.Setpoints = append(i.Setpoints, v)
		inputs[id] = i
	}
	e = rows.Err()
	rows.Close()
	return inputs, identities, e
}

// IssueDeviationTokens пишет только видимую страницу, ограничивает TTL и число
// сохранённых оснований одного пользователя. Экспорт токены не создаёт.
func (r *Repository) IssueDeviationTokens(ctx context.Context, policy domain.OperatingPolicy, rows []domain.DeviationRow) error {
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	a, _, e := operatingAuthority(ctx, tx, "operating_reports.read", "telemetry.read", "integrations.read")
	if e != nil {
		return e
	}
	if _, e = tx.Exec(ctx, `DELETE FROM deviation_context WHERE expires_at<=now()`); e != nil {
		return e
	}
	batch := &pgx.Batch{}
	for n := range rows {
		row := &rows[n]
		if row.Context == nil || row.Status != "deviation" {
			continue
		}
		raw, e := json.Marshal(row.Context)
		if e != nil {
			return e
		}
		row.ContextToken = uuid.NewString()
		query, args, e := build(sqlBuilder.Insert("deviation_context").Columns("token", "actor_id", "app_scope", "cohort_version", "snapshot", "expires_at").Values(row.ContextToken, a.AccountID, policy.AppScope, policy.CohortVersion, raw, time.Now().Add(30*time.Minute)))
		if e != nil {
			return e
		}
		batch.Queue(query, args...)
	}
	if batch.Len() > 0 {
		result := tx.SendBatch(ctx, batch)
		if e = result.Close(); e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `DELETE FROM deviation_context WHERE actor_id=$1 AND token IN(SELECT token FROM deviation_context WHERE actor_id=$1 ORDER BY expires_at DESC,token OFFSET 2000)`, a.AccountID); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
