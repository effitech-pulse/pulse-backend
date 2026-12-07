package domain

import "time"

type TeamReportQuery struct {
	From           string
	To             string
	EmployeeID     *int64
	Metric         string
	ExpectedViewID string
	Limit          int
	Cursor         string
	AfterKey       string
	AfterID        int64
	FromTime       time.Time
	ToTime         time.Time
}
type TeamReportWindow struct {
	From     string `json:"from"`
	To       string `json:"to"`
	Timezone string `json:"timezone"`
}
type TeamReportMetric struct {
	Value  *string `json:"value"`
	Reason *string `json:"reason"`
}
type TeamReportQuality struct {
	Available              bool               `json:"available"`
	Reason                 string             `json:"reason"`
	Coverage               TeamReportCoverage `json:"coverage"`
	TrackingStartedAt      string             `json:"tracking_started_at"`
	FirstAccepted          TeamReportMetric   `json:"first_accepted"`
	FirstReturned          TeamReportMetric   `json:"first_returned"`
	FirstReviewed          TeamReportMetric   `json:"first_reviewed"`
	FirstAcceptancePercent *string            `json:"first_acceptance_percent"`
	ClosingPendingReviews  TeamReportMetric   `json:"closing_pending_reviews"`
	OtherReviewDecisions   TeamReportMetric   `json:"other_review_decisions"`
}
type TeamReportCoverage struct {
	Complete bool    `json:"complete"`
	Reason   *string `json:"reason"`
}
type TeamReportSource struct {
	ID        string             `json:"id"`
	Label     string             `json:"label"`
	Synthetic bool               `json:"synthetic"`
	Coverage  TeamReportCoverage `json:"coverage"`
}
type TeamReportEmployee struct {
	Employee         UAEmployee        `json:"employee"`
	OpeningOpen      TeamReportMetric  `json:"opening_open"`
	ClosingOpen      TeamReportMetric  `json:"closing_open"`
	ClosingOverdue   TeamReportMetric  `json:"closing_overdue"`
	AssignedTasks    TeamReportMetric  `json:"assigned_tasks"`
	CompletedTasks   TeamReportMetric  `json:"completed_tasks"`
	CompletionEvents TeamReportMetric  `json:"completion_events"`
	Actions          TeamReportMetric  `json:"actions"`
	Quality          TeamReportQuality `json:"quality"`
}
type TeamReport struct {
	Window    TeamReportWindow     `json:"window"`
	ViewID    string               `json:"view_id"`
	Coverage  TeamReportCoverage   `json:"coverage"`
	Sources   []TeamReportSource   `json:"sources"`
	Employees []TeamReportEmployee `json:"employees"`
}
type TeamReportDetail struct {
	Review     *UATaskSubmission `json:"review"`
	ID         string            `json:"id"`
	OccurredAt string            `json:"occurred_at"`
	SourceID   string            `json:"source_id"`
	Action     string            `json:"action"`
	TaskID     *int64            `json:"task_id,string"`
	ObjectID   string            `json:"object_id"`
	Title      string            `json:"title"`
	Actor      *UAEmployee       `json:"actor"`
	Assignee   *UAEmployee       `json:"assignee"`
	Status     string            `json:"status"`
	DueDate    string            `json:"due_date"`
	Completion *UATaskCompletion `json:"completion"`
	Reason     *string           `json:"reason"`
}
type TeamReportDetails struct {
	Coverage   TeamReportCoverage `json:"coverage"`
	Window     TeamReportWindow   `json:"window"`
	ViewID     string             `json:"view_id"`
	Items      []TeamReportDetail `json:"items"`
	NextCursor *string            `json:"next_cursor"`
	AfterID    int64              `json:"-"`
	AfterKey   string             `json:"-"`
}

func NormalizeTeamReportQuery(q TeamReportQuery, now time.Time, details bool) (TeamReportQuery, error) {
	bad := func() (TeamReportQuery, error) { return q, UAErrorf(Invalid, "invalid_request") }
	zone := time.FixedZone("Europe/Moscow", 10800)
	from, e := time.ParseInLocation("2006-01-02", q.From, zone)
	if e != nil {
		return bad()
	}
	to, e := time.ParseInLocation("2006-01-02", q.To, zone)
	if e != nil {
		return bad()
	}
	today := time.Date(now.In(zone).Year(), now.In(zone).Month(), now.In(zone).Day(), 0, 0, 0, 0, zone)
	if !to.After(from) || to.After(today) || to.Sub(from) > 90*24*time.Hour || q.EmployeeID != nil && *q.EmployeeID <= 0 {
		return bad()
	}
	if details {
		if q.EmployeeID == nil || q.ExpectedViewID == "" || len(q.ExpectedViewID) > 100 || q.Limit < 1 || q.Limit > 100 {
			return bad()
		}
		switch q.Metric {
		case "first_accepted", "first_returned", "first_reviewed", "closing_pending_reviews", "other_review_decisions", "actions", "opening_open", "closing_open", "closing_overdue", "assigned_tasks", "completed_tasks", "completion_events":
		default:
			return bad()
		}
	}
	q.FromTime = from.UTC()
	q.ToTime = to.UTC()
	return q, nil
}
