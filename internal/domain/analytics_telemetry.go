package domain

import "time"

// AnalyticsTelemetryInput содержит только проверенные сервером selectors.
type AnalyticsTelemetryInput struct {
	WellID      int64
	Profile     string
	Range       AnalyticsTimeRange
	Timezone    string
	EvaluatedAt time.Time
	Channels    []string
}

// AnalyticsTelemetryPoint сохраняет профиль единиц до нормализации.
// engineering означает уже применённые coef_k/coef_b; raw — исходные единицы.
type AnalyticsTelemetryPoint struct {
	Measurement
	Source string
	Units  string
}

// AnalyticsTelemetryInputSet — полный bounded вход до dedup/value filters.
type AnalyticsTelemetryInputSet struct {
	Points         []AnalyticsTelemetryPoint
	Complete       bool
	CandidateCount int64
	InputBytes     int64
	ArchiveBytes   int64
	From           time.Time
	To             time.Time
	WellFields     map[string]AnalyticsScalar
	SourceVersion  string
}

// AnalyticsArchiveInput разрешается из scoped well mapping, не из HTTP body.
type AnalyticsArchiveInput struct {
	WellID   string
	From, To time.Time
}

// AnalyticsArchiveManifest — внутренний reviewed source manifest, не wire version.
const AnalyticsArchiveManifest = "pulse-data-hourly-2026-10-23-v1"

// AnalyticsArchiveChannels — source-defined subset, не обещание наличия сенсоров.
func AnalyticsArchiveChannels() []string {
	return []string{"F_out", "Ia", "Ib", "Ic", "Ped_load", "CosF", "R_izol", "Motor_winding_temperature", "Pump_intake_pressure_kgs", "Annulus_pressure", "Vibration_X", "Vibration_Y", "Vibration_Z"}
}
