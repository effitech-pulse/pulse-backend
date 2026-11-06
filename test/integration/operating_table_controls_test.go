package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestOperatingArchiveSelectionPagingAndExport(t *testing.T) {
	r, ctx, p := operatingFixtureDB(t)
	if _, e := p.Exec(ctx, `INSERT INTO well(ngdu,department) SELECT 0,0 FROM generate_series(3,10);INSERT INTO well(ngdu,department,fund_type)VALUES(0,0,'presentation')`); e != nil {
		t.Fatal(e)
	}
	for id := domain.PassportID(1); id <= 4; id++ {
		if _, e := r.ApplyOperatingCommand(ctx, domain.OperatingPolicy{AppScope: "research"}, id, operatingCreate()); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := p.Exec(ctx, `UPDATE well SET archived_at=clock_timestamp() WHERE id IN(2,4,6,8,10,11);UPDATE well SET active=false WHERE id=10`); e != nil {
		t.Fatal(e)
	}
	svc, e := service.NewOperatingReports(r, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	for _, tc := range []struct {
		name, filters string
		legacy        bool
		count, repair int64
		first         domain.PassportID
	}{
		{"yes", `[{"field":"archived","op":"in","values":[true]}]`, true, 5, 2, 2},
		{"no", `[{"field":"archived","op":"in","values":[false]}]`, true, 5, 2, 1},
		{"all", `[{"field":"archived","op":"in","values":[true,false]}]`, true, 10, 4, 1},
		{"legacy default", `[]`, false, 5, 2, 1},
		{"legacy all", `[]`, true, 10, 4, 1},
		{"legacy AND", `[{"field":"archived","op":"in","values":[true]}]`, false, 0, 0, 0},
		{"yes unknown", `[{"field":"state","op":"in","values":["unknown"]},{"field":"archived","op":"in","values":[true]}]`, true, 3, 0, 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := domain.OperatingReportRequest{OperatingQuery: domain.OperatingQuery{Mode: "current", Selection: domain.OperatingSelection{IncludeArchived: tc.legacy}}, PageSize: 2}
			if e := json.Unmarshal([]byte(tc.filters), &req.Query.Filters); e != nil {
				t.Fatal(e)
			}
			report, e := svc.Report(ctx, req)
			if e != nil {
				t.Fatal(e)
			}
			if report.Totals.WellCount != tc.count || report.Totals.StateCounts["repair"] != tc.repair || len(report.Items) != min(2, int(tc.count)) {
				t.Fatalf("wrong totals/page %+v", report)
			}
			if tc.count > 0 && (report.Items[0].WellID != tc.first || report.Groups[0].Summary.WellCount != tc.count) {
				t.Fatalf("wrong scoped group/row %+v", report)
			}
			var out bytes.Buffer
			if e := svc.Export(ctx, domain.OperatingExportRequest{OperatingQuery: report.NormalizedQuery, ExpectedViewID: report.ViewID}, &out); e != nil {
				t.Fatal(e)
			}
			book, e := excelize.OpenReader(bytes.NewReader(out.Bytes()))
			if e != nil {
				t.Fatal(e)
			}
			rows, e := book.GetRows("Скважины")
			book.Close()
			if e != nil || len(rows) != int(tc.count)+1 {
				t.Fatalf("export count%d expected%d %v", len(rows), tc.count+1, e)
			}
			if tc.name == "yes" {
				for _, row := range report.Items {
					if row.ArchivedAt == nil {
						t.Fatal("active well in archived result")
					}
				}
				last := 3
				page, e := svc.Report(ctx, domain.OperatingReportRequest{OperatingQuery: report.NormalizedQuery, ExpectedViewID: report.ViewID, PageSize: 2, PageNumber: &last})
				if e != nil || len(page.Items) != 1 || page.Items[0].WellID != 10 || page.Items[0].Active || page.ViewID != report.ViewID {
					t.Fatalf("direct last page %+v %v", page, e)
				}
				cursor, e := svc.Report(ctx, domain.OperatingReportRequest{OperatingQuery: report.NormalizedQuery, ExpectedViewID: report.ViewID, PageSize: 2, Cursor: *report.NextCursor})
				if e != nil || cursor.Items[0].WellID != 6 {
					t.Fatalf("legacy cursor %+v %v", cursor, e)
				}
				// Archive selection and period denominator use the same full scoped five wells.
				from := domain.OperatingTime{Time: time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Microsecond)}
				to := domain.OperatingTime{Time: from.Add(24 * time.Hour)}
				periodReq := req
				periodReq.Mode = "period"
				periodReq.From = &from
				periodReq.To = &to
				period, e := svc.Report(ctx, periodReq)
				if e != nil || period.Totals.Period.DenominatorUS != 432000000000 {
					t.Fatalf("archive denominator %+v %v", period, e)
				}
			}
		})
	}
}

