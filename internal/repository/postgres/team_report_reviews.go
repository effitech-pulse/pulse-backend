package postgres

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	sq "github.com/Masterminds/squirrel"
	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

// These facts serve both totals and details, with the exclusive report boundary
// applied to resolutions rather than the mutable current task status.
const teamReportReviewsSQL = `
review_access AS (SELECT ?::text fingerprint),
review_tasks AS (?),
review_rows AS (?),
review_classified AS (
 SELECT s.*,s.attempt_number=1 AND s.submitted_at>=(SELECT started_at FROM ua_task_review_tracking) AND NOT EXISTS(
 SELECT 1 FROM ua_task_submission old JOIN ua_task_submission_resolution ox USING(submission_id)
 WHERE old.task_id=s.task_id AND old.attempt_number=1 AND ox.kind='withdrawn') first_attempt
 FROM review_rows s
),
review_metric_rows AS (
 SELECT s.*,v.metric,CASE WHEN v.metric='closing_pending_reviews' THEN s.submitted_at ELSE s.resolved_at END occurred_at
 FROM review_classified s CROSS JOIN params p CROSS JOIN LATERAL (
 SELECT 'first_'||s.kind metric WHERE s.first_attempt AND s.kind IN('accepted','returned') AND s.resolved_at>=p.f AND s.resolved_at<p.z
 UNION ALL SELECT 'first_reviewed' WHERE s.first_attempt AND s.kind IN('accepted','returned') AND s.resolved_at>=p.f AND s.resolved_at<p.z
 UNION ALL SELECT 'other_review_decisions' WHERE NOT COALESCE(s.first_attempt,false) AND s.kind IN('accepted','returned') AND s.resolved_at>=p.f AND s.resolved_at<p.z
 UNION ALL SELECT 'closing_pending_reviews' WHERE s.submitted_at<p.z AND (s.resolved_at IS NULL OR s.resolved_at>=p.z)
 )v
),
review_facts AS (
 SELECT s.metric,s.assignee_id employee_id,'r:'||s.submission_id::text id,s.occurred_at recorded_at,'pulse-task-reviews' source_id,
 jsonb_build_object('id','r:'||s.submission_id::text,'occurred_at',to_char(s.occurred_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
 'source_id','pulse-task-reviews','action',CASE WHEN s.metric='closing_pending_reviews' THEN 'pending' ELSE s.kind END,
 'task_id',s.task_id::text,'object_id',s.task_id::text,'title',s.snapshot->>'title','status','completed','due_date',s.snapshot->>'due_date',
 'assignee',s.snapshot->'assignee','completion',s.snapshot->'completion','reason',CASE WHEN s.metric='closing_pending_reviews' THEN NULL ELSE s.reason END) detail
 FROM review_metric_rows s
),
review_coverage AS (
 SELECT u.account_id,t.started_at,
 CASE WHEN p.f<t.started_at THEN 'review_tracking_not_started'
 WHEN p.f<?::timestamptz OR EXISTS(
 SELECT 1 FROM review_tasks rt JOIN ua_task_event e ON e.task_id=rt.task_id
 WHERE e.action='complete' AND e.recorded_at>=t.started_at AND e.recorded_at<p.z
 AND e.after_state->'assignee'->>'account_id'=u.account_id::text
 AND NOT EXISTS(SELECT 1 FROM ua_task_submission s WHERE s.task_id=e.task_id AND s.completion_revision=e.revision)
 ) OR EXISTS(
 SELECT 1 FROM ua_task_submission s JOIN review_tasks rt ON rt.task_id=s.task_id
 WHERE s.submitted_at<p.z AND EXISTS(SELECT 1 FROM ua_task_submission own WHERE own.task_id=s.task_id AND own.assignee_id=u.account_id)
 GROUP BY s.task_id HAVING min(s.attempt_no)<>1 OR count(*)<>max(s.attempt_no)
 ) THEN 'history_incomplete' END reason
 FROM employees u CROSS JOIN ua_task_review_tracking t CROSS JOIN params p
),
`

