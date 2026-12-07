package integration

import (
	"context"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestRunAdmissionQueuedInterrupted(t *testing.T) {
	p := testDB(t)
	app := New(testConfig(), p, &fakeML{})
	ctx := legacyResearchFixtureContext()
	held, ok, e := app.store.Reserve(ctx)
	if e != nil || !ok {
		t.Fatal(ok, e)
	}
	admission, ok := held.(service.RunAdmissionLease)
	if !ok {
		held.Close()
		t.Fatal("persisted admission unavailable")
	}
	id, e := admission.Enqueue(ctx, "manual", "research", "")
	if e != nil {
		held.Close()
		t.Fatal(e)
	}
	rows, e := app.store.MLRuns(ctx, 10)
	if e != nil || len(rows) != 1 || rows[0].ID != id || rows[0].State != "queued" || rows[0].ExecutionStartedAt != nil || rows[0].EnqueuedAt == nil {
		held.Close()
		t.Fatal(rows, e)
	}
	// A second process may not reconcile an execution while its physical owner is alive.
	if e = app.store.ReconcileRuns(context.Background()); e != nil {
		held.Close()
		t.Fatal(e)
	}
	rows, _ = app.store.MLRuns(ctx, 10)
	if rows[0].State != "queued" {
		held.Close()
		t.Fatal(rows)
	}
	held.Close()
	if e = app.store.ReconcileRuns(context.Background()); e != nil {
		t.Fatal(e)
	}
	rows, e = app.store.MLRuns(ctx, 10)
	if e != nil || rows[0].State != "failed" || rows[0].FailureReasonCode == nil || *rows[0].FailureReasonCode != "process_interrupted" || rows[0].FinishedAt == nil {
		t.Fatal(rows, e)
	}
}

func TestRunAdmissionRevokedBeforeExecution(t *testing.T) {
	p := testDB(t)
	app := New(testConfig(), p, &fakeML{})
	base := context.Background()
	user := rbacReadUser(t, p, "runactor", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "runs.start", "runs.read", "risks.read", "wells.read")
	eventsExec(t, p, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, user)
	a, e := app.store.Authorization(base, user)
	if e != nil {
		t.Fatal(e)
	}
	ctx := domain.WithRBACMode(domain.WithPrincipal(base, domain.Principal{Authenticated: true, AccountID: &user, Authorization: &a}), domain.RBACEnforce)
	held, ok, e := app.store.Reserve(ctx)
	if e != nil || !ok {
		t.Fatal(e)
	}
	defer held.Close()
	admission := held.(service.RunAdmissionLease)
	id, e := admission.Enqueue(ctx, "manual", "research", "")
	if e != nil {
		t.Fatal(e)
	}
	eventsExec(t, p, `UPDATE auth_user SET authz_epoch=authz_epoch+1 WHERE id=$1`, user)
	if e = admission.StartQueued(ctx, id); e == nil {
		t.Fatal("revoked actor started execution")
	}
	if e = held.Fail(ctx, id, "access_revoked: secret SQL must never escape"); e != nil {
		t.Fatal(e)
	}
	rows, e := app.store.MLRuns(ctx, 1)
	if e != nil || len(rows) != 1 || rows[0].ExecutionStartedAt != nil || rows[0].State != "failed" || rows[0].FailureReasonCode == nil || *rows[0].FailureReasonCode != "access_revoked" || rows[0].Error == nil || *rows[0].Error != "Расчёт завершился ошибкой" {
		t.Fatal(rows, e)
	}
}

func TestRunAdmissionHTTPQueuedVisibleBeforeExecution(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	app := New(testConfig(), p, &fakeML{})
	// A physical DB barrier freezes the queued→running transaction, not the handler.
	eventsExec(t, p, `CREATE FUNCTION admission_barrier() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF OLD.status='queued' AND NEW.status='running' THEN PERFORM pg_advisory_xact_lock(74019991);END IF;RETURN NEW;END $$;CREATE TRIGGER admission_barrier BEFORE UPDATE ON ml_run FOR EACH ROW EXECUTE FUNCTION admission_barrier()`)
	barrier, e := p.Begin(ctx)
	if e != nil {
		t.Fatal(e)
	}
	defer barrier.Rollback(ctx)
	if _, e = barrier.Exec(ctx, "SELECT pg_advisory_xact_lock(74019991)"); e != nil {
		t.Fatal(e)
	}
	h := app.Handler()
	response := call(t, h, "POST", "/api/v1/ml/wells/refresh", "", 200).(map[string]any)
	if response["started"] != true || response["state"] != "queued" || response["run_id"] == nil {
		t.Fatal(response)
	}
	out := call(t, h, "GET", "/api/v1/ml/runs", "", 200).(map[string]any)
	row := out["runs"].([]any)[0].(map[string]any)
	if row["id"] != response["run_id"] || row["state"] != "queued" || row["execution_started_at"] != nil || row["enqueued_at"] == nil {
		t.Fatal(out)
	}
	call(t, h, "POST", "/api/v1/ml/wells/refresh", "", 409)
	if e = barrier.Commit(ctx); e != nil {
		t.Fatal(e)
	}
	app.Wait()
	rows, e := app.store.MLRuns(legacyResearchFixtureContext(), 1)
	if e != nil || rows[0].State != "success" || rows[0].ExecutionStartedAt == nil || rows[0].FinishedAt == nil {
		t.Fatal(rows, e)
	}
}
