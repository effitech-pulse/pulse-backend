package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/xuri/excelize/v2"
)

func exportPrincipal(t *testing.T, r *postgres.Repository, actor int64) context.Context {
	t.Helper()
	a, e := r.Authorization(context.Background(), actor)
	if e != nil {
		t.Fatal(e)
	}
	return domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{Authenticated: true, AccountID: &actor, Mechanism: "session", Authorization: &a}), domain.RBACEnforce)
}
func exportCSVRows(t *testing.T, file domain.TableExportFile) [][]string {
	t.Helper()
	if file.Empty || !bytes.HasPrefix(file.Body, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatalf("invalid CSV result: %+v", file)
	}
	reader := csv.NewReader(bytes.NewReader(file.Body[3:]))
	reader.Comma = ';'
	rows, e := reader.ReadAll()
	if e != nil {
		t.Fatal(e)
	}
	return rows
}
func TestTableExportsPeopleAllMatchingRowsAndOrder(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	ctx := context.Background()
	actor := rbacReadUser(t, pool, "reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	if _, e := pool.Exec(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope,job_title) SELECT 'bulk-'||i,'Сотрудник '||lpad(i::text,3,'0'),'hash','viewer','{"funds":[]}','Инженер' FROM generate_series(1,137) i`); e != nil {
		t.Fatal(e)
	}
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Access: access}, spreadsheet.TableExportEncoder{})
	value := "Сотрудник"
	file, e := exports.Export(exportPrincipal(t, r, actor), domain.TableExportRequest{ReportKey: "people", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"job_title", "name", "workplace", "manager", "active"}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "name", Op: "contains", Value: &value}}, Sort: []domain.TableSort{{Field: "name", Direction: "desc"}}}})
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 138 || rows[1][1] != "Сотрудник 137" || rows[137][1] != "Сотрудник 001" || rows[0][0] != "Должность" {
		t.Fatalf("full query/order: %d rows first=%v last=%v", len(rows), rows[1], rows[len(rows)-1])
	}
}
func TestTableExportsManualChecksBeyondFirstPage(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	ctx := domain.WithSystemPrincipal(context.Background())
	eventsWell(t, pool, 11, 0)
	for i := 0; i < 137; i++ {
		id := fmt.Sprintf("export-check-%03d", i)
		if _, e := pool.Exec(ctx, `INSERT INTO manual_check(id,well_id,request_id,start_at,end_at,created_at,input_sha256,points_count,resolution,result) VALUES($1,11,$1,'2026-10-01','2026-10-10','2026-10-24T10:00:00Z','hash',1,'raw','{"model_name":"Модель","verdict":"norm"}')`, id); e != nil {
			t.Fatal(e)
		}
	}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Checks: service.NewChecks(r, nil)}, spreadsheet.TableExportEncoder{})
	well := int64(11)
	file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "manualchecks", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"created_at", "period", "verdict", "model_name"}, Context: domain.TableExportContext{WellID: &well}, Query: domain.TableQuery{Version: 1}})
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 138 || rows[1][2] != "Норма" || rows[1][3] != "Модель" {
		t.Fatalf("all checks: %d %v", len(rows), rows[1])
	}
}
func TestTableExportsPreservesExportPermission(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	actor := rbacReadUser(t, pool, "reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read")
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r)}, spreadsheet.TableExportEncoder{})
	file, e := exports.Export(exportPrincipal(t, r, actor), domain.TableExportRequest{ReportKey: "wells", View: "management", SchemaVersion: 1, Format: "csv", Columns: []string{"id"}, Context: domain.TableExportContext{Archive: "all"}, Query: domain.TableQuery{Version: 1}})
	var problem *domain.Error
	if !errors.As(e, &problem) || problem.Kind != domain.Forbidden || len(file.Body) > 0 {
		t.Fatalf("export grant bypass: %+v %v", file, e)
	}
}
func TestTableExportsAccessWholeVisibleGraph(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	actor := rbacManager(t, pool)
	ctx := exportPrincipal(t, r, actor)
	if _, e := pool.Exec(ctx, `INSERT INTO auth_role(name,description) SELECT 'Экспорт '||lpad(i::text,3,'0'),'Описание' FROM generate_series(1,137) i`); e != nil {
		t.Fatal(e)
	}
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Access: access}, spreadsheet.TableExportEncoder{})
	value := "Экспорт"
	file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "access-roles", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"name", "description", "permissions", "scope"}, Query: domain.TableQuery{Version: 1, Filters: []domain.TableFilter{{Field: "name", Op: "contains", Value: &value}}}})
	if e != nil {
		t.Fatal(e)
	}
	rows := exportCSVRows(t, file)
	if len(rows) != 138 || !strings.HasPrefix(rows[1][0], "Экспорт") || rows[1][2] != "Нет разрешений" {
		t.Fatalf("access whole graph: %d %v", len(rows), rows[1])
	}
}

