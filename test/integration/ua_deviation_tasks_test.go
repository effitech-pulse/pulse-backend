package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func deviationFixture(t *testing.T) (*pgxpool.Pool, *service.UATasks, context.Context, int64, int64, domain.DeviationContext, string) {
	t.Helper()
	p, s, ctx, actor := uaTasksFixture(t)
	r := postgres.New(p)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage','wells.read','telemetry.read','integrations.read','operating_reports.read','telemetry.observations.read','telemetry.observations.create','telemetry.observations.export'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)SELECT $1,$1,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k`, actor); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithPrincipal(ctx, domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &a})
	var well int64
	if e = p.QueryRow(ctx, `INSERT INTO well(well_number,unitek_id,ngdu,department)VALUES('observation',9001,1,1) RETURNING id`).Scan(&well); e != nil {
		t.Fatal(e)
	}
	pair := domain.DeviationPair{PairID: "load", SourceID: "obs", MeasurementFieldID: "obs:Ped_load", SetpointFieldID: "obs:set_Underload_setting", MeasurementChannel: "Ped_load", SetpointChannel: "set_Underload_setting", RunningField: "F_out", RunningThreshold: 1, Unit: "%", SetpointUnit: "%", AbsoluteUnit: "п.п.", Direction: "below", MaxAgeSeconds: 3600, MappingVersion: "1"}
	source := domain.TelemetrySource{ID: "obs", Mappings: []domain.Mapping{{Parameter: "Ped_load", Unit: "%"}, {Parameter: "set_Underload_setting", Unit: "%", IsSet: true}, {Parameter: "F_out", Unit: "Hz"}}}
	sourceRaw, _ := json.Marshal(source)
	pairRaw, _ := json.Marshal(pair)
	if _, e = p.Exec(ctx, `INSERT INTO telemetry_source(id,config)VALUES('obs',$1);`, sourceRaw); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO deviation_pair(pair_id,source_id,config)VALUES('load','obs',$1)`, pairRaw); e != nil {
		t.Fatal(e)
	}
	at := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	if _, e = p.Exec(ctx, `INSERT INTO telemetry_measurement(well_id,measured_at,values,quality,source_id)VALUES($1,$2,'{"Ped_load":40,"F_out":50}','good','obs')`, "pulse:"+fmt.Sprint(well), at); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO telemetry_setpoint(source_id,profile_version,well_id,field_id,valid_from,value,quality)VALUES('obs',1,$1,'set_Underload_setting',$2,65,'good')`, well, at.Add(-time.Hour)); e != nil {
		t.Fatal(e)
	}
	report, e := r.ReadDeviationReport(ctx, domain.OperatingPolicy{AppScope: "research"}, domain.DeviationQuery{AsOf: at.Add(time.Minute), PairID: "load", Direction: "below", Mode: "absolute", Threshold: 10, View: "deviations"}, []domain.OperatingWell{{WellID: domain.PassportID(well)}})
	if e != nil || len(report.Items) != 1 {
		t.Fatal(report, e)
	}
	if e = r.IssueDeviationTokens(ctx, domain.OperatingPolicy{AppScope: "research"}, report.Items); e != nil {
		t.Fatal(e)
	}
	return p, s, ctx, actor, well, *report.Items[0].Context, report.Items[0].ContextToken
}
func TestDeviationAssignmentRaceReplayResultAndObservations(t *testing.T) {
	p, s, ctx, actor, well, c, token := deviationFixture(t)
	in := domain.DeviationTaskCreate{RequestID: uaReq(900), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"}
	var wg sync.WaitGroup
	outs := make(chan domain.DeviationTaskResult, 2)
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			x := in
			x.RequestID = uaReq(900 + i)
			out, e := s.CreateDeviation(ctx, x)
			outs <- out
			errs <- e
		}(i)
	}
	wg.Wait()
	close(outs)
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatal(e)
		}
	}
	var task domain.UATask
	created := 0
	for out := range outs {
		if task.ID != 0 && task.ID != out.Task.ID {
			t.Fatal("duplicate created")
		}
		task = out.Task
		if out.Disposition == "created" {
			created++
		}
	}
	if created != 1 {
		t.Fatal(created)
	}
	replay, e := s.CreateDeviation(ctx, in)
	if e != nil || !replay.Replay || replay.Task.ID != task.ID {
		t.Fatal(replay, e)
	}
	in.Title = "Другое"
	if _, e = s.CreateDeviation(ctx, in); e == nil {
		t.Fatal("conflicting request accepted")
	}
	obsIn := domain.TelemetryObservationCreate{RequestID: uaReq(910), WellID: well, SourceID: "obs", Channels: []string{"Ped_load"}, From: c.GraphFrom, To: c.GraphTo, Comment: "Проверена нагрузка"}
	obs, e := s.CreateObservation(ctx, obsIn)
	if e != nil {
		t.Fatal(e)
	}
	again, e := s.CreateObservation(ctx, obsIn)
	if e != nil || again.ID != obs.ID {
		t.Fatal(again, e)
	}
	link := domain.DeviationObservationCommand{RequestID: uaReq(911), ExpectedRevision: task.Revision, Action: "link_observation", ObservationID: obs.ID}
	linked, e := s.LinkObservation(ctx, task.ID, link)
	if e != nil || len(linked.Task.Observations) != 1 {
		t.Fatal(linked, e)
	}
	if _, e = s.LinkObservation(ctx, task.ID, link); e != nil {
		t.Fatal(e)
	}
	started, e := s.Command(ctx, task.ID, domain.UATaskCommand{RequestID: uaReq(912), ExpectedRevision: linked.Task.Revision, Action: "start"})
	if e != nil {
		t.Fatal(e)
	}
	note := "Недогрузка подтверждена"
	completed, e := s.Command(ctx, task.ID, domain.UATaskCommand{RequestID: uaReq(913), ExpectedRevision: started.Task.Revision, Action: "complete", CompletionNote: &note})
	if e != nil {
		t.Fatal(e)
	}
	results, e := s.DeviationResults(ctx, well, c.MeasurementFieldID, c.SetpointFieldID)
	if e != nil || results.Open != nil || results.LatestCompleted == nil || *results.LatestCompleted.Completion.Note != note {
		t.Fatal(results, e)
	}
	if _, e = s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(914), ContextToken: token, AssigneeID: actor, Title: "Повторная проверка", DueDate: "2026-12-11"}); e != nil {
		t.Fatal(e)
	}
	if _, e = s.Command(ctx, task.ID, domain.UATaskCommand{RequestID: uaReq(915), ExpectedRevision: completed.Task.Revision, Action: "reopen", Reason: "Повтор", DueDate: "2026-12-11"}); e == nil {
		t.Fatal("reopened into duplicate")
	}
	enriched, e := s.EnrichDeviationRows(ctx, domain.DeviationQuery{PairID: "load", View: "checks"}, []domain.DeviationRow{{WellID: domain.PassportID(well)}, {WellID: 999999}})
	if e != nil || len(enriched) != 1 || enriched[0].Results.Open == nil || enriched[0].Results.LatestCompleted == nil || len(enriched[0].Results.LatestCompleted.Observations) != 1 {
		t.Fatal(enriched, e)
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_deviation_task`).Scan(&count); e != nil || count != 2 {
		t.Fatal(count, e)
	}
}
func TestDeviationSourceChangedAndACLRevoked(t *testing.T) {
	p, s, ctx, actor, _, _, token := deviationFixture(t)
	in := domain.DeviationTaskCreate{RequestID: uaReq(920), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"}
	created, e := s.CreateDeviation(ctx, in)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE telemetry_measurement SET values='{"Ped_load":35,"F_out":50}'`); e != nil {
		t.Fatal(e)
	}
	in.RequestID = uaReq(921)
	if _, e = s.CreateDeviation(ctx, in); e == nil {
		t.Fatal("changed context accepted")
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='integrations.read'`); e != nil {
		t.Fatal(e)
	}
	in.RequestID = uaReq(920)
	if _, e = s.CreateDeviation(ctx, in); e == nil {
		t.Fatal("replay bypassed source revocation")
	}
	if _, e = s.Get(ctx, created.Task.ID); e == nil {
		t.Fatal("task context leaked after source revocation")
	}
}

func TestDeviationSavedTaskSurvivesDictionaryRoleChange(t *testing.T) {
	p, tasks, ctx, actor, well, basis, token := deviationFixture(t)
	created, err := tasks.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(99701), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
	if err != nil {
		t.Fatal(err)
	}
	var source domain.TelemetrySource
	var raw []byte
	if err = p.QueryRow(ctx, `SELECT config FROM telemetry_source WHERE id='obs'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &source); err != nil {
		t.Fatal(err)
	}
	source.Mappings[0].ReportField = &domain.SourceFieldOptions{Name: "Нагрузка", Type: "number", Purpose: "attribute"}
	raw, _ = json.Marshal(source)
	if _, err = p.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
		t.Fatal(err)
	}
	task, err := tasks.Get(ctx, created.Task.ID)
	if err != nil || task.DeviationContext == nil || task.DeviationContext.Fact != basis.Fact {
		t.Fatalf("saved task lost: %+v %v", task, err)
	}
	page, err := tasks.List(ctx, domain.UATaskQuery{View: "self"})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("saved task broke list: %+v %v", page, err)
	}
	if _, err = tasks.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(99702), ContextToken: token, AssigneeID: actor, Title: "Новая проверка", DueDate: "2026-12-10"}); err == nil {
		t.Fatal("new calculation allowed after role change")
	}
	started, err := tasks.Command(ctx, task.ID, domain.UATaskCommand{RequestID: uaReq(99703), ExpectedRevision: task.Revision, Action: "start"})
	if err != nil {
		t.Fatal(err)
	}
	note := "Исторический замер проверен"
	completed, err := tasks.Command(ctx, task.ID, domain.UATaskCommand{RequestID: uaReq(99704), ExpectedRevision: started.Task.Revision, Action: "complete", CompletionNote: &note})
	if err != nil {
		t.Fatal(err)
	}
	history, err := tasks.History(ctx, task.ID, domain.UAPageQuery{})
	if err != nil || len(history.Items) != 3 {
		t.Fatalf("saved history lost: %+v %v", history, err)
	}
	results, err := tasks.DeviationResults(ctx, well, basis.MeasurementFieldID, basis.SetpointFieldID)
	if err != nil || results.LatestCompleted == nil || results.LatestCompleted.ID != completed.Task.ID {
		t.Fatalf("saved result lost: %+v %v", results, err)
	}
	rows, err := tasks.EnrichDeviationRows(ctx, domain.DeviationQuery{PairID: "load", View: "checks"}, []domain.DeviationRow{{WellID: domain.PassportID(well)}})
	if err != nil || len(rows) != 1 || rows[0].Results.LatestCompleted == nil {
		t.Fatalf("saved checks lost: %+v %v", rows, err)
	}
	// Keeping the snapshot readable does not bypass channel existence.
	source.Mappings[0].Parameter = "other_channel"
	missingChannel, _ := json.Marshal(source)
	if _, err = p.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, missingChannel); err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Get(ctx, task.ID); err == nil {
		t.Fatal("saved task bypassed current channel binding")
	}
	if _, err = p.Exec(ctx, `UPDATE telemetry_source SET config=$1 WHERE id='obs'`, raw); err != nil {
		t.Fatal(err)
	}
	if _, err = p.Exec(ctx, `UPDATE deviation_pair SET enabled=false WHERE pair_id='load'`); err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Get(ctx, task.ID); err == nil {
		t.Fatal("saved task bypassed disabled pair")
	}
	if _, err = p.Exec(ctx, `UPDATE deviation_pair SET enabled=true WHERE pair_id='load'`); err != nil {
		t.Fatal(err)
	}
	// Current permissions still guard historical evidence.
	if _, err = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key='integrations.read'`); err != nil {
		t.Fatal(err)
	}
	if _, err = tasks.Get(ctx, task.ID); err == nil {
		t.Fatal("saved task bypassed current source ACL")
	}
}
