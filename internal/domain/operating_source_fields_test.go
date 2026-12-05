package domain

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestOperatingSourceFieldsFilterBeforeSummaryAndSort(t *testing.T) {
	now := OperatingTime{Time: time.Now()}
	q := OperatingQuery{Mode: "current", AsOf: &now, SourceFields: &OperatingSourceQuery{Columns: []string{"s:load"}, Presence: []string{"s"}, Query: TableQuery{Version: 1, Filters: []TableFilter{{Field: "s:load", Op: "range", From: json.RawMessage(`0`), To: json.RawMessage(`20`)}}, Sort: []TableSort{{Field: "s:load", Direction: "desc"}}}}}
	input := OperatingSnapshot{Wells: []OperatingWell{{WellID: 1}, {WellID: 2}, {WellID: 3}}, SourceFields: OperatingSourceSnapshot{Fields: []OperatingSourceColumn{{FieldID: "s:load", SourceID: "s", Name: "Нагрузка", Type: "number", Unit: "%", ColumnEnabled: true, FilterEnabled: true, SortEnabled: true, Operators: []string{"range", "in", "is_null"}}}, Values: map[PassportID]map[string]OperatingSourceValue{1: {"s:load": {Value: json.RawMessage(`0`), Status: "present"}}, 2: {"s:load": {Value: json.RawMessage(`15`), Status: "present"}}, 3: {"s:load": {Value: json.RawMessage(`null`), Status: "missing"}}}}}
	report, e := CalculateOperatingReport(q, input)
	if e != nil {
		t.Fatal(e)
	}
	if len(report.Items) != 2 || report.Items[0].WellID != 2 || report.Items[1].WellID != 1 || report.Totals.WellCount != 2 || string(report.Items[1].SourceValues["s:load"].Value) != "0" {
		t.Fatalf("%+v", report)
	}
	input.SourceFields.Fields[0].SortEnabled = false
	if _, e = CalculateOperatingReport(q, input); e == nil {
		t.Fatal("disabled sort accepted")
	}
}
func TestOperatingSourceFieldsRejectWrongTypesAndFlags(t *testing.T) {
	fields := []OperatingSourceColumn{{FieldID: "s:x", SourceID: "s", Type: "number", ColumnEnabled: true, FilterEnabled: true, Operators: []string{"in", "range", "is_null"}}}
	for _, f := range []TableFilter{{Field: "s:x", Op: "in", Values: []json.RawMessage{json.RawMessage(`"0"`)}}, {Field: "s:x", Op: "contains", Value: func() *string { s := "a"; return &s }()}, {Field: "unknown", Op: "is_null"}} {
		q := OperatingSourceQuery{Columns: []string{"s:x"}, Query: TableQuery{Version: 1, Filters: []TableFilter{f}}}
		if e := ValidateOperatingSourceQuery(q, fields); e == nil {
			t.Fatalf("accepted %+v", f)
		}
	}
}

func TestOperatingSourceStrictNumberThreshold(t *testing.T) {
	fields := []OperatingSourceColumn{{FieldID: "s:n", SourceID: "s", Type: "number", FilterEnabled: true, Operators: []string{"gt", "lt"}}}
	q := OperatingSourceQuery{Query: TableQuery{Version: 1, Filters: []TableFilter{{Field: "s:n", Op: "gt", Values: []json.RawMessage{json.RawMessage(`15`)}}}}}
	if e := ValidateOperatingSourceQuery(q, fields); e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		value string
		want  bool
	}{{`15`, false}, {`15.1`, true}, {`0`, false}} {
		if got := operatingSourceMatches(q, fields, map[string]OperatingSourceValue{"s:n": {Value: json.RawMessage(tc.value), Status: "present"}}); got != tc.want {
			t.Fatalf("%s got %t", tc.value, got)
		}
	}
}

func TestSourceContainsLengthCountsCharacters(t *testing.T) {
	field := OperatingSourceColumn{FieldID: "s:label", Type: "string", FilterEnabled: true, Operators: []string{"contains"}}
	for _, size := range []int{0, 500, 501} {
		text := strings.Repeat("я", size)
		query := OperatingSourceQuery{Query: TableQuery{Version: 1, Filters: []TableFilter{{Field: field.FieldID, Op: "contains", Value: &text}}}}
		err := ValidateOperatingSourceQuery(query, []OperatingSourceColumn{field})
		if (err == nil) != (size == 500) {
			t.Fatalf("contains length %d, error=%v", size, err)
		}
	}
}
