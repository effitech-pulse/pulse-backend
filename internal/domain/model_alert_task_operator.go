package domain

type ModelTaskOperatorInput struct {
	Action              string
	SourceCohortVersion string
	Apply               bool
	ExpectedRunID       int64
	ExpectedSnapshotID  string
	ExpectedSHA256      string
}
type ModelTaskRoutingDiagnostic struct {
	WellID             int64   `json:"well_id,string"`
	AlertID            *int64  `json:"alert_id,string"`
	TaskID             *int64  `json:"task_id,string"`
	AssigneeID         *int64  `json:"assignee_id,string"`
	AssignmentRequired bool    `json:"assignment_required"`
	RoutingReason      *string `json:"routing_reason"`
	ReviewStatus       string  `json:"review_status"`
}
type ModelTaskOperatorReport struct {
	RunID               int64                        `json:"run_id,string"`
	SnapshotID          string                       `json:"snapshot_id"`
	SHA256              string                       `json:"sha256"`
	AppScope            string                       `json:"app_scope"`
	CohortVersion       string                       `json:"cohort_version"`
	SourceCohortVersion string                       `json:"source_cohort_version"`
	Applied             bool                         `json:"applied"`
	Items               []ModelTaskRoutingDiagnostic `json:"items"`
}
