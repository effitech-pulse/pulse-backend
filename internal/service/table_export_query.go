package service

import (
	"bytes"
	"cmp"
	"encoding/json"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// Typed providers describe only their public query fields; no DTO reflection is used.
type exportQueryValue struct {
	value string
	kind  string
	valid bool
	end   string
}
type exportQueryRow[T any] struct {
	Value  T
	ID     int64
	Fields map[string]exportQueryValue
}

func exportText(v string) exportQueryValue {
	return exportQueryValue{value: v, kind: "text", valid: true}
}
func exportInteger(v int64) exportQueryValue {
	return exportQueryValue{value: strconv.FormatInt(v, 10), kind: "number", valid: true}
}
func exportNumber(v float64) exportQueryValue {
	return exportQueryValue{value: strconv.FormatFloat(v, 'f', -1, 64), kind: "number", valid: true}
}
func exportBoolean(v bool) exportQueryValue {
	return exportQueryValue{value: strconv.FormatBool(v), kind: "bool", valid: true}
}
func exportOptionalText(v *string) exportQueryValue {
	if v == nil {
		return exportQueryValue{}
	}
	return exportText(*v)
}
func exportFold(v string) string {
	const upper = "ABCDEFGHIJKLMNOPQRSTUVWXYZАБВГДЕЁЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯӘӨҮҖҢҺ"
	const lower = "abcdefghijklmnopqrstuvwxyzабвгдеёжзийклмнопрстуфхцчшщъыьэюяәөүҗңһ"
	runes := []rune(lower)
	return strings.Map(func(r rune) rune {
		for i, u := range []rune(upper) {
			if r == u {
				return runes[i]
			}
		}
		return r
	}, v)
}
func exportCompare(a, b exportQueryValue) int {
	if !a.valid {
		if !b.valid {
			return 0
		}
		return 1
	}
	if !b.valid {
		return -1
	}
	if a.kind == "time" {
		at, ae := time.Parse(time.RFC3339Nano, a.value)
		bt, be := time.Parse(time.RFC3339Nano, b.value)
		if ae == nil && be == nil {
			return at.Compare(bt)
		}
	}
	if a.kind == "number" {
		x, ok := new(big.Rat).SetString(a.value)
		y, ok2 := new(big.Rat).SetString(b.value)
		if ok && ok2 {
			return x.Cmp(y)
		}
	}
	if a.kind == "text" {
		return cmp.Compare(exportFold(a.value), exportFold(b.value))
	}
	return cmp.Compare(a.value, b.value)
}
func exportQueryArgument(raw json.RawMessage, kind string) exportQueryValue {
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return exportQueryValue{}
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = string(raw)
	}
	return exportQueryValue{value: text, kind: kind, valid: true}
}
func exportMatches(v exportQueryValue, f domain.TableFilter) bool {
	switch f.Op {
	case "contains":
		return v.valid && f.Value != nil && strings.Contains(exportFold(v.value), exportFold(*f.Value))
	case "in":
		for _, raw := range f.Values {
			a := exportQueryArgument(raw, v.kind)
			equal := false
			if a.valid && v.valid {
				if v.kind == "text" {
					equal = v.value == a.value
				} else {
					equal = exportCompare(v, a) == 0
				}
			}
			if !a.valid && !v.valid || equal {
				return true
			}
		}
		return false
	case "range", "overlap":
		if !v.valid {
			return false
		}
		if len(f.From) > 0 {
			a := v
			if f.Op == "overlap" {
				a.value = v.end
			}
			if exportCompare(a, exportQueryArgument(f.From, v.kind)) < 0 {
				return false
			}
		}
		if len(f.To) > 0 && exportCompare(v, exportQueryArgument(f.To, v.kind)) > 0 {
			return false
		}
		return true
	}
	return false
}
func filterExportRows[T any](rows []exportQueryRow[T], query domain.TableQuery, defaults []domain.TableSort, limit int) ([]T, error) {
	filtered := make([]exportQueryRow[T], 0, len(rows))
	for _, r := range rows {
		match := true
		for _, f := range query.Filters {
			v, ok := r.Fields[f.Field]
			if !ok || !exportMatches(v, f) {
				match = false
				break
			}
		}
		if match {
			filtered = append(filtered, r)
		}
	}
	if len(filtered) > limit {
		return nil, &domain.ExportLimitError{Reason: "rows"}
	}
	sorts := query.Sort
	if len(sorts) == 0 {
		sorts = defaults
	}
	sort.SliceStable(filtered, func(i, j int) bool {
		a, b := filtered[i], filtered[j]
		for _, s := range sorts {
			av, bv := a.Fields[s.Field], b.Fields[s.Field]
			c := exportCompare(av, bv)
			if c != 0 {
				if av.valid && bv.valid && s.Direction == "desc" {
					c = -c
				}
				return c < 0
			}
		}
		return a.ID < b.ID
	})
	out := make([]T, 0, len(filtered))
	for _, r := range filtered {
		out = append(out, r.Value)
	}
	return out, nil
}
