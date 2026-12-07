package spreadsheet

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestOperatingExportIncludesSourceColumnsUnitsAndZero(t *testing.T) {
	report := domain.OperatingReport{SourceColumns: []domain.OperatingSourceColumn{{FieldID: "s:n", SourceID: "s", Name: "Нагрузка", Type: "number", Unit: "%"}}, Items: []domain.OperatingRow{{OperatingWell: domain.OperatingWell{WellID: 2}, SourceValues: map[string]domain.OperatingSourceValue{"s:n": {Value: json.RawMessage(`0`), Status: "present"}}}}}
	var b bytes.Buffer
	if e := (OperatingReportEncoder{}).EncodeOperatingReport(context.Background(), &b, domain.OperatingReportExport{Report: report}); e != nil {
		t.Fatal(e)
	}
	f, e := excelize.OpenReader(bytes.NewReader(b.Bytes()))
	if e != nil {
		t.Fatal(e)
	}
	defer f.Close()
	rows, e := f.GetRows("Скважины")
	if e != nil {
		t.Fatal(e)
	}
	found := false
	for col, v := range rows[0] {
		if v == "Нагрузка [s] (%)" {
			found = true
			if rows[1][col] != "0" {
				t.Fatalf("value=%q", rows[1][col])
			}
		}
	}
	if !found {
		t.Fatalf("headers %+v", rows[0])
	}
}
