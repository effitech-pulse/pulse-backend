package domain

// Типизированная независимая диагностика; nullable evidence сохраняет отсутствие и нули.
type EquipmentDiagnosticInputIdentity struct {
	InputSHA256          string  `json:"input_sha256"`
	InputKind            string  `json:"input_kind"`
	InputSnapshotID      *string `json:"input_snapshot_id,omitempty"`
	SourceManifestSHA256 string  `json:"source_manifest_sha256"`
	ComputedAt           string  `json:"computed_at"`
	AsOf                 string  `json:"as_of"`
	WindowStart          string  `json:"window_start"`
	WindowEnd            string  `json:"window_end"`
}

type InsulationEvidence struct {
	TotalRows             int64    `json:"total_rows"`
	ValidRRows            int64    `json:"valid_r_rows"`
	ValidIRows            int64    `json:"valid_i_rows"`
	MinRKohm              *float64 `json:"min_r_kohm,omitempty"`
	MaxIDisbalancePercent *float64 `json:"max_i_disbalance_percent,omitempty"`
}

type VFDEvidence struct {
	TotalRows         int64    `json:"total_rows"`
	VoltageAvailable  *bool    `json:"voltage_available,omitempty"`
	PhaseAvailable    *bool    `json:"phase_available,omitempty"`
	ValidURows        int64    `json:"valid_u_rows"`
	ValidPhaseRows    int64    `json:"valid_phase_rows"`
	UAbove10Rows      int64    `json:"u_above_10_rows"`
	UAbove5Rows       int64    `json:"u_above_5_rows"`
	PhaseAbove010Rows int64    `json:"phase_above_0_10_rows"`
	MaxUPercent       *float64 `json:"max_u_percent,omitempty"`
	FracUAbove10      *float64 `json:"frac_u_above_10,omitempty"`
	FracUAbove5       *float64 `json:"frac_u_above_5,omitempty"`
	MaxPhaseRatio     *float64 `json:"max_phase_ratio,omitempty"`
	FracPhaseAbove010 *float64 `json:"frac_phase_above_0_10,omitempty"`
}

type EquipmentFinding struct {
	DetectorID         string              `json:"detector_id"`
	Severity           string              `json:"severity"`
	StableCode         string              `json:"stable_code"`
	AssessmentValidity string              `json:"assessment_validity"`
	Insulation         *InsulationEvidence `json:"insulation,omitempty"`
	VFD                *VFDEvidence        `json:"vfd,omitempty"`
}

type EquipmentQualityEvidence struct {
	Code                    string   `json:"code"`
	Validity                string   `json:"validity"`
	TotalRows               int64    `json:"total_rows"`
	RecordRows              *int64   `json:"record_rows,omitempty"`
	SilenceFraction         *float64 `json:"silence_fraction,omitempty"`
	MaxGapMinutes           *float64 `json:"max_gap_minutes,omitempty"`
	SilenceThresholdMinutes *float64 `json:"silence_threshold_minutes,omitempty"`
	RunningSpanMinutes      *float64 `json:"running_span_minutes,omitempty"`
	SpanMinutes             *float64 `json:"span_minutes,omitempty"`
}

type WindowSamplingEvidence struct {
	TotalRows          int64    `json:"total_rows"`
	Denominator        string   `json:"denominator"`
	ObservedStart      *string  `json:"observed_start,omitempty"`
	ObservedEnd        *string  `json:"observed_end,omitempty"`
	MinIntervalSeconds *float64 `json:"min_interval_seconds,omitempty"`
	MaxIntervalSeconds *float64 `json:"max_interval_seconds,omitempty"`
}

type EquipmentDiagnostics struct {
	SchemaVersion             string                            `json:"schema_version"`
	PolicyID                  string                            `json:"policy_id"`
	PolicySHA256              string                            `json:"policy_sha256"`
	PreprocessingRecipeSHA256 string                            `json:"preprocessing_recipe_sha256"`
	SourceKind                string                            `json:"source_kind"`
	Identity                  *EquipmentDiagnosticInputIdentity `json:"identity,omitempty"`
	Equipment                 []*EquipmentFinding               `json:"equipment"`
	Quality                   []*EquipmentQualityEvidence       `json:"quality"`
	AssessmentValidity        string                            `json:"assessment_validity"`
	Sampling                  *WindowSamplingEvidence           `json:"sampling,omitempty"`
}
