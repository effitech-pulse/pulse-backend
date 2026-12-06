package postgres

import (
	"context"
	"encoding/json"
	"strconv"
	"time"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// teamReportSQL keeps metric facts and their drill-down in one scoped snapshot.
const teamReportSQL = `WITH params AS (SELECT ?::timestamptz f,?::timestamptz z,?::date closing_day),
employees AS (?), tasks AS (?),
selected_events AS (
 SELECT e.*,t.org_kind,t.ngdu_id,t.department_id,
 NOT EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(e.after_state->'wells')='array' THEN e.after_state->'wells' WHEN e.after_state->>'well_id' IS NOT NULL THEN jsonb_build_array(jsonb_build_object('well_id',e.after_state->>'well_id')) ELSE '[]'::jsonb END) sw WHERE NOT EXISTS (?)) well_permitted
 FROM tasks t JOIN LATERAL (
  (SELECT e.* FROM ua_task_event e,params p WHERE e.task_id=t.task_id AND e.recorded_at<p.f ORDER BY e.revision DESC LIMIT 1)
  UNION ALL
  (SELECT e.* FROM ua_task_event e,params p WHERE e.task_id=t.task_id AND e.recorded_at>=p.f AND e.recorded_at<p.z)
 ) e ON TRUE

),
events AS (
 SELECT e.*,NULLIF(e.after_state->'assignee'->>'account_id','')::bigint assignee,
 NULLIF(e.before_state->'assignee'->>'account_id','')::bigint previous_assignee,
 'n:'||lpad(e.event_id::text,20,'0') id,
 e.well_permitted AND EXISTS(SELECT 1 FROM employees u WHERE u.account_id=NULLIF(e.after_state->'assignee'->>'account_id','')::bigint AND (u.grant_kind='organization' OR (u.grant_ngdu=e.ngdu_id AND (u.grant_kind='ngdu' OR (e.org_kind='department' AND u.grant_department=e.department_id))))) permitted
 FROM selected_events e
),
opening AS (SELECT DISTINCT ON(task_id) * FROM events,params WHERE recorded_at<f ORDER BY task_id,revision DESC),
closing AS (SELECT DISTINCT ON(task_id) * FROM events ORDER BY task_id,revision DESC),
base_facts AS (
 SELECT 'opening_open' metric,assignee employee_id,id,task_id,recorded_at,actor_id,action,after_state,reason,org_kind,ngdu_id,department_id FROM opening WHERE permitted AND after_state->>'status' IN('assigned','in_progress')
 UNION ALL SELECT 'closing_open',assignee,id,task_id,recorded_at,actor_id,action,after_state,reason,org_kind,ngdu_id,department_id FROM closing WHERE permitted AND after_state->>'status' IN('assigned','in_progress')
 UNION ALL SELECT 'closing_overdue',assignee,id,task_id,recorded_at,actor_id,action,after_state,reason,org_kind,ngdu_id,department_id FROM closing,params WHERE permitted AND after_state->>'status' IN('assigned','in_progress') AND (after_state->>'due_date')::date<closing_day
 UNION ALL SELECT 'assigned_tasks',assignee,id,task_id,recorded_at,actor_id,action,after_state,reason,org_kind,ngdu_id,department_id FROM events,params WHERE permitted AND recorded_at>=f AND action IN('create','reassign') AND assignee IS DISTINCT FROM previous_assignee
 UNION ALL SELECT 'completed_tasks',assignee,id,task_id,recorded_at,actor_id,action,after_state,reason,org_kind,ngdu_id,department_id FROM events,params WHERE permitted AND recorded_at>=f AND action='complete'
 UNION ALL SELECT 'completion_events',assignee,id,task_id,recorded_at,actor_id,action,after_state,reason,org_kind,ngdu_id,department_id FROM events,params WHERE permitted AND recorded_at>=f AND action='complete'
 UNION ALL SELECT 'actions',actor_id,id,task_id,recorded_at,actor_id,action,after_state,reason,org_kind,ngdu_id,department_id FROM events,params WHERE permitted AND recorded_at>=f
),
native_facts AS (
 SELECT DISTINCT ON(b.metric,b.employee_id,CASE WHEN b.metric IN('assigned_tasks','completed_tasks') THEN b.task_id::text ELSE b.id END)
 b.metric,b.employee_id,b.id,b.recorded_at,'pulse-tasks' source_id,
 jsonb_build_object('id',b.id,'occurred_at',to_char(b.recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
 'source_id','pulse-tasks','action',b.action,'task_id',b.task_id::text,'object_id',b.task_id::text,'title',b.after_state->>'title',
 'actor',(SELECT jsonb_build_object('account_id',a.account_id::text,'display_name',a.display_name,'active',a.active) FROM employees a WHERE a.account_id=b.actor_id),
 'assignee',CASE WHEN EXISTS(SELECT 1 FROM employees x WHERE x.account_id=NULLIF(b.after_state->'assignee'->>'account_id','')::bigint) THEN b.after_state->'assignee' ELSE NULL END,
 'status',b.after_state->>'status','due_date',b.after_state->>'due_date','completion',b.after_state->'completion','reason',b.reason) detail
 FROM base_facts b JOIN employees u ON u.account_id=b.employee_id
 WHERE u.grant_kind='organization' OR (u.grant_ngdu=b.ngdu_id AND (u.grant_kind='ngdu' OR (b.org_kind='department' AND u.grant_department=b.department_id)))
 ORDER BY b.metric,b.employee_id,CASE WHEN b.metric IN('assigned_tasks','completed_tasks') THEN b.task_id::text ELSE b.id END,b.recorded_at DESC,b.id DESC
),
external_facts AS (
 SELECT 'actions'::text metric,e.actor_account_id employee_id,'e:'||e.source_id||':'||e.event_id id,e.occurred_at recorded_at,e.source_id,
 jsonb_build_object('id','e:'||e.source_id||':'||e.event_id,'occurred_at',to_char(e.occurred_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
 'source_id',e.source_id,'action',e.action,'task_id',NULL,'object_id',e.object_id,'title',e.object_id,
 'actor',jsonb_build_object('account_id',u.account_id::text,'display_name',u.display_name,'active',u.active),'assignee',NULL,'status','','due_date','','completion',NULL,'reason',NULL) detail
 FROM employee_work_event e JOIN employees u ON u.account_id=e.actor_account_id CROSS JOIN params p
 WHERE e.app_scope=? AND e.cohort_version=? AND e.occurred_at>=p.f AND e.occurred_at<p.z AND e.actor_kind='personal'
 AND (u.grant_kind='organization' OR (u.grant_ngdu=e.ngdu_id AND (u.grant_kind='ngdu' OR (e.org_kind='department' AND u.grant_department=e.department_id))))
 AND ?
),
coverage_by_employee AS (SELECT u.account_id,
 (SELECT f>=?::timestamptz FROM params) AND NOT EXISTS(
 SELECT 1 FROM tasks t,params p WHERE t.created_at<p.z
 AND (t.assignee_id=u.account_id OR EXISTS(SELECT 1 FROM ua_task_event h WHERE h.task_id=t.task_id AND h.after_state->'assignee'->>'account_id'=u.account_id::text))
 AND NOT EXISTS(SELECT 1 FROM ua_task_event h WHERE h.task_id=t.task_id AND h.revision=1)) complete FROM employees u),
coverage AS (SELECT COALESCE(bool_and(complete),true) complete FROM coverage_by_employee),
external_coverage AS (SELECT f>=?::timestamptz complete FROM params),
` + teamReportReviewsSQL + `
facts AS (SELECT * FROM native_facts UNION ALL SELECT * FROM external_facts UNION ALL SELECT * FROM review_facts),
version AS (SELECT 'team-v1:'||md5(COALESCE((SELECT string_agg(row_to_json(u)::text,',' ORDER BY u.account_id) FROM employees u),'')||COALESCE((SELECT string_agg(f.metric||f.employee_id::text||f.detail::text,',' ORDER BY f.metric,f.employee_id,f.id) FROM facts f),'')||COALESCE((SELECT string_agg(account_id::text||complete::text,',' ORDER BY account_id) FROM coverage_by_employee),'')||(SELECT complete::text FROM external_coverage)||COALESCE((SELECT string_agg(row_to_json(c)::text,',' ORDER BY c.account_id) FROM review_coverage c),'')||COALESCE((SELECT string_agg(row_to_json(r)::text,',' ORDER BY r.submission_id) FROM review_rows r),'')||(SELECT fingerprint FROM review_access)||(SELECT extract(epoch FROM f)::text||extract(epoch FROM z)::text FROM params)) view_id)
`

func (r *Repository) teamReportQuery(ctx context.Context, tx pgx.Tx, s domain.UAScope, q domain.TeamReportQuery, a domain.AuthorizationSnapshot) (sq.Sqlizer, error) {
	employee := sqlBuilder.Select("u.id account_id", "u.name display_name", "u.active", "g.org_kind grant_kind", "g.ngdu_id grant_ngdu", "g.department_id grant_department").From("auth_user u").Join("ua_employee_grant g ON g.subject_id=u.id").Where(sq.Eq{"g.viewer_id": *s.Principal.AccountID, "g.permission": domain.UAWorkEmployeeRead, "g.app_scope": s.AppScope, "g.cohort_version": s.CohortVersion, "g.revoked_at": nil}).Where(sq.Expr("NOT EXISTS(SELECT 1 FROM ua_subject_erasure er WHERE er.subject_id=u.id)"))
	if a.Organization == nil {
		employee = employee.Where("FALSE")
	} else {
		switch a.Organization.Kind {
		case "organization":
		case "ngdu":
			employee = employee.Where(sq.Expr("u.organization_scope->>'ngdu_id'=?", strconv.FormatInt(*a.Organization.NGDUID, 10)))
		case "department":
			employee = employee.Where(sq.Expr("u.organization_scope->>'ngdu_id'=? AND u.organization_scope->>'department_id'=?", strconv.FormatInt(*a.Organization.NGDUID, 10), strconv.FormatInt(*a.Organization.DepartmentID, 10)))
		default:
			employee = employee.Where("FALSE")
		}
	}
	employee = employee.Where(sq.Expr("(g.org_kind='organization' OR (u.organization_scope->>'ngdu_id'=g.ngdu_id::text AND (g.org_kind='ngdu' OR u.organization_scope->>'department_id'=g.department_id::text)))"))
	tasks := sqlBuilder.Select("t.*").From("ua_task t").Where(sq.Eq{"t.app_scope": s.AppScope, "t.cohort_version": s.CohortVersion, "t.visibility": "managed"}).Where(uaOrgPredicate(a.Organization, "t")).Where(sq.Expr(`EXISTS(SELECT 1 FROM employees e WHERE e.account_id=t.assignee_id OR EXISTS(SELECT 1 FROM ua_task_event h WHERE h.task_id=t.task_id AND h.after_state->'assignee'->>'account_id'=e.account_id::text))`))
	well := sqlBuilder.Select("1").From("well hw").Where(sq.Expr("hw.id::text=sw->>'well_id'")).Where(visibleWellPredicate(a, "hw"))
	if a.Require("wells.read") != nil {
		well = well.Where("FALSE")
	}
	if s.AppScope == "cohort" {
		well = well.Where(sq.Eq{"hw.id": s.WellIDs})
	}
	extOrg := uaOrgPredicate(a.Organization, "e")
	access, e := json.Marshal(a)
	if e != nil {
		return nil, e
	}
	prefix := sq.Expr(teamReportSQL, q.FromTime, q.ToTime, q.To, employee, tasks, well, s.AppScope, s.CohortVersion, extOrg, uaNow(s).UTC().AddDate(0, 0, -365), uaNow(s).UTC().AddDate(0, 0, -90), string(access), sqlBuilder.Select("t.*").From("tasks t").Where(uaTaskPredicate(a, s, "t")), teamReportReviewRows(s, a, well), uaNow(s).UTC().AddDate(0, 0, -365))
	return prefix, nil
}

type teamReportSession struct {
	tx            pgx.Tx
	prefix        sq.Sqlizer
	authorization domain.AuthorizationSnapshot
}

func (r *Repository) teamReportSession(ctx context.Context, s domain.UAScope, q domain.TeamReportQuery) (teamReportSession, error) {
	tx, e := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if e != nil {
		return teamReportSession{}, e
	}
	fail := func(err error) (teamReportSession, error) { _ = tx.Rollback(ctx); return teamReportSession{}, err }
	if _, e = tx.Exec(ctx, "SET LOCAL statement_timeout='5s';SET LOCAL lock_timeout='1s';SET LOCAL jit=off"); e != nil {
		return fail(e)
	}
	frame, e := r.uaTaskFrame(ctx, tx, s, nil, false)
	if e != nil {
		return fail(e)
	}
	if frame.Authorization.Require(domain.UAWorkEmployeeRead) != nil {
		return fail(domain.UAErrorf(domain.Forbidden, "permission_required"))
	}
	if q.EmployeeID != nil {
		if e = uaTaskEmployeeGrant(ctx, tx, s, frame.Authorization, *q.EmployeeID, domain.UAWorkEmployeeRead); e != nil {
			return fail(e)
		}
	}
	prefix, e := r.teamReportQuery(ctx, tx, s, q, frame.Authorization)
	if e != nil {
		return fail(e)
	}
	return teamReportSession{tx, prefix, frame.Authorization}, nil
}
func teamReportWindow(q domain.TeamReportQuery) domain.TeamReportWindow {
	return domain.TeamReportWindow{From: q.From, To: q.To, Timezone: "Europe/Moscow"}
}
func teamReportMetric(value string, complete bool) domain.TeamReportMetric {
	if !complete {
		why := "history_incomplete"
		return domain.TeamReportMetric{Reason: &why}
	}
	return domain.TeamReportMetric{Value: &value}
}
func (r *Repository) ReadTeamReport(ctx context.Context, s domain.UAScope, q domain.TeamReportQuery) (out domain.TeamReport, err error) {
	defer func() { err = uaStoreError(err) }()
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	session, e := r.teamReportSession(ctx, s, q)
	if e != nil {
		return out, e
	}
	defer session.tx.Rollback(ctx)
	out.Window = teamReportWindow(q)
	out.Employees = []domain.TeamReportEmployee{}
	out.Sources = []domain.TeamReportSource{}
	query := sqlBuilder.Select().Column(`(SELECT jsonb_agg(row_to_json(c) ORDER BY c.account_id) FROM (SELECT u.account_id::text account_id,u.display_name,u.active,cov.complete,
 count(*) FILTER(WHERE f.metric='opening_open')::text opening_open,count(*) FILTER(WHERE f.metric='closing_open')::text closing_open,
 count(*) FILTER(WHERE f.metric='closing_overdue')::text closing_overdue,count(*) FILTER(WHERE f.metric='assigned_tasks')::text assigned_tasks,
 count(*) FILTER(WHERE f.metric='completed_tasks')::text completed_tasks,count(*) FILTER(WHERE f.metric='completion_events')::text completion_events,
 count(*) FILTER(WHERE f.metric='actions')::text actions,
 (SELECT count(*) FROM review_facts r WHERE r.employee_id=u.account_id AND r.metric='first_accepted') first_accepted,
 (SELECT count(*) FROM review_facts r WHERE r.employee_id=u.account_id AND r.metric='first_returned') first_returned,
 (SELECT count(*) FROM review_facts r WHERE r.employee_id=u.account_id AND r.metric='closing_pending_reviews') closing_pending_reviews,
 (SELECT count(*) FROM review_facts r WHERE r.employee_id=u.account_id AND r.metric='other_review_decisions') other_review_decisions,
 (SELECT to_char(started_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM review_coverage r WHERE r.account_id=u.account_id) tracking_started_at,
 (SELECT reason FROM review_coverage r WHERE r.account_id=u.account_id) review_reason FROM employees u JOIN coverage_by_employee cov ON cov.account_id=u.account_id LEFT JOIN facts f ON f.employee_id=u.account_id
 WHERE (?::bigint IS NULL OR u.account_id=?::bigint) GROUP BY u.account_id,u.display_name,u.active,cov.complete) c)`, q.EmployeeID, q.EmployeeID).Columns("version.view_id", "coverage.complete", `(SELECT complete FROM external_coverage)`).From("version,coverage").PrefixExpr(session.prefix)
	raw, args, e := build(query)
	if e != nil {
		return out, e
	}
	var employees []byte
	var externalComplete bool
	if e = session.tx.QueryRow(ctx, raw, args...).Scan(&employees, &out.ViewID, &out.Coverage.Complete, &externalComplete); e != nil {
		return out, e
	}
	var values []struct {
		AccountID             string `json:"account_id"`
		DisplayName           string `json:"display_name"`
		Active                bool   `json:"active"`
		Complete              bool   `json:"complete"`
		OpeningOpen           string `json:"opening_open"`
		ClosingOpen           string `json:"closing_open"`
		ClosingOverdue        string `json:"closing_overdue"`
		AssignedTasks         string `json:"assigned_tasks"`
		CompletedTasks        string `json:"completed_tasks"`
		CompletionEvents      string `json:"completion_events"`
		Actions               string `json:"actions"`
		FirstAccepted         int64  `json:"first_accepted"`
		FirstReturned         int64  `json:"first_returned"`
		ClosingPendingReviews int64  `json:"closing_pending_reviews"`
		OtherReviewDecisions  int64  `json:"other_review_decisions"`
		TrackingStartedAt     string `json:"tracking_started_at"`
		ReviewReason          string `json:"review_reason"`
	}
	if len(employees) > 0 {
		if e = json.Unmarshal(employees, &values); e != nil {
			return out, e
		}
	}
	if q.EmployeeID != nil && len(values) == 0 {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	for _, v := range values {
		id, e := strconv.ParseInt(v.AccountID, 10, 64)
		if e != nil {
			return out, e
		}
		actions := teamReportMetric(v.Actions, v.Complete)
		if v.Complete && !externalComplete {
			why := "external_history_expired"
			actions = domain.TeamReportMetric{Reason: &why}
		}
		out.Employees = append(out.Employees, domain.TeamReportEmployee{Employee: domain.UAEmployee{AccountID: id, DisplayName: v.DisplayName, Active: v.Active}, OpeningOpen: teamReportMetric(v.OpeningOpen, v.Complete), ClosingOpen: teamReportMetric(v.ClosingOpen, v.Complete), ClosingOverdue: teamReportMetric(v.ClosingOverdue, v.Complete), AssignedTasks: teamReportMetric(v.AssignedTasks, v.Complete), CompletedTasks: teamReportMetric(v.CompletedTasks, v.Complete), CompletionEvents: teamReportMetric(v.CompletionEvents, v.Complete), Actions: actions, Quality: teamReportQuality(v.FirstAccepted, v.FirstReturned, v.ClosingPendingReviews, v.OtherReviewDecisions, v.TrackingStartedAt, v.ReviewReason)})
	}
	if !out.Coverage.Complete {
		why := "history_incomplete"
		out.Coverage.Reason = &why
	}
	out.Sources = append(out.Sources, domain.TeamReportSource{ID: "pulse-tasks", Label: "Поручения Pulse", Coverage: out.Coverage})
	externalCoverage := domain.TeamReportCoverage{Complete: externalComplete}
	if !externalComplete {
		why := "external_history_expired"
		externalCoverage.Reason = &why
		out.Coverage.Complete = false
		if out.Coverage.Reason == nil {
			out.Coverage.Reason = &why
		}
	}
	out.Sources = append(out.Sources, domain.TeamReportSource{ID: "demo-work-journal", Label: "Тестовый журнал работ", Synthetic: true, Coverage: externalCoverage})
	return out, session.tx.Commit(ctx)
}
func (r *Repository) ReadTeamReportDetails(ctx context.Context, s domain.UAScope, q domain.TeamReportQuery) (out domain.TeamReportDetails, err error) {
	defer func() { err = uaStoreError(err) }()
	ctx, cancel := context.WithTimeout(ctx, 7*time.Second)
	defer cancel()
	session, e := r.teamReportSession(ctx, s, q)
	if e != nil {
		return out, e
	}
	defer session.tx.Rollback(ctx)
	out.Window = teamReportWindow(q)
	out.Items = []domain.TeamReportDetail{}
	detail := sqlBuilder.Select("f.detail", `to_char(f.recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US')||'|'||f.id sort_key`).From("facts f").Where(sq.Eq{"f.employee_id": *q.EmployeeID, "f.metric": q.Metric}).Where(sq.Expr(`(?='' OR to_char(f.recorded_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US')||'|'||f.id<?)`, q.AfterKey, q.AfterKey)).OrderBy("f.recorded_at DESC", "f.id DESC").Limit(uint64(q.Limit + 1))
	query := sqlBuilder.Select("version.view_id").Column(sq.Expr("(?)", sqlBuilder.Select("jsonb_agg(row_to_json(d) ORDER BY d.sort_key DESC)").FromSelect(detail, "d"))).Column("(SELECT EXISTS(SELECT 1 FROM employees WHERE account_id=?))", *q.EmployeeID).Column("(SELECT complete FROM coverage_by_employee WHERE account_id=?)", *q.EmployeeID).Column("(SELECT complete FROM external_coverage)").Column("(SELECT reason FROM review_coverage WHERE account_id=?)", *q.EmployeeID).From("version").PrefixExpr(session.prefix)
	raw, args, e := build(query)
	if e != nil {
		return out, e
	}
	var payload []byte
	var exists bool
	var nativeComplete *bool
	var reviewReason *string
	var externalComplete bool
	if e = session.tx.QueryRow(ctx, raw, args...).Scan(&out.ViewID, &payload, &exists, &nativeComplete, &externalComplete, &reviewReason); e != nil {
		return out, e
	}
	if !exists {
		return out, domain.UAErrorf(domain.Missing, "resource_unavailable")
	}
	out.Coverage = domain.TeamReportCoverage{Complete: nativeComplete != nil && *nativeComplete}
	if !out.Coverage.Complete {
		why := "history_incomplete"
		out.Coverage.Reason = &why
	} else if q.Metric == "actions" && !externalComplete {
		why := "external_history_expired"
		out.Coverage = domain.TeamReportCoverage{Reason: &why}
	}
	if teamReportReviewMetric(q.Metric) {
		out.Coverage = domain.TeamReportCoverage{Complete: reviewReason == nil, Reason: reviewReason}
	}
	if out.ViewID != q.ExpectedViewID {
		return out, domain.UAErrorf(domain.Duplicate, "report_changed")
	}
	var rows []struct {
		Detail  domain.TeamReportDetail `json:"detail"`
		SortKey string                  `json:"sort_key"`
	}
	if len(payload) > 0 {
		if e = json.Unmarshal(payload, &rows); e != nil {
			return out, e
		}
	}
	if len(rows) > q.Limit {
		rows = rows[:q.Limit]
		out.AfterKey = rows[len(rows)-1].SortKey
	}
	for _, row := range rows {
		if e = r.teamReportHydrateReview(ctx, session.tx, s, session.authorization, q.Metric, &row.Detail); e != nil {
			return out, e
		}
		out.Items = append(out.Items, row.Detail)
	}
	return out, session.tx.Commit(ctx)
}
