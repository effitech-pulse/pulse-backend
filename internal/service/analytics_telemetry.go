package service

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// AnalyticsTelemetryReader возвращает полный вход; legacy capped reader здесь неприменим.
type AnalyticsTelemetryReader interface {
	ReadComplete(context.Context, domain.AnalyticsAccess, domain.AnalyticsTelemetryInput) (domain.AnalyticsTelemetryInputSet, error)
}
type AnalyticsTelemetry struct {
	reader AnalyticsTelemetryReader
	schema domain.TelemetrySchemaSnapshot
}

func NewAnalyticsTelemetry(r AnalyticsTelemetryReader) *AnalyticsTelemetry {
	return &AnalyticsTelemetry{reader: r}
}
func (s *AnalyticsTelemetry) WithSchema(schema domain.TelemetrySchemaSnapshot) *AnalyticsTelemetry {
	s.schema = schema
	return s
}
func atInvalid(reason string) error {
	if strings.HasSuffix(reason, "_limit") {
		return domain.NewError(domain.Kind("limit_exceeded"), reason)
	}
	return domain.NewError(domain.Invalid, reason)
}
func atScalar(v any) domain.AnalyticsScalar { b, _ := json.Marshal(v); return b }

func (s *AnalyticsTelemetry) input(p domain.AnalyticsPlan, pin domain.AnalyticsExecutionPin) (domain.AnalyticsTelemetryInput, error) {
	in := domain.AnalyticsTelemetryInput{Profile: p.Query.ReadProfile, Timezone: p.Timezone, EvaluatedAt: pin.EvaluatedAt}
	if p.Query.DatasetID != "telemetry" || pin.EvaluatedAt.IsZero() || !slices.Contains([]string{"local_stored", "archive_overlay"}, in.Profile) {
		return in, atInvalid("telemetry_profile_unavailable")
	}
	var wells, ranges int
	for _, pred := range p.Query.Where {
		if pred.Target.ID == "well.id" && wells == 0 {
			wells++
			if pred.Filter.Op != "eq" || len(pred.Filter.Values) != 1 {
				return in, atInvalid("one_well_required")
			}
			var id string
			if json.Unmarshal(pred.Filter.Values[0], &id) != nil {
				return in, atInvalid("one_well_required")
			}
			n, e := strconv.ParseInt(id, 10, 64)
			if e != nil || n <= 0 || strconv.FormatInt(n, 10) != id {
				return in, atInvalid("one_well_required")
			}
			in.WellID = n
		}
		if pred.Target.ID == "telemetry.timestamp" && pred.Filter.Op == "range" && ranges == 0 {
			ranges++
			if pred.Filter.Range == nil {
				return in, atInvalid("telemetry_range_required")
			}
			in.Range = *pred.Filter.Range
		}
	}
	if wells != 1 || ranges != 1 {
		return in, atInvalid("telemetry_bounds_required")
	}
	ids := []string{}
	add := func(id string) {
		if strings.HasPrefix(id, "channel:") && !slices.Contains(ids, strings.TrimPrefix(id, "channel:")) {
			ids = append(ids, strings.TrimPrefix(id, "channel:"))
		}
	}
	for _, id := range p.TelemetryChannels {
		add("channel:" + id)
	}
	for _, id := range p.Query.Columns {
		add(id)
	}
	for _, d := range p.Query.GroupBy {
		add(d.FieldID)
	}
	for _, m := range p.Query.Metrics {
		add(m.FieldID)
	}
	if p.Query.Histogram != nil {
		add(p.Query.Histogram.FieldID)
	}
	for _, v := range p.Query.Where {
		add(v.Target.ID)
	}
	for _, v := range p.Sorts {
		add(v.Target.ID)
	}
	if len(ids) < 1 || len(ids) > 8 || !analyticsSchemaDigestValid(s.schema.SHA256) {
		return in, atInvalid("telemetry_schema_or_channels_unavailable")
	}
	for _, id := range ids {
		if in.Profile == "archive_overlay" && !slices.Contains(domain.AnalyticsArchiveChannels(), id) {
			return in, atInvalid("telemetry_channel_unavailable")
		}
		found := false
		for _, ch := range s.schema.Channels {
			if ch.Canonical == id && !ch.IsSet && !strings.HasPrefix(id, "set_") && ch.Scale != 0 && atFinite(ch.Scale) && atFinite(ch.Offset) {
				found = true
			}
		}
		if !found {
			return in, atInvalid("telemetry_channel_unavailable")
		}
	}
	if in.Range.Kind == "latest_available_days" {
		if in.Range.Days < 1 || in.Range.Days > 31 {
			return in, atInvalid("telemetry_range")
		}
	} else {
		from, to, e := ResolveAnalyticsRange(in.Range, "timestamp", in.Timezone, pin.EvaluatedAt)
		if e != nil {
			return in, e
		}
		f, e := time.Parse(time.RFC3339Nano, from)
		if e != nil {
			return in, atInvalid("telemetry_range")
		}
		t, e := time.Parse(time.RFC3339Nano, to)
		if e != nil || !f.Before(t) || t.Sub(f) > 31*24*time.Hour {
			return in, atInvalid("telemetry_range")
		}
	}
	in.Channels = ids
	return in, nil
}
func atFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

