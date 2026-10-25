package spreadsheet

import (
	"bytes"
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestWorkWorkbookModesAndRoundtrip(t *testing.T) {
	var buf bytes.Buffer
	id := domain.PassportID(9007199254740993)
	if e := (WorkCodec{}).Encode(context.Background(), &buf, domain.WorkExport{Template: true, Mode: "archive_facts", Wells: []domain.PassportView{{WellID: id, WellRevision: 1}}}); e != nil {
		t.Fatal(e)
	}
	w, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(buf.Bytes()))
	if e != nil {
		t.Fatal(e)
	}
	if len(w.ChangeSet.Rows) != 1 || w.ChangeSet.Rows[0].WellID != id || w.ChangeSet.Rows[0].SourceRecordKey == "" {
		t.Fatalf("template scalar loss %+v", w)
	}
}

func workTestExport(t *testing.T, mode string, records []domain.WorkRecord) []byte {
	t.Helper()
	var b bytes.Buffer
	in := domain.WorkExport{Mode: mode, Records: records, Wells: []domain.PassportView{{WellID: 1, WellRevision: 1}}, ExportedAt: time.Date(2026, 10, 26, 0, 0, 0, 0, time.UTC)}
	if e := (WorkCodec{}).Encode(context.Background(), &b, in); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func workTestEdit(t *testing.T, raw []byte, edit func(*excelize.File)) []byte {
	t.Helper()
	book, e := excelize.OpenReader(bytes.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	defer book.Close()
	edit(book)
	var b bytes.Buffer
	if e = book.Write(&b); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func workTestRecord() domain.WorkRecord {
	zero := domain.PassportDecimal("0")
	return domain.WorkRecord{ID: 9007199254740993, WellID: 1, Revision: 2, State: "recorded", SourceNamespace: "archive", SourceRecordKey: "001", Origin: "work_record", Effect: "none", WorkContent: domain.WorkContent{Kind: "repair", Description: "=literal", DurationHours: &zero}}
}
func TestWorkExportRedactedRoundtrip(t *testing.T) {
	record := workTestRecord()
	record.EquipmentRedacted = true
	raw := workTestExport(t, "archive_facts", []domain.WorkRecord{record})
	w, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	m := w.ChangeSet.Rows[0]
	if m.WorkID == nil || *m.WorkID != record.ID || m.DurationHours.Value != "0" || m.Equipment != nil || m.Description.Value != "=literal" || m.Reason != "" {
		t.Fatalf("roundtrip %+v", m)
	}
	if _, e = (WorkCodec{}).Decode(context.Background(), bytes.NewReader(workTestExport(t, "history", nil))); e == nil {
		t.Fatal("history import accepted")
	}
}
func TestWorkWorkbookModesAndLimits(t *testing.T) {
	raw := workTestExport(t, "archive_facts", []domain.WorkRecord{workTestRecord()})
	for name, edit := range map[string]func(*excelize.File){"numeric id": func(b *excelize.File) { _ = b.SetCellInt("works", "C2", 9007199254740993) }, "reserved namespace": func(b *excelize.File) {
		_ = b.SetCellStr("works", "B2", "create")
		_ = b.SetCellStr("works", "C2", "")
		_ = b.SetCellStr("works", "D2", "")
		_ = b.SetCellStr("works", "G2", "passport:1")
	}, "unknown reason column": func(b *excelize.File) { _ = b.SetCellStr("works", "Y1", "reason") }, "void": func(b *excelize.File) { _ = b.SetCellStr("works", "B2", "void") }, "archive replacements": func(b *excelize.File) { _ = b.SetCellStr("replacements", "A2", "x") }, "wrong date": func(b *excelize.File) { _ = b.SetCellStr("works", "J2", "26.10.2026") }, "scientific decimal": func(b *excelize.File) { _ = b.SetCellStr("works", "L2", "1e3") }, "mixed mode": func(b *excelize.File) { _ = b.SetCellStr("meta", "B3", "apply_replacements") }} {
		t.Run(name, func(t *testing.T) {
			_, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(workTestEdit(t, raw, edit)))
			if e == nil {
				t.Fatal("invalid workbook accepted")
			}
		})
	}
	records := []domain.WorkRecord{}
	for i := 0; i < 301; i++ {
		r := workTestRecord()
		r.ID = domain.PassportID(i + 1)
		r.SourceRecordKey = fmt.Sprint(i)
		records = append(records, r)
	}
	_, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(workTestExport(t, "archive_facts", records)))
	if e == nil {
		t.Fatal("301 rows accepted")
	}
	_, e = (WorkCodec{}).Decode(context.Background(), bytes.NewReader(workTestExport(t, "archive_facts", records[:300])))
	if e != nil {
		t.Fatal("300 archive rows rejected", e)
	}
}
func TestWorkWorkbookCorrectionReasonAndClearFields(t *testing.T) {
	raw := workTestExport(t, "archive_facts", []domain.WorkRecord{workTestRecord()})
	raw = workTestEdit(t, raw, func(b *excelize.File) {
		_ = b.SetCellStr("meta", "B5", "  Общая причина  ")
		_ = b.SetCellStr("works", "W2", "performer;old_model")
		_ = b.SetCellStr("works", "Q2", "pump")
	})
	w, e := (WorkCodec{}).Decode(context.Background(), bytes.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	m := w.ChangeSet.Rows[0]
	if m.Reason != "Общая причина" || !m.Performer.Null || m.Equipment == nil || !m.Equipment.OldModel.Null {
		t.Fatalf("patch loss %+v", m)
	}
}
