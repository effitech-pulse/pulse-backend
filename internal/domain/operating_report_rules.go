package domain

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"math/bits"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var operatingTimePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,6})?(Z|[+-]\d{2}:\d{2})$`)

func ParseOperatingTime(s string) (OperatingTime, error) {
	if !operatingTimePattern.MatchString(s) {
		return OperatingTime{}, OperatingError(Invalid, "validation_error")
	}
	if s[len(s)-1] != 'Z' {
		offset := s[len(s)-6:]
		hour, _ := strconv.Atoi(offset[1:3])
		minute, _ := strconv.Atoi(offset[4:6])
		if hour > 23 || minute > 59 {
			return OperatingTime{}, OperatingError(Invalid, "validation_error")
		}
	}
	t, e := time.Parse(time.RFC3339Nano, s)
	if e != nil {
		return OperatingTime{}, OperatingError(Invalid, "validation_error")
	}
	return OperatingTime{t.UTC()}, nil
}
func (t OperatingTime) MarshalJSON() ([]byte, error) {
	return json.Marshal(t.UTC().Format("2006-01-02T15:04:05.000000Z"))
}
func (t *OperatingTime) UnmarshalJSON(b []byte) error {
	var s string
	if e := json.Unmarshal(b, &s); e != nil {
		return e
	}
	v, e := ParseOperatingTime(s)
	if e == nil {
		*t = v
	}
	return e
}
func operatingValidState(s OperatingState) bool { return slices.Contains(OperatingStates, s) }
func NormalizeOperatingQuery(q OperatingQuery, now time.Time) (OperatingQuery, error) {
	bad := func() (OperatingQuery, error) { return q, OperatingError(Invalid, "validation_error") }
	if q.SourceFields != nil {
		copy := *q.SourceFields
		q.SourceFields = &copy
		if q.Mode != "current" || NormalizeOperatingSourceQuery(q.SourceFields) != nil {
			return bad()
		}
	}
	if q.Timezone == "" {
		q.Timezone = "Europe/Moscow"
	}
	if q.Timezone != "Europe/Moscow" {
		return bad()
	}
	if q.Mode == "current" {
		if q.From != nil || q.To != nil {
			return bad()
		}
		if q.AsOf == nil {
			v := OperatingTime{now.UTC().Truncate(time.Microsecond)}
			q.AsOf = &v
		}
		if q.AsOf.After(now) || q.AsOf.IsZero() {
			return bad()
		}
	} else if q.Mode == "period" {
		if q.AsOf != nil || (q.From == nil) != (q.To == nil) {
			return bad()
		}
		if q.From == nil {
			loc, e := time.LoadLocation("Europe/Moscow")
			if e != nil {
				return q, e
			}
			n := now.In(loc)
			f := OperatingTime{time.Date(n.Year(), n.Month(), 1, 0, 0, 0, 0, loc).UTC()}
			t := OperatingTime{now.UTC().Truncate(time.Microsecond)}
			q.From = &f
			q.To = &t
		}
		if !q.From.Before(q.To.Time) || q.To.After(now) || q.From.IsZero() || q.To.UnixMicro()-q.From.UnixMicro() > 31622400000000 {
			return bad()
		}
	} else {
		return bad()
	}
	if len(q.Selection.WellIDs) > 10000 {
		return bad()
	}
	q.Selection.WellIDs = slices.Clone(q.Selection.WellIDs)
	for _, id := range q.Selection.WellIDs {
		if id <= 0 {
			return bad()
		}
	}
	slices.Sort(q.Selection.WellIDs)
	q.Selection.WellIDs = slices.Compact(q.Selection.WellIDs)
	if q.Selection.WellIDs == nil {
		q.Selection.WellIDs = []PassportID{}
	}
	arrays := []*[]OperatingReferenceID{&q.Selection.NGDUIDs, &q.Selection.DepartmentIDs}
	for _, p := range arrays {
		if len(*p) > 10000 {
			return bad()
		}
		*p = slices.Clone(*p)
		slices.Sort(*p)
		*p = slices.Compact(*p)
		if *p == nil {
			*p = []OperatingReferenceID{}
		}
	}
	if !utf8.ValidString(q.Selection.Search) || utf8.RuneCountInString(q.Selection.Search) > 200 {
		return bad()
	}
	if q.Query.Version == 0 {
		q.Query.Version = 1
	}
	if q.Query.Version != 1 || len(q.Query.Filters) > 2 || len(q.Query.Sort) > 3 {
		return bad()
	}
	filters := []TableFilter{}
	seenFilters := map[string]bool{}
	for _, f := range q.Query.Filters {
		if (f.Field != "state" && f.Field != "archived") || seenFilters[f.Field] || f.Op != "in" || len(f.Values) == 0 || f.Value != nil || len(f.From) > 0 || len(f.To) > 0 {
			return bad()
		}
		seenFilters[f.Field] = true
		if f.Field == "archived" {
			seen := map[bool]bool{}
			for _, raw := range f.Values {
				value := string(bytes.TrimSpace(raw))
				if value != "true" && value != "false" {
					return bad()
				}
				v := value == "true"
				if seen[v] {
					return bad()
				}
				seen[v] = true
			}
			if len(seen) == 2 {
				continue
			}
		} else {
			seen := map[OperatingState]bool{}
			for _, raw := range f.Values {
				var state OperatingState
				if json.Unmarshal(raw, &state) != nil || !operatingValidState(state) || seen[state] {
					return bad()
				}
				seen[state] = true
			}
		}
		filters = append(filters, f)
	}
	q.Query.Filters = filters
	if len(q.Query.Sort) == 0 {
		q.Query.Sort = []TableSort{{Field: "ngdu_name", Direction: "asc"}, {Field: "department_name", Direction: "asc"}, {Field: "well_id", Direction: "asc"}}
	}
	seen := map[string]bool{}
	sorts := []TableSort{}
	for _, s := range q.Query.Sort {
		if !slices.Contains([]string{"well_id", "well_number", "ngdu_name", "department_name", "state"}, s.Field) || s.Direction != "asc" && s.Direction != "desc" || seen[s.Field] {
			return bad()
		}
		seen[s.Field] = true
		if s.Field != "well_id" {
			sorts = append(sorts, s)
		}
	}
	if len(sorts) > 2 {
		return bad()
	}
	direction := "asc"
	for _, s := range q.Query.Sort {
		if s.Field == "well_id" {
			direction = s.Direction
		}
	}
	q.Query.Sort = append(sorts, TableSort{Field: "well_id", Direction: direction})
	return q, nil
}
func (m OperatingMetrics) MarshalJSON() ([]byte, error) {
	type plain OperatingMetrics
	duration := map[OperatingState]string{}
	for _, s := range OperatingStates {
		duration[s] = strconv.FormatInt(m.DurationUS[s], 10)
	}
	return json.Marshal(struct {
		plain
		Duration map[OperatingState]string `json:"duration_us"`
	}{plain(m), duration})
}
func (s OperatingSummary) MarshalJSON() ([]byte, error) {
	type plain OperatingSummary
	counts := map[OperatingState]string{}
	for _, state := range OperatingStates {
		counts[state] = strconv.FormatInt(s.StateCounts[state], 10)
	}
	return json.Marshal(struct {
		plain
		Counts map[OperatingState]string `json:"state_counts"`
	}{plain(s), counts})
}

// decimalRatio округляет только готовое отображаемое значение, без float64.
func operatingDecimal(n, d int64) string {
	whole := n / d
	rest := n % d
	fraction := (rest*100 + d/2) / d
	if fraction == 100 {
		whole++
		fraction = 0
	}
	return fmt.Sprintf("%d.%02d", whole, fraction)
}

// operatingPercent считает rounded hundredths процентов в 128-bit intermediate.
// Сам фонд помещается в int64, но 10000×366 суток в микросекундах ×10000 — нет.
func operatingPercent(n, d int64) string {
	high, low := bits.Mul64(uint64(n), 10000)
	low, carry := bits.Add64(low, uint64(d/2), 0)
	high += carry
	cents, _ := bits.Div64(high, low, uint64(d))
	return fmt.Sprintf("%d.%02d", cents/100, cents%100)
}
func operatingMetrics(den int64, durations map[OperatingState]int64) *OperatingMetrics {
	m := &OperatingMetrics{DenominatorUS: den, DurationUS: durations, Hours: map[OperatingState]string{}, Percent: map[OperatingState]*string{}}
	for _, s := range OperatingStates {
		m.Hours[s] = operatingDecimal(durations[s], 3600000000)
		m.Percent[s] = nil
		if den > 0 {
			v := operatingPercent(durations[s], den)
			m.Percent[s] = &v
		}
	}
	if den > 0 {
		v := operatingPercent(den-durations["unknown"], den)
		m.CoveragePercent = &v
	}
	return m
}
func operatingDurations() map[OperatingState]int64 {
	return map[OperatingState]int64{"operating": 0, "repair": 0, "idle": 0, "unknown": 0}
}
func operatingSummary(rows []OperatingRow, period bool) OperatingSummary {
	s := OperatingSummary{WellCount: int64(len(rows)), StateCounts: operatingDurations()}
	d := operatingDurations()
	var den int64
	for _, r := range rows {
		s.StateCounts[r.State]++
		if period {
			den += r.Period.DenominatorUS
			for _, state := range OperatingStates {
				d[state] += r.Period.DurationUS[state]
			}
		}
	}
	if period {
		s.Period = operatingMetrics(den, d)
	}
	return s
}
func RedactOperatingInterval(i OperatingInterval, allowed bool) OperatingInterval {
	if !allowed {
		i.WorkRef = nil
		i.WorkRefRedacted = true
	} else {
		i.WorkRefRedacted = false
		if i.WorkRef == nil {
			var ref *PassportID
			i.WorkRef = &ref
		}
	}
	return i
}
func operatingBasis(i *OperatingInterval, allowed bool) OperatingStateBasis {
	b := OperatingStateBasis{Kind: "gap", WorkRefRedacted: !allowed}
	if i != nil {
		v := RedactOperatingInterval(*i, allowed)
		b = OperatingStateBasis{Kind: "interval", IntervalID: &v.ID, EffectiveFrom: &v.EffectiveFrom, EffectiveTo: v.EffectiveTo, LastConfirmedAt: &v.LastConfirmedAt, Reason: v.Reason, WorkRef: v.WorkRef, WorkRefRedacted: v.WorkRefRedacted}
	}
	return b
}

// OperatingSegments строит полный timeline с явными пробелами; input проверяется на пересечения.
func OperatingSegments(from, to OperatingTime, intervals []OperatingInterval, allowed bool) ([]OperatingSegment, error) {
	items := slices.Clone(intervals)
	slices.SortFunc(items, func(a, b OperatingInterval) int { return a.EffectiveFrom.Compare(b.EffectiveFrom.Time) })
	out := []OperatingSegment{}
	at := from
	var previous *OperatingInterval
	for _, i := range items {
		if i.Validity != "recorded" {
			continue
		}
		if !operatingValidState(i.State) || i.EffectiveTo != nil && !i.EffectiveFrom.Before(i.EffectiveTo.Time) {
			return nil, OperatingError(Unavailable, "report_unavailable")
		}
		if previous != nil && (previous.EffectiveTo == nil || previous.EffectiveTo.After(i.EffectiveFrom.Time)) {
			return nil, OperatingError(Unavailable, "report_unavailable")
		}
		copy := i
		previous = &copy
		if !i.EffectiveFrom.Before(to.Time) || i.EffectiveTo != nil && !i.EffectiveTo.After(from.Time) {
			continue
		}
		start := i.EffectiveFrom
		if start.Before(from.Time) {
			start = from
		}
		end := to
		if i.EffectiveTo != nil && i.EffectiveTo.Before(end.Time) {
			end = *i.EffectiveTo
		}
		if start.After(at.Time) {
			out = append(out, OperatingSegment{From: at, To: start, State: "unknown", Kind: "gap"})
		}
		v := RedactOperatingInterval(i, allowed)
		out = append(out, OperatingSegment{From: start, To: end, State: i.State, Kind: "interval", Interval: &v})
		at = end
	}
	if at.Before(to.Time) {
		out = append(out, OperatingSegment{From: at, To: to, State: "unknown", Kind: "gap"})
	}
	return out, nil
}
func CalculateOperatingReport(q OperatingQuery, input OperatingSnapshot) (OperatingReport, error) {
	r := OperatingReport{SchemaVersion: OperatingSchemaVersion, Basis: OperatingBasis, NormalizedQuery: q, CapturedAt: input.CapturedAt, Items: []OperatingRow{}, Groups: []OperatingGroup{}, Guard: input.Guard}
	if len(input.Wells) > MaxOperatingWells || len(input.Intervals) > MaxOperatingIntervals {
		return r, OperatingError(Invalid, "report_too_large")
	}
	var sourceEvaluator operatingSourceEvaluator
	if q.SourceFields != nil {
		sourceEvaluator = newOperatingSourceEvaluator(*q.SourceFields, input.SourceFields.Fields)
		if e := ValidateOperatingSourceQuery(*q.SourceFields, input.SourceFields.Fields); e != nil {
			return r, e
		}
		for _, id := range q.SourceFields.Columns {
			for _, f := range input.SourceFields.Fields {
				if f.FieldID == id {
					r.SourceColumns = append(r.SourceColumns, f)
				}
			}
		}
	}
	byWell := map[PassportID][]OperatingInterval{}
	for _, i := range input.Intervals {
		byWell[i.WellID] = append(byWell[i.WellID], i)
	}
	for _, w := range input.Wells {
		row := OperatingRow{OperatingWell: w, State: "unknown", StateBasis: operatingBasis(nil, input.CanReadWork)}
		intervals := byWell[w.WellID]
		var basis *OperatingInterval
		if q.Mode == "period" {
			segments, e := OperatingSegments(*q.From, *q.To, intervals, input.CanReadWork)
			if e != nil {
				return r, e
			}
			d := operatingDurations()
			for _, s := range segments {
				d[s.State] += s.To.UnixMicro() - s.From.UnixMicro()
			}
			row.Period = operatingMetrics(q.To.UnixMicro()-q.From.UnixMicro(), d)
			if len(segments) > 0 {
				last := segments[len(segments)-1]
				row.State = last.State
				basis = last.Interval
			}
		} else {
			end := OperatingTime{q.AsOf.Add(time.Microsecond)}
			if _, e := OperatingSegments(*q.AsOf, end, intervals, input.CanReadWork); e != nil {
				return r, e
			}
			for _, i := range intervals {
				if i.Validity == "recorded" && !i.EffectiveFrom.After(q.AsOf.Time) && (i.EffectiveTo == nil || i.EffectiveTo.After(q.AsOf.Time)) {
					v := i
					basis = &v
					row.State = i.State
				}
			}
		}
		row.StateBasis = operatingBasis(basis, input.CanReadWork)
		include := true
		if q.SourceFields != nil {
			values := input.SourceFields.Values[w.WellID]
			include = sourceEvaluator.matches(values)
			row.SourceValues = map[string]OperatingSourceValue{}
			for _, id := range q.SourceFields.Columns {
				value, ok := values[id]
				if !ok {
					value = OperatingSourceValue{Value: json.RawMessage("null"), Status: "missing", Reason: "missing_value"}
				}
				row.SourceValues[id] = value
			}
		}
		for _, f := range q.Query.Filters {
			if f.Field != "state" {
				continue
			}
			stateMatch := false
			for _, raw := range f.Values {
				var s OperatingState
				_ = json.Unmarshal(raw, &s)
				if s == row.State {
					stateMatch = true
				}
			}
			include = include && stateMatch
		}
		if include {
			r.Items = append(r.Items, row)
		}
	}
	slices.SortStableFunc(r.Items, func(a, b OperatingRow) int {
		if q.SourceFields != nil {
			if c := sourceEvaluator.compare(input.SourceFields.Values[a.WellID], input.SourceFields.Values[b.WellID]); c != 0 {
				return c
			}
		}
		for _, s := range q.Query.Sort {
			c := 0
			switch s.Field {
			case "well_id":
				c = cmp.Compare(a.WellID, b.WellID)
			case "well_number":
				c = operatingNullableCompare(a.WellNumber, b.WellNumber, s.Direction)
			case "ngdu_name":
				c = operatingNullableCompare(operatingName(a.NGDU), operatingName(b.NGDU), s.Direction)
			case "department_name":
				c = operatingNullableCompare(operatingName(a.Department), operatingName(b.Department), s.Direction)
			case "state":
				c = cmp.Compare(slices.Index(OperatingStates, a.State), slices.Index(OperatingStates, b.State))
			}
			if c != 0 {
				if s.Direction == "desc" && s.Field != "well_number" && s.Field != "ngdu_name" && s.Field != "department_name" {
					c = -c
				}
				return c
			}
		}
		return 0
	})
	period := q.Mode == "period"
	r.Totals = operatingSummary(r.Items, period)
	type referenceKey struct {
		ID      OperatingReferenceID
		Present bool
	}
	groupRows := map[referenceKey][]OperatingRow{}
	refs := map[referenceKey]*OperatingReference{}
	for _, row := range r.Items {
		id := referenceKey{}
		if row.NGDU != nil {
			id = referenceKey{ID: row.NGDU.ID, Present: true}
		}
		groupRows[id] = append(groupRows[id], row)
		refs[id] = row.NGDU
	}
	keys := make([]referenceKey, 0, len(groupRows))
	for id := range groupRows {
		keys = append(keys, id)
	}
	slices.SortFunc(keys, func(a, b referenceKey) int {
		c := operatingNullableCompare(operatingName(refs[a]), operatingName(refs[b]), "asc")
		if c == 0 {
			return cmp.Compare(a.ID, b.ID)
		}
		return c
	})
	for _, id := range keys {
		rows := groupRows[id]
		g := OperatingGroup{NGDU: refs[id], Summary: operatingSummary(rows, period), Departments: []OperatingDepartmentGroup{}}
		departments := map[referenceKey][]OperatingRow{}
		drefs := map[referenceKey]*OperatingReference{}
		for _, row := range rows {
			d := referenceKey{}
			if row.Department != nil {
				d = referenceKey{ID: row.Department.ID, Present: true}
			}
			departments[d] = append(departments[d], row)
			drefs[d] = row.Department
		}
		ds := []referenceKey{}
		for d := range departments {
			ds = append(ds, d)
		}
		slices.SortFunc(ds, func(a, b referenceKey) int {
			c := operatingNullableCompare(operatingName(drefs[a]), operatingName(drefs[b]), "asc")
			if c == 0 {
				return cmp.Compare(a.ID, b.ID)
			}
			return c
		})
		for _, d := range ds {
			g.Departments = append(g.Departments, OperatingDepartmentGroup{Department: drefs[d], Summary: operatingSummary(departments[d], period)})
		}
		r.Groups = append(r.Groups, g)
	}
	return r, nil
}
func operatingName(r *OperatingReference) *string {
	if r == nil {
		return nil
	}
	return &r.Name
}
func operatingNullableCompare(a, b *string, direction string) int {
	if a == nil {
		if b == nil {
			return 0
		}
		return 1
	}
	if b == nil {
		return -1
	}
	v := strings.Compare(*a, *b)
	if direction == "desc" {
		v = -v
	}
	return v
}
