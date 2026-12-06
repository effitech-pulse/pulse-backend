package integration

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/adapter/workevents"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestTeamReportHistoricalAssignmentsAndReopen(t *testing.T) {
	p, _, ctx, actor := uaTasksFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) SELECT $1,$1,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k`, actor); e != nil {
		t.Fatal(e)
	}
	r := postgres.New(p)
	a, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &a})
	clock := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	svc, e := service.NewUATasks(r, service.UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Работа в Pulse", EmployeeRecipients: []string{"Руководитель"}}, Now: func() time.Time { return clock }})
	if e != nil {
		t.Fatal(e)
	}
	created, e := svc.Create(ctx, domain.UATaskCreate{RequestID: uaReq(45001), Visibility: "managed", AssigneeID: &actor, Title: "Проверить", DueDate: "2026-12-03"})
	if e != nil {
		t.Fatal(e)
	}
	id := created.Task.ID
	clock = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	_, e = svc.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(45002), ExpectedRevision: 1, Action: "start"})
	if e != nil {
		t.Fatal(e)
	}
	clock = time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	note := "Готово"
	_, e = svc.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(45003), ExpectedRevision: 2, Action: "complete", CompletionNote: &note})
	if e != nil {
		t.Fatal(e)
	}
	clock = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	_, e = svc.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(45004), ExpectedRevision: 3, Action: "reopen", Reason: "Перепроверить", DueDate: "2026-12-07"})
	if e != nil {
		t.Fatal(e)
	}
	clock = time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	_, e = svc.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(45005), ExpectedRevision: 4, Action: "start"})
	if e != nil {
		t.Fatal(e)
	}
	_, e = svc.Command(ctx, id, domain.UATaskCommand{RequestID: uaReq(45006), ExpectedRevision: 5, Action: "complete", CompletionNote: &note})
	if e != nil {
		t.Fatal(e)
	}

	second := rbacReadUser(t, p, "report-second", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self")
	if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) SELECT $1,$2,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k`, actor, second); e != nil {
		t.Fatal(e)
	}
	clock = time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	other, e := svc.Create(ctx, domain.UATaskCreate{RequestID: uaReq(45007), Visibility: "managed", AssigneeID: &actor, Title: "Остаток", DueDate: "2026-12-06"})
	if e != nil {
		t.Fatal(e)
	}
	clock = time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	if _, e = svc.Command(ctx, other.Task.ID, domain.UATaskCommand{RequestID: uaReq(45008), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal(e)
	}
	// This completion is exactly at the exclusive Moscow upper boundary.
	clock = time.Date(2026, 12, 7, 21, 0, 0, 0, time.UTC)
	if _, e = svc.Command(ctx, other.Task.ID, domain.UATaskCommand{RequestID: uaReq(45009), ExpectedRevision: 2, Action: "complete", CompletionNote: &note}); e != nil {
		t.Fatal(e)
	}
	clock = time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	if _, e = svc.Command(ctx, other.Task.ID, domain.UATaskCommand{RequestID: uaReq(45010), ExpectedRevision: 3, Action: "reopen", Reason: "Переназначить", DueDate: "2026-12-11"}); e != nil {
		t.Fatal(e)
	}
	if _, e = svc.Command(ctx, other.Task.ID, domain.UATaskCommand{RequestID: uaReq(45011), ExpectedRevision: 4, Action: "reassign", AssigneeID: &second, DueDate: "2026-12-11", Reason: "Другой исполнитель"}); e != nil {
		t.Fatal(e)
	}
	clock = time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	q := domain.TeamReportQuery{From: "2026-12-01", To: "2026-12-08"}
	out, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if len(out.Employees) != 2 {
		t.Fatalf("%+v", out)
	}
	row := out.Employees[0]
	if metricValue(out.Employees[1].ClosingOpen) != "0" || metricValue(row.ClosingOverdue) != "1" || metricValue(row.AssignedTasks) != "1" {
		t.Fatalf("historical assignment %+v", out)
	}
	for name, pair := range map[string][2]string{"opening": {metricValue(row.OpeningOpen), "1"}, "closing": {metricValue(row.ClosingOpen), "1"}, "unique": {metricValue(row.CompletedTasks), "1"}, "events": {metricValue(row.CompletionEvents), "2"}, "actions": {metricValue(row.Actions), "7"}} {
		if pair[0] != pair[1] {
			t.Fatalf("%s got %s want %s", name, pair[0], pair[1])
		}
	}
	detailQ := q
	detailQ.EmployeeID = &actor
	detailQ.Metric = "completion_events"
	detailQ.ExpectedViewID = out.ViewID
	detailQ.Limit = 1
	detail, e := svc.TeamReportDetails(ctx, detailQ)
	if e != nil {
		t.Fatal(e)
	}
	if len(detail.Items) != 1 || detail.NextCursor == nil {
		t.Fatalf("%+v", detail)
	}
	detailQ.Cursor = *detail.NextCursor
	page, e := svc.TeamReportDetails(ctx, detailQ)
	if e != nil || len(page.Items) != 1 || page.NextCursor != nil || page.Items[0].ID == detail.Items[0].ID {
		t.Fatalf("%+v %v", page, e)
	}

	// A partial history affects its employee only. Known external facts remain in drill-down.
	tx, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `SET LOCAL pulse.ua_maintenance='on'`); e != nil {
		t.Fatal(e)
	}
	if _, e = tx.Exec(ctx, `DELETE FROM ua_task_event WHERE task_id=$1 AND revision=1`, id); e != nil {
		t.Fatal(e)
	}
	if e = tx.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	incomplete, e := svc.TeamReport(ctx, q)
	if e != nil {
		t.Fatal(e)
	}
	if incomplete.Employees[0].OpeningOpen.Value != nil || incomplete.Employees[1].OpeningOpen.Value == nil {
		t.Fatalf("per-employee coverage %+v", incomplete)
	}
	older, e := svc.TeamReport(ctx, domain.TeamReportQuery{From: "2025-01-01", To: "2025-01-02"})
	if e != nil {
		t.Fatal(e)
	}
	if older.Coverage.Complete || older.Employees[1].ClosingOpen.Value != nil {
		t.Fatalf("expired history %+v", older)
	}
	if _, e = p.Exec(context.Background(), `UPDATE ua_employee_grant SET revoked_at=now() WHERE permission='ua.work.employee.read'`); e != nil {
		t.Fatal(e)
	}
	out, e = svc.TeamReport(ctx, q)
	if e != nil || len(out.Employees) != 0 {
		t.Fatalf("revoked %+v %v", out, e)
	}
	if _, e = svc.TeamReportDetails(ctx, detailQ); e == nil {
		t.Fatal("revoked detail granted")
	}
}
func metricValue(m domain.TeamReportMetric) string {
	if m.Value == nil {
		return "null"
	}
	return *m.Value
}

