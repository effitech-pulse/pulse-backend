package postgres

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func operatingSourceCatalogTx(ctx context.Context, tx pgx.Tx) ([]domain.OperatingSourceColumn, map[string]domain.TelemetrySource, error) {
	rows, e := tx.Query(ctx, `SELECT id,config FROM telemetry_source WHERE archived_at IS NULL ORDER BY id LIMIT 501`)
	if e != nil {
		return nil, nil, e
	}
	sources := map[string]domain.TelemetrySource{}
	fields := []domain.OperatingSourceColumn{}
	for rows.Next() {
		var id string
		var raw []byte
		if e = rows.Scan(&id, &raw); e != nil {
			rows.Close()
			return nil, nil, e
		}
		var source domain.TelemetrySource
		if e = json.Unmarshal(raw, &source); e != nil {
			rows.Close()
			return nil, nil, e
		}
		source.ID = id
		sources[id] = source
		for _, f := range domain.SourceFields(source) {
			if !f.ColumnEnabled && !f.FilterEnabled && !f.SortEnabled {
				continue
			}
			fields = append(fields, domain.OperatingSourceColumn{
				FieldID: f.FieldID, SourceID: f.SourceID, SourceName: source.Name,
				Key: f.Key, Entity: f.Entity, Binding: f.Binding, EntityKey: f.EntityKey,
				Name: f.Name, Type: f.Type, Unit: f.Unit, Purpose: f.Purpose,
				ColumnEnabled: f.ColumnEnabled, FilterEnabled: f.FilterEnabled,
				SortEnabled: f.SortEnabled, Operators: f.Operators, Revision: f.Revision,
			})
		}
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, nil, e
	}
	if len(sources) > 500 || len(fields) > 5000 {
		return nil, nil, domain.OperatingError(domain.Invalid, "report_too_large")
	}
	return fields, sources, nil
}
func (r *Repository) OperatingSourceCatalog(ctx context.Context, policy domain.OperatingPolicy) ([]domain.OperatingSourceColumn, error) {
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return nil, e
	}
	defer tx.Rollback(ctx)
	if _, _, e = operatingAuthority(ctx, tx, "operating_reports.read", "integrations.read", "telemetry.read"); e != nil {
		return nil, e
	}
	fields, _, e := operatingSourceCatalogTx(ctx, tx)
	if e != nil {
		return nil, e
	}
	return fields, tx.Commit(ctx)
}
func readOperatingSourceFieldsTx(ctx context.Context, tx pgx.Tx, q domain.OperatingSourceQuery, wellIDs []domain.PassportID, asOf time.Time) (domain.OperatingSourceSnapshot, error) {
	out := domain.OperatingSourceSnapshot{Values: map[domain.PassportID]map[string]domain.OperatingSourceValue{}}
	fields, sources, e := operatingSourceCatalogTx(ctx, tx)
	if e != nil {
		return out, e
	}
	out.Fields = fields
	if e = domain.ValidateOperatingSourceQuery(q, fields); e != nil {
		return out, e
	}
	wanted := map[string]bool{}
	for _, id := range q.Columns {
		wanted[id] = true
	}
	for _, f := range q.Query.Filters {
		wanted[f.Field] = true
	}
	for _, s := range q.Query.Sort {
		wanted[s.Field] = true
	}
	for _, f := range fields {
		if slices.Contains(q.Presence, f.SourceID) && (f.ColumnEnabled || f.FilterEnabled) {
			wanted[f.FieldID] = true
		}
	}
	if len(wellIDs)*len(wanted) > 200000 {
		return out, domain.OperatingError(domain.Invalid, "report_too_large")
	}
	ids := []int64{}
	for _, id := range wellIDs {
		ids = append(ids, int64(id))
		out.Values[id] = map[string]domain.OperatingSourceValue{}
	}
	if len(ids) == 0 {
		return out, nil
	}
	// Only current, already ACL-scoped Pulse wells reach this helper. The legacy
	// fallback counts external bindings globally to avoid selecting an arbitrary well.
	type identity struct {
		ID     int64
		Unitek *int64
	}
	wells, e := list[identity](ctx, tx, sqlBuilder.Select("id", "unitek_id AS unitek").From("well").Where(sq.Eq{"id": ids}))
	if e != nil {
		return out, e
	}
	legacyCounts := map[int64]int{}
	rows, e := tx.Query(ctx, `SELECT unitek_id,count(*) FROM well WHERE unitek_id IS NOT NULL GROUP BY unitek_id`)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var id int64
		var count int
		if e = rows.Scan(&id, &count); e != nil {
			rows.Close()
			return out, e
		}
		legacyCounts[id] = count
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	sourceFields := map[string][]domain.OperatingSourceColumn{}
	for _, f := range fields {
		if wanted[f.FieldID] {
			sourceFields[f.SourceID] = append(sourceFields[f.SourceID], f)
		}
	}
	total := 0
	sourceIDs := []string{}
	for id := range sourceFields {
		sourceIDs = append(sourceIDs, id)
	}
	slices.Sort(sourceIDs)
	for _, sourceID := range sourceIDs {
		source := sources[sourceID]
		issues, err := operatingSourceHistoryIssues(ctx, tx, source, sourceFields[sourceID])
		if err != nil {
			return out, err
		}
		for _, well := range wells {
			for field, reason := range issues.Fields {
				out.Values[domain.PassportID(well.ID)][field] = domain.OperatingSourceValue{Value: json.RawMessage("null"), Status: "unavailable", Reason: reason}
			}
		}
		byStorage := map[string]domain.PassportID{}
		storageKeys := []string{}
		measuredKeys := []string{}
		setKeys := []string{}
		attributeKeys := []string{}
		byKey := map[string]domain.OperatingSourceColumn{}
		for _, f := range sourceFields[sourceID] {
			byKey[f.Key] = f
			switch f.Purpose {
			case "measurement":
				measuredKeys = append(measuredKeys, f.Key)
			case "setpoint":
				setKeys = append(setKeys, f.Key)
			case "attribute":
				attributeKeys = append(attributeKeys, f.Key)
			}
		}
		for _, w := range wells {
			pulse := domain.PassportID(w.ID)
			key := "pulse:" + strconv.FormatInt(w.ID, 10)
			if source.WellIdentity == "" {
				if w.Unitek == nil {
					for _, f := range sourceFields[sourceID] {
						out.Values[pulse][f.FieldID] = domain.OperatingSourceValue{Value: json.RawMessage("null"), Status: "unavailable", Reason: "unknown_mapping"}
					}
					continue
				}
				if legacyCounts[*w.Unitek] != 1 {
					for _, f := range sourceFields[sourceID] {
						out.Values[pulse][f.FieldID] = domain.OperatingSourceValue{Value: json.RawMessage("null"), Status: "unavailable", Reason: "ambiguous_mapping"}
					}
					continue
				}
				key = strconv.FormatInt(*w.Unitek, 10)
			}
			byStorage[key] = pulse
			storageKeys = append(storageKeys, key)
		}
		storeValue := func(well domain.PassportID, key string, raw []byte, quality string, at time.Time, validTo *time.Time, profileVersion int) {
			f := byKey[key]
			v := domain.OperatingSourceValue{Value: json.RawMessage(raw), Status: "present", ObservedAt: &domain.OperatingTime{Time: at}}
			if len(raw) == 0 || string(raw) == "null" {
				v.Value = json.RawMessage("null")
				v.Status = "missing"
				v.Reason = "missing_value"
			}
			if quality != "" && quality != "good" {
				v.Value = json.RawMessage("null")
				v.Status = "unavailable"
				v.Reason = "bad_quality"
			}
			if profileVersion > 0 && !issues.Versions[profileVersion] {
				v.Value = json.RawMessage("null")
				v.Status = "unavailable"
				v.Reason = "unknown_history"
			}
			if f.Purpose == "setpoint" || f.Purpose == "attribute" {
				v.ValidFrom = &domain.OperatingTime{Time: at}
				if validTo != nil {
					v.ValidTo = &domain.OperatingTime{Time: *validTo}
				}
			}
			if _, exists := out.Values[well][f.FieldID]; exists {
				return
			}
			out.Values[well][f.FieldID] = v
		}
		if len(measuredKeys) > 0 && len(storageKeys) > 0 {
			count, err := readOperatingSourceMeasurements(ctx, tx, sourceID, storageKeys, measuredKeys, asOf, byStorage, storeValue)
			if err != nil {
				return out, err
			}
			total += count
		}
		for _, history := range []struct {
			query string
			keys  []string
		}{
			{operatingSetpointHistorySQL, setKeys},
			{operatingAttributeHistorySQL, attributeKeys},
		} {
			if len(history.keys) == 0 {
				continue
			}
			count, err := readOperatingSourceHistory(ctx, tx, history.query, sourceID, ids, history.keys, asOf, storeValue)
			if err != nil {
				return out, err
			}
			total += count
		}

		if total > 200000 {
			return out, domain.OperatingError(domain.Invalid, "report_too_large")
		}
	}
	return out, nil
}

