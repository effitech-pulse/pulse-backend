package integration

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

const standSeedTarget = "34ac3f36-719a-40c3-8409-b2c18de18730"

func standSeedRegister(t *testing.T, r *postgres.Repository) {
	t.Helper()
	raw, e := os.ReadFile("../../configs/stand-seed-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var c domain.StandSeedConfig
	if e = json.Unmarshal(raw, &c); e != nil {
		t.Fatal(e)
	}
	p, e := service.PlanStandSeed(c)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.RegisterStandSeedManifest(context.Background(), standSeedTarget, p); e != nil {
		t.Fatal(e)
	}
}
func TestStandSeedJournalAtomicCAS(t *testing.T) {
	p := testDB(t)
	r := postgres.New(p)
	ctx := context.Background()
	standSeedRegister(t, r)
	request := domain.StandSeedRequest{RequestID: uaReq(800), ExpectedRevision: 3, Body: json.RawMessage(`{"kind":"well","key":"SKW-0001"}`)}
	hash, e := domain.StandSeedRequestCommitment(request)
	if e != nil {
		t.Fatal(e)
	}
	op, e := r.BeginStandSeedOperation(ctx, standSeedTarget, "catalog:1", request, hash)
	if e != nil {
		t.Fatal(e)
	}
	changed := request
	changed.ExpectedRevision = 4
	if _, e = r.BeginStandSeedOperation(ctx, standSeedTarget, "catalog:1", changed, hash); e == nil {
		t.Fatal("changed request revision replayed")
	}
	receipt := domain.StandSeedReceipt{ReceiptID: uaReq(801), Payload: json.RawMessage(`{"recorded":true}`), Objects: []domain.StandSeedObject{{Kind: "well", Key: "SKW-0001", ObjectID: 1, OriginalRevision: 3, OriginalSHA256: strings.Repeat("a", 64)}, {Kind: "well", Key: "SKW-0002", ObjectID: 1, OriginalRevision: 3, OriginalSHA256: strings.Repeat("a", 64)}}}
	if e = r.CompleteStandSeedOperation(ctx, op, receipt); e == nil {
		t.Fatal("duplicate object ID accepted")
	}
	var count int
	if e = p.QueryRow(ctx, `SELECT count(*) FROM stand_seed_object`).Scan(&count); e != nil || count != 0 {
		t.Fatal("partial object mapping committed", count, e)
	}
	receipt.Objects = receipt.Objects[:1]
	if e = r.CompleteStandSeedOperation(ctx, op, receipt); e != nil {
		t.Fatal(e)
	}
	if e = r.CompleteStandSeedOperation(ctx, op, receipt); e != nil {
		t.Fatal("identical completion replay", e)
	}
	receipt.Objects[0].OriginalRevision = 4
	if e = r.CompleteStandSeedOperation(ctx, op, receipt); e == nil {
		t.Fatal("changed receipt accepted")
	}
	replay, e := r.BeginStandSeedOperation(ctx, standSeedTarget, "catalog:1", request, hash)
	if e != nil || replay.State != "completed" || replay.Receipt == nil {
		t.Fatal("completed receipt not read back", e)
	}
}
func TestStandSeedOldUAContextPreserved(t *testing.T) {
	p, _, ctx, actor := uaTasksFixture(t)
	r := postgres.New(p)
	if _, e := p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,k FROM auth_user_role CROSS JOIN unnest(ARRAY['wells.read','wells.update'])k WHERE user_id=$1 ON CONFLICT DO NOTHING`, actor); e != nil {
		t.Fatal(e)
	}
	actorAuth, e := r.Authorization(ctx, actor)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &actorAuth}), domain.RBACEnforce)
	wells := []domain.Well{}
	for i := 0; i < 1100; i++ {
		u := int64(-930000 - i)
		w, e := r.CreateWell(legacyResearchFixtureContext(), domain.Well{UnitekID: &u, ArmitsID: &u, FundType: "operational", Active: true})
		if e != nil {
			t.Fatal(e)
		}
		wells = append(wells, w)
	}
	old, e := r.CaptureFund(ctx, standSeedCaptureInput(t, ctx, r, "dev100-v1", wells[:100]))
	if e != nil {
		t.Fatal(e)
	}
	oldScope, e := service.NewFundScope(ctx, r, old.Version)
	if e != nil {
		t.Fatal(e)
	}
	opts := service.UAOptions{AuthMode: "local", Scope: oldScope, Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Работа в Pulse", EmployeeRecipients: []string{"Руководитель"}}, Now: func() time.Time { return time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC) }}
	before, e := service.NewUATasks(r, opts)
	if e != nil {
		t.Fatal(e)
	}
	created, e := before.Create(ctx, domain.UATaskCreate{RequestID: uaReq(810), Visibility: "personal", Title: "Сохранить старое поручение", DueDate: "2026-11-05", WellIDs: []int64{wells[0].ID}, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}

	manager := rbacReadUser(t, p, "old-manager", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.work.employee.read", "ua.tasks.employee.manage", "wells.read")
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1');`, manager); e != nil {
		t.Fatal(e)
	}
	for _, permission := range []string{"ua.work.employee.read", "ua.tasks.employee.manage"} {
		if _, e = p.Exec(ctx, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)VALUES($1,$2,$3,'cohort','dev100-v1','organization')`, manager, actor, permission); e != nil {
			t.Fatal(e)
		}
	}
	managerAuth, e := r.Authorization(ctx, manager)
	if e != nil {
		t.Fatal(e)
	}
	managerCtx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &manager, Authenticated: true, Mechanism: "session", Authorization: &managerAuth}), domain.RBACEnforce)
	managed, e := before.Create(managerCtx, domain.UATaskCreate{RequestID: uaReq(814), Visibility: "managed", AssigneeID: &actor, Title: "Старое поручение руководителя", DueDate: "2026-11-05", WellIDs: []int64{wells[0].ID}, WellsInput: true})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = before.Get(managerCtx, created.Task.ID); e == nil {
		t.Fatal("manager read old personal task")
	}
	history, e := before.History(ctx, created.Task.ID, domain.UAPageQuery{})
	if e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES($1,'old-cohort','cohort','dev100-v1','2020-01-01'),($2,'old-cohort','cohort','dev100-v1','2020-01-01')`, actor, manager); e != nil {
		t.Fatal(e)
	}
	var facts string
	if e = p.QueryRow(ctx, `SELECT jsonb_build_object('notice',(SELECT jsonb_agg(to_jsonb(n)) FROM ua_policy_notice n),'task',(SELECT to_jsonb(t) FROM ua_task t WHERE task_id=$1),'grants',(SELECT jsonb_agg(to_jsonb(g)) FROM ua_employee_grant g),'enrollment',(SELECT jsonb_agg(to_jsonb(e) ORDER BY subject_id) FROM ua_enrollment e))::text`, created.Task.ID).Scan(&facts); e != nil {
		t.Fatal(e)
	}
	// A legitimate manual metadata revision between captures must not corrupt source bindings.
	if _, e = p.Exec(ctx, `UPDATE well SET responsible='Сохранённая ручная правка',revision=revision+1 WHERE id=$1`, wells[0].ID); e != nil {
		t.Fatal(e)
	}
	wells[0].Revision++
	active, e := r.CaptureFund(ctx, standSeedCaptureInput(t, ctx, r, "stand-fleet-v1", wells))
	if e != nil {
		t.Fatal(e)
	}
	standSeedRegister(t, r)
	capture := domain.StandSeedContextCapture{ActiveVersion: active.Version, SourceVersion: old.Version, ActiveSHA256: active.ManifestSHA256, SourceSHA256: old.ManifestSHA256, ActorIDs: []int64{actor, manager}}
	body, _ := json.Marshal(capture)
	request := domain.StandSeedRequest{RequestID: uaReq(811), Body: body}
	hash, _ := domain.StandSeedRequestCommitment(request)
	op, e := r.BeginStandSeedOperation(ctx, standSeedTarget, "ua-context:dev100-v1:stand-fleet-v1", request, hash)
	if e != nil {
		t.Fatal(e)
	}
	if e = r.PublishStandSeedUAContext(ctx, op, capture); e != nil {
		t.Fatal(e)
	}
	activeScope, e := service.NewFundScope(ctx, r, active.Version)
	if e != nil {
		t.Fatal(e)
	}
	r.WithUAProducer("cohort", active.Version, "api")
	opts.Scope = activeScope
	opts.ContextResolver = r
	after, e := service.NewUATasks(r, opts)
	if e != nil {
		t.Fatal(e)
	}
	if _, e = after.Get(managerCtx, managed.Task.ID); e != nil {
		t.Fatal("old manager grant lost", e)
	}
	if _, e = after.Get(managerCtx, created.Task.ID); e == nil {
		t.Fatal("personal ownership leaked at cutover")
	}
	got, e := after.Get(ctx, created.Task.ID)
	if e != nil || got.ID != created.Task.ID {
		t.Fatal("old task orphaned", e)
	}
	historyAfter, e := after.History(ctx, created.Task.ID, domain.UAPageQuery{})
	if e != nil {
		t.Fatal(e)
	}
	a, _ := json.Marshal(history)
	b, _ := json.Marshal(historyAfter)
	if string(a) != string(b) {
		t.Fatal("history changed at cutover")
	}
	var afterFacts string
	if e = p.QueryRow(ctx, `SELECT jsonb_build_object('notice',(SELECT jsonb_agg(to_jsonb(n)) FROM ua_policy_notice n),'task',(SELECT to_jsonb(t) FROM ua_task t WHERE task_id=$1),'grants',(SELECT jsonb_agg(to_jsonb(g)) FROM ua_employee_grant g),'enrollment',(SELECT jsonb_agg(to_jsonb(e) ORDER BY subject_id) FROM ua_enrollment e))::text`, created.Task.ID).Scan(&afterFacts); e != nil || facts != afterFacts {
		t.Fatal("old private rows changed", e)
	}
	// Actual background paths must keep old source enrollment while new actors use aggregate.
	newcomer := rbacReadUser(t, p, "new-operator", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read")
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1');`, newcomer); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_enrollment(subject_id,cohort_id,app_scope,cohort_version,enabled_from)VALUES($1,'new-cohort','cohort','stand-fleet-v1','2020-01-01')`, newcomer); e != nil {
		t.Fatal(e)
	}
	newAuth, e := r.Authorization(ctx, newcomer)
	if e != nil {
		t.Fatal(e)
	}
	newCtx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &newcomer, Authenticated: true, Mechanism: "session", Authorization: &newAuth}), domain.RBACEnforce)
	newScope, e := r.ResolveStandSeedUAContext(newCtx, active.Version, newcomer)
	if e != nil || newScope.CohortVersion != active.Version || len(newScope.WellIDs) != 1100 {
		t.Fatal("new actor inherited old context", e)
	}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET collection=true,cutoff_at='2020-01-01'`); e != nil {
		t.Fatal(e)
	}
	r.WithUAClock(opts.Now)
	if _, e = after.Create(newCtx, domain.UATaskCreate{RequestID: uaReq(815), Visibility: "personal", Title: "Новый фонд", DueDate: "2026-11-05", WellIDs: []int64{wells[100].ID}, WellsInput: true}); e != nil {
		t.Fatal("new actor cannot use aggregate", e)
	}
	resolved, e := r.ResolveStandSeedUAContext(ctx, active.Version, actor)
	if e != nil || resolved.CohortVersion != old.Version || len(resolved.WellIDs) != 100 {
		t.Fatal("wrong source context", e)
	}
	forged := resolved
	forged.Principal, _ = domain.CurrentPrincipal(ctx)
	forged.PolicyVersion = "p1"
	forged.WellIDs = append(forged.WellIDs, wells[100].ID)
	if _, e = r.GetTask(ctx, forged, created.Task.ID); e == nil {
		t.Fatal("forged widened context accepted")
	}
	if _, e = after.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(812), ExpectedRevision: 1, Action: "start"}); e != nil {
		t.Fatal("old command denied", e)
	}

	var sourceContext, outboxContext string
	if e = p.QueryRow(ctx, `SELECT cohort_version FROM ua_source_fact WHERE actor_account_id=$1 AND source_kind='task_command' ORDER BY source_recorded_at DESC,source_revision DESC LIMIT 1`, actor).Scan(&sourceContext); e != nil || sourceContext != "dev100-v1" {
		t.Fatal("no-origin old source fact misplaced", sourceContext, e)
	}
	if e = p.QueryRow(ctx, `SELECT cohort_version FROM ua_capture_outbox WHERE source_actor_id=$1 AND source_kind='task_command' LIMIT 1`, actor).Scan(&outboxContext); e != nil || outboxContext != "dev100-v1" {
		t.Fatal("no-origin old outbox misplaced", outboxContext, e)
	}
	if e = p.QueryRow(ctx, `SELECT cohort_version FROM ua_source_fact WHERE actor_account_id=$1 AND source_kind='task_command' LIMIT 1`, newcomer).Scan(&sourceContext); e != nil || sourceContext != "stand-fleet-v1" {
		t.Fatal("new source context misplaced", sourceContext, e)
	}
	if e = r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal("background maintenance", e)
	}
	var oldFacts, newFacts, heartbeats int
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*)FROM ua_eligibility_day WHERE subject_id=$1 AND cohort_version='dev100-v1'),(SELECT count(*)FROM ua_eligibility_day WHERE subject_id=$2 AND cohort_version='stand-fleet-v1'),(SELECT count(*)FROM ua_collector_state WHERE cohort_version IN('dev100-v1','stand-fleet-v1'))`, actor, newcomer).Scan(&oldFacts, &newFacts, &heartbeats); e != nil || oldFacts == 0 || newFacts == 0 || heartbeats != 2 {
		t.Fatal("old background context orphaned", oldFacts, newFacts, heartbeats, e)
	}
	if _, e = p.Exec(ctx, `DELETE FROM ua_policy_notice WHERE subject_id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e = after.Command(ctx, created.Task.ID, domain.UATaskCommand{RequestID: uaReq(816), ExpectedRevision: 2, Action: "complete", CompletionNote: ptr("Готово")}); e == nil {
		t.Fatal("revoked notice accepted")
	}
	var outboxBefore, outboxAfter int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_capture_outbox WHERE source_actor_id=$1`, actor).Scan(&outboxBefore); e != nil {
		t.Fatal(e)
	}
	if _, e = r.PatchWell(ctx, wells[0].ID, domain.WellPatch{Responsible: domain.Field[string]{Present: true, Value: "Проверка отозванного notice"}}); e != nil {
		t.Fatal(e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_capture_outbox WHERE source_actor_id=$1`, actor).Scan(&outboxAfter); e != nil || outboxBefore != outboxAfter {
		t.Fatal("notice-revoked source captured", outboxBefore, outboxAfter, e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, actor); e != nil {
		t.Fatal(e)
	}
	if _, e = after.Create(ctx, domain.UATaskCreate{RequestID: uaReq(813), Visibility: "personal", Title: "Нельзя новый фонд", DueDate: "2026-11-05", WellIDs: []int64{wells[100].ID}, WellsInput: true}); e == nil {
		t.Fatal("old account reached new well")
	}
	if _, e = p.Exec(ctx, `UPDATE ua_employee_grant SET revoked_at=now(),revision=revision+1 WHERE viewer_id=$1 AND subject_id=$2 AND permission IN('ua.work.employee.read','ua.tasks.employee.manage')`, manager, actor); e != nil {
		t.Fatal(e)
	}
	if _, e = after.Get(managerCtx, managed.Task.ID); e == nil {
		t.Fatal("revoked old grant accepted")
	}
	r.WithUAClock(func() time.Time { return opts.Now().AddDate(0, 0, 1) })
	if e = r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	var managerEligible int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_eligibility_day WHERE subject_id=$1 AND feature='ua_tasks' AND day='2026-11-05'`, manager).Scan(&managerEligible); e != nil || managerEligible != 0 {
		t.Fatal("revoked old grant remained eligible", managerEligible, e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET organization_scope='{"kind":"ngdu","ngdu_id":999,"department_id":null}' WHERE id=$1`, actor); e != nil {
		t.Fatal(e)
	}
	current, e := r.Authorization(context.Background(), actor)
	if e != nil {
		t.Fatal(e)
	}
	changedCtx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{AccountID: &actor, Authenticated: true, Mechanism: "session", Authorization: &current}), domain.RBACEnforce)
	if _, e = r.ResolveStandSeedUAContext(changedCtx, active.Version, actor); e == nil {
		t.Fatal("current scope without old intersection accepted")
	}
	r.WithUAClock(func() time.Time { return opts.Now().AddDate(0, 0, 2) })
	if e = r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	var deniedEligible int
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_eligibility_day WHERE subject_id=$1 AND day='2026-11-06'`, actor).Scan(&deniedEligible); e != nil || deniedEligible != 0 {
		t.Fatal("narrowed old actor still eligible", deniedEligible, e)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=false WHERE id=$1`, newcomer); e != nil {
		t.Fatal(e)
	}
	r.WithUAClock(func() time.Time { return opts.Now().AddDate(0, 0, 3) })
	if e = r.UAMaintenanceTick(ctx); e != nil {
		t.Fatal(e)
	}
	if e = p.QueryRow(ctx, `SELECT count(*)FROM ua_eligibility_day WHERE subject_id=$1 AND day='2026-11-07'`, newcomer).Scan(&deniedEligible); e != nil || deniedEligible != 0 {
		t.Fatal("inactive new actor still eligible", deniedEligible, e)
	}
	if _, e = p.Exec(ctx, `ALTER TABLE app_cohort DISABLE TRIGGER app_cohort_immutable`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE app_cohort SET manifest_sha256=repeat('b',64) WHERE version='dev100-v1'`); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `ALTER TABLE app_cohort ENABLE TRIGGER app_cohort_immutable`); e != nil {
		t.Fatal(e)
	}
	if _, e = r.ResolveStandSeedUAContext(managerCtx, active.Version, manager); e == nil {
		t.Fatal("changed source manifest hash accepted")
	}
	if e = r.UAMaintenanceTick(ctx); e == nil {
		t.Fatal("tampered source produced background heartbeat")
	}

}
