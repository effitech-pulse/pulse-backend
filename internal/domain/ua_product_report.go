package domain

// UAProductReport contains only public, suppressed metrics; the internal family is never serialized.
type UAProductMetricView struct {
	State  UAProductMetricState       `json:"state"`
	Value  *string                    `json:"value"`
	Reason UAProductSuppressionReason `json:"reason,omitempty"`
}
type UAProductOutcomeMetrics struct {
	DisplaySuccess  UAProductMetricView `json:"display_success"`
	ExportGenerated UAProductMetricView `json:"export_generated"`
	PreviewReady    UAProductMetricView `json:"preview_ready"`
	Committed       UAProductMetricView `json:"committed"`
	NoOp            UAProductMetricView `json:"no_op"`
	Error           UAProductMetricView `json:"error"`
	Cancelled       UAProductMetricView `json:"cancelled"`
	Waiting         UAProductMetricView `json:"waiting"`
	Unknown         UAProductMetricView `json:"unknown"`
}
type UAProductFeedbackMetrics struct {
	Missing   UAProductMetricView `json:"missing"`
	Difficult UAProductMetricView `json:"difficult"`
	Remove    UAProductMetricView `json:"remove"`
}
type UAProductFeatureReport struct {
	Feature        UAFeature                `json:"feature"`
	Availability   string                   `json:"availability"`
	State          string                   `json:"state"`
	Eligible       UAProductMetricView      `json:"eligible"`
	ActiveUsers    UAProductMetricView      `json:"active_users"`
	UseCount       UAProductMetricView      `json:"use_count"`
	UseShare       *float64                 `json:"use_share"`
	Outcomes       *UAProductOutcomeMetrics `json:"outcomes"`
	FeedbackCounts UAProductFeedbackMetrics `json:"feedback_counts"`
}
type UAProductReport struct {
	Window         UAWindow                 `json:"window"`
	Coverage       UACoverage               `json:"coverage"`
	CatalogVersion string                   `json:"catalog_version"`
	PolicyVersion  string                   `json:"policy_version"`
	CohortLabel    string                   `json:"cohort_label"`
	Eligible       UAProductMetricView      `json:"eligible"`
	Active         UAProductMetricView      `json:"active"`
	Features       []UAProductFeatureReport `json:"features"`
}
