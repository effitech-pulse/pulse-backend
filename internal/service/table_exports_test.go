package service

import (
	"context"
	"errors"
	"testing"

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
