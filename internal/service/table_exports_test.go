package service

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type exportTestAuthority struct{ value domain.AuthorizationSnapshot }

func (a *exportTestAuthority) Authorization(context.Context, int64) (domain.AuthorizationSnapshot, error) {
	return a.value, nil
}

type exportTestEncoder struct {
	beforeReturn func()
	called       bool
}

func (e *exportTestEncoder) EncodeTableExport(context.Context, domain.ExportDocument, domain.ExportFormat) (domain.TableExportFile, error) {
	e.called = true
	if e.beforeReturn != nil {
		e.beforeReturn()
	}
	return domain.TableExportFile{Body: []byte("private"), MIME: "text/csv", Filename: "report.csv"}, nil
}
func exportTestContext() (context.Context, domain.AuthorizationSnapshot) {
	ctx := domain.WithSystemPrincipal(context.Background())
	p, _ := domain.CurrentPrincipal(ctx)
	id := int64(7)
	p.AccountID = &id
	p.Mechanism = "session"
	a := *p.Authorization
	a.AccountID = id
	a.Epoch = 1
	a.GraphRevision = 1
	p.Authorization = &a
	return domain.WithPrincipal(ctx, p), a
}
func TestTableExportReauthorizesAfterEncode(t *testing.T) {
	ctx, a := exportTestContext()
	authority := &exportTestAuthority{value: a}
	encoder := &exportTestEncoder{beforeReturn: func() { authority.value.Epoch++ }}
	s := NewTableExports(TableExportDependencies{}, encoder)
	s.authority = authority
	s.providers["audit"] = func(context.Context, domain.TableExportSelection) (domain.ExportDocument, error) {
		return domain.ExportDocument{Rows: []domain.ExportRow{{exportString("GET")}}}, nil
	}
	file, e := s.Export(ctx, domain.TableExportRequest{ReportKey: "audit", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"method"}, Query: domain.TableQuery{Version: 1}})
	var problem *domain.Error
	if !errors.As(e, &problem) || problem.Kind != domain.Unauthorized || len(file.Body) != 0 {
		t.Fatalf("revoked private file returned: %+v %v", file, e)
	}
}
func TestTableExportEmptyAvoidsFileAndEncoder(t *testing.T) {
	ctx, a := exportTestContext()
	encoder := &exportTestEncoder{}
	s := NewTableExports(TableExportDependencies{}, encoder)
	s.authority = &exportTestAuthority{value: a}
	s.providers["audit"] = func(context.Context, domain.TableExportSelection) (domain.ExportDocument, error) {
		return domain.ExportDocument{}, nil
	}
	file, e := s.Export(ctx, domain.TableExportRequest{ReportKey: "audit", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"method"}, Query: domain.TableQuery{Version: 1}})
	if e != nil || !file.Empty || len(file.Body) != 0 || encoder.called {
		t.Fatalf("empty export: %+v %v encoded=%v", file, e, encoder.called)
	}
}
func TestTableExportRejectsHasMore(t *testing.T) {
	out, e := projectExport(domain.TableExportSelection{ColumnKeys: []string{"name"}, Limit: 1}, domain.TableRows[string]{Items: []string{"allowed"}, HasMore: true}, nil, map[string]func(string) domain.ExportCell{"name": exportString})
	if e == nil || len(out.Rows) != 0 {
		t.Fatalf("partial file accepted: %+v %v", out, e)
	}
}

func TestTableExportRejectsIncompleteRegisteredProjection(t *testing.T) {
	_, e := projectExport(domain.TableExportSelection{ReportKey: "people", View: "default", SchemaVersion: 1, ColumnKeys: []string{"name"}, Limit: 1}, domain.TableRows[string]{Items: []string{"Visible"}}, nil, map[string]func(string) domain.ExportCell{"name": exportString})
	if e == nil {
		t.Fatal("provider with missing registered visual extractors was accepted")
	}
}

type exportOwnerFixture struct {
	Store
	captured domain.TableExportSnapshot
}

func (f exportOwnerFixture) ReadExportSnapshot(context.Context, string, *int64) (domain.TableExportSnapshot, error) {
	return f.captured, nil
}
func TestTableExportOwnerUsesScreenTrimAndNullBeforeQuery(t *testing.T) {
	padded, blank := "  Иванов  ", "   "
	run := int64(1)
	wells := []domain.Well{{ID: 1, Responsible: &padded}, {ID: 2, Responsible: &blank}}
	snapshot := domain.CohortSnapshot{RunID: &run}
	for _, w := range wells {
		snapshot.Outcomes = append(snapshot.Outcomes, domain.CohortOutcome{AppWellID: w.ID, Metadata: w, Status: "scored", Result: &domain.UploadResult{Verdict: "norm"}})
	}
	fixture := exportOwnerFixture{captured: domain.TableExportSnapshot{Wells: wells, Snapshot: &snapshot}}
	ml := &ML{scope: struct{ FundScope }{}, options: RunOptions{Profile: "cohort", CohortVersion: "v1"}}
	s := NewTableExports(TableExportDependencies{Catalog: NewCatalog(fixture), ML: ml}, &exportTestEncoder{})
	for _, tc := range []struct {
		raw  string
		want string
	}{{`"Иванов"`, "Иванов"}, {`null`, "Не назначен"}} {
		doc, e := s.readMLExport(context.Background(), domain.TableExportSelection{ReportKey: "alerts", View: "default", SchemaVersion: 1, ColumnKeys: []string{"owner"}, Limit: 10, Context: domain.TableExportContext{RunID: &run}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "owner", Op: "in", Values: []json.RawMessage{json.RawMessage(tc.raw)}}}}})
		if e != nil || len(doc.Rows) != 1 || doc.Rows[0][0].Text == nil || *doc.Rows[0][0].Text != tc.want {
			t.Fatalf("owner %s: %+v %v", tc.raw, doc.Rows, e)
		}
	}
}

