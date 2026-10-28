package service

import (
	"encoding/json"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestExportMemoryQueryExactInt64FoldNullsAndStableOrder(t *testing.T) {
	rows := []exportQueryRow[string]{
		{Value: "null", ID: 3, Fields: map[string]exportQueryValue{"name": {}, "id": exportInteger(9223372036854775807)}},
		{Value: "upper", ID: 2, Fields: map[string]exportQueryValue{"name": exportText("ӘӨҮҖҢҺ"), "id": exportInteger(9007199254740993)}},
		{Value: "lower", ID: 1, Fields: map[string]exportQueryValue{"name": exportText("әөүҗңһ"), "id": exportInteger(9007199254740992)}},
	}
	value := "әөүҗңһ"
	query := domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "name", Op: "contains", Value: &value}}, Sort: []domain.TableSort{{Field: "name", Direction: "desc"}}}
	out, e := filterExportRows(rows, query, nil, 10)
	if e != nil || len(out) != 2 || out[0] != "lower" || out[1] != "upper" {
		t.Fatalf("fold/order %+v %v", out, e)
	}
	query.Filters = []domain.TableFilter{{Field: "id", Op: "range", From: json.RawMessage(`"9007199254740993"`), To: json.RawMessage(`"9223372036854775807"`)}}
	out, e = filterExportRows(rows, query, nil, 10)
	if e != nil || len(out) != 2 || out[0] != "upper" || out[1] != "null" {
		t.Fatalf("exact integer/nulls last %+v %v", out, e)
	}
	_, e = filterExportRows(rows, domain.TableQuery{Version: 1}, nil, 2)
	if e == nil {
		t.Fatal("silently truncated complete report")
	}
}

func TestExportMemoryQueryTimeFractionsAndOffsets(t *testing.T) {
	rows := []exportQueryRow[string]{{Value: "fraction", ID: 1, Fields: map[string]exportQueryValue{"stamp": exportTimeValue("2026-10-01T00:00:00.1Z")}}, {Value: "whole", ID: 2, Fields: map[string]exportQueryValue{"stamp": exportTimeValue("2026-10-01T03:00:00+03:00")}}}
	out, e := filterExportRows(rows, domain.TableQuery{Version: 1, Sort: []domain.TableSort{{Field: "stamp", Direction: "asc"}}}, nil, 10)
	if e != nil || len(out) != 2 || out[0] != "whole" {
		t.Fatalf("instant order: %v %v", out, e)
	}
}

func TestExportMemoryInTextIsExactWhileContainsAndSortFold(t *testing.T) {
	rows := []exportQueryRow[string]{{Value: "exact", ID: 1, Fields: map[string]exportQueryValue{"owner": exportText("Иванов")}}, {Value: "different-case", ID: 2, Fields: map[string]exportQueryValue{"owner": exportText("иванов")}}}
	query := domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "owner", Op: "in", Values: []json.RawMessage{json.RawMessage(`"Иванов"`)}}}}
	out, e := filterExportRows(rows, query, nil, 10)
	if e != nil || len(out) != 1 || out[0] != "exact" {
		t.Fatalf("text IN equality: %v %v", out, e)
	}
}
