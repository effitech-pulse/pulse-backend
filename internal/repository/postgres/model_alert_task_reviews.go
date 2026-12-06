package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type modelEpisodeReview struct {
	AlertID int64
	State   domain.ReviewState
}

func modelInitialReview(status string) domain.ReviewState {
	v := domain.ReviewState{Status: "new"}
	switch status {
	case "acknowledged":
		v.Status = "in_progress"
	case "false_positive", "confirmed", "inconclusive":
		v.Status = "closed"
		v.Conclusion = status
		if status == "false_positive" {
			v.Conclusion = "not_confirmed"
		}
	}
	return v
}
func modelEpisodeReviews(ctx context.Context, tx pgx.Tx, task int64) ([]modelEpisodeReview, error) {
	rows, e := tx.Query(ctx, `SELECT a.alert_id,m.status FROM ua_model_task_alert a JOIN ml_alert m ON m.id=a.alert_id WHERE a.task_id=$1 ORDER BY a.alert_id`, task)
	if e != nil {
		return nil, e
	}
	out := []modelEpisodeReview{}
	for rows.Next() {
		var v modelEpisodeReview
		var status string
		if e = rows.Scan(&v.AlertID, &status); e != nil {
			rows.Close()
			return nil, e
		}
		v.State = domain.ReviewState{Status: "new"}
		out = append(out, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return nil, e
	}
	for i := range out {
		target := domain.ReviewTarget{Kind: "alert", ID: fmt.Sprint(out[i].AlertID), AlertID: &out[i].AlertID, Initial: out[i].State}
		initial, e := json.Marshal(target.Initial)
		if e != nil {
			return nil, e
		}
		if _, e = tx.Exec(ctx, `INSERT INTO case_review(kind,target_id,alert_id,well_id,state,revision) SELECT 'alert',$1,$2,app_well_id,$3,0 FROM ml_alert WHERE id=$2 ON CONFLICT(kind,target_id)DO NOTHING`, target.ID, out[i].AlertID, initial); e != nil {
			return nil, e
		}
		out[i].State, e = readReviewState(ctx, tx, target, true)
		if e != nil {
			return nil, e
		}
	}
	return out, nil
}
func writeModelReview(ctx context.Context, tx pgx.Tx, task domain.UATask, v modelEpisodeReview, status, conclusion, note, request string, actor domain.ReviewActor, actorKind string, actorID *int64, now time.Time) error {
	before := v.State
	if before.Status == status && (status != "closed" || before.Conclusion == conclusion) {
		return nil
	}
	owner := before.Owner
	if owner == "" && task.Assignee != nil {
		owner = task.Assignee.DisplayName
	}
	after := domain.ReviewState{Revision: before.Revision + 1, Status: status, Owner: owner, Conclusion: conclusion, UpdatedAt: &now}
	b, _ := json.Marshal(before)
	a, _ := json.Marshal(after)
	who, _ := json.Marshal(actor)
	_, e := tx.Exec(ctx, `INSERT INTO case_review(kind,target_id,alert_id,well_id,state,revision)VALUES('alert',$1,$2,$3,$4,$5) ON CONFLICT(kind,target_id)DO UPDATE SET state=excluded.state,revision=excluded.revision`, fmt.Sprint(v.AlertID), v.AlertID, task.WellID, a, after.Revision)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO review_event(kind,target_id,revision,request_id,fingerprint,created_at,actor,comment,before_state,after_state,actor_kind,actor_account_id,source_recorded_at,ua_origin)VALUES('alert',$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$5,$12)`, fmt.Sprint(v.AlertID), after.Revision, request, fmt.Sprintf("task:%d:%d:%s", task.ID, task.Revision, status), now, who, note, b, a, actorKind, actorID, uaOriginBytes(ctx, "reviews.save_alert"))
	if e != nil {
		return e
	}
	legacy := "acknowledged"
	if status == "closed" {
		legacy = conclusion
		if legacy == "not_confirmed" {
			legacy = "false_positive"
		}
	}
	_, e = tx.Exec(ctx, `UPDATE ml_alert SET status=$2,updated_at=$3 WHERE id=$1`, v.AlertID, legacy, now)
	return e
}
func (r *Repository) syncModelTaskReviewTx(ctx context.Context, tx pgx.Tx, t domain.UATask, in domain.UATaskCommand, actor int64, now time.Time) error {
	if t.SourceKind != domain.TaskSourceModelAlert || in.Action != "start" && in.Action != "complete" {
		return nil
	}
	if t.WellID == nil {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if _, e := requireScopedWellTx(ctx, tx, "alerts.review", *t.WellID); e != nil {
		return e
	}
	reviews, e := modelEpisodeReviews(ctx, tx, t.ID)
	if e != nil {
		return e
	}
	conclusion := ""
	if in.CompletionConclusion != nil {
		conclusion = *in.CompletionConclusion
	}
	for _, v := range reviews {
		if v.State.Status == "closed" && (in.Action == "start" || v.State.Conclusion != conclusion) {
			return domain.UAErrorf(domain.Duplicate, "review_conflict")
		}
	}
	status := "in_progress"
	note := ""
	if in.Action == "complete" {
		status = "closed"
		if in.CompletionNote != nil {
			note = *in.CompletionNote
		}
	}
	name := ""
	if t.Assignee != nil {
		name = t.Assignee.DisplayName
	}
	who := domain.ReviewActor{ID: fmt.Sprint(actor), Name: name, Authenticated: true}
	for _, v := range reviews {
		if e = writeModelReview(ctx, tx, t, v, status, conclusion, note, "task:"+in.RequestID, who, "personal", &actor, now); e != nil {
			return e
		}
	}
	return nil
}
func (r *Repository) syncModelTaskReviewsSystemTx(ctx context.Context, tx pgx.Tx, t domain.UATask, now time.Time) error {
	reviews, e := modelEpisodeReviews(ctx, tx, t.ID)
	if e != nil {
		return e
	}
	for _, v := range reviews {
		if v.State.Status == "new" {
			if e = writeModelReview(ctx, tx, t, v, "in_progress", "", "", fmt.Sprintf("task-source:%d:%d", t.ID, t.Revision), domain.ReviewActor{ID: "system", Name: "Система"}, "system", nil, now); e != nil {
				return e
			}
		}
	}
	return nil
}
func (r *Repository) modelTaskSourceTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, t *domain.UATask) error {
	if t.SourceKind != domain.TaskSourceModelAlert {
		return nil
	}
	t.Source = &domain.ModelTaskSource{Kind: domain.TaskSourceModelAlert, Availability: "unavailable"}
	if a.Require("alerts.read", "wells.read") != nil || t.WellUnavailable || len(t.Wells) != 1 {
		return nil
	}
	var source domain.ModelTaskSource
	source.Kind = domain.TaskSourceModelAlert
	source.Availability = "available"
	e := tx.QueryRow(ctx, `SELECT (array_agg(alert_id ORDER BY run_id,alert_id))[1],(array_agg(alert_id ORDER BY run_id DESC,alert_id DESC))[1],min(run_id),max(run_id),(array_agg(verdict ORDER BY run_id DESC,alert_id DESC))[1],count(*) FROM ua_model_task_alert WHERE task_id=$1`, t.ID).Scan(&source.FirstAlertID, &source.LatestAlertID, &source.FirstRunID, &source.LatestRunID, &source.Verdict, &source.AlertCount)
	if e != nil {
		return e
	}
	if source.AlertCount == 0 {
		return nil
	}
	v := t.SourceCohortVersion
	source.SourceCohortVersion = &v
	t.Source = &source
	return nil
}
func modelConclusionNote(in domain.ReviewInput) error {
	if !domain.ValidTaskConclusion(in.Conclusion) || strings.TrimSpace(in.Comment) == "" || len([]rune(in.Comment)) > 1000 {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return nil
}

// modelTaskForDirectReview берёт state/task до case_review и не действует от имени другого исполнителя.
func (r *Repository) modelTaskForDirectReview(ctx context.Context, tx pgx.Tx, target domain.ReviewTarget) (*domain.UATask, error) {
	if target.Kind != "alert" || target.AlertID == nil {
		return nil, nil
	}
	p, ok := domain.CurrentPrincipal(ctx)
	if !ok || p.AccountID == nil || p.Mechanism != "session" || !domain.RBACEnforced(ctx) {
		return nil, nil
	}
	var id int64
	var assignee *int64
	e := tx.QueryRow(ctx, `SELECT t.task_id,t.assignee_id FROM ua_model_task_alert a JOIN ua_task t ON t.task_id=a.task_id WHERE a.alert_id=$1 AND t.source_kind='model_alert' AND t.status IN('assigned','in_progress')`, *target.AlertID).Scan(&id, &assignee)
	if e == pgx.ErrNoRows {
		return nil, nil
	}
	if e != nil {
		return nil, e
	}
	if assignee == nil || *assignee != *p.AccountID {
		return nil, nil
	}
	if e = uaLockUsers(ctx, tx, []int64{*p.AccountID}); e != nil {
		return nil, e
	}
	var s domain.UAScope
	s.Principal = p
	if e = tx.QueryRow(ctx, `SELECT t.app_scope,t.cohort_version,a.policy_version FROM ua_task t CROSS JOIN ua_activation a WHERE t.task_id=$1 AND a.id`, id).Scan(&s.AppScope, &s.CohortVersion, &s.PolicyVersion); e != nil {
		return nil, e
	}
	if s.AppScope == "cohort" {
		rows, e := tx.Query(ctx, `SELECT well_id FROM app_cohort_member WHERE version=$1`, s.CohortVersion)
		if e != nil {
			return nil, e
		}
		for rows.Next() {
			var well int64
			if e = rows.Scan(&well); e != nil {
				rows.Close()
				return nil, e
			}
			s.WellIDs = append(s.WellIDs, well)
		}
		e = rows.Err()
		rows.Close()
		if e != nil {
			return nil, e
		}
	}
	v, e := r.uaTaskFrame(ctx, tx, s, nil, true)
	if e != nil {
		var authority *domain.UAError
		if errors.As(e, &authority) {
			switch authority.Detail {
			case "feature_off", "notice_required", "ua_unavailable", "permission_required", "resource_unavailable":
				return nil, nil
			}
		}
		return nil, e
	}
	if v.Authorization.Require(domain.UATasksSelf) != nil {
		return nil, nil
	}
	if e = lockModelTaskState(ctx, tx, id); e != nil {
		return nil, e
	}
	t, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id, true)
	if e != nil {
		return nil, e
	}
	if t.AssigneeID != *p.AccountID {
		return nil, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	if t.AssignmentRequired {
		return nil, nil
	}
	return &t, nil
}
func (r *Repository) syncDirectReviewTaskTx(ctx context.Context, tx pgx.Tx, t *domain.UATask, in domain.ReviewInput, now time.Time) error {
	if t == nil || in.Status == "new" || t.Status != "assigned" && t.Status != "in_progress" {
		return nil
	}
	action := "start"
	if in.Status == "closed" {
		if e := modelConclusionNote(in); e != nil {
			return e
		}
		action = "complete"
	} else if t.Status == "in_progress" {
		return nil
	}
	original := *t
	work := *t
	if action == "complete" && work.Status == "assigned" {
		work.Status = "in_progress"
		stamp := domain.UATimestamp(now)
		work.StartedAt = &stamp
	}
	command := domain.UATaskCommand{Action: action, RequestID: "review:" + in.RequestID, CompletionConclusion: &in.Conclusion, CompletionNote: &in.Comment}
	if action == "start" {
		command.CompletionConclusion = nil
		command.CompletionNote = nil
	}
	change, e := domain.TransitionUATask(work, command, domain.UATaskAuthority{ActorID: t.AssigneeID, Self: true, AssigneeActive: true}, now)
	if e != nil {
		return e
	}
	if e = r.syncModelTaskReviewTx(ctx, tx, *t, command, t.AssigneeID, now); e != nil {
		return e
	}
	next := change.Task
	var kind, note *string
	var conclusion *domain.TaskConclusion
	if next.Completion != nil {
		kind = &next.Completion.Kind
		note = next.Completion.Note
		conclusion = next.Completion.Conclusion
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_task SET revision=$2,status=$3,started_at=$4::timestamptz,terminal_at=$5::timestamptz,completion_kind=$6,completion_note=$7,completion_conclusion=$8,updated_at=$9 WHERE task_id=$1`, next.ID, next.Revision, next.Status, next.StartedAt, next.TerminalAt, kind, note, conclusion, now); e != nil {
		return e
	}
	if e = uaSaveTaskEvent(ctx, tx, t.AssigneeID, action, "", &original, next, now); e != nil {
		return e
	}
	return uaTrackSubmissionTx(ctx, tx, original, next, action, "", t.AssigneeID, now)
}
