package postgres

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// WellTelemetrySources агрегирует числовые факты до передачи в память, в одном RR snapshot.
func (r *Repository) WellTelemetrySources(ctx context.Context, well int64, policy domain.OperatingPolicy) (out domain.WellTelemetrySources, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := passportTx(ctx, r, true)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	a, e := currentScopeAuthorization(ctx, tx, "telemetry.read")
	if e != nil {
		return out, e
	}
	if e = a.Require("wells.read", "integrations.read"); e != nil {
		return out, e
	}
	if _, e = passportWells(ctx, tx, policy, a, []domain.PassportID{domain.PassportID(well)}, false); e != nil {
		return out, e
	}

	q := sqlBuilder.Select("s.id", "s.config", "v.key", "min(m.measured_at)", "max(m.measured_at)").From("telemetry_source_measurement m").Join("telemetry_source s ON s.id=m.source_id").Join("LATERAL jsonb_each(m.values) v ON jsonb_typeof(v.value)='number'").Where(sq.Eq{"m.well_id": "pulse:" + strconv.FormatInt(well, 10)}).GroupBy("s.id", "s.config", "v.key").OrderBy("s.id", "v.key")
	query, args, e := build(q)
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, query, args...)
	if e != nil {
		return out, e
	}
	defer rows.Close()
	out.Items = []domain.WellTelemetrySource{}
	for rows.Next() {
		var id, key string
		var raw []byte
		var from, to time.Time
		if e = rows.Scan(&id, &raw, &key, &from, &to); e != nil {
			return out, e
		}
		var source domain.TelemetrySource
		if e = json.Unmarshal(raw, &source); e != nil {
			return out, e
		}
		for _, m := range source.Mappings {
			if m.Parameter != key || !domain.TelemetryMeasurementMapping(m) {
				continue
			}
			options := domain.SourceMappingOptions(m)
			if options.Name == "" {
				options.Name = m.Parameter
			}
			if len(out.Items) == 0 || out.Items[len(out.Items)-1].SourceID != id {
				out.Items = append(out.Items, domain.WellTelemetrySource{SourceID: id, Name: source.Name, Channels: []domain.WellTelemetryChannel{}, From: from, To: to.Add(time.Microsecond)})
			}
			item := &out.Items[len(out.Items)-1]
			if !slices.ContainsFunc(item.Channels, func(c domain.WellTelemetryChannel) bool { return c.Channel == key }) {
				item.Channels = append(item.Channels, domain.WellTelemetryChannel{Channel: key, Label: options.Name, Unit: m.Unit})
			}
			if from.Before(item.From) {
				item.From = from
			}
			if end := to.Add(time.Microsecond); end.After(item.To) {
				item.To = end
			}
			break
		}
	}
	if e = rows.Err(); e != nil {
		return out, e
	}
	rows.Close()
	return out, tx.Commit(ctx)
}