func teamReportReviewRows(s domain.UAScope, a domain.AuthorizationSnapshot, well sq.Sqlizer) sq.Sqlizer {
	return sqlBuilder.Select("s.*", "x.kind", "x.recorded_at resolved_at", "x.reason", "x.actor_id").From("ua_task_submission s").Join("tasks t ON t.task_id=s.task_id").Join("employees u ON u.account_id=s.assignee_id").LeftJoin("ua_task_submission_resolution x ON x.submission_id=s.submission_id").
		Where(uaTaskPredicate(a, s, "t")).
		Where(`s.submitted_by IS NOT NULL AND NOT EXISTS(SELECT 1 FROM ua_subject_erasure er WHERE er.subject_id=s.submitted_by)`).
		Where(`(u.grant_kind='organization' OR (u.grant_ngdu=t.ngdu_id AND (u.grant_kind='ngdu' OR (t.org_kind='department' AND u.grant_department=t.department_id))))`).
		Where(sq.Expr(`NOT EXISTS (SELECT 1 FROM jsonb_array_elements(CASE WHEN jsonb_typeof(s.snapshot->'wells')='array' THEN s.snapshot->'wells' WHEN s.snapshot->>'well_id' IS NOT NULL THEN jsonb_build_array(jsonb_build_object('well_id',s.snapshot->>'well_id')) ELSE '[]'::jsonb END) sw WHERE NOT EXISTS (?))`, well))
}

func teamReportReviewMetric(metric string) bool {
	switch metric {
	case "first_accepted", "first_returned", "first_reviewed", "closing_pending_reviews", "other_review_decisions":
		return true
	}
	return false
}

func teamReportQuality(accepted, returned, pending, other int64, started, reason string) domain.TeamReportQuality {
	metric := func(n int64) domain.TeamReportMetric {
		v := strconv.FormatInt(n, 10)
		return domain.TeamReportMetric{Value: &v}
	}
	q := domain.TeamReportQuality{TrackingStartedAt: started, Coverage: domain.TeamReportCoverage{Complete: reason == ""}, FirstAccepted: metric(accepted), FirstReturned: metric(returned), FirstReviewed: metric(accepted + returned), ClosingPendingReviews: metric(pending), OtherReviewDecisions: metric(other)}
	if reason != "" {
		q.Coverage.Reason = &reason
		q.Reason = "review_coverage_incomplete"
	} else if accepted+returned == 0 {
		q.Reason = "no_reviewed_tasks"
	} else {
		q.Available = true
		v := fmt.Sprintf("%.1f", 100*float64(accepted)/float64(accepted+returned))
		q.FirstAcceptancePercent = &v
	}
	return q
}

func (r *Repository) teamReportHydrateReview(ctx context.Context, tx pgx.Tx, s domain.UAScope, a domain.AuthorizationSnapshot, metric string, detail *domain.TeamReportDetail) error {
	if detail.SourceID != "pulse-task-reviews" {
		return nil
	}
	id, e := strconv.ParseInt(strings.TrimPrefix(detail.ID, "r:"), 10, 64)
	if e != nil {
		return e
	}
	review, e := r.uaReadSubmissionTx(ctx, tx, s, a, id)
	if e != nil {
		return e
	}
	// This is a historical fact. A later resolution and current write actions
	// must not be presented as if they were known at the report boundary.
	review.Actions = domain.UATaskSubmissionActions{}
	if metric == "closing_pending_reviews" {
		review.State = "pending"
		review.Resolution = nil
		detail.Actor = review.SubmittedBy
		detail.Reason = nil
	} else if review.Resolution != nil {
		detail.Actor = review.Resolution.Actor
		detail.Reason = review.Resolution.Reason
	}
	detail.Assignee = review.Assignee
	detail.Completion = review.Completion
	detail.Review = &review
	return nil
}
