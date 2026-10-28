package spreadsheet

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

var _ interface {
	EncodeTableExport(context.Context, domain.ExportDocument, domain.ExportFormat) (domain.TableExportFile, error)
} = TableExportEncoder{}

func exportTestText(value string) domain.ExportCell    { return domain.ExportCell{Text: &value} }
func exportTestNumber(value float64) domain.ExportCell { return domain.ExportCell{Number: &value} }
func exportTestBool(value bool) domain.ExportCell      { return domain.ExportCell{Boolean: &value} }
func exportTestDocument() domain.ExportDocument {
	return domain.ExportDocument{
		Columns: []domain.ExportColumn{{Key: "id", Header: "ID Pulse", Kind: "int64"}, {Key: "text", Header: "Описание", Kind: "text"}, {Key: "value", Header: "Значение", Kind: "number"}, {Key: "active", Header: "Активна", Kind: "boolean"}},
		Rows: []domain.ExportRow{
			{exportTestText("9223372036854775807"), exportTestText("=SUM(1;2)\n\"Текст\""), exportTestNumber(0), exportTestBool(false)},
			{exportTestText("2"), exportTestText("  @formula"), exportTestNumber(-1.25), {}},
		},
		Metadata: domain.ExportMetadata{ReportKey: "test", View: "default", SchemaVersion: 1, GeneratedAt: time.Date(2026, 10, 28, 12, 0, 0, 0, time.UTC), Query: domain.TableQuery{Version: 1}},
	}
}

func TestTableExportXLSXPreservesTypedCellsAndExactID(t *testing.T) {
	doc := exportTestDocument()
	file, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), doc, "xlsx")
	if err != nil {
		t.Fatal(err)
	}
	book, err := excelize.OpenReader(bytes.NewReader(file.Body))
	if err != nil {
		t.Fatal(err)
	}
	defer book.Close()
	if got := book.GetSheetList(); len(got) != 2 || got[0] != "Данные" || got[1] != "Параметры" {
		t.Fatal(got)
	}
	for cell, want := range map[string]string{"A2": "9223372036854775807", "B2": "=SUM(1;2)\n\"Текст\"", "C2": "0", "D2": "Нет", "C3": "-1.25", "D3": ""} {
		got, e := book.GetCellValue("Данные", cell)
		if e != nil || got != want {
			t.Fatalf("%s=%q want %q err=%v", cell, got, want, e)
		}
	}
	if typ, _ := book.GetCellType("Данные", "A2"); typ != excelize.CellTypeSharedString && typ != excelize.CellTypeInlineString {
		t.Fatalf("ID type %v", typ)
	}
	if formula, _ := book.GetCellFormula("Данные", "B2"); formula != "" {
		t.Fatal("formula created", formula)
	}
}

func TestTableExportCSVUsesExcelProfileAndEscapesTextOnly(t *testing.T) {
	file, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), exportTestDocument(), "csv")
	if err != nil {
		t.Fatal(err)
	}
	data := file.Body
	if !bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) || !bytes.Contains(data, []byte("\r\n")) {
		t.Fatal("missing BOM/CRLF")
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(data), "\uFEFF")))
	r.Comma = ';'
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || len(rows[0]) != 4 || rows[1][0] != "9223372036854775807" || rows[1][1] != "'=SUM(1;2)\n\"Текст\"" || rows[1][2] != "0" || rows[1][3] != "Нет" || rows[2][1] != "'  @formula" || rows[2][2] != "-1,25" || rows[2][3] != "" {
		t.Fatalf("%#v", rows)
	}
}

func TestTableExportCSVPreservesSignedInt64DecimalString(t *testing.T) {
	doc := exportTestDocument()
	doc.Rows[0][0] = exportTestText("-9223372036854775808")
	file, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), doc, "csv")
	if err != nil {
		t.Fatal(err)
	}
	r := csv.NewReader(strings.NewReader(strings.TrimPrefix(string(file.Body), "\uFEFF")))
	r.Comma = ';'
	rows, err := r.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if rows[1][0] != "-9223372036854775808" {
		t.Fatalf("signed int64 changed: %q", rows[1][0])
	}
}