func TestOperatingArchiveFilterBeforeWellCap(t *testing.T) {
	r, ctx, p := operatingFixtureDB(t)
	if _, e := p.Exec(ctx, `INSERT INTO well(ngdu,department) SELECT 0,0 FROM generate_series(1,10001);UPDATE well SET archived_at=clock_timestamp() WHERE id=1`); e != nil {
		t.Fatal(e)
	}
	q := domain.OperatingQuery{Mode: "current", Selection: domain.OperatingSelection{IncludeArchived: true}}
	q.Query.Filters = []domain.TableFilter{{Field: "archived", Op: "in", Values: []json.RawMessage{json.RawMessage(`true`)}}}
	normalized, e := domain.NormalizeOperatingQuery(q, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	snapshot, e := r.ReadOperatingSnapshot(ctx, domain.OperatingPolicy{AppScope: "research"}, normalized)
	if e != nil || len(snapshot.Wells) != 1 || snapshot.Wells[0].WellID != 1 {
		t.Fatalf("archive predicate applied after cap: wells%d %v", len(snapshot.Wells), e)
	}
	q.Query.Filters = nil
	normalized, e = domain.NormalizeOperatingQuery(q, time.Now())
	if e != nil {
		t.Fatal(e)
	}
	_, e = r.ReadOperatingSnapshot(ctx, domain.OperatingPolicy{AppScope: "research"}, normalized)
	equipmentKind(t, e, domain.Invalid)
}

func TestOperatingPageMetadataHTTP(t *testing.T) {
	p := testDB(t)
	app := New(testConfig(), p, &fakeML{})
	access, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = access.Bootstrap(t.Context(), accountInput("operating-pages", "admin")); e != nil {
		t.Fatal(e)
	}
	access.WithRBACMode(domain.RBACEnforce)
	app.http.Access = access
	app.http.OperatingReports, e = service.NewOperatingReports(app.store, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(t.Context(), `INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['operating_reports.read','operating_reports.export'])k WHERE builtin_key='admin';INSERT INTO well(ngdu,department) SELECT 0,0 FROM generate_series(1,5)`); e != nil {
		t.Fatal(e)
	}
	h := app.Handler()
	cookie := loginCookie(t, h, "operating-pages")
	first := authRequest(t, h, "POST", "/api/v1/operating-reports/query", `{"mode":"current","page_number":1,"page_size":2}`, cookie, 200)
	var report domain.OperatingReport
	if e = json.Unmarshal(first.Body.Bytes(), &report); e != nil {
		t.Fatal(e)
	}
	req := map[string]any{}
	raw, _ := json.Marshal(report.NormalizedQuery)
	json.Unmarshal(raw, &req)
	req["expected_view_id"] = report.ViewID
	req["page_size"] = 2
	req["page_number"] = 3
	raw, _ = json.Marshal(req)
	last := authRequest(t, h, "POST", "/api/v1/operating-reports/query", string(raw), cookie, 200)
	var page domain.OperatingReport
	json.Unmarshal(last.Body.Bytes(), &page)
	if len(page.Items) != 1 || page.Items[0].WellID != 5 || page.ViewID != report.ViewID {
		t.Fatalf("lastpage %s", last.Body.String())
	}
	for _, extra := range []string{`"page_number":null`, `"page_number":0`, `"page_number":1.1`, `"page_number":"2"`, `"page_number":1,"cursor":""`, `"page_number":1,"cursor":null`, `"page_number":2`} {
		authRequest(t, h, "POST", "/api/v1/operating-reports/query", `{"mode":"current",`+extra+`}`, cookie, 422)
	}
	for _, value := range []string{"1", "null", "0", "1.5", `"1"`} {
		authRequest(t, h, "POST", "/api/v1/operating-reports/export", fmt.Sprintf(`{"mode":"current","expected_view_id":%q,"page_number":%s}`, report.ViewID, value), cookie, 422)
	}
}