type atRow map[string]domain.AnalyticsScalar

func (s *AnalyticsTelemetry) Execute(ctx context.Context, a domain.AnalyticsAccess, p domain.AnalyticsPlan, pin domain.AnalyticsExecutionPin, page domain.AnalyticsQueryPage) (domain.AnalyticsQueryBatch, error) {
	fail := func(e error) (domain.AnalyticsQueryBatch, error) { return domain.AnalyticsQueryBatch{}, e }
	if !a.Enabled || !a.CanRead || (!a.CanQuery && !a.CanPreview) {
		return fail(domain.NewError(domain.Forbidden, "scope_changed"))
	}
	in, e := s.input(p, pin)
	if e != nil {
		return fail(e)
	}
	if a.WellIDs != nil && !slices.Contains(a.WellIDs, in.WellID) {
		return fail(domain.NewError(domain.Forbidden, "scope_changed"))
	}
	if page.Size == 0 {
		page.Size = 50
	}
	if page.Size < 1 || page.Size > 500 {
		return fail(atInvalid("page"))
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if s.reader == nil {
		return fail(domain.NewError(domain.Unavailable, "telemetry_reader_unavailable"))
	}
	set, e := s.reader.ReadComplete(ctx, a, in)
	if e != nil {
		return fail(e)
	}
	if e = ctx.Err(); e != nil {
		return fail(e)
	}
	if !set.Complete || set.CandidateCount > 100000 || len(set.Points) > 100000 || set.InputBytes > 16<<20 || set.ArchiveBytes > 8<<20 {
		return fail(atInvalid("incomplete_source"))
	}
	metadataBytes, err := json.Marshal(set.WellFields)
	if err != nil || len(metadataBytes) > 16<<20 {
		return fail(atInvalid("incomplete_source"))
	}
	actualBytes := int64(len(metadataBytes))
	for _, point := range set.Points {
		raw, err := json.Marshal(point.Measurement)
		if err != nil {
			return fail(atInvalid("incomplete_source"))
		}
		actualBytes += int64(len(raw))
		if actualBytes > 16<<20 {
			return fail(atInvalid("incomplete_source"))
		}
	}
	meta := domain.AnalyticsQueryMeta{GeneratedAt: pin.EvaluatedAt, DatasetID: "telemetry", ReadProfile: in.Profile, ScopeRevision: a.ScopeRevision, SourceVersion: set.SourceVersion + ":" + s.schema.SHA256, Completeness: "complete", InputResolution: "sample", AggregationBasis: "available_samples", Lineage: "unknown", MetadataTemporalSemantics: "current", Warnings: []string{"channel_availability_unknown"}, Channels: []domain.AnalyticsQualityCounts{}}
	if pin.DefinitionRevision != "" {
		v := pin.DefinitionRevision
		meta.DefinitionRevision = &v
	}
	if in.Profile == "archive_overlay" {
		meta.InputResolution = "hour"
		meta.AggregationBasis = "hourly_last_samples"
		meta.Lineage = "mixed_or_unknown"
	}
	// Бюджеты выше проверяются на всех исходных точках; замещается целая точка.
	merged := map[int64]domain.AnalyticsTelemetryPoint{}
	priority := map[string]int{"archive": 1, "legacy": 2, "pulse": 3}
	local := false
	for _, point := range set.Points {
		if priority[point.Source] == 0 || !slices.Contains([]string{"raw", "engineering"}, point.Units) {
			return fail(atInvalid("telemetry_units_unavailable"))
		}
		if in.Profile == "local_stored" && point.Source == "archive" {
			return fail(atInvalid("telemetry_profile_unavailable"))
		}
		if !set.From.IsZero() && (point.Timestamp.Before(set.From) || !point.Timestamp.Before(set.To)) {
			continue
		}
		key := point.Timestamp.UnixNano()
		old, exists := merged[key]
		if !exists || priority[point.Source] > priority[old.Source] {
			merged[key] = point
		}
	}
	points := make([]domain.AnalyticsTelemetryPoint, 0, len(merged))
	for _, point := range merged {
		points = append(points, point)
	}
	sort.Slice(points, func(i, j int) bool { return points[i].Timestamp.Before(points[j].Timestamp) })
	channels := map[string]domain.TelemetryChannel{}
	for _, ch := range s.schema.Channels {
		channels[ch.Canonical] = ch
	}
	for _, id := range in.Channels {
		meta.Channels = append(meta.Channels, domain.AnalyticsQualityCounts{Channel: id})
	}
	rows := []atRow{}
	for i, point := range points {
		if i%256 == 0 {
			if e = ctx.Err(); e != nil {
				return fail(e)
			}
		}
		if point.Source != "archive" {
			local = true
		}
		row := atRow{}
		for k, v := range set.WellFields {
			row[k] = v
		}
		row["well.id"] = atScalar(strconv.FormatInt(in.WellID, 10))
		row["telemetry.timestamp"] = atScalar(point.Timestamp.UTC().Format(time.RFC3339Nano))
		row["telemetry.quality"] = atScalar(nil)
		if point.Quality != "" {
			row["telemetry.quality"] = atScalar(point.Quality)
		}
		for j, id := range in.Channels {
			q := &meta.Channels[j]
			ch := channels[id]
			v, present := point.Values[id]
			row["channel:"+id] = atScalar(nil)
			if !present {
				for _, alias := range ch.Aliases {
					if _, ok := point.Values[alias]; ok {
						return fail(atInvalid("telemetry_units_unavailable"))
					}
				}
				q.AbsentCount++
				continue
			}
			if v == nil {
				q.NullCount++
				continue
			}
			if !atFinite(*v) {
				return fail(atInvalid("nonfinite_telemetry"))
			}
			for _, alias := range ch.Aliases {
				if alias != id {
					if _, ok := point.Values[alias]; ok {
						return fail(atInvalid("telemetry_units_unavailable"))
					}
				}
			}
			n := *v
			raw := n
			if point.Units == "engineering" {
				raw = (n - ch.Offset) / ch.Scale
			}
			marker := false
			for token := range strings.FieldsFuncSeq(ch.Missing, func(r rune) bool { return r == ';' || r == ',' || r == ' ' }) {
				x, err := strconv.ParseFloat(token, 64)
				if err == nil && math.Abs(raw-x) <= 1e-6 {
					marker = true
				}
			}
			if marker {
				q.MarkerCount++
				continue
			}
			if point.Units == "raw" {
				n = n*ch.Scale + ch.Offset
			}
			if !atFinite(n) {
				return fail(atInvalid("nonfinite_telemetry"))
			}
			row["channel:"+id] = atScalar(n)
			q.ValidCount++
		}
		rows = append(rows, row)
	}
	meta.InputCount = int64(len(rows))
	for _, q := range meta.Channels {
		meta.ValidCount += q.ValidCount
		meta.NullCount += q.NullCount
		meta.AbsentCount += q.AbsentCount
		meta.MarkerCount += q.MarkerCount
	}
	if in.Profile == "archive_overlay" && local {
		meta.AggregationBasis = "mixed_samples"
	}
	for i, pred := range p.Query.Where {
		if pred.Target.ID == "telemetry.timestamp" && pred.Filter.Op == "range" && pred.Filter.Range != nil && pred.Filter.Range.Kind == "latest_available_days" && !set.To.IsZero() {
			p.Query.Where = slices.Clone(p.Query.Where)
			r := domain.AnalyticsTimeRange{Kind: "absolute", From: set.To.Add(-time.Duration(pred.Filter.Range.Days) * 24 * time.Hour).Format(time.RFC3339Nano), To: set.To.Format(time.RFC3339Nano)}
			p.Query.Where[i].Filter.Range = &r
		}
	}
	filtered := []atRow{}
	for _, row := range rows {
		ok, err := atPredicates(row, p.Query.Where, in, pin)
		if err != nil {
			return fail(err)
		}
		if ok {
			filtered = append(filtered, row)
		}
	}
	batch, e := s.compute(filtered, p, in, pin, page, meta)
	if e != nil {
		return fail(e)
	}
	raw, e := json.Marshal(batch)
	if e != nil || len(raw) > 2<<20-8192 {
		return fail(atInvalid("output_limit"))
	}
	if e = ctx.Err(); e != nil {
		return fail(e)
	}
	return batch, nil
}
func atValue(row atRow, id string) domain.AnalyticsScalar {
	if v, ok := row[id]; ok {
		return v
	}
	return atScalar(nil)
}
func atDecode(raw domain.AnalyticsScalar) any { var v any; _ = json.Unmarshal(raw, &v); return v }
func atCompare(a, b domain.AnalyticsScalar) int {
	av, bv := atDecode(a), atDecode(b)
	if av == nil && bv == nil {
		return 0
	}
	if av == nil {
		return 1
	}
	if bv == nil {
		return -1
	}
	switch x := av.(type) {
	case float64:
		y, ok := bv.(float64)
		if ok {
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
			return 0
		}
	case bool:
		y, ok := bv.(bool)
		if ok {
			if x == y {
				return 0
			}
			if !x {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(fmt.Sprint(av), fmt.Sprint(bv))
}
func atPredicates(row atRow, preds []domain.AnalyticsPredicate, in domain.AnalyticsTelemetryInput, pin domain.AnalyticsExecutionPin) (bool, error) {
	for _, pred := range preds {
		if pred.Target.ID == "telemetry.timestamp" && pred.Filter.Op == "range" && pred.Filter.Range != nil && pred.Filter.Range.Kind == "latest_available_days" {
			continue
		}
		v := atValue(row, pred.Target.ID)
		f := pred.Filter
		null := atDecode(v) == nil
		ok := false
		switch f.Op {
		case "is_null":
			ok = null
		case "is_not_null":
			ok = !null
		case "range":
			if f.Range == nil {
				return false, atInvalid("range")
			}
			from, to, e := ResolveAnalyticsRange(*f.Range, "timestamp", in.Timezone, pin.EvaluatedAt)
			if e != nil {
				return false, e
			}
			tm, e := time.Parse(time.RFC3339Nano, fmt.Sprint(atDecode(v)))
			if e != nil {
				return false, nil
			}
			left, e := time.Parse(time.RFC3339Nano, from)
			if e != nil {
				return false, e
			}
			right, e := time.Parse(time.RFC3339Nano, to)
			if e != nil {
				return false, e
			}
			ok = !tm.Before(left) && tm.Before(right)
		case "eq", "in":
			for _, x := range f.Values {
				if !null && atCompare(v, x) == 0 {
					ok = true
				}
			}
		case "gt", "gte", "lt", "lte":
			if len(f.Values) != 1 {
				return false, atInvalid("filter")
			}
			c := atCompare(v, f.Values[0])
			ok = !null && ((f.Op == "gt" && c > 0) || (f.Op == "gte" && c >= 0) || (f.Op == "lt" && c < 0) || (f.Op == "lte" && c <= 0))
		case "between":
			if len(f.Values) != 2 {
				return false, atInvalid("filter")
			}
			ok = !null && atCompare(v, f.Values[0]) >= 0 && atCompare(v, f.Values[1]) <= 0
		case "prefix":
			if len(f.Values) != 1 {
				return false, atInvalid("filter")
			}
			ok = !null && strings.HasPrefix(fmt.Sprint(atDecode(v)), fmt.Sprint(atDecode(f.Values[0])))
		default:
			return false, atInvalid("filter")
		}
		if !ok {
			return false, nil
		}
	}
	return true, nil
}
func atBucket(raw domain.AnalyticsScalar, bucket, timezone string) (domain.AnalyticsScalar, error) {
	if bucket == "" {
		return raw, nil
	}
	if timezone == "" {
		timezone = "Europe/Moscow"
	}
	loc, e := time.LoadLocation(timezone)
	if e != nil {
		return nil, e
	}
	tm, e := time.Parse(time.RFC3339Nano, fmt.Sprint(atDecode(raw)))
	if e != nil {
		return nil, e
	}
	if bucket == "hour" {
		return atScalar(tm.UTC().Truncate(time.Hour).Format(time.RFC3339Nano)), nil
	}
	tm = tm.In(loc)
	d := time.Date(tm.Year(), tm.Month(), tm.Day(), 0, 0, 0, 0, loc)
	switch bucket {
	case "day":
	case "week":
		d = d.AddDate(0, 0, -(int(d.Weekday())+6)%7)
	case "month":
		d = time.Date(tm.Year(), tm.Month(), 1, 0, 0, 0, 0, loc)
	default:
		return nil, atInvalid("bucket")
	}
	return atScalar(d.UTC().Format(time.RFC3339Nano)), nil
}
func (s *AnalyticsTelemetry) compute(rows []atRow, p domain.AnalyticsPlan, in domain.AnalyticsTelemetryInput, pin domain.AnalyticsExecutionPin, page domain.AnalyticsQueryPage, meta domain.AnalyticsQueryMeta) (domain.AnalyticsQueryBatch, error) {
	out := domain.AnalyticsQueryBatch{Rows: [][]domain.AnalyticsScalar{}, Columns: []domain.AnalyticsResultColumn{}, Meta: meta}
	descriptors := map[string]domain.AnalyticsResultColumn{}
	for _, f := range analyticsWellFields() {
		descriptors[f.ID] = domain.AnalyticsResultColumn{ID: f.ID, Label: f.Label, Type: f.Type, Nullable: f.Nullable, SemanticRole: f.Role, WireEncoding: "json_scalar"}
		if f.Type == "id" {
			c := descriptors[f.ID]
			c.WireEncoding = "decimal_string"
			descriptors[f.ID] = c
		}
	}
	descriptors["telemetry.timestamp"] = domain.AnalyticsResultColumn{ID: "telemetry.timestamp", Label: "Время отсчёта", Type: "timestamp", SemanticRole: "time", WireEncoding: "json_scalar"}
	descriptors["telemetry.quality"] = domain.AnalyticsResultColumn{ID: "telemetry.quality", Label: "Качество", Type: "enum", Nullable: true, SemanticRole: "dimension", WireEncoding: "json_scalar"}
	for _, ch := range s.schema.Channels {
		descriptors["channel:"+ch.Canonical] = domain.AnalyticsResultColumn{ID: "channel:" + ch.Canonical, Label: ch.Canonical, Unit: ch.Unit, Type: "number", Nullable: true, SemanticRole: "measure", WireEncoding: "json_scalar"}
	}
	ids := append([]string(nil), p.Query.Columns...)
	result := rows
	if p.Query.Histogram != nil {
		values := []float64{}
		for _, r := range rows {
			if n, ok := atDecode(atValue(r, p.Query.Histogram.FieldID)).(float64); ok {
				values = append(values, n)
			}
		}
		bins, e := BuildHistogram(values, p.Query.Histogram.BinCount)
		if e != nil {
			return out, e
		}
		for _, id := range []string{"lower", "upper", "count", "degenerate"} {
			unit := ""
			if id == "lower" || id == "upper" {
				unit = descriptors[p.Query.Histogram.FieldID].Unit
			}
			typ := "number"
			if id == "degenerate" {
				typ = "boolean"
			}
			if id == "count" {
				typ = "integer"
			}
			out.Columns = append(out.Columns, domain.AnalyticsResultColumn{ID: id, Label: id, Type: typ, Unit: unit, WireEncoding: "json_scalar"})
		}
		for _, bin := range bins {
			out.Rows = append(out.Rows, []domain.AnalyticsScalar{atScalar(bin.Lower), atScalar(bin.Upper), atScalar(bin.Count), atScalar(bin.Degenerate)})
		}
		return out, nil
	}
	if p.Query.Mode == "aggregate" {
		ids = nil
		groups := map[string][]atRow{}
		groupValues := map[string]atRow{}
		for _, r := range rows {
			vals := []domain.AnalyticsScalar{}
			g := atRow{}
			for _, d := range p.Query.GroupBy {
				v, e := atBucket(atValue(r, d.FieldID), d.Bucket, p.Timezone)
				if e != nil {
					return out, e
				}
				vals = append(vals, v)
				g[d.FieldID] = v
			}
			keyBytes, _ := json.Marshal(vals)
			key := string(keyBytes)
			groups[key] = append(groups[key], r)
			groupValues[key] = g
		}
		if len(p.Query.GroupBy) == 0 && len(rows) == 0 {
			groups["[]"] = nil
			groupValues["[]"] = atRow{}
		}
		cap := 2000
		if p.Kind == "category_bar" {
			cap = 100
		}
		if len(groups) > cap {
			return out, atInvalid("group_limit")
		}
		result = []atRow{}
		for _, d := range p.Query.GroupBy {
			ids = append(ids, d.FieldID)
		}
		for _, m := range p.Query.Metrics {
			ids = append(ids, m.ID)
			typ := "number"
			if strings.HasPrefix(m.Op, "count") {
				typ = "integer"
			}
			unit := ""
			if m.Op == "min" || m.Op == "max" || m.Op == "avg" {
				unit = descriptors[m.FieldID].Unit
			}
			descriptors[m.ID] = domain.AnalyticsResultColumn{ID: m.ID, Label: m.ID, Type: typ, Unit: unit, Nullable: !strings.HasPrefix(m.Op, "count"), SemanticRole: "measure", WireEncoding: "json_scalar"}
		}
		for key, rs := range groups {
			r := groupValues[key]
			for _, m := range p.Query.Metrics {
				v, e := atAggregate(rs, m)
				if e != nil {
					return out, e
				}
				r[m.ID] = v
			}
			ok, e := atPredicates(r, p.Query.Having, in, pin)
			if e != nil {
				return out, e
			}
			if ok {
				result = append(result, r)
			}
		}
	}
	for _, id := range ids {
		c, ok := descriptors[id]
		if !ok {
			return out, atInvalid("field")
		}
		out.Columns = append(out.Columns, c)
	}
	order := append([]domain.AnalyticsSort(nil), p.Sorts...)
	ties := p.Grain
	if p.Query.Mode == "aggregate" {
		ties = nil
		for _, d := range p.Query.GroupBy {
			ties = append(ties, d.FieldID)
		}
	}
	if p.Kind == "line" {
		order = nil
		ties = nil
		for _, d := range p.Query.GroupBy {
			ties = append(ties, d.FieldID)
		}
	}
	for _, id := range ties {
		found := false
		for _, o := range order {
			if o.Target.ID == id {
				found = true
			}
		}
		if !found {
			order = append(order, domain.AnalyticsSort{Target: domain.AnalyticsTarget{ID: id}, Direction: "asc"})
		}
	}
	less := func(a, b atRow) int {
		for _, o := range order {
			av, bv := atValue(a, o.Target.ID), atValue(b, o.Target.ID)
			c := atCompareTyped(av, bv, descriptors[o.Target.ID].Type)
			if c != 0 {
				if o.Direction == "desc" && atDecode(av) != nil && atDecode(bv) != nil {
					c = -c
				}
				return c
			}
		}
		return 0
	}
	sort.SliceStable(result, func(i, j int) bool { return less(result[i], result[j]) < 0 })
	if page.After != nil {
		if len(page.After.Values) != len(order) {
			return out, atInvalid("cursor_key")
		}
		r := atRow{}
		for i, o := range order {
			v, e := atUnkey(page.After.Values[i])
			if e != nil {
				return out, e
			}
			r[o.Target.ID] = v
		}
		start := 0
		for start < len(result) && less(result[start], r) <= 0 {
			start++
		}
		result = result[start:]
	}
	limit := page.Size
	if p.Kind == "line" {
		limit = 2000
		if len(result) > limit {
			return out, atInvalid("line_limit")
		}
	}
	if p.Kind == "category_bar" {
		limit = 100
	}
	if len(result) > limit {
		last := result[limit-1]
		key := &domain.AnalyticsKeyset{}
		for _, o := range order {
			key.Values = append(key.Values, atKey(atValue(last, o.Target.ID), descriptors[o.Target.ID].Type))
		}
		out.NextKey = key
		result = result[:limit]
	}
	for _, r := range result {
		row := []domain.AnalyticsScalar{}
		for _, id := range ids {
			row = append(row, atValue(r, id))
		}
		out.Rows = append(out.Rows, row)
	}
	return out, nil
}
func atAggregate(rows []atRow, m domain.AnalyticsMetric) (domain.AnalyticsScalar, error) {
	if m.Op == "count_rows" {
		return atScalar(len(rows)), nil
	}
	values := []float64{}
	distinct := map[string]bool{}
	count := 0
	for _, r := range rows {
		v := atValue(r, m.FieldID)
		if atDecode(v) == nil {
			continue
		}
		count++
		distinct[string(v)] = true
		if n, ok := atDecode(v).(float64); ok {
			values = append(values, n)
		}
	}
	switch m.Op {
	case "count":
		return atScalar(count), nil
	case "count_distinct":
		return atScalar(len(distinct)), nil
	case "min", "max", "avg":
	default:
		return nil, atInvalid("aggregation")
	}
	if len(values) == 0 {
		return atScalar(nil), nil
	}
	v := values[0]
	if m.Op == "avg" {
		v = 0
	}
	for _, n := range values {
		switch m.Op {
		case "min":
			v = math.Min(v, n)
		case "max":
			v = math.Max(v, n)
		case "avg":
			v += n
		}
	}
	if m.Op == "avg" {
		v /= float64(len(values))
	}
	if !atFinite(v) {
		return nil, atInvalid("aggregate_overflow")
	}
	return atScalar(v), nil
}
func atKey(raw domain.AnalyticsScalar, typ string) domain.AnalyticsKeyValue {
	v := atDecode(raw)
	if v == nil {
		return domain.AnalyticsKeyValue{Kind: "null"}
	}
	switch x := v.(type) {
	case float64:
		return domain.AnalyticsKeyValue{Kind: "number", Number: json.Number(string(raw))}
	case bool:
		return domain.AnalyticsKeyValue{Kind: "boolean", Boolean: x}
	case string:
		if typ == "timestamp" {
			tm, _ := time.Parse(time.RFC3339Nano, x)
			return domain.AnalyticsKeyValue{Kind: "timestamp", Time: tm}
		}
		if typ == "id" {
			return domain.AnalyticsKeyValue{Kind: "id", String: x}
		}
		return domain.AnalyticsKeyValue{Kind: "string", String: x}
	}
	return domain.AnalyticsKeyValue{Kind: "null"}
}
func atUnkey(k domain.AnalyticsKeyValue) (domain.AnalyticsScalar, error) {
	switch k.Kind {
	case "null":
		return atScalar(nil), nil
	case "number":
		n, e := strconv.ParseFloat(string(k.Number), 64)
		if e != nil || !atFinite(n) {
			return nil, atInvalid("cursor_key")
		}
		return atScalar(n), nil
	case "boolean":
		return atScalar(k.Boolean), nil
	case "string", "id":
		return atScalar(k.String), nil
	case "timestamp":
		return atScalar(k.Time.UTC().Format(time.RFC3339Nano)), nil
	}
	return nil, atInvalid("cursor_key")
}

func atCompareTyped(a, b domain.AnalyticsScalar, typ string) int {
	if atDecode(a) == nil || atDecode(b) == nil {
		return atCompare(a, b)
	}
	if typ == "timestamp" {
		x, e := time.Parse(time.RFC3339Nano, fmt.Sprint(atDecode(a)))
		y, f := time.Parse(time.RFC3339Nano, fmt.Sprint(atDecode(b)))
		if e == nil && f == nil {
			if x.Before(y) {
				return -1
			}
			if x.After(y) {
				return 1
			}
			return 0
		}
	}
	if typ == "id" {
		x, e := strconv.ParseInt(fmt.Sprint(atDecode(a)), 10, 64)
		y, f := strconv.ParseInt(fmt.Sprint(atDecode(b)), 10, 64)
		if e == nil && f == nil {
			if x < y {
				return -1
			}
			if x > y {
				return 1
			}
			return 0
		}
	}
	return atCompare(a, b)
}
