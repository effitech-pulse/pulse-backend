package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/adapter/spreadsheet"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/telemetry"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"golang.org/x/crypto/bcrypt"
)

// TestDeviationWorkflowHTTP uses independent personal sessions for the supervisor and operator.
// Its two source records deliberately separate the setpoint from the later measurement.
func TestDeviationWorkflowHTTP(t *testing.T) {
	p, tasks, _, manager := uaTasksFixture(t)
	ctx := context.Background()
	cfg := testConfig()
	cfg.AuthMode = "local"
	app := New(cfg, p, &fakeML{})
	var err error
	app.http.Access, err = service.NewAccess(app.store, true)
	if err != nil {
		t.Fatal(err)
	}
	app.http.Access.WithRBACMode(domain.RBACEnforce)
	app.http.OperatingReports, err = service.NewOperatingReports(app.store, spreadsheet.OperatingReportEncoder{}, service.OperatingOptions{AppScope: "research"})
	if err != nil {
		t.Fatal(err)
	}
	app.http.Integrations = service.NewIntegrations(app.store, telemetry.Connector{}, telemetry.Secrets{})
	app.http.UATasks = tasks
	app.http.OperatingReports.WithDeviationResults(tasks.EnrichDeviationRows)
	app.http.UAAccess, err = service.NewUAAccess(app.store, service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Поддержка", NoticeText: "Работа в Pulse", EmployeeRecipients: []string{"Начальник"}}})
	if err != nil {
		t.Fatal(err)
	}
	op := rbacReadUser(t, p, "deviation-field", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read", "telemetry.read", "telemetry.observations.read", "telemetry.observations.create", "telemetry.observations.export", "operating_reports.read", "integrations.read")
	exec := func(query string, args ...any) {
		t.Helper()
		if _, e := p.Exec(ctx, query, args...); e != nil {
			t.Fatal(e)
		}
	}
	exec(`INSERT INTO auth_role_permission SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage','operating_reports.read','telemetry.read','telemetry.observations.read','wells.read','integrations.read','integrations.update','integrations.ingest','telemetry.import','integrations.create','integrations.status']) k WHERE user_id=$1 ON CONFLICT DO NOTHING`, manager)
	exec(`INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) SELECT $1,$2,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage']) k`, manager, op)
	exec(`INSERT INTO ua_policy_notice(subject_id,policy_version) VALUES($1,'p1')`, op)
	exec(`UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, manager)
	hash, e := bcrypt.GenerateFromPassword([]byte("long-local-test-password"), bcrypt.MinCost)
	if e != nil {
		t.Fatal(e)
	}
	exec(`UPDATE auth_user SET password_hash=$1 WHERE id IN ($2,$3)`, string(hash), manager, op)
	exec(`INSERT INTO ngdu(id,name)VALUES(-900,'Signed NGDU'); INSERT INTO department(id,name)VALUES(-900,'Signed department'); INSERT INTO well(ngdu,department,well_number,unitek_id) VALUES(-900,-900,'D-906',906)`)
	handler := app.Handler()
	supervisor := loginCookie(t, handler, "tasks-self")
	operator := loginCookie(t, handler, "deviation-field")
	request := func(actor *http.Cookie, method, path string, input any, out any, expected ...int) {
		t.Helper()
		raw, e := json.Marshal(input)
		if e != nil {
			t.Fatal(e)
		}
		want := http.StatusOK
		if len(expected) > 0 {
			want = expected[0]
		}
		if method == "GET" {
			raw = nil
		}
		w := authRequest(t, handler, method, path, string(raw), actor, want)
		if out != nil {
			if e = json.Unmarshal(w.Body.Bytes(), out); e != nil {
				t.Fatal(e)
			}
		}
	}
	const integrations = "/api/v1/integrations"
	maps := []domain.Mapping{{Field: "load", Parameter: "Ped_load", Unit: "%", Scale: 1}, {Field: "setting", Parameter: "set_Underload_setting", Unit: "%", IsSet: true, Scale: 1}, {Field: "freq", Parameter: "F_out", Unit: "Гц", Scale: 1}}
	// Independent numeric fields supplied by the demonstration source.
	maps = append(maps, domain.Mapping{Field: "temp", Parameter: "Motor_winding_temperature", Unit: "°C", Scale: 1}, domain.Mapping{Field: "temp_limit", Parameter: "set_Demo_temperature_limit", Unit: "°C", Scale: 1, IsSet: true})
	var source domain.TelemetrySource
	request(supervisor, "POST", integrations, map[string]any{"name": "Архив нагрузки", "kind": "json_push", "well_identity": "unitek", "interval_seconds": 60, "well_field": "device", "time_field": "dt", "mappings": maps}, &source)
	request(supervisor, "PATCH", integrations+"/"+source.ID+"/status", map[string]any{"status": "running"}, nil)
	const stamp = "2025-08-06T18:26:27Z"
	request(supervisor, "POST", integrations+"/"+source.ID+"/ingest", map[string]any{"records": []any{map[string]any{"device": "906", "dt": "2025-08-05T21:13:10Z", "setting": 40, "temp_limit": 80}, map[string]any{"device": "906", "dt": stamp, "load": 31.1, "temp": 98, "freq": 42.9}}}, nil)
	pair := domain.DeviationPair{PairID: "test-load", SourceID: source.ID, MeasurementChannel: "Ped_load", SetpointChannel: "set_Underload_setting", Unit: "%", SetpointUnit: "%", AbsoluteUnit: "п.п.", Direction: "below", MaxAgeSeconds: 3600, RunningField: "F_out", RunningThreshold: 1, Demo: true, MappingVersion: "1", MeasurementFieldID: source.ID + ":Ped_load", SetpointFieldID: source.ID + ":set_Underload_setting"}
	request(supervisor, "PUT", "/api/v1/operating-reports/deviations/pairs/"+pair.PairID, pair, nil)
	query := map[string]any{"as_of": stamp, "pair_id": pair.PairID, "direction": "below", "mode": "absolute", "threshold": 5, "view": "deviations", "selection": map[string]any{"ngdu_ids": []string{"-900"}, "department_ids": []string{"-900"}}}
	var report domain.DeviationReport
	request(supervisor, "POST", "/api/v1/operating-reports/deviations/query", query, &report)
	if len(report.Items) != 1 || report.Items[0].ContextToken == "" || report.Items[0].Context.Setpoint != 40 {
		t.Fatalf("report: %+v", report)
	}
	assign := map[string]any{"context_token": report.Items[0].ContextToken, "assignee_id": fmt.Sprint(op), "request_id": uaReq(501), "title": "Проверить загрузку", "due_date": "2026-11-05", "description": ""}
	var created, again domain.DeviationTaskResult
	request(supervisor, "POST", "/api/v1/ua/deviation-tasks", assign, &created, http.StatusCreated)
	assign["request_id"] = uaReq(502)
	request(supervisor, "POST", "/api/v1/ua/deviation-tasks", assign, &again)
	if created.Disposition != "created" || again.Disposition != "existing" || again.Task.ID != created.Task.ID {
		t.Fatalf("duplicate assignment: %+v %+v", created, again)
	}
	taskPath := fmt.Sprintf("/api/v1/ua/tasks/%d/commands", created.Task.ID)
	command := func(action string, revision int64, key int, note string) domain.UATaskCommandResult {
		t.Helper()
		in := map[string]any{"action": action, "expected_revision": fmt.Sprint(revision), "request_id": uaReq(key)}
		if note != "" {
			in["completion_note"] = note
		}
		var out domain.UATaskCommandResult
		request(operator, "POST", taskPath, in, &out)
		return out
	}
	started := command("start", created.Task.Revision, 503, "")
	var catalog domain.WellTelemetrySources
	sourcesPath := fmt.Sprintf("/api/v1/wells/%d/telemetry/sources", report.Items[0].WellID)
	request(operator, "GET", sourcesPath, nil, &catalog)
	if len(catalog.Items) != 1 || catalog.Items[0].SourceID != source.ID || len(catalog.Items[0].Channels) != 3 {
		t.Fatalf("sources: %+v", catalog)
	}
	request(operator, "GET", sourcesPath+"?unexpected=1", nil, nil, http.StatusUnprocessableEntity)
	var observation domain.TelemetryObservation
	measuredAt, _ := time.Parse(time.RFC3339, stamp)
	request(operator, "POST", "/api/v1/telemetry/observations", map[string]any{"request_id": uaReq(504), "well_id": fmt.Sprint(report.Items[0].WellID), "source_id": source.ID, "channels": []string{"Ped_load"}, "from": measuredAt.Add(-time.Minute).Add(123456 * time.Microsecond), "to": measuredAt.Add(time.Minute).Add(654321 * time.Microsecond), "comment": "В этот момент нагрузка снизилась"}, &observation, http.StatusCreated)
	var exported domain.TelemetryObservationPage
	request(operator, "GET", fmt.Sprintf("/api/v1/telemetry/observations/export?well_id=%d&source_id=%s", report.Items[0].WellID, url.QueryEscape(source.ID)), nil, &exported)
	if len(exported.Items) != 1 || exported.Items[0].ID != observation.ID || exported.Items[0].Comment != observation.Comment || exported.Items[0].RecordedAt.IsZero() {
		t.Fatalf("exported observation: %+v", exported)
	}
	var exact domain.TelemetryObservation
	request(operator, "GET", fmt.Sprintf("/api/v1/telemetry/observations/%d", observation.ID), nil, &exact)
	if !exact.From.Equal(measuredAt.Add(-time.Minute).Add(123456*time.Microsecond)) || !exact.To.Equal(measuredAt.Add(time.Minute).Add(654321*time.Microsecond)) || exact.AuthorID != op {
		t.Fatalf("exact observation: %+v", exact)
	}
	var linked domain.UATaskCommandResult
	request(operator, "POST", fmt.Sprintf("/api/v1/ua/deviation-tasks/%d/commands", created.Task.ID), map[string]any{"action": "link_observation", "request_id": uaReq(505), "expected_revision": fmt.Sprint(started.Task.Revision), "observation_id": fmt.Sprint(observation.ID)}, &linked)
	done := command("complete", linked.Task.Revision, 506, "Сверено на месте")
	if done.Task.Status != "completed" {
		t.Fatalf("completion: %+v", done)
	}

	params := url.Values{"well_id": {fmt.Sprint(report.Items[0].WellID)}, "measurement_field_id": {pair.MeasurementFieldID}, "setpoint_field_id": {pair.SetpointFieldID}}
	var results domain.DeviationTaskResults
	request(supervisor, "GET", "/api/v1/ua/deviation-tasks/results?"+params.Encode(), nil, &results)
	if results.Open != nil || results.LatestCompleted == nil || results.LatestCompleted.ID != created.Task.ID || results.LatestCompleted.Completion == nil || results.LatestCompleted.Completion.Note == nil || *results.LatestCompleted.Completion.Note != "Сверено на месте" {
		t.Fatalf("returned result: %+v", results)
	}

	request(supervisor, "POST", integrations+"/"+source.ID+"/ingest", map[string]any{"records": []any{map[string]any{"device": "906", "dt": "2025-08-06T18:40:00Z", "load": 49, "freq": 42.9}}}, nil)
	query["as_of"] = "2025-08-06T18:40:00Z"
	query["view"] = "checks"
	var checks domain.DeviationReport
	request(supervisor, "POST", "/api/v1/operating-reports/deviations/query", query, &checks)
	if len(checks.Items) != 1 || checks.Items[0].Status != "normal" || checks.Items[0].Results == nil || checks.Items[0].Results.LatestCompleted == nil || checks.Items[0].Results.LatestCompleted.ID != created.Task.ID {
		t.Fatalf("normalized row with prior check: %+v", checks)
	}

	// Publish a second pair at runtime. Each pair must retain its own evidence and assignments.
	second := pair
	second.PairID = "test-temperature"
	second.Unit = "°C"
	second.SetpointUnit = "°C"
	second.AbsoluteUnit = "°C"
	second.Direction = "above"
	second.MeasurementChannel = "Motor_winding_temperature"
	second.SetpointChannel = "set_Demo_temperature_limit"
	second.MeasurementFieldID = source.ID + ":" + second.MeasurementChannel
	second.SetpointFieldID = source.ID + ":" + second.SetpointChannel
	invalid := second
	invalid.RelativeAllowed = true
	request(supervisor, "PUT", "/api/v1/operating-reports/deviations/pairs/"+second.PairID, invalid, nil, http.StatusUnprocessableEntity)
	invalid = second
	invalid.SetpointUnit = "°F"
	request(supervisor, "PUT", "/api/v1/operating-reports/deviations/pairs/"+second.PairID, invalid, nil, http.StatusUnprocessableEntity)
	request(supervisor, "PUT", "/api/v1/operating-reports/deviations/pairs/"+second.PairID, second, nil)
	query["as_of"] = stamp
	query["view"] = "deviations"
	query["pair_id"] = second.PairID
	query["direction"] = "above"
	query["threshold"] = 15
	var secondReport domain.DeviationReport
	request(supervisor, "POST", "/api/v1/operating-reports/deviations/query", query, &secondReport)
	if len(secondReport.Items) != 1 || secondReport.Items[0].Context == nil || secondReport.Items[0].Context.Fact != 98 || secondReport.Items[0].Context.Setpoint != 80 {
		t.Fatalf("second pair: %+v", secondReport)
	}
	assign["context_token"] = secondReport.Items[0].ContextToken
	assign["request_id"] = uaReq(507)
	var secondTask domain.DeviationTaskResult
	request(supervisor, "POST", "/api/v1/ua/deviation-tasks", assign, &secondTask, http.StatusCreated)
	if secondTask.Task.ID == created.Task.ID || secondTask.Task.DeviationContext == nil || secondTask.Task.DeviationContext.Unit != "°C" {
		t.Fatalf("second assignment: %+v", secondTask)
	}

	exec(`UPDATE ua_activation SET tasks=false`)
	var dataOnly domain.DeviationReport
	request(supervisor, "POST", "/api/v1/operating-reports/deviations/query", query, &dataOnly)
	if len(dataOnly.Items) != 1 || dataOnly.Items[0].Results != nil {
		t.Fatalf("expected operational data without task metadata: %+v", dataOnly)
	}
}
