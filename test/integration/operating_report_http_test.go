package integration

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestOperatingReportHTTP(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), p, &fakeML{})
	access, e := service.NewAccess(app.store, true)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = access.Bootstrap(ctx, accountInput("operating-http", "admin")); e != nil {
		t.Fatal(e)
	}
	access.WithRBACMode(domain.RBACEnforce)
	app.http.Access = access
	operating, e := service.NewOperatingReports(app.store, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	app.http.OperatingReports = operating
	h := app.Handler()
	cookie := loginCookie(t, h, "operating-http")
	authRequest(t, h, "POST", "/api/v1/operating-reports/query", `{"mode":"current"}`, nil, 401)
	authRequest(t, h, "POST", "/api/v1/operating-reports/query", `{"mode":"current"}`, cookie, 403)
	_, e = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['operating_reports.read','operating_states.update','operating_reports.export'])k WHERE builtin_key='admin';INSERT INTO well(ngdu,department,well_number)VALUES(0,0,'=unsafe'),(0,0,'2')`)
	if e != nil {
		t.Fatal(e)
	}
	first := authRequest(t, h, "POST", "/api/v1/operating-reports/query", `{"mode":"current","page_size":1}`, cookie, 200)
	if first.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("cache")
	}
	var result map[string]json.RawMessage
	if e = json.Unmarshal(first.Body.Bytes(), &result); e != nil {
		t.Fatal(e)
	}
	var query map[string]any
	json.Unmarshal(result["normalized_query"], &query)
	query["expected_view_id"] = json.RawMessage(result["view_id"])
	raw, _ := json.Marshal(query)
	export := authRequest(t, h, "POST", "/api/v1/operating-reports/export", string(raw), cookie, 200)
	if !strings.Contains(export.Header().Get("Content-Type"), "spreadsheetml") || !strings.HasPrefix(export.Body.String(), "PK") {
		t.Fatalf("export %s", export.Body.String())
	}
	book, e := excelize.OpenReader(bytes.NewReader(export.Body.Bytes()))
	if e != nil {
		t.Fatal(e)
	}
	rows, e := book.GetRows("Скважины")
	book.Close()
	if e != nil || len(rows) != 3 {
		t.Fatalf("full export omitted next page: rows%d %v", len(rows), e)
	}
	authRequest(t, h, "POST", "/api/v1/operating-reports/query", `{"mode":"current","mode":"period"}`, cookie, 400)
	cmd := operatingCreate()
	body, _ := json.Marshal(cmd)
	authRequest(t, h, "POST", "/api/v1/wells/1/operating-states/commands", string(body), cookie, 200)
	authRequest(t, h, "POST", "/api/v1/operating-reports/export", string(raw), cookie, 409)
}

type operatingRevokeEncoder struct{ revoke func() error }

func (e operatingRevokeEncoder) EncodeOperatingReport(_ context.Context, w io.Writer, _ domain.OperatingReportExport) error {
	if _, err := w.Write([]byte("encoded")); err != nil {
		return err
	}
	return e.revoke()
}
func TestOperatingSessionRevokedAfterEncoding(t *testing.T) {
	r, ctx, p := operatingFixtureDB(t)
	token := "operating-session"
	sum := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(sum[:])
	if e := r.CreateSession(ctx, 1, 1, hash, time.Now().Add(time.Hour)); e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithOperatingSessionHash(ctx, hash)
	encoder := operatingRevokeEncoder{revoke: func() error { _, e := p.Exec(ctx, `DELETE FROM auth_session WHERE token_hash=$1`, hash); return e }}
	s, e := service.NewOperatingReports(r, encoder, service.OperatingOptions{AppScope: "research"})
	if e != nil {
		t.Fatal(e)
	}
	report, e := s.Report(ctx, domain.OperatingReportRequest{OperatingQuery: domain.OperatingQuery{Mode: "current"}})
	if e != nil {
		t.Fatal(e)
	}
	var dst bytes.Buffer
	e = s.Export(ctx, domain.OperatingExportRequest{OperatingQuery: report.NormalizedQuery, ExpectedViewID: report.ViewID}, &dst)
	equipmentKind(t, e, domain.Unauthorized)
	if dst.Len() != 0 {
		t.Fatal("logout leaked bytes")
	}
}
