package domain

import "context"

type FundDailyQuery struct {
	Date         string
	DepartmentID *int64
	Sort         string
}
type FundDailyDepartment struct {
	ID   string  `json:"id"`
	Name *string `json:"name"`
}
type FundDailySource struct {
	SourceID           string         `json:"source_id"`
	DatasetVersion     string         `json:"dataset_version"`
	Kind               string         `json:"kind"`
	Synthetic          bool           `json:"synthetic"`
	Label              string         `json:"label"`
	ExpectedDefinition string         `json:"expected_definition"`
	RecipeVersion      string         `json:"recipe_version"`
	ManifestSHA256     string         `json:"manifest_sha256"`
	Available          DailyFlowRange `json:"available"`
}
type FundDailyRow struct {
	WellID        string   `json:"well_id"`
	WellNumber    *string  `json:"well_number"`
	SourceID      string   `json:"source_id"`
	DatasetSHA256 string   `json:"dataset_sha256"`
	WellViewID    *string  `json:"well_view_id"`
	ScenarioCode  string   `json:"scenario_code"`
	Actual        *float64 `json:"actual"`
	Expected      *float64 `json:"expected"`
	Gap           *float64 `json:"gap"`
	Reason        string   `json:"reason,omitempty"`
}
type FundDailyCoverage struct {
	TotalWells      int `json:"total_wells"`
	ComparableWells int `json:"comparable_wells"`
	MissingWells    int `json:"missing_wells"`
	ShortfallWells  int `json:"shortfall_wells"`
}
type FundDailySummary struct {
	TotalShortfall *float64 `json:"total_shortfall"`
}
type FundDailyReport struct {
	Enabled          bool                  `json:"enabled"`
	Reason           string                `json:"reason,omitempty"`
	SchemaVersion    string                `json:"schema_version"`
	Date             string                `json:"date"`
	CalendarTimezone string                `json:"calendar_timezone"`
	DepartmentID     *string               `json:"department_id"`
	Departments      []FundDailyDepartment `json:"departments"`
	Sort             string                `json:"sort,omitempty"`
	State            string                `json:"state,omitempty"`
	EmptyReason      *string               `json:"empty_reason"`
	Quantity         string                `json:"quantity,omitempty"`
	Unit             string                `json:"unit,omitempty"`
	Comparability    string                `json:"comparability,omitempty"`
	MixedSources     bool                  `json:"mixed_sources"`
	ViewID           string                `json:"view_id,omitempty"`
	ReadComplete     bool                  `json:"read_complete"`
	Available        *DailyFlowRange       `json:"available,omitempty"`
	Sources          []FundDailySource     `json:"sources,omitempty"`
	Coverage         *FundDailyCoverage    `json:"coverage,omitempty"`
	Summary          *FundDailySummary     `json:"summary,omitempty"`
	Shortfalls       []FundDailyRow        `json:"shortfalls"`
	Missing          []FundDailyRow        `json:"missing"`
}
type fundSessionKey struct{}

func WithFundDailySessionHash(ctx context.Context, hash string) context.Context {
	return context.WithValue(ctx, fundSessionKey{}, hash)
}
func FundDailySessionHash(ctx context.Context) string {
	v, _ := ctx.Value(fundSessionKey{}).(string)
	return v
}
