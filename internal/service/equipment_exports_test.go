package service

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestDiagnosticsEnumAndFullSnapshotExportIndependentOfML(t *testing.T) {
	raw := `{"version":1,"filters":[{"field":"diagnostics","op":"in","values":["attention"]}],"sort":[]}`
	q, e := NormalizeTableQuery("alerts", raw)
	if e != nil {
		t.Fatal(e)
	}
	for _, bad := range []string{`{"version":1,"filters":[{"field":"diagnostics","op":"in","values":["ALARM"]}]}`, `{"version":1,"filters":[{"field":"diagnostics","op":"contains","value":"attention"}]}`, `{"version":1,"filters":[{"field":"diagnostics","op":"in","values":[null]}]}`} {
		if _, e := NormalizeTableQuery("alerts", bad); e == nil {
			t.Fatal("invalid enum accepted", bad)
		}
	}
	b, _ := os.ReadFile("../domain/testdata/equipment_norm_alarm.json")
	var result domain.UploadResult
	if e = json.Unmarshal(b, &result); e != nil {
		t.Fatal(e)
	}
	run := int64(3)
	wells := []domain.Well{{ID: 1}, {ID: 2}, {ID: 3}}
	insufficient := result
	insufficient.Verdict = "insufficient"
	snapshot := domain.CohortSnapshot{RunID: &run, Outcomes: []domain.CohortOutcome{
		{AppWellID: 1, Metadata: wells[0], Status: "scored", Result: &result},
		{AppWellID: 2, Metadata: wells[1], Status: "insufficient", ReasonCode: "insufficient_running_windows", Result: &insufficient},
		{AppWellID: 3, Metadata: wells[2], Status: "scored", Result: &domain.UploadResult{Verdict: "alert"}},
	}}
	fixture := exportOwnerFixture{captured: domain.TableExportSnapshot{Wells: wells, Snapshot: &snapshot}}
	ml := &ML{scope: struct{ FundScope }{}, options: RunOptions{Profile: "cohort", CohortVersion: "v1"}}
	s := NewTableExports(TableExportDependencies{Catalog: NewCatalog(fixture), ML: ml}, &exportTestEncoder{})
	doc, e := s.readMLExport(context.Background(), domain.TableExportSelection{ReportKey: "alerts", View: "default", SchemaVersion: 1, ColumnKeys: []string{"well", "diagnostics", "model", "reason"}, Limit: 10, Context: domain.TableExportContext{RunID: &run}, Query: q})
	if e != nil || len(doc.Rows) != 2 {
		t.Fatal("full snapshot attention filter dropped norm/insufficient or admitted ML alert", doc, e)
	}
	if doc.Rows[1][2].Text == nil || *doc.Rows[1][2].Text != "Недостаточно данных · без оценки" || doc.Rows[1][3].Text == nil || !strings.Contains(*doc.Rows[1][3].Text, "Граница окна не передана") {
		t.Fatal("insufficient fabricated legacy window", doc.Rows[1])
	}
}
