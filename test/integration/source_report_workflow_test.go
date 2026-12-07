package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/telemetry"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

type sourceReportFixture struct {
	handler       http.Handler
	admin         *http.Cookie
	reader        *http.Cookie
	sourceID      string
	otherSourceID string
}

const sourceReportSampleTime = "2025-08-06T18:26:27Z"

func (f sourceReportFixture) request(t *testing.T, actor *http.Cookie, method, path string, input any, status int, out any) {
	t.Helper()
	var raw []byte
	if input != nil {
		var err error
		if raw, err = json.Marshal(input); err != nil {
			t.Fatal(err)
		}
	}
	w := authRequest(t, f.handler, method, path, string(raw), actor, status)
	if out != nil {
		if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
			t.Fatal(err)
		}
	}
}

func newSourceReportFixture(t *testing.T) sourceReportFixture {
	t.Helper()
	ctx := context.Background()
	p := testDB(t)
	cfg := testConfig()
	cfg.AuthMode = "local"
	app := New(cfg, p, &fakeML{})
	var err error
	app.http.Access, err = service.NewAccess(app.store, true)
	if err != nil {
		t.Fatal(err)
	}
	admin := accountInput("fields-admin", "admin")
	admin.Scope.Funds = []string{"operational", "presentation"}
	if _, err = app.http.Access.Bootstrap(ctx, admin); err != nil {
		t.Fatal(err)
	}
	app.http.Access.WithRBACMode(domain.RBACEnforce)
	app.http.OperatingReports, err = service.NewOperatingReports(app.store, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{AppScope: "research"})
	if err != nil {
		t.Fatal(err)
	}
	app.http.Integrations = service.NewIntegrations(app.store, telemetry.Connector{}, telemetry.Secrets{})
	reader := rbacReadUser(t, p, "fields-reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "telemetry.read", "integrations.read", "operating_reports.read", "operating_reports.export")
	if _, err = p.Exec(ctx, `UPDATE auth_user SET password_hash=(SELECT password_hash FROM auth_user WHERE login='fields-admin') WHERE id=$1`, reader); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT id,k FROM auth_role CROSS JOIN unnest(ARRAY['operating_reports.read','integrations.read','integrations.update','integrations.create','integrations.ingest','telemetry.import','integrations.status','telemetry.read'])k WHERE builtin_key='admin' ON CONFLICT DO NOTHING;
INSERT INTO well(ngdu,department,well_number,unitek_id) VALUES(0,0,'101',101),(0,0,'102',102),(0,0,'103',103)`); err != nil {
		t.Fatal(err)
	}
	f := sourceReportFixture{handler: app.Handler()}
	f.admin = loginCookie(t, f.handler, "fields-admin")
	f.reader = loginCookie(t, f.handler, "fields-reader")
	addSource := func(name string, records []map[string]any) string {
		t.Helper()
		mappings := []domain.Mapping{{Field: "load", Parameter: "Ped_load", Unit: "%", Scale: 1}, {Field: "temp", Parameter: "Motor_winding_temperature", Unit: "°C", Scale: 1}, {Field: "setting", Parameter: "set_Demo_temperature_limit", Unit: "°C", Scale: 1, IsSet: true}}
		var source domain.TelemetrySource
		const path = "/api/v1/integrations"
		f.request(t, f.admin, "POST", path, map[string]any{"name": name, "kind": "json_push", "well_identity": "unitek", "interval_seconds": 60, "well_field": "device", "time_field": "dt", "mappings": mappings}, 200, &source)
		f.request(t, f.admin, "PATCH", path+"/"+source.ID+"/status", map[string]string{"status": "running"}, 200, nil)
		f.request(t, f.admin, "POST", path+"/"+source.ID+"/ingest", map[string]any{"records": records}, 200, nil)
		return source.ID
	}
	f.sourceID = addSource("Модуль замеров", []map[string]any{
		{"device": "101", "dt": sourceReportSampleTime, "load": 0, "temp": 98, "setting": 80},
		{"device": "102", "dt": sourceReportSampleTime, "load": 65, "temp": 67, "setting": 70},
	})
	f.otherSourceID = addSource("Дополнительный модуль", []map[string]any{
		{"device": "103", "dt": sourceReportSampleTime, "temp": 105},
		{"device": "101", "dt": sourceReportSampleTime, "temp": 109},
	})
	return f
}

type sourceReportFieldEdit struct {
	Key     string `json:"key"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Purpose string `json:"purpose"`
	Column  bool   `json:"column_enabled"`
	Filter  bool   `json:"filter_enabled"`
	Sort    bool   `json:"sort_enabled"`
}

func (f sourceReportFixture) configureField(t *testing.T, source, key, name string, sort bool) {
	t.Helper()
	path := "/api/v1/integrations/" + source + "/fields"
	var fields struct {
		Revision int                     `json:"revision"`
		Fields   []sourceReportFieldEdit `json:"fields"`
	}
	f.request(t, f.admin, "GET", path, nil, 200, &fields)
	found := false
	for i := range fields.Fields {
		if fields.Fields[i].Key == key {
			found = true
			fields.Fields[i].Name = name
			fields.Fields[i].Column = true
			fields.Fields[i].Filter = true
			fields.Fields[i].Sort = sort
		}
	}
	if !found {
		t.Fatalf("field %s absent", key)
	}
	update := map[string]any{"expected_revision": fields.Revision, "fields": fields.Fields}
	f.request(t, f.reader, "PUT", path, update, 403, nil)
	f.request(t, f.admin, "PUT", path, update, 200, nil)
	f.request(t, f.admin, "PUT", path, update, 409, nil)
}

func TestSourceReportWorkflowHTTP(t *testing.T) {
	f := newSourceReportFixture(t)
	const catalogPath = "/api/v1/operating-reports/source-fields/catalog"
	const reportPath = "/api/v1/operating-reports/query"
	const tempKey = "Motor_winding_temperature"
	load := f.sourceID + ":Ped_load"
	temp := f.sourceID + ":" + tempKey
	other := f.otherSourceID + ":" + tempKey
	f.configureField(t, f.sourceID, "Ped_load", "Загрузка", true)
	var initial struct {
		Items []domain.OperatingSourceColumn `json:"items"`
	}
	f.request(t, f.reader, "GET", catalogPath, nil, 200, &initial)
	if len(initial.Items) != 1 || initial.Items[0].FieldID != load {
		t.Fatalf("expected only the first published field: %+v", initial.Items)
	}
	f.configureField(t, f.sourceID, tempKey, "Температура", false)
	f.configureField(t, f.otherSourceID, tempKey, "Температура", false)
	var catalog struct {
		Items []domain.OperatingSourceColumn `json:"items"`
	}
	f.request(t, f.reader, "GET", catalogPath, nil, 200, &catalog)
	names := map[string]string{}
	for _, field := range catalog.Items {
		names[field.FieldID] = field.Name
	}
	if len(names) != 3 || names[temp] != "Температура" || names[other] != "Температура" || names[load] != "Загрузка" {
		t.Fatal("catalog source identities or visibility", names)
	}

	table := map[string]any{"version": 1, "sort": []map[string]string{{"field": load, "direction": "asc"}}}
	fields := map[string]any{"columns": []string{load, temp}, "presence": []string{f.sourceID}, "query": table}
	query := map[string]any{"mode": "current", "as_of": sourceReportSampleTime, "page_size": 1, "source_fields": fields}
	var first domain.OperatingReport
	f.request(t, f.reader, "POST", reportPath, query, 200, &first)
	if len(first.Items) != 1 || first.NextCursor == nil || string(first.Items[0].SourceValues[load].Value) != "0" {
		t.Fatalf("source presence must retain zero before pagination: %+v", first)
	}
	table["filters"] = []map[string]any{{"field": temp, "op": "gt", "values": []int{67}}}
	var filtered domain.OperatingReport
	f.request(t, f.reader, "POST", reportPath, query, 200, &filtered)
	if len(filtered.Items) != 1 || filtered.NextCursor != nil || string(filtered.Items[0].SourceValues[temp].Value) != "98" {
		t.Fatalf("strict threshold, data source or pagination incorrect: %+v", filtered)
	}
	table["sort"] = []map[string]string{{"field": temp, "direction": "desc"}}
	f.request(t, f.reader, "POST", reportPath, query, 422, nil)
	delete(table, "sort")
	delete(table, "filters")
	fields["presence"] = []string{f.otherSourceID}
	fields["columns"] = []string{temp, other}
	query["page_size"] = 10
	var alternate domain.OperatingReport
	f.request(t, f.reader, "POST", reportPath, query, 200, &alternate)
	if len(alternate.Items) != 2 || alternate.NextCursor != nil {
		t.Fatalf("expected both wells observed by second source: %+v", alternate.Items)
	}
	got := map[string]string{}
	for _, row := range alternate.Items {
		got[string(row.SourceValues[other].Value)] = string(row.SourceValues[temp].Value)
	}
	if missingValue, ok := got["105"]; !ok || missingValue != "null" || got["109"] != "98" {
		t.Fatalf("overlapping source measurements must keep their own value: %+v", got)
	}
	query["as_of"] = "2025-08-06T18:26:26Z"
	var before domain.OperatingReport
	f.request(t, f.reader, "POST", reportPath, query, 200, &before)
	if len(before.Items) != 0 {
		t.Fatalf("future data in historical report: %+v", before.Items)
	}
}
