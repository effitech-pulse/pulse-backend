package service

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

var analyticsUUID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[1-8][0-9a-fA-F]{3}-[89abAB][0-9a-fA-F]{3}-[0-9a-fA-F]{12}$`)
var analyticsAlias = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
var analyticsCheckID = regexp.MustCompile(`^[0-9a-f]{32}$`)
var analyticsDecimal = regexp.MustCompile(`^[1-9][0-9]*$`)

func analyticsInvalid(reason string) error {
	return domain.NewError(domain.Invalid, "Некорректная аналитика: "+reason)
}
func ValidateDashboard(def domain.DashboardDefinition, c domain.AnalyticsCatalog) error {
	def = NormalizeAnalyticsLayouts(def)
	raw, e := json.Marshal(def)
	if e != nil || len(raw) > 256<<10 {
		return analyticsInvalid("definition limit")
	}
	if def.SchemaVersion != 1 || strings.TrimSpace(def.Title) == "" || utf8.RuneCountInString(def.Title) > 120 || utf8.RuneCountInString(def.Description) > 1000 || len(def.Widgets) < 1 || len(def.Widgets) > 20 {
		return analyticsInvalid("dashboard shape")
	}
	if _, e = time.LoadLocation(def.Timezone); e != nil || def.Timezone == "" {
		return analyticsInvalid("timezone")
	}
	if def.CohortRun.Kind == "selected" {
		if _, err := strconv.ParseInt(def.CohortRun.RunID, 10, 64); err != nil {
			return analyticsInvalid("run ID")
		}
	}
	if (def.CohortRun.Kind != "latest" && def.CohortRun.Kind != "selected") || (def.CohortRun.Kind == "latest" && def.CohortRun.RunID != "") || (def.CohortRun.Kind == "selected" && !analyticsValidDecimalID("cohort.run_id", def.CohortRun.RunID)) {
		return analyticsInvalid("run")
	}
	ids := map[string]domain.WidgetDefinition{}
	for _, w := range def.Widgets {
		key := strings.ToLower(w.ID)
		if !analyticsUUID.MatchString(w.ID) || ids[key].ID != "" {
			return analyticsInvalid("widget UUID")
		}
		ids[key] = w
		if _, e := ValidateRuntime(w, domain.AnalyticsRuntime{}, c); e != nil {
			return e
		}
	}
	for _, bp := range []struct {
		items []domain.AnalyticsGridItem
		cols  int
	}{{def.Layouts.LG, 12}, {def.Layouts.MD, 8}, {def.Layouts.SM, 4}} {
		if len(bp.items) != len(ids) {
			return analyticsInvalid("layout completeness")
		}
		seen := map[string]bool{}
		for i, v := range bp.items {
			key := strings.ToLower(v.WidgetID)
			w, ok := ids[key]
			if !ok || seen[key] || v.X < 0 || v.Y < 0 || v.W < 1 || v.H < 1 || v.X > bp.cols-v.W || v.Y > 100000 || v.H > 100000 {
				return analyticsInvalid("layout bounds")
			}
			seen[key] = true
			minW, minH := 4, 6
			if w.Kind == "kpi" {
				minW, minH = 2, 3
			}
			if v.W < minW || v.H < minH {
				return analyticsInvalid("layout minimum")
			}
			for _, u := range bp.items[:i] {
				if v.X < u.X+u.W && u.X < v.X+v.W && v.Y < u.Y+u.H && u.Y < v.Y+v.H {
					return analyticsInvalid("layout overlap")
				}
			}
		}
	}
	return nil
}
func ValidateRuntime(w domain.WidgetDefinition, r domain.AnalyticsRuntime, c domain.AnalyticsCatalog) (domain.AnalyticsPlan, error) {
	fail := func(s string) (domain.AnalyticsPlan, error) { return domain.AnalyticsPlan{}, analyticsInvalid(s) }
	raw, err := json.Marshal(struct {
		Widget  domain.WidgetDefinition
		Runtime domain.AnalyticsRuntime
	}{w, r})
	if err != nil || len(raw) > 256<<10 {
		return fail("query body limit")
	}
	var ds domain.AnalyticsDataset
	for _, d := range c.Datasets {
		if d.ID == w.Query.DatasetID {
			ds = d
			break
		}
	}
	if ds.ID == "" || ds.Availability != "available" {
		return fail("dataset unavailable")
	}
	q := w.Query
	q.Columns = slices.Clone(q.Columns)
	q.GroupBy = slices.Clone(q.GroupBy)
	q.Metrics = slices.Clone(q.Metrics)
	q.Where = slices.Clone(q.Where)
	q.Having = slices.Clone(q.Having)
	if utf8.RuneCountInString(w.Title) > 120 || !analyticsUUID.MatchString(w.ID) || len(q.Columns) > 20 || len(q.GroupBy) > 2 || len(q.Metrics) > 4 {
		return fail("query shape")
	}
	fields := map[string]domain.AnalyticsField{}
	for _, f := range ds.Fields {
		fields[f.ID] = f
	}
	metrics := map[string]domain.AnalyticsField{}
	outputs := map[domain.AnalyticsTarget]bool{}
	seen := map[string]bool{}
	for _, id := range q.Columns {
		if _, ok := fields[id]; !ok || seen[id] {
			return fail("column")
		}
		seen[id] = true
		outputs[domain.AnalyticsTarget{Kind: "field", ID: id}] = true
	}
	seen = map[string]bool{}
	for _, g := range q.GroupBy {
		f, ok := fields[g.FieldID]
		if !ok || !f.Groupable || seen[g.FieldID] || (g.Bucket != "" && !slices.Contains(f.Buckets, g.Bucket)) {
			return fail("dimension")
		}
		if (f.Type == "date" || f.Type == "timestamp") && g.Bucket == "" {
			return fail("time bucket")
		}
		seen[g.FieldID] = true
		outputs[domain.AnalyticsTarget{Kind: "field", ID: g.FieldID}] = true
	}
	for _, m := range q.Metrics {
		if !analyticsAlias.MatchString(m.ID) || metrics[m.ID].ID != "" || fields[m.ID].ID != "" {
			return fail("metric alias")
		}
		f, ok := fields[m.FieldID]
		if m.Op == "count_rows" {
			if m.FieldID != "" {
				return fail("count_rows field")
			}
			f = analyticsField(m.ID, m.ID, "integer", false)
		} else if !ok || !slices.Contains(f.AllowedAggregations, m.Op) {
			return fail("aggregation")
		}
		typ := "number"
		unit := f.Unit
		if m.Op == "count" || m.Op == "count_distinct" || m.Op == "count_rows" {
			typ = "integer"
			unit = ""
		}
		mf := analyticsField(m.ID, m.ID, typ, m.Op != "count_rows")
		mf.Unit = unit
		metrics[m.ID] = mf
		outputs[domain.AnalyticsTarget{Kind: "metric", ID: m.ID}] = true
	}
	switch q.Mode {
	case "rows":
		if len(q.Columns) == 0 || len(q.GroupBy) > 0 || len(q.Metrics) > 0 || q.Histogram != nil || len(q.Having) > 0 {
			return fail("rows shape")
		}
	case "aggregate":
		if len(q.Columns) > 0 || len(q.Metrics) == 0 || q.Histogram != nil {
			return fail("aggregate shape")
		}
	case "histogram":
		if q.Histogram == nil || len(q.Columns) > 0 || len(q.GroupBy) > 0 || len(q.Metrics) > 0 || len(q.Having) > 0 {
			return fail("histogram shape")
		}
		f, ok := fields[q.Histogram.FieldID]
		if !ok || (f.Type != "number" && f.Type != "integer") || q.Histogram.BinCount < 2 || q.Histogram.BinCount > 100 {
			return fail("histogram field/bins")
		}
	default:
		return fail("mode")
	}
	noSort := w.Kind == "line" || w.Kind == "histogram" || w.Kind == "kpi"
	switch w.Kind {
	case "table":
		if q.Mode == "histogram" {
			return fail("table mode")
		}
	case "kpi":
		if q.Mode != "aggregate" || len(q.Metrics) != 1 || len(q.GroupBy) != 0 {
			return fail("KPI shape")
		}
	case "histogram":
		if q.Mode != "histogram" {
			return fail("histogram mode")
		}
	case "category_bar":
		if q.Mode != "aggregate" || len(q.GroupBy) != 1 {
			return fail("category shape")
		}
		f := fields[q.GroupBy[0].FieldID]
		if f.Role == "time" || f.Type == "number" || f.Type == "integer" {
			return fail("category dimension")
		}
	case "line":
		if q.Mode != "aggregate" || len(q.GroupBy) < 1 || fields[q.GroupBy[0].FieldID].Role != "time" {
			return fail("line time dimension")
		}
		if len(q.GroupBy) == 2 && (fields[q.GroupBy[1].FieldID].Role == "time" || !fields[q.GroupBy[1].FieldID].Groupable) {
			return fail("line series")
		}
	default:
		return fail("widget kind")
	}
	if w.Kind == "line" || w.Kind == "category_bar" {
		unit := ""
		for i, m := range q.Metrics {
			if i == 0 {
				unit = metrics[m.ID].Unit
			} else if metrics[m.ID].Unit != unit {
				return fail("incompatible units")
			}
		}
	}
	resolve := func(t domain.AnalyticsTarget) (domain.AnalyticsField, bool) {
		if t.Kind == "field" {
			f, ok := fields[t.ID]
			return f, ok
		}
		if t.Kind == "metric" && q.Mode == "aggregate" {
			f, ok := metrics[t.ID]
			return f, ok
		}
		return domain.AnalyticsField{}, false
	}
	checkPredicate := func(p domain.AnalyticsPredicate, kind string) error {
		f, ok := resolve(p.Target)
		if !ok || p.Target.Kind != kind {
			return analyticsInvalid("predicate target")
		}
		return analyticsValidateFilter(f, p.Filter, ds.ID)
	}
	whereTargets := map[domain.AnalyticsTarget]bool{}
	for _, p := range q.Where {
		if whereTargets[p.Target] {
			return fail("duplicate WHERE target")
		}
		whereTargets[p.Target] = true
		if e := checkPredicate(p, "field"); e != nil {
			return domain.AnalyticsPlan{}, e
		}
	}
	havingTargets := map[domain.AnalyticsTarget]bool{}
	for _, p := range q.Having {
		if havingTargets[p.Target] {
			return fail("duplicate HAVING target")
		}
		havingTargets[p.Target] = true
		if e := checkPredicate(p, "metric"); e != nil {
			return domain.AnalyticsPlan{}, e
		}
	}
	interactions := map[domain.AnalyticsTarget]domain.AnalyticsInteraction{}
	defaults := map[domain.AnalyticsTarget]*domain.AnalyticsFilter{}
	order := []domain.AnalyticsTarget{}
	for _, in := range w.Interactions {
		f, ok := resolve(in.Target)
		if !ok {
			return fail("interaction target")
		}
		if _, ok := interactions[in.Target]; ok {
			return fail("duplicate interaction")
		}
		if in.CanSort && (noSort || !f.Sortable || !outputs[in.Target]) {
			return fail("sort permission")
		}
		if q.Mode == "histogram" && in.Target.Kind != "field" {
			return fail("histogram interaction")
		}
		if in.DefaultFilter != nil {
			if e := analyticsValidateFilter(f, *in.DefaultFilter, ds.ID); e != nil {
				return domain.AnalyticsPlan{}, e
			}
		}
		interactions[in.Target] = in
		defaults[in.Target] = in.DefaultFilter
		order = append(order, in.Target)
	}
	seenRuntime := map[domain.AnalyticsTarget]bool{}
	for _, in := range r.Filters {
		policy, ok := interactions[in.Target]
		if !ok || !policy.CanFilter || seenRuntime[in.Target] {
			return fail("filter permission")
		}
		seenRuntime[in.Target] = true
		if in.Filter != nil {
			f, _ := resolve(in.Target)
			if e := analyticsValidateFilter(f, *in.Filter, ds.ID); e != nil {
				return domain.AnalyticsPlan{}, e
			}
		}
		defaults[in.Target] = in.Filter
	}
	predicateCount := len(q.Where) + len(q.Having) + len(r.Filters)
	for _, in := range w.Interactions {
		if in.DefaultFilter != nil {
			predicateCount++
		}
	}
	if predicateCount > 20 {
		return fail("predicate limit")
	}
	for _, target := range order {
		filter := defaults[target]
		if filter == nil {
			continue
		}
		p := domain.AnalyticsPredicate{Target: target, Filter: *filter}
		if target.Kind == "field" {
			q.Where = append(q.Where, p)
		} else {
			q.Having = append(q.Having, p)
		}
	}
	validateSort := func(sorts []domain.AnalyticsSort, runtime bool) error {
		if len(sorts) > 3 || (noSort && len(sorts) > 0) {
			return analyticsInvalid("sort shape")
		}
		seen := map[domain.AnalyticsTarget]bool{}
		for _, s := range sorts {
			f, ok := resolve(s.Target)
			if !ok || !f.Sortable || !outputs[s.Target] || seen[s.Target] || (s.Direction != "asc" && s.Direction != "desc") {
				return analyticsInvalid("sort target")
			}
			if runtime && !interactions[s.Target].CanSort {
				return analyticsInvalid("sort permission")
			}
			seen[s.Target] = true
		}
		return nil
	}
	if e := validateSort(w.DefaultSort, false); e != nil {
		return domain.AnalyticsPlan{}, e
	}
	sorts := slices.Clone(w.DefaultSort)
	if r.Sorts != nil {
		if noSort {
			return fail("runtime sort unsupported")
		}
		if e := validateSort(*r.Sorts, true); e != nil {
			return domain.AnalyticsPlan{}, e
		}
		sorts = slices.Clone(*r.Sorts)
	}
	var telemetryChannels []string
	if ds.ID == "telemetry" {
		profile := false
		resolution := ""
		for _, p := range ds.ReadProfiles {
			if p.ID == q.ReadProfile {
				profile = true
				resolution = p.InputResolution
			}
		}
		if !profile {
			return fail("read profile")
		}
		channels := map[string]bool{}
		for _, id := range q.Columns {
			if strings.HasPrefix(id, "channel:") {
				channels[id] = true
			}
		}
		for _, m := range q.Metrics {
			if strings.HasPrefix(m.FieldID, "channel:") {
				channels[m.FieldID] = true
			}
		}
		if q.Histogram != nil && strings.HasPrefix(q.Histogram.FieldID, "channel:") {
			channels[q.Histogram.FieldID] = true
		}
		for _, p := range q.Where {
			if strings.HasPrefix(p.Target.ID, "channel:") {
				channels[p.Target.ID] = true
			}
		}
		for _, in := range w.Interactions {
			if strings.HasPrefix(in.Target.ID, "channel:") {
				channels[in.Target.ID] = true
			}
		}

		if q.ReadProfile == "archive_overlay" {
			for id := range channels {
				if !slices.Contains(domain.AnalyticsArchiveChannels(), strings.TrimPrefix(id, "channel:")) {
					return fail("archive channel unavailable")
				}
			}
		}
		if len(channels) < 1 || len(channels) > 8 {
			return fail("channel limit")
		}
		for id := range channels {
			telemetryChannels = append(telemetryChannels, strings.TrimPrefix(id, "channel:"))
		}
		slices.Sort(telemetryChannels)
		wells, windows := 0, 0
		for _, p := range w.Query.Where {
			if p.Target.ID == "well.id" {
				if p.Filter.Op != "eq" {
					return fail("one fixed well required")
				}
				wells++
			}
			if p.Target.ID == "telemetry.timestamp" {
				if p.Filter.Op != "range" {
					return fail("one fixed time range required")
				}
				windows++
				if q.ReadProfile == "archive_overlay" && p.Filter.Range.Kind == "absolute" {
					for _, raw := range []string{p.Filter.Range.From, p.Filter.Range.To} {
						at, _ := time.Parse(time.RFC3339Nano, raw)
						if at.UTC().Minute() != 0 || at.Second() != 0 || at.Nanosecond() != 0 {
							return fail("archive hourly bounds")
						}
					}
				}
			}
		}
		if wells != 1 || windows != 1 {
			return fail("one fixed well required")
		}
		rank := map[string]int{"sample": 0, "second": 0, "minute": 0, "hour": 1, "day": 2, "week": 3, "month": 4}
		minimum, known := rank[resolution]
		if !known {
			return fail("unknown input resolution")
		}
		for _, g := range q.GroupBy {
			if g.FieldID == "telemetry.timestamp" && rank[g.Bucket] < minimum {
				return fail("bucket finer than input resolution")
			}
		}

	} else if q.ReadProfile != "" {
		return fail("unexpected read profile")
	}
	if ds.MandatoryConstraints.TimeField != "" {
		bounded := false
		for _, p := range q.Where {
			if p.Target.Kind == "field" && p.Target.ID == ds.MandatoryConstraints.TimeField && p.Filter.Op == "range" {
				bounded = true
			}
		}
		if !bounded {
			return fail("bounded time required")
		}
	}
	grain := slices.Clone(ds.Grain)
	if q.Mode == "aggregate" {
		grain = []string{}
		for _, g := range q.GroupBy {
			grain = append(grain, g.FieldID)
		}
	}
	if q.Mode == "histogram" {
		grain = []string{"bin_lower"}
	}
	return domain.AnalyticsPlan{Query: q, Kind: w.Kind, Sorts: sorts, Grain: grain, TelemetryChannels: telemetryChannels}, nil
}
func analyticsValidateFilter(f domain.AnalyticsField, filter domain.AnalyticsFilter, dataset string) error {
	if !slices.Contains(f.FilterOps, filter.Op) {
		return analyticsInvalid("filter operator")
	}
	n := len(filter.Values)
	switch filter.Op {
	case "is_null", "is_not_null":
		if n != 0 || filter.Range != nil {
			return analyticsInvalid("null filter")
		}
		return nil
	case "range":
		if n != 0 || filter.Range == nil {
			return analyticsInvalid("time range")
		}
		return analyticsValidateRange(*filter.Range, f.Type, dataset)
	case "in":
		if n < 1 || n > 100 {
			return analyticsInvalid("in limit")
		}
	case "between":
		if n != 2 {
			return analyticsInvalid("between values")
		}
	default:
		if n != 1 {
			return analyticsInvalid("filter value")
		}
	}
	if filter.Range != nil {
		return analyticsInvalid("unexpected range")
	}
	seenIDs := map[string]bool{}
	for _, v := range filter.Values {
		decoder := json.NewDecoder(bytes.NewReader(v))
		decoder.UseNumber()
		var scalar any
		if e := decoder.Decode(&scalar); e != nil {
			return analyticsInvalid("scalar")
		}
		if e := decoder.Decode(new(any)); e != io.EOF {
			return analyticsInvalid("scalar trailing data")
		}
		switch x := scalar.(type) {
		case nil:
			return analyticsInvalid("use null operator")
		case bool:
			if f.Type != "boolean" {
				return analyticsInvalid("boolean type")
			}
		case string:
			if f.Type == "id" {
				if seenIDs[x] {
					return analyticsInvalid("duplicate ID")
				}
				seenIDs[x] = true
				if f.ID == "check.id" {
					if !analyticsCheckID.MatchString(x) {
						return analyticsInvalid("check ID")
					}
					continue
				}
				if !analyticsValidDecimalID(f.ID, x) {
					return analyticsInvalid("decimal ID")
				}
				if _, e := strconv.ParseInt(x, 10, 64); e != nil {
					return analyticsInvalid("ID range")
				}
			} else if f.Type != "string" && f.Type != "enum" {
				return analyticsInvalid("string type")
			}
			if utf8.RuneCountInString(x) > 1000 {
				return analyticsInvalid("string limit")
			}
		case json.Number:
			if f.Type != "number" && f.Type != "integer" {
				return analyticsInvalid("number type")
			}
			value, e := x.Float64()
			if e != nil || math.IsNaN(value) || math.IsInf(value, 0) || math.Abs(value) > 9007199254740991 {
				return analyticsInvalid("unsafe number")
			}
			if f.Type == "integer" && math.Trunc(value) != value {
				return analyticsInvalid("integer type")
			}
		default:
			return analyticsInvalid("scalar type")
		}
	}
	return nil
}
func analyticsValidateRange(r domain.AnalyticsTimeRange, typ, dataset string) error {
	maxDays := 366
	if dataset == "telemetry" {
		maxDays = 31
	}
	switch r.Kind {
	case "relative_days", "latest_available_days":
		if r.Days < 1 || r.Days > maxDays || r.From != "" || r.To != "" || (r.Kind == "latest_available_days" && dataset != "telemetry") {
			return analyticsInvalid("relative period")
		}
	case "absolute":
		if r.Days != 0 {
			return analyticsInvalid("absolute period")
		}
		layout := time.RFC3339Nano
		if typ == "date" {
			layout = time.DateOnly
		}
		from, e1 := time.Parse(layout, r.From)
		to, e2 := time.Parse(layout, r.To)
		if e1 != nil || e2 != nil || !from.Before(to) || to.Sub(from) > time.Duration(maxDays)*24*time.Hour {
			return analyticsInvalid("absolute period")
		}
	default:
		return analyticsInvalid("range kind")
	}
	return nil
}

// NormalizeAnalyticsLayouts fills missing older responsive breakpoints using
// version 1: retain LG order, clamp width and stack vertically. Persist this
// returned definition; explicit (including empty) breakpoint layouts are validated.
func NormalizeAnalyticsLayouts(def domain.DashboardDefinition) domain.DashboardDefinition {
	stack := func(cols int) []domain.AnalyticsGridItem {
		result := make([]domain.AnalyticsGridItem, 0, len(def.Layouts.LG))
		y := 0
		for _, v := range def.Layouts.LG {
			if v.W > cols {
				v.W = cols
			}
			v.X = 0
			v.Y = y
			if v.H > 0 && v.H <= 100000 && y <= 100000 {
				y += v.H
			} else {
				y = 100001
			}
			result = append(result, v)
		}
		return result
	}
	if def.Layouts.MD == nil {
		def.Layouts.MD = stack(8)
	}
	if def.Layouts.SM == nil {
		def.Layouts.SM = stack(4)
	}
	return def
}

// NewAnalyticsDashboard creates the specified V1 draft without selecting a well
// or narrowing active/archived data. The caller supplies a fresh widget UUID.
func NewAnalyticsDashboard(widgetID string) domain.DashboardDefinition {
	w := domain.WidgetDefinition{ID: widgetID, Title: "Скважины", Kind: "table", Query: domain.AnalyticsQueryDefinition{DatasetID: "wells", Mode: "rows", Columns: []string{"well.id", "well.number", "well.ngdu_name", "well.department_name", "well.active", "well.archived"}}, DefaultSort: []domain.AnalyticsSort{{Target: domain.AnalyticsTarget{Kind: "field", ID: "well.id"}, Direction: "asc"}}}
	return NormalizeAnalyticsLayouts(domain.DashboardDefinition{SchemaVersion: 1, Title: "Новый дашборд", Timezone: "Europe/Moscow", CohortRun: domain.AnalyticsRunRef{Kind: "latest"}, Widgets: []domain.WidgetDefinition{w}, Layouts: domain.AnalyticsLayouts{LG: []domain.AnalyticsGridItem{{WidgetID: widgetID, W: 6, H: 8}}}})
}

// analyticsValidDecimalID keeps structure IDs signed without changing Pulse identities.
func analyticsValidDecimalID(field, value string) bool {
	n, err := strconv.ParseInt(value, 10, 64)
	return err == nil && strconv.FormatInt(n, 10) == value && (n > 0 || field == "well.ngdu_id" || field == "well.department_id")
}