type exportRevokeEncoder struct{ revoke func() }

func (e exportRevokeEncoder) EncodeTableExport(ctx context.Context, doc domain.ExportDocument, format domain.ExportFormat) (domain.TableExportFile, error) {
	file, err := (spreadsheet.TableExportEncoder{}).EncodeTableExport(ctx, doc, format)
	if err == nil {
		e.revoke()
	}
	return file, err
}
func TestTableExportsSessionRevokedAfterEncoding(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	actor := rbacReadUser(t, pool, "reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	token := "table-export-session"
	digest := sha256.Sum256([]byte(token))
	a, e := r.Authorization(context.Background(), actor)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.CreateSession(context.Background(), actor, a.Epoch, hex.EncodeToString(digest[:]), time.Now().Add(time.Hour)); e != nil {
		t.Fatal(e)
	}
	encoder := exportRevokeEncoder{revoke: func() {
		if e := access.Logout(context.Background(), token); e != nil {
			t.Fatal(e)
		}
	}}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Access: access}, encoder)
	ctx := service.WithTableExportSession(exportPrincipal(t, r, actor), token)
	file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "people", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"name"}, Query: domain.TableQuery{Version: 1}})
	var problem *domain.Error
	if !errors.As(e, &problem) || problem.Kind != domain.Unauthorized || len(file.Body) > 0 {
		t.Fatalf("revoked session file returned: %+v %v", file, e)
	}
}

func TestTableExportsManagementXLSXSwitchState(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	ctx := domain.WithSystemPrincipal(context.Background())
	eventsWell(t, pool, 11, 0)
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r)}, spreadsheet.TableExportEncoder{})
	for _, tc := range []struct {
		active bool
		want   string
	}{{false, "Нет"}, {true, "Да"}} {
		if _, e := pool.Exec(ctx, `UPDATE well SET active=$1 WHERE id=11`, tc.active); e != nil {
			t.Fatal(e)
		}
		file, e := exports.Export(ctx, domain.TableExportRequest{ReportKey: "wells", View: "management", SchemaVersion: 1, Format: "xlsx", Columns: []string{"id", "well_number", "ngdu", "department", "active"}, Context: domain.TableExportContext{Archive: "all"}, Query: domain.TableQuery{Version: 1}})
		if e != nil {
			t.Fatal(e)
		}
		book, e := excelize.OpenReader(bytes.NewReader(file.Body))
		if e != nil {
			t.Fatal(e)
		}
		active, e := book.GetCellValue("Данные", "E2")
		_ = book.Close()
		if e != nil || active != tc.want {
			t.Fatalf("switch %v: %s %v", tc.active, active, e)
		}
	}
}

func TestTableExportsCurrentWorkplaceRevokedAfterEncoding(t *testing.T) {
	pool := testDB(t)
	r := postgres.New(pool)
	ctx := context.Background()
	actor := rbacReadUser(t, pool, "reader", `{"kind":"department","ngdu_id":1,"department_id":2}`)
	target := rbacReadUser(t, pool, "visible", `{"kind":"organization","ngdu_id":null,"department_id":null}`)
	if _, e := pool.Exec(ctx, `INSERT INTO ngdu(id,name)VALUES(1,'N');INSERT INTO department(id,name)VALUES(2,'Allowed'),(3,'Foreign')`); e != nil {
		t.Fatal(e)
	}
	if _, e := pool.Exec(ctx, `UPDATE auth_user SET workplace_ngdu_id=1,workplace_department_id=2 WHERE id=$1`, target); e != nil {
		t.Fatal(e)
	}
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	encoder := exportRevokeEncoder{revoke: func() {
		if _, e := pool.Exec(ctx, `UPDATE auth_user SET workplace_department_id=3 WHERE id=$1`, target); e != nil {
			t.Fatal(e)
		}
	}}
	exports := service.NewTableExports(service.TableExportDependencies{Catalog: service.NewCatalog(r), Access: access}, encoder)
	file, e := exports.Export(exportPrincipal(t, r, actor), domain.TableExportRequest{ReportKey: "people", View: "default", SchemaVersion: 1, Format: "csv", Columns: []string{"name"}, Query: domain.TableQuery{Version: 1}})
	var problem *domain.Error
	if !errors.As(e, &problem) || problem.Kind != domain.Duplicate || problem.Message != "table_export_source_changed" || len(file.Body) > 0 {
		t.Fatalf("outside workplace returned: %+v %v", file, e)
	}
}
