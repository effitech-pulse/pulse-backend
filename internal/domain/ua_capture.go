package domain

import "time"

// UAOutcomeOrigin is durable attribution evidence; it excludes session credentials and source content.
type UAOutcomeOrigin struct {
	IntentID      string     `json:"intent_id"`
	SubjectID     int64      `json:"subject_id"`
	Action        UAActionID `json:"action"`
	AcceptedAt    time.Time  `json:"accepted_at"`
	CohortID      string     `json:"cohort_id"`
	AppScope      string     `json:"app_scope"`
	CohortVersion string     `json:"cohort_version"`
	PolicyVersion string     `json:"policy_version"`
}
type UAOutcomeKind string

const (
	UADisplaySuccess  UAOutcomeKind = "display_success"
	UAExportGenerated UAOutcomeKind = "export_generated"
	UAPreviewReady    UAOutcomeKind = "preview_ready"
	UACommitted       UAOutcomeKind = "committed"
	UANoOp            UAOutcomeKind = "no_op"
	UAOutcomeError    UAOutcomeKind = "error"
	UACancelled       UAOutcomeKind = "cancelled"
	UAWaiting         UAOutcomeKind = "waiting"
	UAUnknown         UAOutcomeKind = "unknown"
)

type UASourceCapture struct {
	SourceIdentity string
	SourceKind     string
	SourceKey      string
	Revision       int64
	Action         UAActionID
	Kind           UAOutcomeKind
	Code           *string
	RecordedAt     time.Time
	ActorKind      string
	ActorAccountID *int64
	Origin         *UAOutcomeOrigin
}
type UAReconcileProgress struct{ Claimed, Projected, Recovered, Expired int }
