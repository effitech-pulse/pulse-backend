package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type modelTaskAlert struct {
	WellID, AlertID, RunID int64
	Verdict                string
}
type modelTaskPublication struct {
	r     *Repository
	frame modelTaskFrame
}

func (r *Repository) modelTaskGate(ctx context.Context, tx pgx.Tx) error {
	if e := r.uaLedgerGuardTx(ctx, tx); e != nil {
		return e
	}
	var tasks, policy, restore bool
	if e := tx.QueryRow(ctx, `SELECT tasks,policy_approved,restore_ready FROM ua_activation WHERE id FOR SHARE`).Scan(&tasks, &policy, &restore); e != nil {
		return e
	}
	if !tasks || !policy || !restore {
		return domain.UAErrorf(domain.Unavailable, "model_task_gate_closed")
	}
	return nil
}
func lockModelTaskState(ctx context.Context, tx pgx.Tx, task int64) error {
	_, e := tx.Exec(ctx, `SELECT 1 FROM ua_model_task_state s WHERE EXISTS(SELECT 1 FROM ua_task t WHERE t.task_id=$1 AND t.app_scope=s.app_scope AND t.cohort_version=s.cohort_version AND t.source_cohort_version=s.source_cohort_version AND t.well_id=s.well_id) ORDER BY s.app_scope,s.cohort_version,s.source_cohort_version,s.well_id FOR UPDATE`, task)
	return e
}
func (r *Repository) applyModelAlertTasksTx(ctx context.Context, tx pgx.Tx, run int64, s domain.CohortSnapshot, alerts []modelTaskAlert, f modelTaskFrame, reconcile bool) error {
	if !r.modelAlertTasksEnabled {
		return nil
	}
	if e := r.validateModelTaskFrame(ctx, tx, s.CohortVersion, f); e != nil {
		return e
	}
	if e := r.modelTaskGate(ctx, tx); e != nil {
		return e
	}
	var frameErr error
	f, frameErr = modelTaskFrameAuthorizations(ctx, tx, f)
	if frameErr != nil {
		return frameErr
	}
	if r.modelTaskAppScope != "research" && r.modelTaskAppScope != "cohort" || r.modelTaskAppScope == "research" && r.modelTaskCohortVersion != "" {
		return domain.NewError(domain.Invalid, "invalid_model_task_namespace")
	}
	var now time.Time
	if e := tx.QueryRow(ctx, `SELECT now()`).Scan(&now); e != nil {
		return e
	}
	byWell := map[int64]modelTaskAlert{}
	for _, a := range alerts {
		byWell[a.WellID] = a
	}
	outcomes := append([]domain.CohortOutcome{}, s.Outcomes...)
	sort.Slice(outcomes, func(i, j int) bool { return outcomes[i].AppWellID < outcomes[j].AppWellID })
	for _, o := range outcomes {
		well := o.AppWellID
		_, e := tx.Exec(ctx, `INSERT INTO ua_model_task_state(app_scope,cohort_version,source_cohort_version,well_id)VALUES($1,$2,$3,$4)ON CONFLICT DO NOTHING`, r.modelTaskAppScope, r.modelTaskCohortVersion, s.CohortVersion, well)
		if e != nil {
			return e
		}
		var cursor int64
		var open, pending *int64
		e = tx.QueryRow(ctx, `SELECT last_run_id,open_task_id,pending_from_run_id FROM ua_model_task_state WHERE app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND well_id=$4 FOR UPDATE`, r.modelTaskAppScope, r.modelTaskCohortVersion, s.CohortVersion, well).Scan(&cursor, &open, &pending)
		if e != nil {
			return e
		}
		if run < cursor || run == cursor && !reconcile {
			continue
		}
		alert, has := byWell[well]
		if !has {
			_, e = tx.Exec(ctx, `UPDATE ua_model_task_state SET last_run_id=$5,updated_at=$6 WHERE app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND well_id=$4`, r.modelTaskAppScope, r.modelTaskCohortVersion, s.CohortVersion, well, run, now)
			if e != nil {
				return e
			}
			continue
		}
		var previousTask *int64
		var exists bool
		e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_model_task_alert WHERE alert_id=$1),(SELECT task_id FROM ua_model_task_alert WHERE alert_id=$1)`, alert.AlertID).Scan(&exists, &previousTask)
		if e != nil {
			return e
		}
		if exists && (previousTask != nil || pending == nil) {
			continue
		}
		if !exists {
			_, e = tx.Exec(ctx, `INSERT INTO ua_model_task_alert(alert_id,run_id,well_id,app_scope,cohort_version,source_cohort_version,verdict,recorded_at)VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, alert.AlertID, run, well, r.modelTaskAppScope, r.modelTaskCohortVersion, s.CohortVersion, alert.Verdict, now)
			if e != nil {
				return e
			}
		}
		var task domain.UATask
		if open != nil {
			task, e = modelTaskRaw(ctx, tx, *open)
			if e != nil {
				return e
			}
			if task.Status != "assigned" && task.Status != "in_progress" || task.AssigneeID == 0 {
				open = nil
			}
		}
		reason := ""
		if open == nil {
			assignee, org, queue, why, e := r.resolveModelTask(ctx, tx, well, f)
			if e != nil {
				return e
			}
			reason = why
			if assignee != 0 {
				priority, due, e := modelPendingTaskPriority(ctx, tx, r.modelTaskAppScope, r.modelTaskCohortVersion, s.CohortVersion, well, pending, run)
				if e != nil {
					return e
				}
				var number *string
				if e = tx.QueryRow(ctx, `SELECT well_number FROM well WHERE id=$1`, well).Scan(&number); e != nil {
					return e
				}
				label := fmt.Sprint(well)
				if number != nil && *number != "" {
					label = *number
				}
				task = domain.UATask{Revision: 1, Visibility: "managed", Status: "assigned", Title: "Проверить риск по скважине " + label, Description: "Сохранённый модельный результат: " + alert.Verdict, AssigneeID: assignee, DueDate: due, Timezone: domain.UATimezone, Organization: org, AppScope: r.modelTaskAppScope, CohortVersion: r.modelTaskCohortVersion, SourceCohortVersion: s.CohortVersion, SourceKind: domain.TaskSourceModelAlert, Priority: priority, AssignmentRequired: queue, WellID: &well, Wells: []domain.UATaskWell{{WellID: well, Number: number}}, CreatedAt: domain.UATimestamp(now), UpdatedAt: domain.UATimestamp(now), Links: []domain.UAResultLink{}}
				task.Assignee, e = uaEmployee(ctx, tx, assignee)
				if e != nil {
					return e
				}
				e = tx.QueryRow(ctx, `INSERT INTO ua_task(visibility,status,title,description,assignee_id,due_date,org_kind,ngdu_id,department_id,app_scope,cohort_version,well_id,source_kind,priority,assignment_required,source_cohort_version,created_at,updated_at)VALUES('managed','assigned',$1,$2,$3,$4::date,$5,$6,$7,$8,$9,$10,'model_alert',$11,$12,$13,$14,$14)RETURNING task_id`, task.Title, task.Description, assignee, due, org.Kind, org.NGDUID, org.DepartmentID, task.AppScope, task.CohortVersion, well, priority, queue, s.CohortVersion, now).Scan(&task.ID)
				if e != nil {
					return e
				}
				if reconcile {
					if e = importModelTaskReview(ctx, tx, &task, alert.AlertID, now); e != nil {
						return e
					}
				} else {
					if _, e = tx.Exec(ctx, `UPDATE ml_alert SET status='new',updated_at=$2 WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM case_review WHERE kind='alert' AND alert_id=$1)`, alert.AlertID, now); e != nil {
						return e
					}
				}
				if e = uaWriteTaskWells(ctx, tx, task.ID, []int64{well}); e != nil {
					return e
				}
				if e = uaSaveModelTaskEvent(ctx, tx, "create", nil, task, now); e != nil {
					return e
				}
				open = &task.ID
			} else if pending == nil {
				v := run
				pending = &v
			}
		} else {
			before := task
			task.Priority, task.DueDate = domain.ModelTaskEscalation(task.Priority, task.DueDate, alert.Verdict, now)
			task.Revision++
			task.UpdatedAt = domain.UATimestamp(now)
			if _, e = tx.Exec(ctx, `UPDATE ua_task SET priority=$2,due_date=$3::date,revision=$4,updated_at=$5 WHERE task_id=$1`, task.ID, task.Priority, task.DueDate, task.Revision, now); e != nil {
				return e
			}
			if e = uaSaveModelTaskEvent(ctx, tx, "source_update", &before, task, now); e != nil {
				return e
			}
		}
		if open != nil {
			from := run
			if pending != nil {
				from = *pending
			}
			_, e = tx.Exec(ctx, `UPDATE ua_model_task_alert SET task_id=$5 WHERE app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND well_id=$4 AND task_id IS NULL AND run_id BETWEEN $6 AND $7`, r.modelTaskAppScope, r.modelTaskCohortVersion, s.CohortVersion, well, *open, from, run)
			if e != nil {
				return e
			}
			pending = nil
			if task.Status == "in_progress" {
				if e = r.syncModelTaskReviewsSystemTx(ctx, tx, task, now); e != nil {
					return e
				}
			}
		}
		stateOpen := open
		if task.Status == "completed" || task.Status == "cancelled" {
			stateOpen = nil
		}
		_, e = tx.Exec(ctx, `UPDATE ua_model_task_state SET last_run_id=$5,last_alert_id=$6,open_task_id=$7,pending_from_run_id=$8,routing_reason=$9,updated_at=$10 WHERE app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND well_id=$4`, r.modelTaskAppScope, r.modelTaskCohortVersion, s.CohortVersion, well, run, alert.AlertID, stateOpen, pending, nullableModelReason(reason), now)
		if e != nil {
			return e
		}
	}
	return nil
}
func nullableModelReason(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func uaSaveModelTaskEvent(ctx context.Context, tx pgx.Tx, action string, before *domain.UATask, after domain.UATask, now time.Time) error {
	var raw []byte
	var e error
	if before != nil {
		raw, e = json.Marshal(domain.UATaskSnapshot(*before))
		if e != nil {
			return e
		}
	}
	next, e := json.Marshal(domain.UATaskSnapshot(after))
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `INSERT INTO ua_task_event(task_id,revision,actor_id,actor_kind,action,before_state,after_state,recorded_at)VALUES($1,$2,NULL,'system',$3,$4,$5,$6)`, after.ID, after.Revision, action, raw, next, now)
	return e
}
func modelTaskRaw(ctx context.Context, tx pgx.Tx, id int64) (domain.UATask, error) {
	var t domain.UATask
	var assignee *int64
	var source *string
	var started, terminal *time.Time
	var kind, note *string
	var conclusion *domain.TaskConclusion
	e := tx.QueryRow(ctx, `SELECT task_id,revision,visibility,status,title,description,to_char(due_date,'YYYY-MM-DD'),assignee_id,well_id,org_kind,ngdu_id,department_id,app_scope,cohort_version,source_cohort_version,source_kind,priority,assignment_required,started_at,terminal_at,completion_kind,completion_note,completion_conclusion FROM ua_task WHERE task_id=$1 FOR UPDATE`, id).Scan(&t.ID, &t.Revision, &t.Visibility, &t.Status, &t.Title, &t.Description, &t.DueDate, &assignee, &t.WellID, &t.Organization.Kind, &t.Organization.NGDUID, &t.Organization.DepartmentID, &t.AppScope, &t.CohortVersion, &source, &t.SourceKind, &t.Priority, &t.AssignmentRequired, &started, &terminal, &kind, &note, &conclusion)
	if e != nil {
		return t, e
	}
	if source != nil {
		t.SourceCohortVersion = *source
	}
	if assignee != nil {
		t.AssigneeID = *assignee
		t.Assignee, e = uaEmployee(ctx, tx, *assignee)
		if e != nil {
			return t, e
		}
	}
	if started != nil {
		v := domain.UATimestamp(*started)
		t.StartedAt = &v
	}
	if terminal != nil {
		v := domain.UATimestamp(*terminal)
		t.TerminalAt = &v
	}
	if kind != nil {
		t.Completion = &domain.UATaskCompletion{Kind: *kind, Note: note, Conclusion: conclusion}
	}
	if t.WellID != nil {
		t.Wells = []domain.UATaskWell{{WellID: *t.WellID}}
	}
	t.Links = []domain.UAResultLink{}
	rows, e := tx.Query(ctx, `SELECT link_id FROM ua_task_result_link WHERE task_id=$1 AND removed_revision IS NULL ORDER BY link_id`, id)
	if e != nil {
		return t, e
	}
	defer rows.Close()
	for rows.Next() {
		var link int64
		if e = rows.Scan(&link); e != nil {
			return t, e
		}
		t.Links = append(t.Links, domain.UAResultLink{LinkID: link, Availability: "unavailable"})
	}
	if e = rows.Err(); e != nil {
		return t, e
	}
	return t, nil
}

// modelPendingTaskPriority сворачивает публикации незакрытого routing-интервала,
// сохраняя high и самый ранний срок до материализации task.
func modelPendingTaskPriority(ctx context.Context, tx pgx.Tx, scope, cohort, source string, well int64, pending *int64, run int64) (domain.TaskPriority, string, error) {
	from := run
	if pending != nil {
		from = *pending
	}
	rows, e := tx.Query(ctx, `SELECT verdict,recorded_at FROM ua_model_task_alert WHERE app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND well_id=$4 AND task_id IS NULL AND run_id BETWEEN $5 AND $6 ORDER BY run_id,alert_id`, scope, cohort, source, well, from, run)
	if e != nil {
		return "", "", e
	}
	defer rows.Close()
	var priority domain.TaskPriority
	due := ""
	for rows.Next() {
		var verdict string
		var at time.Time
		if e = rows.Scan(&verdict, &at); e != nil {
			return "", "", e
		}
		priority, due = domain.ModelTaskEscalation(priority, due, verdict, at)
	}
	if e = rows.Err(); e != nil {
		return "", "", e
	}
	if priority == "" || due == "" {
		return "", "", fmt.Errorf("pending model source interval is empty")
	}
	return priority, due, nil
}
