package postgres

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

var _ service.UATaskStore = (*Repository)(nil)

func uaNow(s domain.UAScope) time.Time {
	if s.Now.IsZero() {
		return time.Now().UTC()
	}
	return s.Now
}
func uaOrgPredicate(org *domain.OrganizationScope, alias string) sq.Sqlizer {
	if org == nil {
		return sq.Expr("FALSE")
	}
	switch org.Kind {
	case "organization":
		return sq.Expr("TRUE")
	case "ngdu":
		return sq.Eq{alias + ".ngdu_id": org.NGDUID}
	case "department":
		return sq.And{sq.Eq{alias + ".org_kind": "department", alias + ".ngdu_id": org.NGDUID, alias + ".department_id": org.DepartmentID}}
	default:
		return sq.Expr("FALSE")
	}
}
func uaGrantPredicate(actor int64, p domain.Permission, s domain.UAScope, alias string) sq.Sqlizer {
	return sq.Expr(`EXISTS(SELECT 1 FROM ua_employee_grant g WHERE g.viewer_id=? AND g.subject_id=`+alias+`.assignee_id AND g.permission=? AND g.app_scope=? AND g.cohort_version=? AND g.revoked_at IS NULL AND (g.org_kind='organization' OR (g.ngdu_id=`+alias+`.ngdu_id AND (g.org_kind='ngdu' OR (`+alias+`.org_kind='department' AND g.department_id=`+alias+`.department_id)))))`, actor, p, s.AppScope, s.CohortVersion)
}
func uaTaskPredicate(a domain.AuthorizationSnapshot, s domain.UAScope, alias string) sq.Sqlizer {
	actor := *s.Principal.AccountID
	terms := sq.Or{}
	if a.Require(domain.UATasksSelf) == nil {
		terms = append(terms, sq.Eq{alias + ".assignee_id": actor})
	}
	if a.Require(domain.UAWorkEmployeeRead) == nil {
		terms = append(terms, sq.And{sq.Eq{alias + ".visibility": "managed"}, uaOrgPredicate(a.Organization, alias), uaGrantPredicate(actor, domain.UAWorkEmployeeRead, s, alias)})
	}
	well := sqlBuilder.Select("uw.id").From("well uw").Where(sq.Expr("uw.id=tm.well_id")).Where(visibleWellPredicate(a, "uw"))
	if s.AppScope == "cohort" {
		well = well.Where(sq.Eq{"uw.id": s.WellIDs})
	}
	denied := sqlBuilder.Select("1").From("ua_task_well tm").Where(sq.Expr("tm.task_id=" + alias + ".task_id"))
	if a.Require("wells.read") == nil {
		denied = denied.Where(sq.Expr("NOT EXISTS(?)", well))
	}
	wellAccess := sq.Expr("NOT EXISTS(?)", denied)
	return sq.And{terms, sq.Eq{alias + ".app_scope": s.AppScope, alias + ".cohort_version": s.CohortVersion}, sq.Expr(`(`+alias+`.terminal_at IS NULL OR `+alias+`.terminal_at>=?::timestamptz-interval '365 days')`, uaNow(s)), wellAccess, sq.Expr(`NOT EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=` + alias + `.assignee_id) AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=` + alias + `.creator_id AND ` + alias + `.visibility='personal')`)}
}
func (r *Repository) uaTaskFrame(ctx context.Context, tx pgx.Tx, s domain.UAScope, ids []int64, write bool) (domain.UAAccessState, error) {
	if s.Principal.AccountID == nil {
		return domain.UAAccessState{}, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	ids = append(ids, *s.Principal.AccountID)
	if e := uaLockUsers(ctx, tx, ids); e != nil {
		return domain.UAAccessState{}, e
	}
	v, e := r.uaAuthorityTx(ctx, tx, s)
	if e != nil {
		return v, e
	}
	if !v.Activation.Tasks || !v.Activation.PolicyApproved || v.Activation.PolicyVersion != s.PolicyVersion {
		return v, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	if s.Generation != 0 && s.Generation != v.Activation.Generation {
		return v, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
	}
	if write && v.AcknowledgedAt == nil {
		return v, domain.UAErrorf(domain.Forbidden, "notice_required")
	}
	return v, nil
}
func uaTaskColumns() string {
	return `t.task_id,t.revision,t.visibility,t.status,t.title,t.description,to_char(t.due_date,'YYYY-MM-DD'),t.creator_id,t.assignee_id,t.org_kind,t.ngdu_id,t.department_id,t.app_scope,t.cohort_version,t.well_id,t.created_at,t.updated_at,t.started_at,t.terminal_at,t.completion_kind,t.completion_note,t.source_kind,t.priority,t.assignment_required,t.source_cohort_version,t.completion_conclusion`
}
func (r *Repository) uaLoadTask(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, id int64, lock bool) (domain.UATask, error) {
	q := sqlBuilder.Select(uaTaskColumns()).From("ua_task t").Where(sq.Eq{"t.task_id": id}).Where(uaTaskPredicate(a, s, "t"))
	if lock {
		q = q.Suffix("FOR UPDATE OF t")
	} else {
		q = q.Suffix("FOR SHARE OF t")
	}
	raw, args, e := build(q)
	if e != nil {
		return domain.UATask{}, e
	}
	var out domain.UATask
	var creator, assignee *int64
	var created, updated time.Time
	var started, terminal *time.Time
	var kind, note *string
	var source *string
	var conclusion *domain.TaskConclusion
	e = tx.QueryRow(ctx, raw, args...).Scan(&out.ID, &out.Revision, &out.Visibility, &out.Status, &out.Title, &out.Description, &out.DueDate, &creator, &assignee, &out.Organization.Kind, &out.Organization.NGDUID, &out.Organization.DepartmentID, &out.AppScope, &out.CohortVersion, &out.WellID, &created, &updated, &started, &terminal, &kind, &note, &out.SourceKind, &out.Priority, &out.AssignmentRequired, &source, &conclusion)
	if errors.Is(e, pgx.ErrNoRows) {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return out, e
	}
	if source != nil {
		out.SourceCohortVersion = *source
	}
	if creator != nil {
		out.CreatorID = *creator
	}
	if assignee != nil {
		out.AssigneeID = *assignee
	}
	out.CreatedAt = domain.UATimestamp(created)
	out.UpdatedAt = domain.UATimestamp(updated)
	if started != nil {
		v := domain.UATimestamp(*started)
		out.StartedAt = &v
	}
	if terminal != nil {
		v := domain.UATimestamp(*terminal)
		out.TerminalAt = &v
	}
	if kind != nil {
		out.Completion = &domain.UATaskCompletion{Kind: *kind, Note: note, Conclusion: conclusion}
	}
	out.Timezone = domain.UATimezone
	out.Overdue = domain.UATaskOverdue(out, uaNow(s))
	out.Links = []domain.UAResultLink{}
	if e = r.uaProjectTask(ctx, tx, s, a, &out); e != nil {
		return out, e
	}
	return out, nil
}
func uaEmployee(ctx context.Context, tx pgx.Tx, id int64) (*domain.UAEmployee, error) {
	if id <= 0 {
		return nil, nil
	}
	var out domain.UAEmployee
	e := tx.QueryRow(ctx, `SELECT id,name,active FROM auth_user WHERE id=$1 AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, id).Scan(&out.AccountID, &out.DisplayName, &out.Active)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, nil
	}
	return &out, e
}
func (r *Repository) uaProjectTask(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, t *domain.UATask) error {
	var e error
	t.Creator, e = uaEmployee(ctx, tx, t.CreatorID)
	if e != nil {
		return e
	}
	t.Assignee, e = uaEmployee(ctx, tx, t.AssigneeID)
	if e != nil {
		return e
	}
	idsQuery := sqlBuilder.Select("well.id").From("well").Join("ua_task_well m ON m.well_id=well.id").Where(sq.Eq{"m.task_id": t.ID}).Where(visibleWellPredicate(a, ""))
	if a.Require("wells.read") != nil {
		idsQuery = idsQuery.Where(sq.Expr("FALSE"))
	}
	if s.AppScope == "cohort" {
		idsQuery = idsQuery.Where(sq.Eq{"well.id": s.WellIDs})
	}
	idsQuery = idsQuery.OrderBy("well.id").Suffix("FOR SHARE OF well")
	found, e := list[struct {
		ID int64 `json:"id"`
	}](ctx, tx, idsQuery)
	if e != nil {
		return e
	}
	var members int
	if e = tx.QueryRow(ctx, `SELECT count(*) FROM ua_task_well WHERE task_id=$1`, t.ID).Scan(&members); e != nil {
		return e
	}
	if len(found) != members {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	t.Wells = []domain.UATaskWell{}
	t.WellLocations = []domain.UATaskWellLocation{}
	rows, e := tx.Query(ctx, `SELECT m.well_id,w.well_number,w.ngdu,n.name,w.department,d.name FROM ua_task_well m JOIN well w ON w.id=m.well_id LEFT JOIN ngdu n ON n.id=w.ngdu LEFT JOIN department d ON d.id=w.department WHERE m.task_id=$1 ORDER BY m.well_id`, t.ID)
	if e != nil {
		return e
	}
	for rows.Next() {
		var w domain.UATaskWell
		var location domain.UATaskWellLocation
		if e = rows.Scan(&w.WellID, &w.Number, &location.NGDUID, &location.NGDUName, &location.DepartmentID, &location.DepartmentName); e != nil {
			rows.Close()
			return e
		}
		t.Wells = append(t.Wells, w)
		location.WellID = w.WellID
		t.WellLocations = append(t.WellLocations, location)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return e
	}
	t.Well = nil
	t.WellUnavailable = false
	if len(t.Wells) == 1 {
		w := t.Wells[0]
		t.Well = &w
	}
	auth, e := r.uaTaskActions(ctx, tx, s, a, *t)
	if e != nil {
		return e
	}
	t.Links, e = r.uaTaskLinks(ctx, tx, s, t.ID)
	if e != nil {
		return e
	}
	if e = r.modelTaskSourceTx(ctx, tx, s, a, t); e != nil {
		return e
	}
	if e = r.deviationTaskContextTx(ctx, tx, s, t); e != nil {
		return e
	}
	if e = r.uaProjectTaskReviewTx(ctx, tx, s, a, t); e != nil {
		return e
	}
	t.Actions = domain.UATaskCurrentActions(*t, auth)
	if t.SourceKind == domain.TaskSourceModelAlert && a.Require("alerts.review") != nil {
		t.Actions.Start = false
		t.Actions.Complete = false
	}
	return nil
}
func (r *Repository) uaTaskActions(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, t domain.UATask) (domain.UATaskAuthority, error) {
	out := domain.UATaskAuthority{ActorID: *s.Principal.AccountID, Self: a.Require(domain.UATasksSelf) == nil, AssigneeActive: t.Assignee != nil && t.Assignee.Active}
	if t.Visibility == "managed" && a.Require(domain.UATasksEmployeeManage) == nil {
		if t.AssignmentRequired && t.AssigneeID == out.ActorID {
			out.Manage = true
			return out, nil
		}
		q := sqlBuilder.Select("t.task_id").From("ua_task t").Where(sq.Eq{"t.task_id": t.ID}).Where(uaOrgPredicate(a.Organization, "t")).Where(uaGrantPredicate(out.ActorID, domain.UATasksEmployeeManage, s, "t"))
		raw, args, e := build(q)
		if e != nil {
			return out, e
		}
		var id int64
		e = tx.QueryRow(ctx, raw, args...).Scan(&id)
		if e == nil {
			out.Manage = true
		} else if !errors.Is(e, pgx.ErrNoRows) {
			return out, e
		}
	}
	return out, nil
}
func (r *Repository) uaLockTaskParticipants(ctx context.Context, tx pgx.Tx, s domain.UAScope, id int64, extra *int64) ([]int64, error) {
	ids := []int64{}
	if s.Principal.AccountID == nil || s.Principal.Authorization == nil {
		return nil, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	current, ok := domain.CurrentPrincipal(ctx)
	if !ok || !current.Authenticated || current.Mechanism != "session" || current.AccountID == nil || *current.AccountID != *s.Principal.AccountID || current.Authorization == nil || current.Authorization.Epoch != s.Principal.Authorization.Epoch || !domain.RBACEnforced(ctx) {
		return nil, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	fresh, e := authorization(ctx, tx, *s.Principal.AccountID)
	if e != nil || !fresh.Active || fresh.Epoch != s.Principal.Authorization.Epoch {
		return nil, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	q := sqlBuilder.Select("t.assignee_id").From("ua_task t").Where(sq.Eq{"t.task_id": id}).Where(uaTaskPredicate(fresh, s, "t"))
	raw, args, e := build(q)
	if e != nil {
		return nil, e
	}
	var subject *int64
	e = tx.QueryRow(ctx, raw, args...).Scan(&subject)
	if errors.Is(e, pgx.ErrNoRows) {
		return nil, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return nil, e
	}
	if subject != nil {
		ids = append(ids, *subject)
	}
	if extra != nil {
		ids = append(ids, *extra)
	}
	return ids, nil
}
func uaCommandLock(ctx context.Context, tx pgx.Tx, actor int64, request string) error {
	_, e := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(74019328,hashtext($1))`, fmt.Sprintf("%d:%s", actor, request))
	return e
}
func uaTaskFingerprint(kind string, id int64, input any) []byte {
	switch v := input.(type) {
	case domain.UATaskCreate:
		if v.WellsInput {
			input = struct {
				Version string
				Legacy  domain.UATaskCreate
				WellIDs []int64
			}{"task-wells-v1", v, domain.UATaskInputIDs(nil, v.WellIDs, true)}
		}
	case domain.UATaskCommand:
		if v.WellsInput {
			input = struct {
				Version string
				Legacy  domain.UATaskCommand
				WellIDs []int64
			}{"task-wells-v1", v, domain.UATaskInputIDs(nil, v.WellIDs, true)}
		}
	}
	b, _ := json.Marshal(struct {
		Kind  string
		ID    int64
		Input any
	}{kind, id, input})
	h := sha256.Sum256(b)
	return h[:]
}
func uaTaskReplay(ctx context.Context, tx pgx.Tx, actor int64, request string, fingerprint []byte) (domain.UATaskReceipt, bool, error) {
	var v domain.UATaskReceipt
	var saved []byte
	var recorded time.Time
	e := tx.QueryRow(ctx, `SELECT request_id::text,task_id,applied_revision,recorded_at,action,changed,fingerprint FROM ua_task_command WHERE actor_id=$1 AND request_id=$2::uuid`, actor, request).Scan(&v.RequestID, &v.TaskID, &v.AppliedRevision, &recorded, &v.Action, &v.Changed, &saved)
	if errors.Is(e, pgx.ErrNoRows) {
		return v, false, nil
	}
	if e != nil {
		return v, false, e
	}
	if !bytes.Equal(saved, fingerprint) {
		return v, false, domain.UAErrorf(domain.Duplicate, "idempotency_conflict")
	}
	v.RecordedAt = domain.UATimestamp(recorded)
	return v, true, nil
}
func (r *Repository) uaSaveTaskReceipt(ctx context.Context, tx pgx.Tx, actor int64, request, action string, t domain.UATask, changed bool, fingerprint []byte, now time.Time) (domain.UATaskReceipt, error) {
	v := domain.UATaskReceipt{RequestID: request, TaskID: t.ID, AppliedRevision: t.Revision, RecordedAt: domain.UATimestamp(now), Action: action, Changed: changed}
	_, e := tx.Exec(ctx, `INSERT INTO ua_task_command(actor_id,request_id,fingerprint,task_id,applied_revision,action,changed,recorded_at,ua_origin)VALUES($1,$2::uuid,$3,$4,$5,$6,$7,$8,$9)`, actor, request, fingerprint, t.ID, t.Revision, action, changed, now, uaOriginBytes(ctx, domain.UAActionID("ua_tasks."+action)))
	if e == nil {
		kind := domain.UACommitted
		if !changed {
			kind = domain.UANoOp
		}
		_ = r.captureUAOutcomeTx(ctx, tx, domain.UASourceCapture{SourceKind: "task_command", SourceKey: fmt.Sprintf("%d:%s", actor, request), Revision: t.Revision, Action: domain.UAActionID("ua_tasks." + action), Kind: kind, RecordedAt: now, ActorKind: "personal", ActorAccountID: &actor, Origin: uaOutcomeOrigin(ctx, domain.UAActionID("ua_tasks."+action))})
	}
	return v, e
}
func (r *Repository) uaAssignment(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, subjectID int64, wellIDs []int64) (domain.OrganizationScope, error) {
	subject, e := authorization(ctx, tx, subjectID)
	if e != nil || !subject.Active || subject.Organization == nil {
		return domain.OrganizationScope{}, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	var erased bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=$1)`, subjectID).Scan(&erased); e != nil {
		return domain.OrganizationScope{}, e
	}
	if erased {
		return domain.OrganizationScope{}, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if len(wellIDs) > 0 {
		if a.Require("wells.read") != nil || subject.Require("wells.read") != nil {
			return domain.OrganizationScope{}, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
		q := sqlBuilder.Select("id").From("well").Where(sq.Eq{"id": wellIDs}).Where(visibleWellPredicate(a, "")).Where(visibleWellPredicate(subject, "")).OrderBy("id").Suffix("FOR SHARE")
		if s.AppScope == "cohort" {
			q = q.Where(sq.Eq{"id": s.WellIDs})
		}
		found, e := list[struct {
			ID int64 `json:"id"`
		}](ctx, tx, q)
		if e != nil {
			return domain.OrganizationScope{}, e
		}
		if len(found) != len(wellIDs) {
			return domain.OrganizationScope{}, domain.UAErrorf(domain.Missing, "resource_unavailable")
		}
	}
	return *subject.Organization, nil
}
func uaRequireGrantTx(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, subject int64, p domain.Permission) error {
	if a.Require(p) != nil {
		return domain.UAErrorf(domain.Forbidden, "permission_required")
	}
	var org domain.OrganizationScope
	e := tx.QueryRow(ctx, `SELECT org_kind,ngdu_id,department_id FROM ua_employee_grant WHERE viewer_id=$1 AND subject_id=$2 AND permission=$3 AND app_scope=$4 AND cohort_version=$5 AND revoked_at IS NULL FOR SHARE`, *s.Principal.AccountID, subject, p, s.AppScope, s.CohortVersion).Scan(&org.Kind, &org.NGDUID, &org.DepartmentID)
	if errors.Is(e, pgx.ErrNoRows) {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	if e != nil {
		return e
	}
	current, e := authorization(ctx, tx, subject)
	if e != nil {
		return e
	}
	if !current.Active || !uaOrgAllows(a, current, org) {
		return domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	return nil
}
func (r *Repository) CreateTask(ctx context.Context, s domain.UAScope, in domain.UATaskCreate) (out domain.UATaskCommandResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	if s.Principal.AccountID == nil {
		return out, domain.UAErrorf(domain.Unauthorized, "session_expired")
	}
	actor := *s.Principal.AccountID
	assignee := actor
	if in.AssigneeID != nil {
		assignee = *in.AssigneeID
	}
	v, e := r.uaTaskFrame(ctx, tx, s, []int64{assignee}, true)
	if e != nil {
		return out, e
	}
	if in.Visibility == "personal" {
		if v.Authorization.Require(domain.UATasksSelf) != nil {
			return out, domain.UAErrorf(domain.Forbidden, "permission_required")
		}
	} else {
		if e = uaRequireGrantTx(ctx, tx, s, v.Authorization, assignee, domain.UATasksEmployeeManage); e != nil {
			return out, e
		}
	}
	org, e := r.uaAssignment(ctx, tx, s, v.Authorization, assignee, domain.UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput))
	if e != nil {
		return out, e
	}
	if e = uaCommandLock(ctx, tx, actor, in.RequestID); e != nil {
		return out, e
	}
	fp := uaTaskFingerprint("create", 0, in)
	receipt, replay, e := uaTaskReplay(ctx, tx, actor, in.RequestID, fp)
	if e != nil {
		return out, e
	}
	if replay {
		t, e := r.uaLoadTask(ctx, tx, s, v.Authorization, receipt.TaskID, false)
		if e != nil {
			return out, e
		}
		return domain.UATaskCommandResult{Receipt: receipt, Task: t, Replay: true}, tx.Commit(ctx)
	}
	now := uaNow(s)
	var id int64
	e = tx.QueryRow(ctx, `INSERT INTO ua_task(creator_id,assignee_id,visibility,title,description,due_date,org_kind,ngdu_id,department_id,app_scope,cohort_version,well_id,created_at,updated_at)VALUES($1,$2,$3,$4,$5,$6::date,$7,$8,$9,$10,$11,$12,$13,$13) RETURNING task_id`, actor, assignee, in.Visibility, in.Title, in.Description, in.DueDate, org.Kind, org.NGDUID, org.DepartmentID, s.AppScope, s.CohortVersion, domain.UATaskSingleton(domain.UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput)), now).Scan(&id)
	if e != nil {
		return out, e
	}
	if e = uaWriteTaskWells(ctx, tx, id, domain.UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput)); e != nil {
		return out, e
	}
	t, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id, false)
	if e != nil {
		return out, e
	}
	if e = uaSaveTaskEvent(ctx, tx, actor, "create", "", nil, t, now); e != nil {
		return out, e
	}
	receipt, e = r.uaSaveTaskReceipt(ctx, tx, actor, in.RequestID, "create", t, true, fp, now)
	if e != nil {
		return out, e
	}
	return domain.UATaskCommandResult{Receipt: receipt, Task: t}, tx.Commit(ctx)
}
func (r *Repository) ApplyTaskCommand(ctx context.Context, s domain.UAScope, id int64, in domain.UATaskCommand) (out domain.UATaskCommandResult, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	ids, e := r.uaLockTaskParticipants(ctx, tx, s, id, in.AssigneeID)
	if e != nil {
		return out, e
	}
	v, e := r.uaTaskFrame(ctx, tx, s, ids, true)
	if e != nil {
		return out, e
	}
	if e = lockDeviationTaskCase(ctx, tx, id); e != nil {
		return out, e
	}
	if e = lockModelTaskState(ctx, tx, id); e != nil {
		return out, e
	}
	t, e := r.uaLoadTask(ctx, tx, s, v.Authorization, id, true)
	if e != nil {
		return out, e
	}
	if !uaContainsID(ids, t.AssigneeID) {
		return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	if e = uaCommandLock(ctx, tx, *s.Principal.AccountID, in.RequestID); e != nil {
		return out, e
	}
	fp := uaTaskFingerprint("command", id, in)
	receipt, replay, e := uaTaskReplay(ctx, tx, *s.Principal.AccountID, in.RequestID, fp)
	if e != nil {
		return out, e
	}
	if replay {
		return domain.UATaskCommandResult{Receipt: receipt, Task: t, Replay: true}, tx.Commit(ctx)
	}
	authority, e := r.uaTaskActions(ctx, tx, s, v.Authorization, t)
	if e != nil {
		return out, e
	}
	if t.Revision != in.ExpectedRevision {
		if uaTaskConflictActionAllowed(t, authority, in.Action) {
			r.uaCommitKnownConflictTx(ctx, tx, domain.UAActionID("ua_tasks."+in.Action))
		}
		return out, domain.UAErrorf(domain.Duplicate, "revision_conflict")
	}
	if e = r.deviationCommandTx(ctx, tx, s, v.Authorization, t, in); e != nil {
		return out, e
	}
	var org *domain.OrganizationScope
	if in.Action == "reassign" {
		if t.SourceKind == domain.TaskSourceModelAlert {
			target, e := authorization(ctx, tx, *in.AssigneeID)
			if e != nil {
				return out, e
			}
			if target.Require(domain.UATasksSelf, "wells.read", "alerts.read", "alerts.review") != nil {
				return out, domain.UAErrorf(domain.Forbidden, "permission_required")
			}
		}
		if !authority.Manage {
			return out, domain.UAErrorf(domain.Forbidden, "permission_required")
		}
		if e = uaRequireGrantTx(ctx, tx, s, v.Authorization, *in.AssigneeID, domain.UATasksEmployeeManage); e != nil {
			return out, e
		}
		o, e := r.uaAssignment(ctx, tx, s, v.Authorization, *in.AssigneeID, domain.UATaskWellIDs(t))
		if e != nil {
			return out, e
		}
		org = &o
	}
	if in.Action == "edit" {
		if t.SourceKind == domain.TaskSourceModelAlert && !slices.Equal(domain.UATaskWellIDs(t), domain.UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput)) {
			return out, domain.UAErrorf(domain.Invalid, "immutable_model_task_source")
		}
		if !in.WellsInput && len(t.Wells) > 1 {
			return out, domain.UAErrorf(domain.Duplicate, "multiwell_client_required")
		}
		if _, e = r.uaAssignment(ctx, tx, s, v.Authorization, t.AssigneeID, domain.UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput)); e != nil {
			return out, e
		}
	}
	if in.Action == "complete" {
		for _, l := range t.Links {
			if l.Availability == "available" {
				authority.AvailableResult = true
			}
		}
		if len(t.Links) > 0 && !authority.AvailableResult && (in.CompletionNote == nil || *in.CompletionNote == "") {
			return out, domain.UAErrorf(domain.Duplicate, "result_unavailable")
		}
	}
	if t.SourceKind == domain.TaskSourceModelAlert && in.Action == "reopen" {
		var conflict bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ua_task WHERE task_id<>$1 AND source_kind='model_alert' AND app_scope=$2 AND cohort_version=$3 AND source_cohort_version=$4 AND well_id=$5 AND status IN('assigned','in_progress') AND assignee_id IS NOT NULL)`, t.ID, t.AppScope, t.CohortVersion, t.SourceCohortVersion, t.WellID).Scan(&conflict); e != nil {
			return out, e
		}
		if conflict {
			return out, domain.UAErrorf(domain.Duplicate, "active_model_task_exists")
		}
	}
	change, e := domain.TransitionUATask(t, in, authority, uaNow(s))
	if e != nil {
		return out, e
	}
	if in.Action == "link" || in.Action == "unlink" {
		if e = r.uaMutateTaskLink(ctx, tx, s, t, in); e != nil {
			return out, e
		}
	}
	if e = r.syncModelTaskReviewTx(ctx, tx, t, in, *s.Principal.AccountID, uaNow(s)); e != nil {
		return out, e
	}
	next := change.Task
	if org != nil {
		next.Organization = *org
	}
	if change.Changed {
		var kind, note *string
		var conclusion *domain.TaskConclusion
		if next.Completion != nil {
			kind = &next.Completion.Kind
			note = next.Completion.Note
			conclusion = next.Completion.Conclusion
		}
		_, e = tx.Exec(ctx, `UPDATE ua_task SET revision=$2,status=$3,title=$4,description=$5,due_date=$6::date,assignee_id=$7,well_id=$8,started_at=$9::timestamptz,terminal_at=$10::timestamptz,updated_at=$11,completion_kind=$12,completion_note=$13,org_kind=$14,ngdu_id=$15,department_id=$16,completion_conclusion=$17,assignment_required=$18 WHERE task_id=$1`, next.ID, next.Revision, next.Status, next.Title, next.Description, next.DueDate, next.AssigneeID, next.WellID, next.StartedAt, next.TerminalAt, uaNow(s), kind, note, next.Organization.Kind, next.Organization.NGDUID, next.Organization.DepartmentID, conclusion, next.AssignmentRequired)
		if e != nil {
			return out, e
		}
		if next.SourceKind == domain.TaskSourceModelAlert && in.Action == "reopen" {
			if _, e = tx.Exec(ctx, `UPDATE ua_model_task_state SET open_task_id=$5 WHERE app_scope=$1 AND cohort_version=$2 AND source_cohort_version=$3 AND well_id=$4`, next.AppScope, next.CohortVersion, next.SourceCohortVersion, next.WellID, next.ID); e != nil {
				return out, e
			}
		}
		if in.Action == "edit" {
			if e = uaWriteTaskWells(ctx, tx, next.ID, domain.UATaskWellIDs(next)); e != nil {
				return out, e
			}
		}
		if e = r.uaProjectTask(ctx, tx, s, v.Authorization, &next); e != nil {
			return out, e
		}
		if e = uaSaveTaskEvent(ctx, tx, *s.Principal.AccountID, in.Action, in.Reason, &t, next, uaNow(s)); e != nil {
			return out, e
		}
	}
	if change.Changed {
		if e = uaTrackSubmissionTx(ctx, tx, t, next, in.Action, in.Reason, *s.Principal.AccountID, uaNow(s)); e != nil {
			return out, e
		}
		if e = r.uaProjectTaskReviewTx(ctx, tx, s, v.Authorization, &next); e != nil {
			return out, e
		}
	}

	receipt, e = r.uaSaveTaskReceipt(ctx, tx, *s.Principal.AccountID, in.RequestID, in.Action, next, change.Changed, fp, uaNow(s))
	if e != nil {
		return out, e
	}
	return domain.UATaskCommandResult{Receipt: receipt, Task: next}, tx.Commit(ctx)
}
func uaContainsID(ids []int64, id int64) bool {
	for _, v := range ids {
		if v == id {
			return true
		}
	}
	return false
}
func (r *Repository) GetTask(ctx context.Context, s domain.UAScope, id int64) (out domain.UATask, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	defer func() { err = uaStoreError(err) }()
	tx, e := r.uaBegin(ctx)
	if e != nil {
		return out, e
	}
	defer tx.Rollback(ctx)
	ids, e := r.uaLockTaskParticipants(ctx, tx, s, id, nil)
	if e != nil {
		return out, e
	}
	v, e := r.uaTaskFrame(ctx, tx, s, ids, false)
	if e != nil {
		return out, e
	}
	out, e = r.uaLoadTask(ctx, tx, s, v.Authorization, id, false)
	if e != nil {
		return out, e
	}
	return out, tx.Commit(ctx)
}

func uaWriteTaskWells(ctx context.Context, tx pgx.Tx, id int64, ids []int64) error {
	if _, e := tx.Exec(ctx, `DELETE FROM ua_task_well WHERE task_id=$1`, id); e != nil {
		return e
	}
	if len(ids) == 0 {
		return nil
	}
	q := sqlBuilder.Insert("ua_task_well").Columns("task_id", "well_id", "position")
	for i, well := range ids {
		q = q.Values(id, well, i+1)
	}
	raw, args, e := build(q)
	if e != nil {
		return e
	}
	_, e = tx.Exec(ctx, raw, args...)
	return e
}