// operatingSourceHistoryIssues проверяет только физический смысл ключа; открытие
// колонки и смена подписи не обесценивают ранее принятые значения.
type operatingSourceHistoryState struct {
	Fields   map[string]string
	Versions map[int]bool
}

func operatingSourceHistoryIssues(ctx context.Context, tx pgx.Tx, source domain.TelemetrySource, fields []domain.OperatingSourceColumn) (operatingSourceHistoryState, error) {
	state := operatingSourceHistoryState{Fields: map[string]string{}, Versions: map[int]bool{}}
	rows, err := tx.Query(ctx, `SELECT version,config FROM telemetry_source_profile WHERE source_id=$1 ORDER BY version LIMIT 1001`, source.ID)
	if err != nil {
		return state, err
	}
	profiles := []domain.TelemetrySource{}
	for rows.Next() {
		var version int
		var raw []byte
		if err = rows.Scan(&version, &raw); err != nil {
			rows.Close()
			return state, err
		}
		var profile domain.TelemetrySource
		if err = json.Unmarshal(raw, &profile); err != nil {
			rows.Close()
			return state, err
		}
		profiles = append(profiles, profile)
		state.Versions[version] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return state, err
	}
	if len(profiles) > 1000 {
		return state, domain.OperatingError(domain.Invalid, "report_too_large")
	}
	for _, field := range fields {
		known := false
		for _, profile := range profiles {
			existed := slices.ContainsFunc(profile.Mappings, func(mapping domain.Mapping) bool { return mapping.Parameter == field.Key })
			if !existed {
				continue
			}
			known = true
			if !domain.SourceFieldHistoryCompatible(source, profile, field.Key) {
				state.Fields[field.FieldID] = "mapping_history_changed"
				break
			}
		}
		if !known {
			state.Fields[field.FieldID] = "unknown_history"
		}
	}
	return state, nil
}

