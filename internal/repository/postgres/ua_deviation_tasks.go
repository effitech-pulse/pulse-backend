package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func deviationPolicy(s domain.UAScope) domain.OperatingPolicy {
	return domain.OperatingPolicy{AppScope: s.AppScope, CohortVersion: s.CohortVersion}
}
func (r *Repository) deviationTargetTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, actor domain.AuthorizationSnapshot, target int64, c domain.DeviationContext) (domain.OrganizationScope, error) {
	a, e := authorization(ctx, tx, target)
	if e != nil {
		return domain.OrganizationScope{}, e
	}
	if a.Require(domain.UATasksSelf, "wells.read", "telemetry.read", "operating_reports.read") != nil {
		return domain.OrganizationScope{}, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	if e = deviationContextAccessForAuthorization(ctx, tx, deviationPolicy(s), a, c); e != nil {
		return domain.OrganizationScope{}, e
	}
	return r.uaAssignment(ctx, tx, s, actor, target, []int64{int64(c.WellID)})
}
func lockDeviationCase(ctx context.Context, tx pgx.Tx, s domain.UAScope, c domain.DeviationContext) (*int64, error) {
	if _, e := tx.Exec(ctx, `INSERT INTO ua_deviation_case(app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id)VALUES($1,$2,$3,$4,$5)ON CONFLICT DO NOTHING`, s.AppScope, s.CohortVersion, c.WellID, c.MeasurementFieldID, c.SetpointFieldID); e != nil {
		return nil, e
	}
	var open *int64
	e := tx.QueryRow(ctx, `SELECT open_task_id FROM ua_deviation_case WHERE app_scope=$1 AND cohort_version=$2 AND well_id=$3 AND measurement_field_id=$4 AND setpoint_field_id=$5 FOR UPDATE`, s.AppScope, s.CohortVersion, c.WellID, c.MeasurementFieldID, c.SetpointFieldID).Scan(&open)
	return open, e
}
func (r *Repository) CreateDeviationTask(ctx context.Context, s domain.UAScope, in domain.DeviationTaskCreate) (out domain.DeviationTaskResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = deviationStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	v, e := r.uaTaskFrame(ctx, tx, s, []int64{in.AssigneeID}, true)
	if e != nil {
		return out, e
	}
	if e = uaRequireGrantTx(ctx, tx, s, v.Authorization, in.AssigneeID, domain.UATasksEmployeeManage); e != nil {
		return out, e
	}
	actor := *s.Principal.AccountID
	if e = uaCommandLock(ctx, tx, actor, in.RequestID); e != nil {
		return out, e
	}
	fp := uaTaskFingerprint("deviation_create", 0, in)
	receipt, replay, e := uaTaskReplay(ctx, tx, actor, in.RequestID, fp)
	if e != nil {
		return out, e
	}
	if replay {
		task, e := r.uaLoadTask(ctx, tx, s, v.Authorization, receipt.TaskID, false)
		if e != nil {
			return out, e
		}
		if task.DeviationContext == nil {
			return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		if _, e = r.deviationTargetTx(ctx, tx, s, v.Authorization, in.AssigneeID, *task.DeviationContext); e != nil {
			return out, e
		}
		disposition := "existing"
		if receipt.Changed {
			disposition = "created"
		}
		return domain.DeviationTaskResult{UATaskCommandResult: domain.UATaskCommandResult{Receipt: receipt, Task: task, Replay: true}, Disposition: disposition}, tx.Commit(ctx)
	}
	c, e := resolveDeviationContext(ctx, tx, deviationPolicy(s), in.ContextToken)
	if e != nil {
		return out, e
	}
	org, e := r.deviationTargetTx(ctx, tx, s, v.Authorization, in.AssigneeID, c)
	if e != nil {
		return out, e
	}
	open, e := lockDeviationCase(ctx, tx, s, c)
	if e != nil {
		return out, e
	}
	if open != nil {
		task, e := r.uaLoadTask(ctx, tx, s, v.Authorization, *open, false)
		if e != nil {
			return out, e
		}
		if task.Status == "assigned" || task.Status == "in_progress" {
			receipt, e = r.uaSaveTaskReceipt(ctx, tx, actor, in.RequestID, "create", task, false, fp, uaNow(s))
			if e != nil {
				return out, e
			}
			return domain.DeviationTaskResult{UATaskCommandResult: domain.UATaskCommandResult{Receipt: receipt, Task: task}, Disposition: "existing"}, tx.Commit(ctx)
		}
	}
	var id int64
	now := uaNow(s)
	e = tx.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,ngdu_id,department_id,app_scope,cohort_version,well_id,created_at,updated_at)VALUES($1,$2,'managed',$3,$4,$5::date,$6,$7,$8,$9,$10,$11,$12,$12)RETURNING task_id`, actor, in.AssigneeID, in.Title, in.Description, in.DueDate, org.Kind, org.NGDUID, org.DepartmentID, s.AppScope, s.CohortVersion, c.WellID, now).Scan(&id)
	if e != nil {
		return out, e
	}
	if e = uaWriteTaskWells(ctx, tx, id, []int64{int64(c.WellID)}); e != nil {
		return out, e
	}
	raw, e := json.Marshal(c)
	if e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `INSERT INTO ua_deviation_task(task_id,app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id,context_snapshot)VALUES($1,$2,$3,$4,$5,$6,$7)`, id, s.AppScope, s.CohortVersion, c.WellID, c.MeasurementFieldID, c.SetpointFieldID, raw); e != nil {
		return out, e
	}
	if _, e = tx.Exec(ctx, `UPDATE ua_deviation_case SET open_task_id=$6 WHERE app_scope=$1 AND cohort_version=$2 AND well_id=$3 AND measurement_field_id=$4 AND setpoint_field_id=$5`, s.AppScope, s.CohortVersion, c.WellID, c.MeasurementFieldID, c.SetpointFieldID, id); e != nil {
		return out, e
	}
	task, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id, false)
	if e != nil {
		return out, e
	}
	if e = uaSaveTaskEvent(ctx, tx, actor, "create", "", nil, task, now); e != nil {
		return out, e
	}
	receipt, e = r.uaSaveTaskReceipt(ctx, tx, actor, in.RequestID, "create", task, true, fp, now)
	if e != nil {
		return out, e
	}
	return domain.DeviationTaskResult{UATaskCommandResult: domain.UATaskCommandResult{Receipt: receipt, Task: task}, Disposition: "created"}, tx.Commit(ctx)
}

// Called from the ordinary UA projection; absence of schema33 preserves legacy tasks.
func (r *Repository) deviationTaskContextTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, t *domain.UATask) error {
	var ready bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('ua_deviation_task')IS NOT NULL`).Scan(&ready); e != nil {
		return e
	}
	if !ready {
		return nil
	}
	var raw []byte
	e := tx.QueryRow(ctx, `SELECT context_snapshot FROM ua_deviation_task WHERE task_id=$1`, t.ID).Scan(&raw)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil
	}
	if e != nil {
		return e
	}
	var c domain.DeviationContext
	if e = json.Unmarshal(raw, &c); e != nil {
		return e
	}
	if e = deviationContextAccess(ctx, tx, deviationPolicy(s), c); e != nil {
		return e
	}
	t.DeviationContext = &c
	t.Observations, e = r.deviationTaskObservationsTx(ctx, tx, s, t.ID)
	return e
}

