package domain

type UAUsageQuery struct {
	WindowDays int
	EmployeeID *int64
}
type UAWindow struct {
	Days     int    `json:"days"`
	From     string `json:"from"`
	To       string `json:"to"`
	AsOf     string `json:"as_of"`
	Timezone string `json:"timezone"`
}
type UACoverage struct {
	StartedAt           *string  `json:"started_at"`
	Complete            bool     `json:"complete"`
	RevisedAfterErasure bool     `json:"revised_after_erasure"`
	Reasons             []string `json:"reasons"`
}
type UAOutcomeCounts struct {
	DisplaySuccess  string `json:"display_success"`
	ExportGenerated string `json:"export_generated"`
	PreviewReady    string `json:"preview_ready"`
	Committed       string `json:"committed"`
	NoOp            string `json:"no_op"`
	Error           string `json:"error"`
	Cancelled       string `json:"cancelled"`
	Waiting         string `json:"waiting"`
	Unknown         string `json:"unknown"`
}

func NewUAOutcomeCounts() UAOutcomeCounts {
	return UAOutcomeCounts{"0", "0", "0", "0", "0", "0", "0", "0", "0"}
}

type UAFeatureUsage struct {
	Feature  UAFeature       `json:"feature"`
	Eligible bool            `json:"eligible"`
	Uses     string          `json:"uses"`
	Outcomes UAOutcomeCounts `json:"outcomes"`
}
type UAUsageSummary struct {
	Window   UAWindow         `json:"window"`
	Coverage UACoverage       `json:"coverage"`
	Features []UAFeatureUsage `json:"features"`
}
