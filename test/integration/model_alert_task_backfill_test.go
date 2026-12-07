package integration

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
)

func TestModelAlertTaskBackfillCurrentReviewPreserved(t *testing.T) {
	for _, status := range []string{"in_progress", "closed"} {
		t.Run(status, func(t *testing.T) {
			p := testDB(t)
			ctx := legacyResearchFixtureContext()
			r := postgres.New(p)
			actor := rbacReadUser(t, p, "Орлова Валерия Ивановна", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.tasks.self", "wells.read", "risks.read", "alerts.read", "alerts.review")
			w, e := r.CreateWell(ctx, domain.Well{NGDU: 1, Department: 4, Active: true, FundType: "operational", Responsible: ptr("Орлова Валерия Ивановна")})
			if e != nil {
				t.Fatal(e)
			}
			if _, e = p.Exec(ctx, `UPDATE ua_activation SET tasks=true,restore_ready=true,policy_approved=true,policy_version='p1',cutoff_at=now()`); e != nil {
				t.Fatal(e)
			}
			if _, e = p.Exec(ctx, `INSERT INTO app_cohort(version,manifest_sha256,expected_count)VALUES('source-one',repeat('a',64),1)`); e != nil {
				t.Fatal(e)
			}
			if _, e = p.Exec(ctx, `INSERT INTO app_cohort_member(version,well_id,unitek_id,revision)VALUES('source-one',$1,1001,1)`, w.ID); e != nil {
				t.Fatal(e)
			}
			var run, alert int64
			if e = p.QueryRow(ctx, `INSERT INTO ml_run(status,trigger,profile,cohort_version)VALUES('done','test','cohort','source-one')RETURNING id`).Scan(&run); e != nil {
				t.Fatal(e)
			}
			if e = p.QueryRow(ctx, `INSERT INTO ml_alert(run_id,app_well_id,unitek_id,risk,status)VALUES($1,$2,1001,.8,'acknowledged')RETURNING id`, run, w.ID).Scan(&alert); e != nil {
				t.Fatal(e)
			}
			sid := "snapshot-one"
			now := time.Now().UTC()
			snapshot := domain.CohortSnapshot{Profile: "cohort", CohortVersion: "source-one", RunID: &run, SnapshotID: &sid, AsOf: &now, OutcomeCompleteness: "complete", Outcomes: []domain.CohortOutcome{{AppWellID: w.ID, Metadata: w, Status: "scored", ReasonCode: "scored", Result: &domain.UploadResult{Verdict: "watch"}}}}
			raw, _ := json.Marshal(snapshot)
			if _, e = p.Exec(ctx, `INSERT INTO ml_run_snapshot(run_id,snapshot_id,format_version,cohort_version,as_of,provenance_status,output_sha256,snapshot)VALUES($1,$2,1,'source-one',now(),'partial',repeat('b',64),$3)`, run, sid, raw); e != nil {
				t.Fatal(e)
			}
			conclusion := ""
			if status == "closed" {
				conclusion = "confirmed"
			}
			state := domain.ReviewState{Revision: 2, Status: status, Owner: "Орлова", Conclusion: conclusion, UpdatedAt: &now}
			stateRaw, _ := json.Marshal(state)
			if _, e = p.Exec(ctx, `INSERT INTO case_review(kind,target_id,alert_id,well_id,state,revision)VALUES('alert',$1,$2,$3,$4,2)`, fmt.Sprint(alert), alert, w.ID, stateRaw); e != nil {
				t.Fatal(e)
			}
			if _, e = p.Exec(ctx, `INSERT INTO review_event(kind,target_id,revision,request_id,fingerprint,created_at,actor,comment,before_state,after_state)VALUES('alert',$1,2,'human-existing','existing',now(),'{}','Проверено на месте','{}',$2)`, fmt.Sprint(alert), stateRaw); e != nil {
				t.Fatal(e)
			}
			var before string
			if e = p.QueryRow(ctx, `SELECT jsonb_build_object('snapshot',(SELECT to_jsonb(s) FROM ml_run_snapshot s),'review',(SELECT to_jsonb(c) FROM case_review c),'events',(SELECT jsonb_agg(to_jsonb(e))FROM review_event e))::text`).Scan(&before); e != nil {
				t.Fatal(e)
			}
			scope := domain.UAScope{AppScope: "research", PolicyVersion: "p1"}
			input := domain.ModelTaskOperatorInput{Action: "backfill-latest", SourceCohortVersion: "source-one"}
			if _, e = r.ModelAlertTaskOperator(context.Background(), scope, input); e == nil {
				t.Fatal("unbound operator accepted")
			}
			operator := uaMaintenanceContext(t, p, r, ctx, actor)
			preview, e := r.ModelAlertTaskOperator(operator, scope, input)
			if e != nil {
				t.Fatal(e)
			}
			var count int
			if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task`).Scan(&count); e != nil || count != 0 {
				t.Fatal("dryrun wrote", count, e)
			}
			input.Apply = true
			input.ExpectedRunID = preview.RunID
			input.ExpectedSnapshotID = "stale"
			input.ExpectedSHA256 = preview.SHA256
			if _, e = r.ModelAlertTaskOperator(operator, scope, input); e == nil {
				t.Fatal("stale expected accepted")
			}
			input.ExpectedSnapshotID = preview.SnapshotID
			for i := 0; i < 2; i++ {
				if _, e = r.ModelAlertTaskOperator(operator, scope, input); e != nil {
					t.Fatal(e)
				}
			}
			var taskStatus string
			if e = p.QueryRow(ctx, `SELECT status FROM ua_task`).Scan(&taskStatus); e != nil {
				t.Fatal(e)
			}
			want := "in_progress"
			if status == "closed" {
				want = "completed"
			}
			if taskStatus != want {
				t.Fatal(taskStatus, want)
			}
			var after string
			if e = p.QueryRow(ctx, `SELECT jsonb_build_object('snapshot',(SELECT to_jsonb(s) FROM ml_run_snapshot s),'review',(SELECT to_jsonb(c) FROM case_review c),'events',(SELECT jsonb_agg(to_jsonb(e))FROM review_event e))::text`).Scan(&after); e != nil || after != before {
				t.Fatal("historical review/snapshot changed", e)
			}
			if status == "closed" {
				if _, e = p.Exec(ctx, `UPDATE ua_task SET terminal_at=now()-interval '366 days'`); e != nil {
					t.Fatal(e)
				}
				for i := 0; i < 20; i++ {
					progress, e := r.SweepUA(operator, time.Now().UTC(), 100)
					if e != nil {
						t.Fatal(e)
					}
					if !progress.More {
						break
					}
				}
				if _, e = r.ModelAlertTaskOperator(operator, scope, input); e != nil {
					t.Fatal(e)
				}
				if e = p.QueryRow(ctx, `SELECT count(*) FROM ua_task`).Scan(&count); e != nil || count != 0 {
					t.Fatal("TTL historical source resurrected task", count, e)
				}
			}

		})
	}
}