const operatingSetpointHistorySQL = `
 SELECT well.well_id, field.key, to_jsonb(point.value), point.quality, point.valid_from,
        (SELECT valid_from FROM telemetry_setpoint
         WHERE source_id=$1 AND well_id=well.well_id AND field_id=field.key
           AND valid_from>point.valid_from ORDER BY valid_from LIMIT 1), point.profile_version
 FROM unnest($2::bigint[]) AS well(well_id)
 CROSS JOIN unnest($3::text[]) AS field(key)
 CROSS JOIN LATERAL (
  SELECT value, quality, valid_from, profile_version FROM telemetry_setpoint
  WHERE source_id=$1 AND well_id=well.well_id AND field_id=field.key AND valid_from<=$4
  ORDER BY valid_from DESC LIMIT 1
 ) point LIMIT 200001`

const operatingAttributeHistorySQL = `
 SELECT well.well_id, field.key, point.value, point.quality, point.measured_at,
        (SELECT measured_at FROM source_attribute
         WHERE source_id=$1 AND well_id=well.well_id AND field_id=field.key
           AND measured_at>point.measured_at ORDER BY measured_at LIMIT 1), point.profile_version
 FROM unnest($2::bigint[]) AS well(well_id)
 CROSS JOIN unnest($3::text[]) AS field(key)
 CROSS JOIN LATERAL (
  SELECT value, quality, measured_at, profile_version FROM source_attribute
  WHERE source_id=$1 AND well_id=well.well_id AND field_id=field.key AND measured_at<=$4
  ORDER BY measured_at DESC LIMIT 1
 ) point LIMIT 200001`

type operatingSourceSink func(domain.PassportID, string, []byte, string, time.Time, *time.Time, int)

func readOperatingSourceMeasurements(ctx context.Context, tx pgx.Tx, sourceID string, wellKeys, fieldKeys []string, asOf time.Time, byStorage map[string]domain.PassportID, sink operatingSourceSink) (int, error) {
	rows, err := tx.Query(ctx, operatingSourceMeasurementSQL, sourceID, wellKeys, asOf, fieldKeys)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var well, key, quality string
		var raw []byte
		var at time.Time
		if err = rows.Scan(&well, &key, &raw, &quality, &at); err != nil {
			return 0, err
		}
		sink(byStorage[well], key, raw, quality, at, nil, 0)
		count++
	}
	return count, rows.Err()
}

func readOperatingSourceHistory(ctx context.Context, tx pgx.Tx, query, sourceID string, wellIDs []int64, fieldKeys []string, asOf time.Time, sink operatingSourceSink) (int, error) {
	rows, err := tx.Query(ctx, query, sourceID, wellIDs, fieldKeys, asOf)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var well int64
		var key, quality string
		var raw []byte
		var at time.Time
		var to *time.Time
		var profileVersion int
		if err = rows.Scan(&well, &key, &raw, &quality, &at, &to, &profileVersion); err != nil {
			return 0, err
		}
		sink(domain.PassportID(well), key, raw, quality, at, to, profileVersion)
		count++
	}
	return count, rows.Err()
}

const operatingSourceMeasurementSQL = `
 SELECT well.well_id, field.key, point.values->field.key, point.quality, point.measured_at
 FROM unnest($2::text[]) AS well(well_id)
 CROSS JOIN unnest($4::text[]) AS field(key)
 CROSS JOIN LATERAL (
  SELECT values, quality, measured_at FROM telemetry_source_measurement
  WHERE source_id=$1 AND well_id=well.well_id AND measured_at<=$3
    AND jsonb_exists(values,field.key)
  ORDER BY measured_at DESC LIMIT 1
 ) point LIMIT 200001`
