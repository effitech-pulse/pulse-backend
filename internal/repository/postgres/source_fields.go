package postgres

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func sourceFieldHasHistoryTx(ctx context.Context, tx pgx.Tx, source, key string) (bool, error) {
	var captured bool
	q := sqlBuilder.Select("1").From("telemetry_source_measurement").Where(sq.Eq{"source_id": source}).Where(sq.Expr("jsonb_exists(values,?)", key)).Limit(1)
	raw, args, e := build(sqlBuilder.Select().Column(sq.Expr("EXISTS(?)", q)))
	if e != nil {
		return false, e
	}
	if e = tx.QueryRow(ctx, raw, args...).Scan(&captured); e != nil || captured {
		return captured, e
	}
	for _, table := range []string{"telemetry_setpoint", "source_attribute"} {
		var ready bool
		if e = tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&ready); e != nil {
			return false, e
		}
		if !ready {
			continue
		}
		query := sqlBuilder.Select("1").From(table).Where(sq.Eq{"source_id": source, "field_id": key}).Limit(1)
		raw, args, e = build(sqlBuilder.Select().Column(sq.Expr("EXISTS(?)", query)))
		if e != nil {
			return false, e
		}
		if e = tx.QueryRow(ctx, raw, args...).Scan(&captured); e != nil || captured {
			return captured, e
		}
	}
	return false, nil
}
func protectSourceFieldHistoryTx(ctx context.Context, tx pgx.Tx, old, next domain.TelemetrySource) error {
	for _, mapping := range old.Mappings {
		if domain.SourceFieldHistoryCompatible(next, old, mapping.Parameter) {
			continue
		}
		// Private legacy mappings retain the old editor behavior. Once a field has
		// been published for any consumer, hiding it does not unlock its history.
		published := false
		for _, source := range []domain.TelemetrySource{old, next} {
			for _, field := range domain.SourceFields(source) {
				if field.Key == mapping.Parameter && (field.ColumnEnabled || field.FilterEnabled || field.SortEnabled) {
					published = true
				}
			}
		}
		if !published {
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM telemetry_source_profile p CROSS JOIN LATERAL jsonb_array_elements(p.config->'mappings') m WHERE p.source_id=$1 AND m->>'parameter'=$2 AND (m->'report_field'->>'column_enabled'='true' OR m->'report_field'->>'filter_enabled'='true' OR m->'report_field'->>'sort_enabled'='true'))`, old.ID, mapping.Parameter).Scan(&published); e != nil {
				return e
			}
		}
		if !published {
			continue
		}
		captured, e := sourceFieldHasHistoryTx(ctx, tx, old.ID, mapping.Parameter)
		if e != nil {
			return e
		}
		if captured {
			return domain.NewError(domain.Duplicate, "source_field_semantics_locked")
		}
	}
	return nil
}
func compatibleSourceFieldProfilesTx(ctx context.Context, tx pgx.Tx, source, key string, oldVersion, newVersion int) (bool, error) {
	if oldVersion == newVersion {
		return true, nil
	}
	rows, e := tx.Query(ctx, `SELECT version,config FROM telemetry_source_profile WHERE source_id=$1 AND version=ANY($2::integer[])`, source, []int{oldVersion, newVersion})
	if e != nil {
		return false, e
	}
	profiles := map[int]domain.TelemetrySource{}
	for rows.Next() {
		var version int
		var raw []byte
		var profile domain.TelemetrySource
		if e = rows.Scan(&version, &raw); e != nil {
			rows.Close()
			return false, e
		}
		if e = json.Unmarshal(raw, &profile); e != nil {
			rows.Close()
			return false, e
		}
		profiles[version] = profile
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return false, e
	}
	a, okA := profiles[oldVersion]
	b, okB := profiles[newVersion]
	return okA && okB && domain.SourceFieldHistoryCompatible(a, b, key), nil
}

// insertSourceAttributes retains one immutable scalar per source/well/key/time.
// Only attribute-only points contribute extra collection-log point counts.
func insertSourceAttributes(ctx context.Context, tx pgx.Tx, w domain.TelemetryWrite) (accepted, duplicates int, err error) {
	has := false
	for _, p := range w.Points {
		has = has || len(p.Attributes) > 0
	}
	if !has {
		return 0, 0, nil
	}
	var ready bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('source_attribute') IS NOT NULL`).Scan(&ready); e != nil {
		return 0, 0, e
	}
	if !ready {
		return 0, 0, domain.NewError(domain.Unavailable, "source_attribute_unavailable")
	}
	var raw []byte
	var source domain.TelemetrySource
	if w.ProfileVersion <= 0 {
		return 0, 0, domain.NewError(domain.Invalid, "attribute_profile_required")
	}
	if e := tx.QueryRow(ctx, `SELECT config FROM telemetry_source_profile WHERE source_id=$1 AND version=$2`, w.SourceID, w.ProfileVersion).Scan(&raw); e != nil {
		return 0, 0, e
	}
	if e := json.Unmarshal(raw, &source); e != nil {
		return 0, 0, e
	}
	mappings := map[string]domain.Mapping{}
	for _, m := range source.Mappings {
		mappings[m.Parameter] = m
	}
	for _, point := range w.Points {
		if len(point.Attributes) == 0 {
			continue
		}
		if !strings.HasPrefix(point.WellID, "pulse:") {
			return 0, 0, domain.NewError(domain.Invalid, "attribute_identity_required")
		}
		well, e := strconv.ParseInt(strings.TrimPrefix(point.WellID, "pulse:"), 10, 64)
		if e != nil || well <= 0 {
			return 0, 0, domain.NewError(domain.Invalid, "attribute_identity_required")
		}
		anyNew := false
		for key, value := range point.Attributes {
			mapping, ok := mappings[key]
			options := domain.SourceMappingOptions(mapping)
			if !ok || options.Purpose != "attribute" || options.Type != value.Type || !json.Valid(value.Value) {
				return 0, 0, domain.NewError(domain.Invalid, "invalid_source_attribute")
			}
			q := sqlBuilder.Insert("source_attribute").Columns("source_id", "profile_version", "well_id", "field_id", "measured_at", "value_type", "value", "quality").Values(w.SourceID, w.ProfileVersion, well, key, point.Timestamp, value.Type, value.Value, point.Quality).Suffix("ON CONFLICT(source_id,well_id,field_id,measured_at) DO NOTHING")
			tag, e := execute(ctx, tx, q)
			if e != nil {
				return 0, 0, e
			}
			if tag.RowsAffected() > 0 {
				anyNew = true
				continue
			}
			var equal bool
			var previous int
			if e = tx.QueryRow(ctx, `SELECT value=$5::jsonb AND value_type=$6 AND quality=$7,profile_version FROM source_attribute WHERE source_id=$1 AND well_id=$2 AND field_id=$3 AND measured_at=$4 FOR SHARE`, w.SourceID, well, key, point.Timestamp, value.Value, value.Type, point.Quality).Scan(&equal, &previous); e != nil {
				return 0, 0, e
			}
			if equal && previous != w.ProfileVersion {
				equal, e = compatibleSourceFieldProfilesTx(ctx, tx, w.SourceID, key, previous, w.ProfileVersion)
				if e != nil {
					return 0, 0, e
				}
			}
			if !equal {
				return 0, 0, domain.NewError(domain.Duplicate, "source_attribute_history_conflict")
			}
		}
		if len(point.Values) == 0 && len(point.Setpoints) == 0 {
			if anyNew {
				accepted++
			} else {
				duplicates++
			}
		}
	}
	return accepted, duplicates, nil
}
func (r *Repository) SourceFieldsCatalog(ctx context.Context, id string) (domain.SourceFieldCatalog, error) {
	var out domain.SourceFieldCatalog
	tx, e := passportTx(ctx, r, false)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	a, e := currentScopeAuthorization(ctx, tx, "integrations.read")
	if e != nil {
		return out, e
	}
	if !a.FullApplicationScope() {
		return out, domain.NewError(domain.Forbidden, "full application scope required")
	}
	raw, args, e := build(sqlBuilder.Select("config", "encrypted_secret", "last_received", "last_measured", "error").From("telemetry_source").Where(sq.Eq{"id": id}).Where("archived_at IS NULL").Suffix("FOR SHARE"))
	if e != nil {
		return out, e
	}
	source, e := scanSource(tx.QueryRow(ctx, raw, args...))
	if e != nil {
		return out, e
	}
	source.ID = id
	out = domain.SourceFieldCatalog{SourceID: source.ID, Revision: source.ProfileVersion, Fields: domain.SourceFields(source)}
	return out, tx.Commit(ctx)
}
