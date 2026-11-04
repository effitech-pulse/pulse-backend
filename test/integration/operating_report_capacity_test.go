package integration

import (
	"bytes"
	"os"
	"runtime"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// Capacity runs explicitly once, not on every full integration suite.
func TestOperatingCapacity(t *testing.T) {
	if os.Getenv("OPERATING_CAPACITY") != "1" {
		t.Skip("explicit bounded capacity run: OPERATING_CAPACITY=1")
	}
	r, ctx, pool := operatingFixtureDB(t)
	_, e := pool.Exec(ctx, `INSERT INTO well(ngdu,department)SELECT 0,0 FROM generate_series(1,1698);INSERT INTO operating_timeline(well_id,revision)SELECT id,1 FROM well;INSERT INTO operating_interval(well_id,revision,state,effective_from,effective_to,validity,source,recorded_at,last_confirmed_at,actor_account_id,reason) SELECT ((n-1)/200)+1,1,'operating','2026-01-01Z'::timestamptz+((n-1)%200)*interval '1 microsecond','2026-01-01Z'::timestamptz+(((n-1)%200)+1)*interval '1 microsecond','recorded','manual',now(),now(),1,'Синтетический факт' FROM generate_series(1,200000)n`)
	if e != nil {
		t.Fatal(e)
	}
	from, e := domain.ParseOperatingTime("2026-01-01T00:00:00Z")
	if e != nil {
		t.Fatal(e)
	}
	to := domain.OperatingTime{Time: from.Add(time.Second)}
	s, e := service.NewOperatingReports(r, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	start := time.Now()
	report, e := s.Report(ctx, domain.OperatingReportRequest{OperatingQuery: domain.OperatingQuery{Mode: "period", From: &from, To: &to}})
	reportTime := time.Since(start)
	if e != nil || report.Totals.WellCount != 1700 {
		t.Fatalf("report: %v count%d", e, report.Totals.WellCount)
	}
	var b bytes.Buffer
	start = time.Now()
	e = s.Export(ctx, domain.OperatingExportRequest{OperatingQuery: report.NormalizedQuery, ExpectedViewID: report.ViewID}, &b)
	exportTime := time.Since(start)
	if e != nil {
		t.Fatal(e)
	}
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	t.Logf("wells=1700 intervals=200000 report=%s export=%s xlsx_bytes=%d heap_alloc=%d heap_sys=%d", reportTime, exportTime, b.Len(), stats.HeapAlloc, stats.HeapSys)
	if reportTime >= 30*time.Second || exportTime >= 30*time.Second {
		t.Fatal("deadline exceeded")
	}
	_, e = pool.Exec(ctx, `INSERT INTO operating_interval(well_id,revision,state,effective_from,effective_to,validity,source,recorded_at,last_confirmed_at,actor_account_id,reason)VALUES(1700,1,'idle','2026-01-01T00:00:00Z','2026-01-01T00:00:00.000001Z','recorded','manual',now(),now(),1,'Cap sentinel')`)
	if e != nil {
		t.Fatal(e)
	}
	_, e = s.Report(ctx, domain.OperatingReportRequest{OperatingQuery: report.NormalizedQuery})
	equipmentKind(t, e, domain.Invalid)
}