// Lock pair/source before case/task, matching context resolution and pair edits.
func lockDeviationTaskCase(ctx context.Context, tx pgx.Tx, id int64) error {
	var ready bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('ua_deviation_task')IS NOT NULL`).Scan(&ready); e != nil {
		return e
	}
	if !ready {
		return nil
	}
	var pairID string
	e := tx.QueryRow(ctx, `SELECT context_snapshot->>'pair_id' FROM ua_deviation_task WHERE task_id=$1`, id).Scan(&pairID)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil
	}
	if e != nil {
		return e
	}
	if _, e = deviationPairBindingsTx(ctx, tx, pairID); e != nil {
		return e
	}
	_, e = tx.Exec(ctx, `SELECT 1 FROM ua_deviation_case c JOIN ua_deviation_task d USING(app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id)WHERE d.task_id=$1 FOR UPDATE OF c`, id)
	return e
}
func (r *Repository) deviationCommandTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, t domain.UATask, in domain.UATaskCommand) error {
	if t.DeviationContext == nil {
		return nil
	}
	switch in.Action {
	case "edit":
		ids := domain.UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput)
		if len(ids) != 1 || ids[0] != int64(t.DeviationContext.WellID) {
			return domain.UAErrorf(domain.Invalid, "immutable_deviation_source")
		}
	case "reassign":
		if _, e := r.deviationTargetTx(ctx, tx, s, a, *in.AssigneeID, *t.DeviationContext); e != nil {
			return e
		}
	case "complete":
		if in.CompletionNote == nil || *in.CompletionNote == "" {
			return domain.UAErrorf(domain.Invalid, "completion_note_required")
		}
	case "reopen":
		var open *int64
		if e := tx.QueryRow(ctx, `SELECT open_task_id FROM ua_deviation_case WHERE app_scope=$1 AND cohort_version=$2 AND well_id=$3 AND measurement_field_id=$4 AND setpoint_field_id=$5`, s.AppScope, s.CohortVersion, t.DeviationContext.WellID, t.DeviationContext.MeasurementFieldID, t.DeviationContext.SetpointFieldID).Scan(&open); e != nil {
			return e
		}
		if open != nil && *open != t.ID {
			return domain.UAErrorf(domain.Duplicate, "active_deviation_task_exists")
		}
	}
	return nil
}
func (r *Repository) deviationResultsTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, well int64, measurement, setpoint string) (domain.DeviationTaskResults, error) {
	out := domain.DeviationTaskResults{}
	q := sqlBuilder.Select("t.task_id", "t.status").From("ua_task t").Join("ua_deviation_task d ON d.task_id=t.task_id").Where(sq.Eq{"d.app_scope": s.AppScope, "d.cohort_version": s.CohortVersion, "d.well_id": well, "d.measurement_field_id": measurement, "d.setpoint_field_id": setpoint}).Where(uaTaskPredicate(a, s, "t")).OrderBy("t.terminal_at DESC NULLS FIRST", "t.task_id DESC")
	raw, args, e := build(q)
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, raw, args...)
	if e != nil {
		return out, e
	}
	type found struct {
		id     int64
		status string
	}
	ids := []found{}
	for rows.Next() {
		var v found
		if e = rows.Scan(&v.id, &v.status); e != nil {
			rows.Close()
			return out, e
		}
		ids = append(ids, v)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	for _, v := range ids {
		if v.status == "cancelled" || v.status == "completed" && out.LatestCompleted != nil || (v.status == "assigned" || v.status == "in_progress") && out.Open != nil {
			continue
		}
		task, e := r.uaLoadTask(ctx, tx, s, a, v.id, false)
		if e != nil {
			if isMissing(e) {
				continue
			}
			return out, e
		}
		if v.status == "completed" {
			out.LatestCompleted = &task
		} else {
			out.Open = &task
		}
		if out.Open != nil && out.LatestCompleted != nil {
			break
		}
	}
	return out, nil
}
func (r *Repository) DeviationTaskResults(ctx context.Context, s domain.UAScope, well int64, measurement, setpoint string) (out domain.DeviationTaskResults, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = deviationStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	v, e := r.uaTaskFrame(ctx, tx, s, nil, false)
	if e != nil {
		return out, e
	}
	out, e = r.deviationResultsTx(ctx, tx, s, v.Authorization, well, measurement, setpoint)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

// DeviationTaskResultsBatch projects current UA truth for a report in one bounded
// query. Source permissions and the pair are checked once; well/task ACL is in SQL.
func (r *Repository) DeviationTaskResultsBatch(ctx context.Context, s domain.UAScope, wellIDs []int64, pairID string) (out map[int64]domain.DeviationRowResults, err error) {
	out = map[int64]domain.DeviationRowResults{}
	if len(wellIDs) == 0 {
		return out, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = deviationStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	v, e := r.uaTaskFrame(ctx, tx, s, nil, false)
	if e != nil {
		return out, e
	}
	if v.Authorization.Require("operating_reports.read", "telemetry.read", "integrations.read") != nil {
		return out, domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	pair, e := deviationPairBindingsTx(ctx, tx, pairID)
	if e != nil {
		return out, e
	}
	q := sqlBuilder.Select(`d.well_id,jsonb_build_object('task_id',t.task_id::text,'revision',t.revision::text,'status',t.status,'due_date',to_char(t.due_date,'YYYY-MM-DD'),'terminal_at',t.terminal_at,'deviation_context',d.context_snapshot,'completion',CASE WHEN t.completion_kind IS NULL THEN NULL ELSE jsonb_build_object('kind',t.completion_kind,'note',t.completion_note)END,'assignee',jsonb_build_object('account_id',u.id::text,'display_name',u.name,'active',u.active)),row_number()OVER(PARTITION BY d.well_id,CASE WHEN t.status IN('assigned','in_progress')THEN 'open' ELSE 'completed'END ORDER BY t.terminal_at DESC NULLS FIRST,t.task_id DESC) AS position`).From("ua_task t").Join("ua_deviation_task d ON d.task_id=t.task_id").Join("auth_user u ON u.id=t.assignee_id").Where(sq.Eq{"d.app_scope": s.AppScope, "d.cohort_version": s.CohortVersion, "d.well_id": wellIDs, "d.measurement_field_id": pair.MeasurementFieldID, "d.setpoint_field_id": pair.SetpointFieldID}).Where(sq.NotEq{"t.status": "cancelled"}).Where(uaTaskPredicate(v.Authorization, s, "t"))
	raw, args, e := build(q)
	if e != nil {
		return out, e
	}
	rows, e := tx.Query(ctx, `SELECT well_id,jsonb_build_object FROM (`+raw+`) projected WHERE position=1`, args...)
	if e != nil {
		return out, e
	}
	for rows.Next() {
		var well int64
		var b []byte
		if e = rows.Scan(&well, &b); e != nil {
			rows.Close()
			return out, e
		}
		var task domain.DeviationTaskSummary
		if e = json.Unmarshal(b, &task); e != nil {
			rows.Close()
			return out, e
		}
		c := task.DeviationContext
		if c == nil || c.SourceID != pair.SourceID || c.MeasurementFieldID != pair.MeasurementFieldID || c.SetpointFieldID != pair.SetpointFieldID {
			continue
		}
		result := out[well]
		if task.Status == "completed" {
			result.LatestCompleted = &task
		} else {
			result.Open = &task
		}
		out[well] = result
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return out, e
	}
	// A second bounded query projects observations only after their independent
	// source/channel permission check. No inaccessible observation ID is returned.
	if v.Authorization.Require("telemetry.observations.read") == nil {
		tasks := map[int64]*domain.DeviationTaskSummary{}
		taskIDs := []int64{}
		for _, result := range out {
			for _, task := range []*domain.DeviationTaskSummary{result.Open, result.LatestCompleted} {
				if task != nil {
					tasks[task.ID] = task
					taskIDs = append(taskIDs, task.ID)
				}
			}
		}
		if len(taskIDs) > 0 {
			rows, e = tx.Query(ctx, `SELECT l.task_id,o.observation_id,o.well_id,o.source_id,o.channels,o.from_at,o.to_at,o.comment,o.author_id,o.recorded_at
    FROM ua_deviation_observation l JOIN telemetry_observation o USING(observation_id)
    JOIN ua_deviation_task d ON d.task_id=l.task_id JOIN telemetry_source os ON os.id=o.source_id AND os.archived_at IS NULL
    WHERE l.task_id=ANY($1::bigint[]) AND l.removed_revision IS NULL AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=o.author_id) AND o.well_id=d.well_id AND o.app_scope=d.app_scope AND o.cohort_version=d.cohort_version
    AND EXISTS(SELECT 1 FROM telemetry_source_measurement m WHERE m.source_id=o.source_id AND m.well_id='pulse:'||o.well_id::text)
    AND NOT EXISTS(SELECT 1 FROM unnest(o.channels)c WHERE NOT EXISTS(SELECT 1 FROM jsonb_array_elements(os.config->'mappings')m WHERE m->>'parameter'=c)) ORDER BY o.observation_id`, taskIDs)
			if e != nil {
				return out, e
			}
			for rows.Next() {
				var taskID int64
				var o domain.TelemetryObservation
				if e = rows.Scan(&taskID, &o.ID, &o.WellID, &o.SourceID, &o.Channels, &o.From, &o.To, &o.Comment, &o.AuthorID, &o.RecordedAt); e != nil {
					rows.Close()
					return out, e
				}
				tasks[taskID].Observations = append(tasks[taskID].Observations, o)
			}
			e = rows.Err()
			rows.Close()
			if e != nil {
				return out, e
			}
		}
	}

	return out, tx.Commit(ctx)
}