func TestTableExportConnectionsExternalIDsQueryAndOrder(t *testing.T) {
	a, b, large := int64(10), int64(2), int64(9007199254740993)
	fixture := exportOwnerFixture{captured: domain.TableExportSnapshot{Wells: []domain.Well{{ID: 1, UnitekID: &a, ArmitsID: &large}, {ID: 2, UnitekID: &b}, {ID: 3, UnitekID: &large}}}}
	s := NewTableExports(TableExportDependencies{Catalog: NewCatalog(fixture)}, &exportTestEncoder{})
	for _, tc := range []struct {
		raw  string
		want []string
	}{
		{`{"version":1,"sort":[{"field":"unitek_id","direction":"asc"}]}`, []string{"10", "2", "9007199254740993"}},
		{`{"version":1,"filters":[{"field":"armits_id","op":"contains","value":"9007199254740993"}]}`, []string{"10"}},
	} {
		q, e := NormalizeTableQuery(exportDataset("connections", "default"), tc.raw)
		if e != nil {
			t.Fatal(e)
		}
		doc, e := s.readMLExport(context.Background(), domain.TableExportSelection{ReportKey: "connections", View: "default", SchemaVersion: 1, ColumnKeys: []string{"unitek_id"}, Limit: 10, Context: domain.TableExportContext{Archive: "all"}, Query: q})
		if e != nil || len(doc.Rows) != len(tc.want) {
			t.Fatalf("external ID query: %+v %v", doc.Rows, e)
		}
		for i, want := range tc.want {
			if doc.Rows[i][0].Text == nil || *doc.Rows[i][0].Text != want {
				t.Fatalf("external ID order: %+v", doc.Rows)
			}
		}
	}
}

type exportResearchML struct {
	MLClient
	snapshot domain.Snapshot
}

func (f exportResearchML) Snapshot(context.Context, *float64) (domain.Snapshot, error) {
	return f.snapshot, nil
}
func TestTableExportResearchPreservesKnownSourceAsOf(t *testing.T) {
	external, asof := int64(11), "2026-10-01T03:00:00+03:00"
	fixture := exportOwnerFixture{captured: domain.TableExportSnapshot{Wells: []domain.Well{{ID: 1, UnitekID: &external}}}}
	ml := &ML{client: exportResearchML{snapshot: domain.Snapshot{Provenance: &domain.Provenance{AsOf: &asof}, Wells: []domain.WellRisk{{UnitekID: &external}}}}}
	s := NewTableExports(TableExportDependencies{Catalog: NewCatalog(fixture), ML: ml}, &exportTestEncoder{})
	doc, e := s.readMLExport(context.Background(), domain.TableExportSelection{ReportKey: "alerts", View: "default", SchemaVersion: 1, ColumnKeys: []string{"well"}, Limit: 10, Query: domain.TableQuery{Version: 1}})
	expected, parseErr := time.Parse(time.RFC3339Nano, asof)
	if e != nil || parseErr != nil || doc.Metadata.AsOf == nil || !doc.Metadata.AsOf.Equal(expected) {
		t.Fatalf("source as_of lost: %+v %v", doc.Metadata, e)
	}
}

func TestTableExportOverviewRetainsAllDashboardRows(t *testing.T) {
	run := int64(1)
	archived := time.Now()
	wells := []domain.Well{{ID: 1, Active: true}, {ID: 2, Active: false}, {ID: 3, Active: true, ArchivedAt: &archived}}
	snapshot := domain.CohortSnapshot{RunID: &run}
	for _, w := range wells {
		snapshot.Outcomes = append(snapshot.Outcomes, domain.CohortOutcome{AppWellID: w.ID, Metadata: w, Status: "scored", Result: &domain.UploadResult{Verdict: "norm"}})
	}
	fixture := exportOwnerFixture{captured: domain.TableExportSnapshot{Wells: wells, Snapshot: &snapshot}}
	ml := &ML{scope: struct{ FundScope }{}, options: RunOptions{Profile: "cohort", CohortVersion: "v1"}}
	s := NewTableExports(TableExportDependencies{Catalog: NewCatalog(fixture), ML: ml}, &exportTestEncoder{})
	doc, e := s.readMLExport(context.Background(), domain.TableExportSelection{ReportKey: "overview-attention", View: "default", SchemaVersion: 1, ColumnKeys: []string{"well"}, Limit: 10, Context: domain.TableExportContext{RunID: &run}, Query: domain.TableQuery{Version: 1}})
	if e != nil || len(doc.Rows) != 3 {
		t.Fatalf("dashboard membership lost normal/inactive/archived rows: %+v %v", doc.Rows, e)
	}
}
