package integration

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func workBookEdit(t *testing.T, raw []byte, edit func(*excelize.File)) []byte {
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
func workService(t *testing.T, r service.WorkRecordStore) *service.WorkRecords {
	t.Helper()
	s, e := service.NewWorkRecords(r, spreadsheet.WorkCodec{}, service.WorkOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	return s
}
func workExportBook(t *testing.T, s *service.WorkRecords, ctx context.Context) []byte {
	t.Helper()
	var b bytes.Buffer
	if e := s.WriteWorkbook(ctx, domain.WorkExportRequest{WellIDs: []domain.PassportID{1}, Mode: "archive_facts"}, false, &b); e != nil {
		t.Fatal(e)
	}
	return b.Bytes()
}
func TestWorkWorkbookCorrectionReasonAtomicity(t *testing.T) {
	p, r, ctx := workFixture(t)
	s := workService(t, r)
	for i := 1; i <= 3; i++ {
		m := workFact()
		m.SourceRecordKey = fmt.Sprint(i)
		workCommit(t, r, ctx, workPrepare(t, r, ctx, m))
	}
	raw := workExportBook(t, s, ctx)
	for _, absent := range []bool{false, true} {
		candidate := raw
		if absent {
			candidate = workBookEdit(t, raw, func(b *excelize.File) { _ = b.SetCellStr("meta", "A5", ""); _ = b.SetCellStr("meta", "B5", "") })
		}
		v, e := s.Import(ctx, bytes.NewReader(candidate))
		if e != nil {
			t.Fatal(e)
		}
		if v.UnchangedCount != 3 || v.ChangedCount != 0 {
			t.Fatal(v)
		}
		workCommit(t, r, ctx, v)
	}
	changed := workBookEdit(t, raw, func(b *excelize.File) {
		_ = b.SetCellStr("works", "M2", "Изменение1")
		_ = b.SetCellStr("works", "M3", "Изменение2")
	})
	v, e := s.Import(ctx, bytes.NewReader(changed))
	if e != nil {
		t.Fatal(e)
	}
	errors := 0
	for _, i := range v.Issues {
		if i.Code == "reason_required" {
			errors++
			if i.Field == nil || *i.Field != "meta.correction_reason" {
				t.Fatal(i)
			}
		}
	}
	if errors != 2 {
		t.Fatalf("missing material row reasons %+v", v)
	}
	_, e = r.CommitWork(ctx, equipmentPolicy, domain.WorkCommitRequest{PreviewID: v.ID, Digest: v.Digest, AcknowledgeWarnings: true, IdempotencyKey: "00000000-0000-0000-0000-000000000001"}, "2026-10-26")
	equipmentKind(t, e, domain.Invalid)
	if equipmentCount(t, p, "work_record_event") != 3 {
		t.Fatal("partial import")
	}
	if e = s.CancelPreview(ctx, v.ID); e != nil {
		t.Fatal(e)
	}
	corrected := workBookEdit(t, changed, func(b *excelize.File) { _ = b.SetCellStr("meta", "B5", "  Общая причина  ") })
	v, e = s.Import(ctx, bytes.NewReader(corrected))
	if e != nil {
		t.Fatal(e)
	}
	if v.ChangedCount != 2 || v.UnchangedCount != 1 {
		t.Fatal(v)
	}
	for _, row := range v.Commands.Rows {
		if row.Reason != "Общая причина" {
			t.Fatal(row)
		}
	}
	workCommit(t, r, ctx, v)
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM work_record_event WHERE action='correct' AND payload->>'reason'='Общая причина'`).Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
	if equipmentCount(t, p, "work_record_event") != 5 {
		t.Fatal("no-op created event")
	}
	// Another identity or scope conflict prevents all rows, without silent deletion.
	forged := workBookEdit(t, raw, func(b *excelize.File) { _ = b.SetCellStr("works", "H2", "forged") })
	_, e = s.Import(ctx, bytes.NewReader(forged))
	equipmentKind(t, e, domain.Duplicate)
}
func TestWorkWorkbookVoidedExactNoop(t *testing.T) {
	p, r, ctx := workFixture(t)
	receipt := workCommit(t, r, ctx, workPrepare(t, r, ctx, workApply(t, r, ctx)))
	w := receipt.Rows[0].Work
	m := workFact()
	m.Action = "void"
	m.WorkID = &w.ID
	m.ExpectedRevision = 1
	m.Reason = "Ошибка"
	workCommit(t, r, ctx, workPrepare(t, r, ctx, m))
	s := workService(t, r)
	if _, e := p.Exec(ctx, `DELETE FROM auth_role_permission WHERE role_id=(SELECT id FROM auth_role WHERE name='equipment-test') AND permission_key LIKE 'equipment_passports.%'`); e != nil {
		t.Fatal(e)
	}
	raw := workExportBook(t, s, ctx)
	v, e := s.Import(ctx, bytes.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	if v.UnchangedCount != 1 || v.ChangedCount != 0 {
		t.Fatal(v)
	}
	workCommit(t, r, ctx, v)
	if equipmentCount(t, p, "work_record_event") != 2 || equipmentCount(t, p, "equipment_passport_event") != 2 {
		t.Fatal("voided no-op changed histories")
	}
	changed := workBookEdit(t, raw, func(b *excelize.File) {
		_ = b.SetCellStr("works", "M2", "Иное описание")
		_ = b.SetCellStr("meta", "B5", "Причина")
	})
	_, e = s.Import(ctx, bytes.NewReader(changed))
	equipmentKind(t, e, domain.Duplicate)
}
func TestWorkWorkbookReservedNamespaceRoundtrip(t *testing.T) {
	_, r, ctx := workFixture(t)
	m := workApply(t, r, ctx)
	pm := *m.Replacement
	pm.RowKey = "replace"
	pm.ChangeReason = "Замена"
	pm.ReplacementOn = m.CompletedOn
	equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(pm)))
	s := workService(t, r)
	raw := workExportBook(t, s, ctx)
	v, e := s.Import(ctx, bytes.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	if v.UnchangedCount != 1 {
		t.Fatal(v)
	}
	workCommit(t, r, ctx, v)
	forged := workBookEdit(t, raw, func(b *excelize.File) {
		_ = b.SetCellStr("works", "B2", "create")
		_ = b.SetCellStr("works", "C2", "")
		_ = b.SetCellStr("works", "D2", "")
	})
	_, e = s.Import(ctx, bytes.NewReader(forged))
	equipmentKind(t, e, domain.Invalid)
}