func TestTableExportXLSXRecordsSeparateSourceCaptureTimes(t *testing.T) {
	doc := exportTestDocument()
	ml := time.Date(2026, 10, 28, 11, 59, 57, 0, time.UTC)
	pg := ml.Add(time.Second)
	doc.Metadata.MLCapturedAt, doc.Metadata.PGCapturedAt = &ml, &pg
	file, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), doc, "xlsx")
	if err != nil {
		t.Fatal(err)
	}
	book, err := excelize.OpenReader(bytes.NewReader(file.Body))
	if err != nil {
		t.Fatal(err)
	}
	defer book.Close()
	rows, err := book.GetRows("Параметры")
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	for _, row := range rows {
		if len(row) == 2 {
			values[row[0]] = row[1]
		}
	}
	if values["Снимок ML получен"] != ml.Format(time.RFC3339Nano) || values["Снимок реестра получен"] != pg.Format(time.RFC3339Nano) {
		t.Fatalf("source capture times missing: %#v", values)
	}
}

func TestTableExportRejectsMalformedRowsAndOversizedCells(t *testing.T) {
	for _, mutate := range []func(*domain.ExportDocument){
		func(d *domain.ExportDocument) { d.Rows[0] = d.Rows[0][:3] },
		func(d *domain.ExportDocument) { d.Rows[0][0] = exportTestNumber(1) },
		func(d *domain.ExportDocument) { d.Rows[0][1] = exportTestBool(true) },
		func(d *domain.ExportDocument) { d.Rows[0][2] = exportTestNumber(math.NaN()) },
		func(d *domain.ExportDocument) { d.Rows[0][2] = exportTestNumber(math.Inf(1)) },
		func(d *domain.ExportDocument) { d.Rows[0][1] = exportTestText(strings.Repeat("😀", 16384)) },
	} {
		doc := exportTestDocument()
		mutate(&doc)
		if _, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), doc, "xlsx"); err == nil {
			t.Fatal("invalid document accepted")
		}
	}
}

func TestTableExportEmptyHasNoDownloadPayload(t *testing.T) {
	doc := exportTestDocument()
	doc.Rows = nil
	file, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), doc, "csv")
	if err != nil || !file.Empty || len(file.Body) != 0 {
		t.Fatalf("%+v %v", file, err)
	}
}

func BenchmarkTableExportRepresentative(b *testing.B) {
	doc := exportTestDocument()
	doc.Columns = make([]domain.ExportColumn, 20)
	for i := range doc.Columns {
		kind := domain.ExportKind("text")
		if i%2 == 1 {
			kind = "number"
		}
		doc.Columns[i] = domain.ExportColumn{Key: fmt.Sprintf("c%d", i), Header: fmt.Sprintf("Параметр %d", i), Kind: kind}
	}
	doc.Rows = make([]domain.ExportRow, domain.MaxTableExportRows)
	for i := range doc.Rows {
		row := make(domain.ExportRow, 20)
		for j := range row {
			if j%2 == 0 {
				row[j] = exportTestText(fmt.Sprintf("Скважина %d, параметр %d", i, j))
			} else {
				row[j] = exportTestNumber(float64(i*j) / 100)
			}
		}
		doc.Rows[i] = row
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		file, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), doc, "xlsx")
		if err != nil {
			b.Fatal(err)
		}
		b.ReportMetric(float64(len(file.Body)), "file-bytes")
	}
}

func TestTableExportHonorsCancellationAndRowLimit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := (TableExportEncoder{}).EncodeTableExport(ctx, exportTestDocument(), "csv"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	doc := exportTestDocument()
	doc.Rows = make([]domain.ExportRow, domain.MaxTableExportRows+1)
	if _, err := (TableExportEncoder{}).EncodeTableExport(context.Background(), doc, "csv"); err == nil {
		t.Fatal("row limit ignored")
	}
}
