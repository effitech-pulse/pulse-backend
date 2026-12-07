package spreadsheet

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestOperatingXLSXLiteralIDsAndRedaction(t *testing.T) {
	number := "=HYPERLINK(\"https://invalid\")"
	report := domain.OperatingReport{SchemaVersion: domain.OperatingSchemaVersion, ViewID: "sha256:fixture", Basis: domain.OperatingBasis, Items: []domain.OperatingRow{{OperatingWell: domain.OperatingWell{WellID: 9223372036854775807, WellNumber: &number}, State: "unknown", StateBasis: domain.OperatingStateBasis{Kind: "gap", WorkRefRedacted: true}}}}
	var b bytes.Buffer
	e := (OperatingReportEncoder{}).EncodeOperatingReport(context.Background(), &b, domain.OperatingReportExport{Report: report})
	if e != nil {
		t.Fatal(e)
	}
	book, e := excelize.OpenReader(bytes.NewReader(b.Bytes()))
	if e != nil {
		t.Fatal(e)
	}
	defer book.Close()
	id, _ := book.GetCellValue("Скважины", "A2")
	if id != "9223372036854775807" {
		t.Fatal(id)
	}
	value, _ := book.GetCellValue("Скважины", "B2")
	if value != number {
		t.Fatal(value)
	}
	z, e := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	if e != nil {
		t.Fatal(e)
	}
	for _, f := range z.File {
		r, _ := f.Open()
		raw, _ := io.ReadAll(r)
		r.Close()
		if strings.Contains(string(raw), "<f>") || strings.Contains(f.Name, "externalLinks") {
			t.Fatal("active Excel content", f.Name)
		}
	}
}
