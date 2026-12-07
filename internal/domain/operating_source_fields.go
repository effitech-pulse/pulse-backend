package domain

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// OperatingSourceQuery — расширение текущего WO-R1 с условиями до пагинации.
type OperatingSourceQuery struct {
	Columns  []string   `json:"columns"`
	Presence []string   `json:"presence"`
	Query    TableQuery `json:"query"`
}
type OperatingSourceColumn struct {
	FieldID       string   `json:"field_id"`
	SourceID      string   `json:"source_id"`
	SourceName    string   `json:"source_name"`
	Key           string   `json:"key"`
	Entity        string   `json:"entity"`
	Binding       string   `json:"binding"`
	EntityKey     string   `json:"entity_key"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	Unit          string   `json:"unit"`
	Purpose       string   `json:"purpose"`
	ColumnEnabled bool     `json:"column_enabled"`
	FilterEnabled bool     `json:"filter_enabled"`
	SortEnabled   bool     `json:"sort_enabled"`
	Operators     []string `json:"operators"`
	Revision      int      `json:"revision"`
}
type OperatingSourceValue struct {
	Value      json.RawMessage `json:"value"`
	Status     string          `json:"status"`
	Reason     string          `json:"reason,omitempty"`
	ObservedAt *OperatingTime  `json:"observed_at,omitempty"`
	ValidFrom  *OperatingTime  `json:"valid_from,omitempty"`
	ValidTo    *OperatingTime  `json:"valid_to,omitempty"`
}
type OperatingSourceSnapshot struct {
	Fields []OperatingSourceColumn
	Values map[PassportID]map[string]OperatingSourceValue
}

func NormalizeOperatingSourceQuery(q *OperatingSourceQuery) error {
	if q == nil {
		return nil
	}
	if len(q.Columns) > 50 || len(q.Presence) > 20 || len(q.Query.Filters) > 50 || len(q.Query.Sort) > 10 {
		return OperatingError(Invalid, "validation_error")
	}
	for _, ids := range [][]string{q.Columns, q.Presence} {
		seen := map[string]bool{}
		for _, id := range ids {
			if id == "" || len(id) > 400 || seen[id] {
				return OperatingError(Invalid, "validation_error")
			}
			seen[id] = true
		}
	}
	if q.Query.Version == 0 {
		q.Query.Version = 1
	}
	if q.Query.Version != 1 {
		return OperatingError(Invalid, "validation_error")
	}
	return nil
}
func operatingSourceScalar(raw json.RawMessage, typ string) (any, bool) {
	if len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return nil, false
	}
	switch typ {
	case "number":
		var n float64
		if json.Unmarshal(raw, &n) != nil || math.IsNaN(n) || math.IsInf(n, 0) {
			return nil, false
		}
		return n, true
	case "string":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, false
		}
		return s, true
	case "boolean":
		var b bool
		if json.Unmarshal(raw, &b) != nil {
			return nil, false
		}
		return b, true
	case "datetime":
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return nil, false
		}
		v, e := time.Parse(time.RFC3339Nano, s)
		return v, e == nil
	}
	return nil, false
}
func ValidateOperatingSourceQuery(q OperatingSourceQuery, fields []OperatingSourceColumn) error {
	bad := func() error { return OperatingError(Invalid, "source_field_not_allowed") }
	byID := map[string]OperatingSourceColumn{}
	sources := map[string]bool{}
	for _, f := range fields {
		byID[f.FieldID] = f
		if f.ColumnEnabled || f.FilterEnabled {
			sources[f.SourceID] = true
		}
	}
	for _, id := range q.Columns {
		f, ok := byID[id]
		if !ok || !f.ColumnEnabled {
			return bad()
		}
	}
	for _, id := range q.Presence {
		if !sources[id] {
			return bad()
		}
	}
	for _, filter := range q.Query.Filters {
		f, ok := byID[filter.Field]
		if !ok || !f.FilterEnabled || !slices.Contains(f.Operators, filter.Op) {
			return bad()
		}
		switch filter.Op {
		case "is_null", "is_not_null":
			if filter.Value != nil || len(filter.Values) > 0 || len(filter.From) > 0 || len(filter.To) > 0 {
				return bad()
			}
		case "gt", "lt":
			if f.Type != "number" || filter.Value != nil || len(filter.From) > 0 || len(filter.To) > 0 || len(filter.Values) != 1 {
				return bad()
			}
			if _, ok := operatingSourceScalar(filter.Values[0], f.Type); !ok {
				return bad()
			}
		case "in":
			if filter.Value != nil || len(filter.From) > 0 || len(filter.To) > 0 || len(filter.Values) < 1 || len(filter.Values) > 100 {
				return bad()
			}
			for _, v := range filter.Values {
				if _, ok := operatingSourceScalar(v, f.Type); !ok {
					return bad()
				}
			}
		case "range":
			if f.Type != "number" && f.Type != "datetime" || filter.Value != nil || len(filter.Values) > 0 || len(filter.From) == 0 && len(filter.To) == 0 {
				return bad()
			}
			for _, v := range []json.RawMessage{filter.From, filter.To} {
				if len(v) > 0 {
					if _, ok := operatingSourceScalar(v, f.Type); !ok {
						return bad()
					}
				}
			}
			if len(filter.From) > 0 && len(filter.To) > 0 && operatingSourceCompareRaw(filter.From, filter.To, f.Type) > 0 {
				return bad()
			}
		case "contains":
			if f.Type != "string" || filter.Value == nil || len(*filter.Value) == 0 || utf8.RuneCountInString(*filter.Value) > 500 || len(filter.Values) > 0 || len(filter.From) > 0 || len(filter.To) > 0 {
				return bad()
			}
		default:
			return bad()
		}
	}
	seen := map[string]bool{}
	for _, sort := range q.Query.Sort {
		f, ok := byID[sort.Field]
		if !ok || !f.SortEnabled || seen[sort.Field] || (sort.Direction != "asc" && sort.Direction != "desc") {
			return bad()
		}
		seen[sort.Field] = true
	}
	return nil
}
func operatingSourceCompareRaw(a, b json.RawMessage, typ string) int {
	av, aok := operatingSourceScalar(a, typ)
	bv, bok := operatingSourceScalar(b, typ)
	if !aok {
		if !bok {
			return 0
		}
		return 1
	}
	if !bok {
		return -1
	}
	switch v := av.(type) {
	case float64:
		return cmp.Compare(v, bv.(float64))
	case string:
		return strings.Compare(v, bv.(string))
	case bool:
		if v == bv.(bool) {
			return 0
		}
		if v {
			return 1
		}
		return -1
	case time.Time:
		return v.Compare(bv.(time.Time))
	}
	return 0
}
func operatingSourcePresent(v OperatingSourceValue) bool {
	return v.Status == "present" && len(v.Value) > 0 && !bytes.Equal(bytes.TrimSpace(v.Value), []byte("null"))
}

type operatingSourceEvaluator struct {
	query  OperatingSourceQuery
	fields map[string]OperatingSourceColumn
}

func newOperatingSourceEvaluator(q OperatingSourceQuery, fields []OperatingSourceColumn) operatingSourceEvaluator {
	evaluator := operatingSourceEvaluator{query: q, fields: make(map[string]OperatingSourceColumn, len(fields))}
	for _, field := range fields {
		evaluator.fields[field.FieldID] = field
	}
	return evaluator
}

func operatingSourceMatches(q OperatingSourceQuery, fields []OperatingSourceColumn, values map[string]OperatingSourceValue) bool {
	return newOperatingSourceEvaluator(q, fields).matches(values)
}

func (e operatingSourceEvaluator) matches(values map[string]OperatingSourceValue) bool {
	q, byID := e.query, e.fields

	for _, source := range q.Presence {
		present := false
		for id, v := range values {
			f := byID[id]
			if f.SourceID == source && (f.ColumnEnabled || f.FilterEnabled) && operatingSourcePresent(v) {
				present = true
				break
			}
		}
		if !present {
			return false
		}
	}
	for _, filter := range q.Query.Filters {
		v := values[filter.Field]
		present := operatingSourcePresent(v)
		f := byID[filter.Field]
		switch filter.Op {
		case "is_null":
			if present {
				return false
			}
		case "is_not_null":
			if !present {
				return false
			}
		case "in":
			if !present {
				return false
			}
			match := false
			for _, raw := range filter.Values {
				if operatingSourceCompareRaw(v.Value, raw, f.Type) == 0 {
					match = true
				}
			}
			if !match {
				return false
			}
		case "gt", "lt":
			if !present {
				return false
			}
			c := operatingSourceCompareRaw(v.Value, filter.Values[0], f.Type)
			if filter.Op == "gt" && c <= 0 || filter.Op == "lt" && c >= 0 {
				return false
			}
		case "range":
			if !present || len(filter.From) > 0 && operatingSourceCompareRaw(v.Value, filter.From, f.Type) < 0 || len(filter.To) > 0 && operatingSourceCompareRaw(v.Value, filter.To, f.Type) > 0 {
				return false
			}
		case "contains":
			if !present {
				return false
			}
			scalar, ok := operatingSourceScalar(v.Value, "string")
			if !ok || !strings.Contains(strings.ToLower(scalar.(string)), strings.ToLower(*filter.Value)) {
				return false
			}
		}
	}
	return true
}
func (e operatingSourceEvaluator) compare(a, b map[string]OperatingSourceValue) int {
	q, byID := e.query, e.fields

	for _, sort := range q.Query.Sort {
		av, bv := a[sort.Field], b[sort.Field]
		ap, bp := operatingSourcePresent(av), operatingSourcePresent(bv)
		if !ap && !bp {
			continue
		}
		if !ap {
			return 1
		}
		if !bp {
			return -1
		}
		c := operatingSourceCompareRaw(av.Value, bv.Value, byID[sort.Field].Type)
		if sort.Direction == "desc" {
			c = -c
		}
		if c != 0 {
			return c
		}
	}
	return 0
}
