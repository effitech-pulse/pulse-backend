package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestWorkBoundedResourcesAndFullExport(t *testing.T) {
	p, r, ctx := workFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO well(ngdu,department) SELECT 0,0 FROM generate_series(1,98)`); e != nil {
		t.Fatal(e)
	}
	s := workService(t, r)
	records := []domain.WorkRecord{}
	wells := []domain.PassportView{}
	ids := []domain.PassportID{}
	for i := 1; i <= 100; i++ {
		wells = append(wells, domain.PassportView{WellID: domain.PassportID(i), WellRevision: 1})
		ids = append(ids, domain.PassportID(i))
	}
	for i := 1; i <= 300; i++ {
		records = append(records, domain.WorkRecord{ID: domain.PassportID(i), WellID: domain.PassportID((i-1)%100 + 1), Revision: 1, State: "recorded", SourceNamespace: "archive-batch", SourceRecordKey: fmt.Sprint(i), WorkContent: domain.WorkContent{Kind: "repair", Description: "Архивная работа"}})
	}
	var b bytes.Buffer
	if e := (spreadsheet.WorkCodec{}).Encode(ctx, &b, domain.WorkExport{Mode: "archive_facts", Wells: wells, Records: records}); e != nil {
		t.Fatal(e)
	}
	raw := workBookEdit(t, b.Bytes(), func(book *excelize.File) {
		for i := 2; i <= 301; i++ {
			_ = book.SetCellStr("works", fmt.Sprintf("B%d", i), "create")
			_ = book.SetCellStr("works", fmt.Sprintf("C%d", i), "")
			_ = book.SetCellStr("works", fmt.Sprintf("D%d", i), "")
		}
	})
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	start := time.Now()
	v, e := s.Import(ctx, bytes.NewReader(raw))
	if e != nil {
		t.Fatal(e)
	}
	prepareTime := time.Since(start)
	start = time.Now()
	receipt := workCommit(t, r, ctx, v)
	commitTime := time.Since(start)
	if receipt.ChangedCount != 300 || equipmentCount(t, p, "work_record") != 300 || equipmentCount(t, p, "work_record_event") != 300 {
		t.Fatal("300 archive was partial")
	}
	// Representative indexed current projection: 100 wells/10000 facts, in this isolated schema only.
	_, e = p.Exec(ctx, `WITH seed AS(SELECT nextval(pg_get_serial_sequence('work_record','id')) AS id,g,((g-1)%100+1)::bigint AS well_id FROM generate_series(1,9700)g)
 INSERT INTO work_record(id,well_id,revision,state,source_namespace,source_record_key,origin,effect,kind,description,create_fingerprint,payload)
 SELECT id,well_id,1,'recorded','benchmark',g::text,'work_record','none','inspection','Осмотр',repeat('0',64),jsonb_build_object('id',id::text,'well_id',well_id::text,'revision','1','state','recorded','source_namespace','benchmark','source_record_key',g::text,'origin','work_record','effect','none','kind','inspection','description','Осмотр','equipment_redacted',false,'recorded_at',clock_timestamp(),'input_channel','manual') FROM seed`)
	if e != nil {
		t.Fatal(e)
	}
	start = time.Now()
	page, e := s.Table(ctx, 1, "", 25, "")
	pageTime := time.Since(start)
	if e != nil || len(page.Items) != 25 || page.NextCursor == nil {
		t.Fatalf("page %+v %v", page, e)
	}
	next, e := s.Table(ctx, 1, "", 25, *page.NextCursor)
	if e != nil || len(next.Items) != 25 {
		t.Fatal(e)
	}
	seen := map[domain.PassportID]bool{}
	for _, w := range page.Items {
		seen[w.ID] = true
	}
	for _, w := range next.Items {
		if seen[w.ID] {
			t.Fatal("unstable cursor")
		}
	}
	b.Reset()
	start = time.Now()
	if e = s.WriteWorkbook(ctx, domain.WorkExportRequest{WellIDs: []domain.PassportID{1}, Mode: "archive_facts"}, false, &b); e != nil {
		t.Fatal(e)
	}
	exportTime := time.Since(start)
	book, e := (spreadsheet.WorkCodec{}).Decode(ctx, bytes.NewReader(b.Bytes()))
	if e != nil || len(book.ChangeSet.Rows) != 100 {
		t.Fatalf("export truncated to visible page: %d %v", len(book.ChangeSet.Rows), e)
	}
	b.Reset()
	e = s.WriteWorkbook(ctx, domain.WorkExportRequest{WellIDs: ids, Mode: "archive_facts"}, false, &b)
	equipmentKind(t, e, domain.Invalid)
	if b.Len() != 0 {
		t.Fatal("oversize export partially emitted")
	}
	runtime.ReadMemStats(&after)
	var usage syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &usage)
	report := struct {
		Wells, Facts, ArchiveRows     int
		Prepare, Commit, Page, Export string
		AllocatedBytes                uint64
		ProcessMaxRSS                 int64
		Note                          string
	}{100, 10000, 300, prepareTime.String(), commitTime.String(), pageTime.String(), exportTime.String(), after.TotalAlloc - before.TotalAlloc, usage.Maxrss, "Isolated synthetic PostgreSQL schema; 9700 indexed current facts seeded directly for query size. Process MaxRSS is cumulative (Darwin bytes/Linux KiB), includes race harness; not production capacity."}
	data, _ := json.MarshalIndent(report, "", "  ")
	t.Log(string(data))
	if dir := os.Getenv("WORK_CONTRACT_DIR"); dir != "" {
		if e = os.WriteFile(filepath.Join(filepath.Dir(dir), "backend-resource-report.json"), append(data, '\n'), 0600); e != nil {
			t.Fatal(e)
		}
	}
}

func TestWorkMaximumApplyBatchBudget(t *testing.T) {
	p, r, ctx := workFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO well(ngdu,department) SELECT 0,0 FROM generate_series(1,98)`); e != nil {
		t.Fatal(e)
	}
	rows := []domain.PassportMutation{}
	ids := []domain.PassportID{}
	for i := 1; i <= 100; i++ {
		ids = append(ids, domain.PassportID(i))
		for _, slot := range []domain.PassportSlot{"pump", "motor", "control_station"} {
			rows = append(rows, domain.PassportMutation{RowKey: fmt.Sprintf("%d:%s", i, slot), WellID: domain.PassportID(i), ExpectedWellRevision: 1, Slot: slot, Action: "register", PassportAttributesPatch: domain.PassportAttributesPatch{Model: domain.Field[string]{Present: true, Value: "Старый"}}, InstalledOn: domain.Field[domain.PassportDate]{Present: true, Value: "2026-10-20"}})
		}
	}
	equipmentCommit(t, r, ctx, equipmentPreview(t, r, ctx, equipmentRows(rows...)))
	s := workService(t, r)
	var b bytes.Buffer
	if e := s.WriteWorkbook(ctx, domain.WorkExportRequest{WellIDs: ids, Mode: "apply_replacements"}, true, &b); e != nil {
		t.Fatal(e)
	}
	raw := workBookEdit(t, b.Bytes(), func(book *excelize.File) {
		for i := 2; i <= 301; i++ {
			_ = book.SetCellStr("works", fmt.Sprintf("M%d", i), "Замена")
			_ = book.SetCellStr("works", fmt.Sprintf("K%d", i), "2026-10-24")
			_ = book.SetCellStr("replacements", fmt.Sprintf("E%d", i), "Новый")
		}
	})
	accepted := 0
	rejected := []int{}
	var preview domain.WorkPreview
	start := time.Now()
	for n := 300; n >= 50; n -= 25 {
		candidate := raw
		if n != 300 {
			candidate = workBookEdit(t, raw, func(book *excelize.File) {
				for i := 301; i > n+1; i-- {
					_ = book.RemoveRow("works", i)
					_ = book.RemoveRow("replacements", i)
				}
			})
		}
		var e error
		preview, e = s.Import(ctx, bytes.NewReader(candidate))
		if e == nil {
			accepted = n
			break
		}
		var pe *domain.PassportError
		if !errors.As(e, &pe) || pe.Code != "file_limit_exceeded" {
			t.Fatal(e)
		}
		rejected = append(rejected, n)
		if equipmentCount(t, p, "work_record") != 0 || equipmentCount(t, p, "equipment_passport_event") != 300 {
			t.Fatal("budget failure partially applied")
		}
	}
	if accepted == 0 {
		t.Fatal("no bounded apply batch admitted")
	}
	prepareTime := time.Since(start)
	start = time.Now()
	receipt := workCommit(t, r, ctx, preview)
	commitTime := time.Since(start)
	if receipt.ChangedCount != accepted || equipmentCount(t, p, "work_record") != accepted || equipmentCount(t, p, "work_record_equipment_link") != accepted || equipmentCount(t, p, "equipment_passport_event") != 300+accepted {
		t.Fatal("max apply counts")
	}
	view, e := r.ReadPassport(ctx, equipmentPolicy, 1)
	if e != nil || view.Revision != 2 {
		t.Fatal(e)
	}
	report := struct {
		CandidateRows, AcceptedRows int
		RejectedByCanonicalPayload  []int
		Prepare, Commit             string
		Note                        string
	}{300, accepted, rejected, prepareTime.String(), commitTime.String(), "300-row workbook cap is conditional on unchanged 1MiB canonical private-payload cap. Rejected batches must emit413 and zero effects; this fixture finds a bounded fitting batch without raising budgets."}
	data, _ := json.MarshalIndent(report, "", "  ")
	t.Log(string(data))
	if dir := os.Getenv("WORK_CONTRACT_DIR"); dir != "" {
		if e = os.WriteFile(filepath.Join(filepath.Dir(dir), "backend-apply-resource-report.json"), append(data, '\n'), 0600); e != nil {
			t.Fatal(e)
		}
	}
}
