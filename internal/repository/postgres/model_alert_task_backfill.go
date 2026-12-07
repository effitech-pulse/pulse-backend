package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// ModelAlertTaskOperator исполняется только через bound maintenance DB profile, dry-run не пишет.
func (r *Repository) ModelAlertTaskOperator(ctx context.Context, s domain.UAScope, in domain.ModelTaskOperatorInput) (domain.ModelTaskOperatorReport, error) {
	var out domain.ModelTaskOperatorReport
	out.Items = []domain.ModelTaskRoutingDiagnostic{}
	if in.Action != "inspect" && in.Action != "backfill-latest" && in.Action != "reconcile" || strings.TrimSpace(in.SourceCohortVersion) == "" || in.Apply && in.Action == "inspect" {
		return out, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if in.Apply {
		var locked bool
		if e = tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, runLock).Scan(&locked); e != nil {
			return out, e
		}
		if !locked {
			return out, domain.UAErrorf(domain.Duplicate, "publication_busy")
		}
	}
	// Preflight all users, including maintenance actor, before the authority check locks its user.
	worker := *r
	worker.WithModelAlertTasks(true, s.AppScope, s.CohortVersion)
	actor, ok := domain.UAOperator(ctx)
	if !ok {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	frame, e := worker.prepareModelTaskPublicationTx(ctx, tx, in.SourceCohortVersion, []int64{actor})
	if e != nil {
		return out, e
	}
	if e = r.uaOperatorAuthorityTx(ctx, tx); e != nil {
		return out, e
	}
	if e = worker.modelTaskGate(ctx, tx); e != nil {
		return out, e
	}
	var raw []byte
	e = tx.QueryRow(ctx, `SELECT run_id,snapshot_id,output_sha256,snapshot FROM ml_run_snapshot WHERE cohort_version=$1 ORDER BY run_id DESC LIMIT 1 FOR SHARE`, in.SourceCohortVersion).Scan(&out.RunID, &out.SnapshotID, &out.SHA256, &raw)
	if e != nil {
		return out, e
	}
	out.AppScope = s.AppScope
	out.CohortVersion = s.CohortVersion
	out.SourceCohortVersion = in.SourceCohortVersion
	if in.Apply && (in.ExpectedRunID != out.RunID || in.ExpectedSnapshotID != out.SnapshotID || in.ExpectedSHA256 != out.SHA256) {
		return out, domain.UAErrorf(domain.Duplicate, "snapshot_changed")
	}
	var snapshot domain.CohortSnapshot
	if e = json.Unmarshal(raw, &snapshot); e != nil {
		return out, e
	}
	// Serialize with new publication of the same source before checking expected latest again.
	if in.Apply {
		var run int64
		if e = tx.QueryRow(ctx, `SELECT id FROM ml_run WHERE id=$1 FOR UPDATE`, out.RunID).Scan(&run); e != nil {
			return out, e
		}
		var latest int64
		if e = tx.QueryRow(ctx, `SELECT max(run_id) FROM ml_run_snapshot WHERE cohort_version=$1`, in.SourceCohortVersion).Scan(&latest); e != nil {
			return out, e
		}
		if latest != out.RunID {
			return out, domain.UAErrorf(domain.Duplicate, "snapshot_changed")
		}
	}
	alerts := []modelTaskAlert{}
	for _, o := range snapshot.Outcomes {
		var alert int64
		alertRun := out.RunID
		verdict := ""
		if o.Status == "scored" && o.Result != nil && (o.Result.Verdict == "watch" || o.Result.Verdict == "alert") {
			verdict = o.Result.Verdict
			if e = tx.QueryRow(ctx, `SELECT id FROM ml_alert WHERE run_id=$1 AND app_well_id=$2`, out.RunID, o.AppWellID).Scan(&alert); e != nil {
				return out, e
			}
		} else {
			if in.Action == "backfill-latest" {
				continue
			}
			e = tx.QueryRow(ctx, `SELECT a.alert_id,a.run_id,a.verdict FROM ua_model_task_state s JOIN ua_model_task_alert a ON a.app_scope=s.app_scope AND a.cohort_version=s.cohort_version AND a.source_cohort_version=s.source_cohort_version AND a.well_id=s.well_id WHERE s.app_scope=$1 AND s.cohort_version=$2 AND s.source_cohort_version=$3 AND s.well_id=$4 AND s.pending_from_run_id IS NOT NULL AND a.task_id IS NULL AND a.run_id BETWEEN s.pending_from_run_id AND s.last_run_id ORDER BY a.run_id DESC,a.alert_id DESC LIMIT 1`, s.AppScope, s.CohortVersion, in.SourceCohortVersion, o.AppWellID).Scan(&alert, &alertRun, &verdict)
			if e == pgx.ErrNoRows {
				continue
			}
			if e != nil {
				return out, e
			}
		}
		diagnostic := domain.ModelTaskRoutingDiagnostic{WellID: o.AppWellID, AlertID: &alert}
		var task *int64
		if e = tx.QueryRow(ctx, `SELECT(SELECT task_id FROM ua_model_task_alert WHERE alert_id=$1)`, alert).Scan(&task); e != nil {
			return out, e
		}
		diagnostic.TaskID = task
		assignee, _, queue, reason, e := worker.resolveModelTask(ctx, tx, o.AppWellID, frame)
		if e != nil {
			return out, e
		}
		if assignee != 0 {
			diagnostic.AssigneeID = &assignee
		}
		diagnostic.AssignmentRequired = queue
		diagnostic.RoutingReason = nullableModelReason(reason)
		var review *string
		if e = tx.QueryRow(ctx, `SELECT(SELECT state->>'status' FROM case_review WHERE kind='alert' AND alert_id=$1)`, alert).Scan(&review); e != nil {
			return out, e
		}
		if review != nil {
			diagnostic.ReviewStatus = *review
		}
		out.Items = append(out.Items, diagnostic)
		alerts = append(alerts, modelTaskAlert{o.AppWellID, alert, alertRun, verdict})
	}
	if !in.Apply {
		return out, tx.Commit(ctx)
	}
	if e = worker.applyModelAlertTasksTx(ctx, tx, out.RunID, snapshot, alerts, frame, true); e != nil {
		return out, e
	}
	for i := range out.Items {
		if e = tx.QueryRow(ctx, `SELECT(SELECT task_id FROM ua_model_task_alert WHERE alert_id=$1)`, out.Items[i].AlertID).Scan(&out.Items[i].TaskID); e != nil {
			return out, e
		}
	}
	out.Applied = true
	return out, tx.Commit(ctx)
}
func importModelTaskReview(ctx context.Context, tx pgx.Tx, t *domain.UATask, alert int64, now time.Time) error {
	var raw []byte
	e := tx.QueryRow(ctx, `SELECT state FROM case_review WHERE kind='alert' AND alert_id=$1 FOR SHARE`, alert).Scan(&raw)
	if e == pgx.ErrNoRows {
		return nil
	}
	if e != nil {
		return e
	}
	var state domain.ReviewState
	if e = json.Unmarshal(raw, &state); e != nil {
		return e
	}
	if state.Status == "new" {
		return nil
	}
	if t.AssignmentRequired {
		return domain.UAErrorf(domain.Duplicate, "review_requires_owner")
	}
	stamp := domain.UATimestamp(now)
	if state.UpdatedAt != nil {
		stamp = domain.UATimestamp(*state.UpdatedAt)
	}
	t.StartedAt = &stamp
	if state.Status == "in_progress" {
		t.Status = "in_progress"
	} else if state.Status == "closed" {
		var note string
		if e = tx.QueryRow(ctx, `SELECT comment FROM review_event WHERE kind='alert' AND target_id=$1::text ORDER BY revision DESC LIMIT 1`, fmt.Sprint(alert)).Scan(&note); e != nil {
			return e
		}
		if !domain.ValidTaskConclusion(state.Conclusion) || strings.TrimSpace(note) == "" || len([]rune(note)) > 1000 {
			return domain.UAErrorf(domain.Duplicate, "review_import_invalid")
		}
		conclusion := domain.TaskConclusion(state.Conclusion)
		t.Completion = &domain.UATaskCompletion{Kind: "self_reported", Note: &note, Conclusion: &conclusion}
		t.Status = "completed"
		t.TerminalAt = &stamp
	}
	var kind, note *string
	var conclusion *domain.TaskConclusion
	if t.Completion != nil {
		kind = &t.Completion.Kind
		note = t.Completion.Note
		conclusion = t.Completion.Conclusion
	}
	_, e = tx.Exec(ctx, `UPDATE ua_task SET status=$2,started_at=$3::timestamptz,terminal_at=$4::timestamptz,completion_kind=$5,completion_note=$6,completion_conclusion=$7 WHERE task_id=$1`, t.ID, t.Status, t.StartedAt, t.TerminalAt, kind, note, conclusion)
	return e
}
