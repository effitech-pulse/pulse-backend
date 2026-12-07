package integration

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func TestDeviationCompletedErasureAndObservationTombstone(t *testing.T) {
	p, s, ctx, actor, well, c, token := deviationFixture(t)
	r := postgres.New(p)
	created, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(960), ContextToken: token, AssigneeID: actor, Title: "Проверить", DueDate: "2026-12-10"})
	if e != nil {
		t.Fatal(e)
	}
	obs, e := s.CreateObservation(ctx, domain.TelemetryObservationCreate{RequestID: uaReq(961), WellID: well, SourceID: "obs", Channels: []string{"Ped_load"}, From: c.GraphFrom, To: c.GraphTo, Comment: "Персональный комментарий"})
	if e != nil {
		t.Fatal(e)
	}
	linked, e := s.LinkObservation(ctx, created.Task.ID, domain.DeviationObservationCommand{RequestID: uaReq(962), ExpectedRevision: 1, Action: "link_observation", ObservationID: obs.ID})
	if e != nil {
		t.Fatal(e)
	}
	started, e := s.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(963), ExpectedRevision: linked.Task.Revision, Action: "start"})
	if e != nil {
		t.Fatal(e)
	}
	note := "Проверено"
	if _, e = s.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(964), ExpectedRevision: started.Task.Revision, Action: "complete", CompletionNote: &note}); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_task SET completion_note=NULL WHERE task_id=$1`, created.Task.ID); e == nil {
		t.Fatal("ordinary SQL bypassed mandatory completion note")
	}
	viewer := rbacReadUser(t, p, "obs-reader", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "telemetry.observations.read")
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['wells.read','telemetry.read','integrations.read','telemetry.observations.export'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, viewer); e != nil {
		t.Fatal(e)
	}
	a, e := r.Authorization(ctx, viewer)
	if e != nil {
		t.Fatal(e)
	}
	readerCtx := domain.WithPrincipal(ctx, domain.Principal{AccountID: &viewer, Authenticated: true, Mechanism: "session", Authorization: &a})
	operator := rbacReadUser(t, p, "erase-operator", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "access.manage_global")
	operatorCtx := uaMaintenanceContext(t, p, r, ctx, operator)
	now := time.Now().UTC()
	in := domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(965), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: actor}
	if _, e = r.BeginUAErase(operatorCtx, in, now); e != nil {
		t.Fatal(e)
	}
	for _, export := range []bool{false, true} {
		page, e := s.Observations(readerCtx, well, 0, "", export)
		if e != nil || len(page.Items) != 0 {
			t.Fatal("pending erased author disclosed in list/export", page, e)
		}
	}
	if _, e = s.Observations(readerCtx, 0, obs.ID, "", false); e == nil {
		t.Fatal("pending erased author disclosed in exact observation")
	}
	entry := domain.UADeletionEntry{SubjectID: actor, RequestID: in.RequestID, RequestedAt: now}
	if e = r.ApplyUADeletion(operatorCtx, entry, domain.UALedgerWatermark{Sequence: 1, Digest: strings.Repeat("a", 64)}, now); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 100; i++ {
		progress, e := r.SweepUA(operatorCtx, now, 5)
		if e != nil {
			t.Fatal("completed deviation blocked bounded erasure", e)
		}
		if !progress.More {
			break
		}
	}
	var remaining int
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*)FROM telemetry_observation WHERE author_id=$1)+(SELECT count(*)FROM ua_deviation_observation WHERE observation_id=$2)+(SELECT count(*)FROM deviation_context WHERE actor_id=$1)+(SELECT count(*)FROM ua_erasure_work WHERE subject_id=$1 AND completed_at IS NULL)`, actor, obs.ID).Scan(&remaining); e != nil || remaining != 0 {
		t.Fatal("authored observation/context not purged", remaining, e)
	}
	var noteAfter *string
	if e = p.QueryRow(ctx, `SELECT completion_note FROM ua_task WHERE task_id=$1`, created.Task.ID).Scan(&noteAfter); e != nil || noteAfter != nil {
		t.Fatal("completed task conclusion not erased", noteAfter, e)
	}
}