func TestTeamReportEmployeeGrantIsolation(t *testing.T) {
	p, svc, ctx, viewer := uaTasksFixture(t)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,'ua.work.employee.read' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, viewer); e != nil {
		t.Fatal(e)
	}
	other := rbacReadUser(t, p, "other-viewer", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.work.employee.read")
	hidden := rbacReadUser(t, p, "hidden-member", `{"kind":"ngdu","ngdu_id":1,"department_id":null}`, "ua.tasks.self")
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) VALUES($1,$1,'ua.work.employee.read','research','','organization')`, viewer); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind,ngdu_id) VALUES($1,$2,'ua.work.employee.read','research','','ngdu',1)`, other, hidden); e != nil {
		t.Fatal(e)
	}
	r := postgres.New(p)
	a, e := r.Authorization(ctx, viewer)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &viewer, Authenticated: true, Mechanism: "session", Authorization: &a})
	q := domain.TeamReportQuery{From: "2026-11-01", To: "2026-11-04"}
	out, e := svc.TeamReport(ctx, q)
	if e != nil || len(out.Employees) != 1 || out.Employees[0].Employee.AccountID != viewer {
		t.Fatalf("cross-viewer grant %+v %v", out, e)
	}
	q.EmployeeID = &hidden
	if _, e = svc.TeamReport(ctx, q); e == nil {
		t.Fatal("foreign grant exposed summary")
	}
	q.Metric = "actions"
	q.ExpectedViewID = out.ViewID
	if _, e = svc.TeamReportDetails(ctx, q); e == nil {
		t.Fatal("foreign grant exposed detail")
	}
}

