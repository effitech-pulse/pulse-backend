package integration

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func TestUATaskReviewModelReturnResumeAndConflicts(t *testing.T) {
	for _, scenario := range []string{"resume", "direct_completion", "manager_permission_revoked", "owner_permission_revoked", "case_changed", "foreign_case_changed", "foreign_closed_before_submission", "owner_scope_revoked", "forced_resolution_failure", "missing_case_pin"} {
		t.Run(scenario, func(t *testing.T) {
			f := newModelReviewRig(t)
			f.publish(t, "alert")
			f.reconcile(t)
			id, alert := f.taskAndAlert(t)
			ownerCtx := f.personal(t, f.owner)
			task, e := f.tasks.Get(ownerCtx, id)
			if e != nil {
				t.Fatal(e)
			}
			start, e := f.tasks.Command(ownerCtx, id, domain.UATaskCommand{RequestID: uaReq(11900), ExpectedRevision: task.Revision, Action: "start"})
			if e != nil {
				t.Fatal(e)
			}
			note, conclusion := "Проверено", "confirmed"
			if scenario == "foreign_closed_before_submission" {
				outsider := rbacReadUser(t, f.p, "other-closer", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "wells.read", "risks.read", "alerts.read", "alerts.review")
				f.exec(t, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, outsider)
				_, e = service.NewReviews(f.r).WithCatalog(f.r).Update(f.personal(t, outsider), "alert", fmt.Sprint(alert), nil, domain.ReviewInput{RequestID: uaReq(11919), Revision: 1, Status: "closed", Owner: "Другой технолог", Conclusion: "confirmed", Comment: "Чужое закрытие"}, domain.ReviewActor{ID: fmt.Sprint(outsider), Name: "Другой технолог", Authenticated: true})
				if e != nil {
					t.Fatal(e)
				}
			}
			var complete domain.UATaskCommandResult
			if scenario == "direct_completion" {
				_, e = service.NewReviews(f.r).WithCatalog(f.r).Update(ownerCtx, "alert", fmt.Sprint(alert), nil, domain.ReviewInput{RequestID: uaReq(11901), Revision: 1, Status: "closed", Owner: "Исполнитель", Conclusion: conclusion, Comment: note}, domain.ReviewActor{ID: fmt.Sprint(f.owner), Name: "Исполнитель", Authenticated: true})
				if e != nil {
					t.Fatal(e)
				}
				complete.Task, e = f.tasks.Get(ownerCtx, id)
			} else {
				complete, e = f.tasks.Command(ownerCtx, id, domain.UATaskCommand{RequestID: uaReq(11901), ExpectedRevision: start.Task.Revision, Action: "complete", CompletionNote: &note, CompletionConclusion: &conclusion})
			}
			if e != nil {
				t.Fatal(e)
			}
			manager := rbacReadUser(t, f.p, "review-manager", `{"kind":"organization","ngdu_id":null,"department_id":null}`, "ua.work.employee.read", "ua.tasks.employee.manage", "wells.read", "risks.read", "alerts.read", "alerts.review")
			f.exec(t, `UPDATE auth_user SET scope='{"funds":["presentation"]}' WHERE id=$1`, manager)
			f.exec(t, `INSERT INTO ua_policy_notice(subject_id,policy_version)VALUES($1,'p1')`, manager)
			f.exec(t, `INSERT INTO ua_employee_grant(viewer_id,subject_id,permission,app_scope,cohort_version,org_kind)SELECT $1,$2,k,'research','','organization' FROM unnest(ARRAY['ua.work.employee.read','ua.tasks.employee.manage'])k`, manager, f.owner)
			managerCtx := f.personal(t, manager)
			switch scenario {
			case "owner_scope_revoked":
				f.exec(t, `UPDATE auth_user SET scope='{"funds":["operational"]}' WHERE id=$1`, f.owner)
			case "missing_case_pin":
				tx, e := f.p.Begin(f.system)
				if e != nil {
					t.Fatal(e)
				}
				defer tx.Rollback(f.system)
				if _, e = tx.Exec(f.system, `SET LOCAL pulse.ua_maintenance=on`); e != nil {
					t.Fatal(e)
				}
				if _, e = tx.Exec(f.system, `UPDATE ua_task_submission SET snapshot=snapshot-'model_cases' WHERE task_id=$1`, id); e != nil {
					t.Fatal(e)
				}
				if e = tx.Commit(f.system); e != nil {
					t.Fatal(e)
				}

			case "manager_permission_revoked", "owner_permission_revoked":
				subject := manager
				if scenario == "owner_permission_revoked" {
					subject = f.owner
				}
				f.exec(t, `DELETE FROM auth_role_permission WHERE permission_key='alerts.review' AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)`, subject)
			case "case_changed", "foreign_case_changed":
				actor := f.owner
				if scenario == "foreign_case_changed" {
					actor = manager
				}
				var state domain.ReviewState
				var raw []byte
				if e = f.p.QueryRow(f.system, `SELECT state FROM case_review WHERE kind='alert' AND alert_id=$1`, alert).Scan(&raw); e != nil {
					t.Fatal(e)
				}
				if e = json.Unmarshal(raw, &state); e != nil {
					t.Fatal(e)
				}
				_, e = service.NewReviews(f.r).WithCatalog(f.r).Update(f.personal(t, actor), "alert", fmt.Sprint(alert), nil, domain.ReviewInput{RequestID: uaReq(11920), Revision: state.Revision, Status: "closed", Owner: "Проверяющий", Conclusion: "confirmed", Comment: "Другая версия"}, domain.ReviewActor{ID: fmt.Sprint(actor), Name: "Проверяющий", Authenticated: true})
				if e != nil {
					t.Fatal(e)
				}
			}
			var caseBefore int64
			var mlBefore []byte
			if e = f.p.QueryRow(f.system, `SELECT revision FROM case_review WHERE kind='alert' AND alert_id=$1`, alert).Scan(&caseBefore); e != nil {
				t.Fatal(e)
			}
			if e = f.p.QueryRow(f.system, `SELECT to_jsonb(m)-'status'-'updated_at' FROM ml_alert m WHERE id=$1`, alert).Scan(&mlBefore); e != nil {
				t.Fatal(e)
			}
			history, e := f.tasks.Submissions(managerCtx, domain.UATaskReviewQuery{TaskID: id, Limit: 10})
			if e != nil {
				t.Fatal(e)
			}
			if len(history.Items) != 1 || history.Items[0].Actions.Return != (scenario == "resume" || scenario == "direct_completion" || scenario == "forced_resolution_failure") {
				t.Fatal("wrong return action", scenario, history)
			}
			reason := "Нужна доработка"
			cmd := domain.UATaskReviewCommand{RequestID: uaReq(11902), ExpectedRevision: complete.Task.Revision, SubmissionID: *complete.Task.ResultReview.PendingSubmissionID, Verdict: "returned", Reason: &reason}
			if scenario == "forced_resolution_failure" {
				f.exec(t, `CREATE FUNCTION fail_model_return()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN RAISE EXCEPTION 'forced resolution failure';END$$;CREATE TRIGGER fail_model_return BEFORE INSERT ON ua_task_submission_resolution FOR EACH ROW EXECUTE FUNCTION fail_model_return()`)
			}
			returned, e := f.tasks.Review(managerCtx, id, cmd)
			if scenario != "resume" && scenario != "direct_completion" {
				if e == nil {
					t.Fatal("conflicting return committed", returned)
				}
				var revision int64
				var resolutions, receipts int
				if e = f.p.QueryRow(f.system, `SELECT revision,(SELECT count(*) FROM ua_task_submission_resolution WHERE submission_id=$2),(SELECT count(*) FROM ua_task_command WHERE actor_id=$3 AND request_id=$4::uuid) FROM ua_task WHERE task_id=$1`, id, cmd.SubmissionID, manager, cmd.RequestID).Scan(&revision, &resolutions, &receipts); e != nil {
					t.Fatal(e)
				}
				if revision != complete.Task.Revision || resolutions != 0 || receipts != 0 {
					t.Fatal("partial return", revision, resolutions, receipts)
				}
				var afterRevision int64
				var afterState string
				if e = f.p.QueryRow(f.system, `SELECT revision,state->>'status' FROM case_review WHERE kind='alert' AND alert_id=$1`, alert).Scan(&afterRevision, &afterState); e != nil {
					t.Fatal(e)
				}
				if afterRevision != caseBefore || afterState != "closed" {
					t.Fatal("partial case reopen", afterRevision, afterState)
				}
				return
			}
			if e != nil {
				t.Fatal("return", e)
			}
			resumed, e := f.tasks.Command(ownerCtx, id, domain.UATaskCommand{RequestID: uaReq(11903), ExpectedRevision: returned.Task.Revision, Action: "start"})
			if e != nil {
				t.Fatal("returned model task cannot resume", e)
			}
			conclusion = "not_confirmed"
			resubmitted, e := f.tasks.Command(ownerCtx, id, domain.UATaskCommand{RequestID: uaReq(11904), ExpectedRevision: resumed.Task.Revision, Action: "complete", CompletionNote: &note, CompletionConclusion: &conclusion})
			if e != nil {
				t.Fatal("resubmit", e)
			}
			if resubmitted.Task.ResultReview.PendingSubmissionID == nil || *resubmitted.Task.ResultReview.PendingSubmissionID == cmd.SubmissionID {
				t.Fatal("no new submission", resubmitted)
			}
			var caseAfter int64
			var mlAfter []byte
			if e = f.p.QueryRow(f.system, `SELECT revision FROM case_review WHERE kind='alert' AND alert_id=$1`, alert).Scan(&caseAfter); e != nil {
				t.Fatal(e)
			}
			if e = f.p.QueryRow(f.system, `SELECT to_jsonb(m)-'status'-'updated_at' FROM ml_alert m WHERE id=$1`, alert).Scan(&mlAfter); e != nil {
				t.Fatal(e)
			}
			if caseAfter != caseBefore+2 || string(mlBefore) != string(mlAfter) {
				t.Fatal("unexpected case/ML mutation", caseBefore, caseAfter, string(mlBefore), string(mlAfter))
			}
			replay, e := f.tasks.Review(managerCtx, id, cmd)
			if e != nil || replay.Receipt != returned.Receipt {
				t.Fatal("return replay", replay, e)
			}
		})
	}
}