func TestDeviationErasureLocksCaseBeforeTask(t *testing.T) {
	p, s, ctx, actor, _, _, token := deviationFixture(t)
	r := postgres.New(p)
	target := rbacReadUser(t, p, "surviving-assignee", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read", "telemetry.read", "integrations.read", "operating_reports.read")
	if _, e := p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)SELECT $1,$2,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k`, actor, target); e != nil {
		t.Fatal(e)
	}
	task, e := s.CreateDeviation(ctx, domain.DeviationTaskCreate{RequestID: uaReq(995), ContextToken: token, AssigneeID: target, Title: "Проверить", DueDate: "2026-12-10"})
	if e != nil {
		t.Fatal(e)
	}
	operator := rbacReadUser(t, p, "erase-operator", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "access.manage_global")
	operatorCtx := uaMaintenanceContext(t, p, r, ctx, operator)
	now := time.Now().UTC()
	in := domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(996), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: actor}
	if _, e = r.BeginUAErase(operatorCtx, in, now); e != nil {
		t.Fatal(e)
	}
	if e = r.ApplyUADeletion(operatorCtx, domain.UADeletionEntry{SubjectID: actor, RequestID: in.RequestID, RequestedAt: now}, domain.UALedgerWatermark{Sequence: 1, Digest: strings.Repeat("a", 64)}, now); e != nil {
		t.Fatal(e)
	}
	holder, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	var pid int
	if e = holder.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&pid); e != nil {
		t.Fatal(e)
	}
	if _, e = holder.Exec(ctx, `SELECT 1 FROM ua_deviation_case WHERE open_task_id=$1 FOR UPDATE`, task.Task.ID); e != nil {
		t.Fatal(e)
	}
	done := make(chan error, 1)
	go func() { _, e := r.SweepUA(operatorCtx, now, 1000); done <- e }()
	defer func() {
		_ = holder.Rollback(context.Background())
		if e := <-done; e != nil {
			t.Error(e)
		}
	}()
	equipmentWaitBlocked(t, p, pid)
	probe, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer probe.Rollback(ctx)
	if _, e = probe.Exec(ctx, `SELECT task_id FROM ua_task WHERE task_id=$1 FOR SHARE NOWAIT`, task.Task.ID); e != nil {
		t.Fatal("erasure acquired task before blocked case", e)
	}
}

func TestDeviationMixedModelErasureRespectsBatch(t *testing.T) {
	f := newModelReviewRig(t)
	if _, err := f.publishE("watch", true); err != nil {
		t.Fatal(err)
	}
	ctx := f.system
	if _, err := f.p.Exec(ctx, `INSERT INTO telemetry_observation(app_scope,cohort_version,well_id,source_id,channels,from_at,to_at,comment,author_id,request_id,fingerprint)
VALUES('research','',$1,'field',ARRAY['Ped_load'],now()-interval '1 hour',now(),'Проверено',$2,$3,decode(repeat('00',32),'hex'))`, f.members[0].ID, f.owner, uaReq(99110)); err != nil {
		t.Fatal(err)
	}
	countSlots := func() int {
		t.Helper()
		var n int
		if err := f.p.QueryRow(ctx, `SELECT count(*) FROM ua_model_task_state s JOIN ua_task t ON t.task_id=s.open_task_id WHERE t.assignee_id=$1`, f.owner).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := countSlots()
	if before < 2 {
		t.Fatal("fixture missing open model checks", before)
	}
	operator := rbacReadUser(t, f.p, "erase-mixed", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "access.manage_global")
	operatorCtx := uaMaintenanceContext(t, f.p, f.r, ctx, operator)
	now := time.Now().UTC()
	in := domain.UAEraseSubjectInput{UAOperatorExpected: domain.UAOperatorExpected{RequestID: uaReq(99111), ExpectedPolicy: "p1", ExpectedGeneration: 1}, SubjectID: f.owner}
	if _, err := f.r.BeginUAErase(operatorCtx, in, now); err != nil {
		t.Fatal(err)
	}
	if err := f.r.ApplyUADeletion(operatorCtx, domain.UADeletionEntry{SubjectID: f.owner, RequestID: in.RequestID, RequestedAt: now}, domain.UALedgerWatermark{Sequence: 1, Digest: strings.Repeat("a", 64)}, now); err != nil {
		t.Fatal(err)
	}
	progress, err := f.r.SweepUA(operatorCtx, now, 2)
	if err != nil || progress.Changed != 2 {
		t.Fatalf("mixed erasure: changed=%d err=%v", progress.Changed, err)
	}
	if after := countSlots(); after != before-1 {
		t.Fatalf("expected one observation and one model slot in batch: before=%d after=%d", before, after)
	}
}