func TestTeamReportExternalRetentionCoverage(t *testing.T) {
	p, _, ctx, actor := uaTasksFixture(t)
	if _, err := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,'ua.work.employee.read' FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind) VALUES($1,$1,'ua.work.employee.read','research','','organization')`, actor); err != nil {
		t.Fatal(err)
	}
	r := postgres.New(p)
	a, err := r.Authorization(ctx, actor)
	if err != nil {
		t.Fatal(err)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &a})
	op := uaMaintenanceContext(t, p, r, ctx, actor)
	recorded := time.Date(2026, 8, 10, 12, 0, 0, 0, time.UTC)
	now := time.Date(2026, 8, 11, 12, 0, 0, 0, time.UTC)
	input := `{"source":"demo-work-journal","event_id":"expired","occurred_at":"2026-08-10T11:00:00Z","employee_key":"a","action":"complete","object_id":"external-v1"}`
	events, err := workevents.Decode(strings.NewReader(input), map[string]int64{"a": actor}, recorded)
	if err != nil {
		t.Fatal(err)
	}
	var database string
	if err = p.QueryRow(ctx, `SELECT current_database()`).Scan(&database); err != nil {
		t.Fatal(err)
	}
	receipt, err := r.ImportSyntheticWorkEvents(op, database, domain.UAScope{AppScope: "research", PolicyVersion: "p1"}, events, recorded)
	if err != nil || receipt.Inserted != 1 {
		t.Fatal(receipt, err)
	}
	svc, err := service.NewUATasks(r, uaIngestOptions(&now, domain.UAIngestLimits{}))
	if err != nil {
		t.Fatal(err)
	}
	emptyQ := domain.TeamReportQuery{From: "2026-08-09", To: "2026-08-10"}
	before, err := svc.TeamReport(ctx, emptyQ)
	if err != nil {
		t.Fatal(err)
	}
	if metricValue(before.Employees[0].Actions) != "0" || len(before.Sources) != 2 {
		t.Fatalf("configured empty source %+v", before)
	}
	now = time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	if _, err = r.SweepUA(op, now, 1000); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err = p.QueryRow(ctx, `SELECT count(*) FROM employee_work_event`).Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal(remaining, err)
	}
	report, err := svc.TeamReport(ctx, domain.TeamReportQuery{From: "2026-08-10", To: "2026-08-11"})
	if err != nil {
		t.Fatal(err)
	}
	if report.Coverage.Complete && report.Employees[0].Actions.Value != nil {
		t.Fatalf("erased external history advertised complete: %+v", report)
	}
	if metricValue(report.Employees[0].ClosingOpen) != "0" || report.Employees[0].Actions.Value != nil || report.Employees[0].Actions.Reason == nil || *report.Employees[0].Actions.Reason != "external_history_expired" {
		t.Fatalf("independent native/external coverage %+v", report)
	}
	if len(report.Sources) != 2 || report.Sources[1].ID != "demo-work-journal" || report.Sources[1].Label != "Тестовый журнал работ" || report.Sources[1].Coverage.Complete || !report.Sources[0].Coverage.Complete {
		t.Fatalf("retained source catalog %+v", report.Sources)
	}
	after, err := svc.TeamReport(ctx, emptyQ)
	if err != nil {
		t.Fatal(err)
	}
	if before.ViewID == after.ViewID {
		t.Fatal("TTL coverage change not fingerprinted")
	}
	detailQ := emptyQ
	detailQ.EmployeeID = &actor
	detailQ.Metric = "actions"
	detailQ.ExpectedViewID = before.ViewID
	if _, err = svc.TeamReportDetails(ctx, detailQ); err == nil {
		t.Fatal("old view accepted after TTL horizon change")
	}
	detailQ.ExpectedViewID = after.ViewID
	details, err := svc.TeamReportDetails(ctx, detailQ)
	if err != nil || details.Coverage.Complete || len(details.Items) != 0 || details.Coverage.Reason == nil || *details.Coverage.Reason != "external_history_expired" {
		t.Fatalf("expired actions details %+v %v", details, err)
	}
	detailQ.Metric = "closing_open"
	details, err = svc.TeamReportDetails(ctx, detailQ)
	if err != nil || !details.Coverage.Complete {
		t.Fatalf("native details %+v %v", details, err)
	}

}
