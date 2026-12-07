package domain

import (
	"time"
)

const OperatingSchemaVersion = "operating-report-v1"
const OperatingBasis = "current_membership_and_organization"
const MaxOperatingWells = 10000
const MaxOperatingIntervals = 200000

type OperatingState string

var OperatingStates = []OperatingState{"operating", "repair", "idle", "unknown"}

type OperatingTime struct{ time.Time }
type OperatingPolicy = PassportPolicy

// OperatingGuard — только серверная граница текущих прав и полного source snapshot.
type OperatingGuard struct {
	ServiceSource string
	IntervalID    PassportID

	Fingerprint string
	Query       OperatingQuery
	Authority   AuthorizationSnapshot
	Wells       []OperatingWell
	SessionHash string
	Source      string
}
type OperatingSelection struct {
	NGDUIDs         []OperatingReferenceID `json:"ngdu_ids"`
	DepartmentIDs   []OperatingReferenceID `json:"department_ids"`
	WellIDs         []PassportID           `json:"well_ids"`
	Search          string                 `json:"search"`
	IncludeArchived bool                   `json:"include_archived"`
}
type OperatingQuery struct {
	SourceFields *OperatingSourceQuery `json:"source_fields,omitempty"`
	Mode         string                `json:"mode"`
	Timezone     string                `json:"timezone"`
	From         *OperatingTime        `json:"from,omitempty"`
	To           *OperatingTime        `json:"to,omitempty"`
	AsOf         *OperatingTime        `json:"as_of,omitempty"`
	Selection    OperatingSelection    `json:"selection"`
	Query        TableQuery            `json:"query"`
}
type OperatingReportRequest struct {
	OperatingQuery
	PageNumber     *int   `json:"page_number,omitempty"`
	PageSize       int    `json:"page_size,omitempty"`
	Cursor         string `json:"cursor,omitempty"`
	ExpectedViewID string `json:"expected_view_id,omitempty"`
}
type OperatingExportRequest = OperatingReportRequest
type OperatingReference struct {
	ID   OperatingReferenceID `json:"id"`
	Name string               `json:"name"`
}
type OperatingWell struct {
	WellID           PassportID          `json:"well_id"`
	WellNumber       *string             `json:"well_number"`
	NGDU             *OperatingReference `json:"ngdu"`
	Department       *OperatingReference `json:"department"`
	Active           bool                `json:"active"`
	ArchivedAt       *OperatingTime      `json:"archived_at"`
	TimelineRevision PassportRevision    `json:"timeline_revision"`
}
type OperatingSnapshot struct {
	SourceFields     OperatingSourceSnapshot
	CurrentIntervals []OperatingInterval
	Wells            []OperatingWell
	Intervals        []OperatingInterval
	Guard            OperatingGuard
	CapturedAt       OperatingTime
	CanReadWork      bool
}
type OperatingMetrics struct {
	DenominatorUS   int64                      `json:"denominator_us,string"`
	DurationUS      map[OperatingState]int64   `json:"-"`
	Hours           map[OperatingState]string  `json:"hours"`
	Percent         map[OperatingState]*string `json:"percent"`
	CoveragePercent *string                    `json:"coverage_percent"`
}
type OperatingSummary struct {
	WellCount   int64                    `json:"well_count,string"`
	StateCounts map[OperatingState]int64 `json:"-"`
	Period      *OperatingMetrics        `json:"period"`
}
type OperatingStateBasis struct {
	Kind            string         `json:"kind"`
	IntervalID      *PassportID    `json:"interval_id,omitempty"`
	EffectiveFrom   *OperatingTime `json:"effective_from,omitempty"`
	EffectiveTo     *OperatingTime `json:"effective_to,omitempty"`
	LastConfirmedAt *OperatingTime `json:"last_confirmed_at,omitempty"`
	Reason          string         `json:"reason,omitempty"`
	WorkRef         **PassportID   `json:"work_ref,omitempty"`
	WorkRefRedacted bool           `json:"work_ref_redacted"`
}
type OperatingRow struct {
	SourceValues map[string]OperatingSourceValue `json:"source_values,omitempty"`
	OperatingWell
	State      OperatingState      `json:"state"`
	StateBasis OperatingStateBasis `json:"state_basis"`
	Period     *OperatingMetrics   `json:"period"`
}
type OperatingDepartmentGroup struct {
	Department *OperatingReference `json:"department"`
	Summary    OperatingSummary    `json:"summary"`
}
type OperatingGroup struct {
	NGDU        *OperatingReference        `json:"ngdu"`
	Departments []OperatingDepartmentGroup `json:"departments"`
	Summary     OperatingSummary           `json:"summary"`
}
type OperatingReport struct {
	SourceColumns   []OperatingSourceColumn `json:"source_columns,omitempty"`
	SchemaVersion   string                  `json:"schema_version"`
	ViewID          string                  `json:"view_id"`
	CapturedAt      OperatingTime           `json:"captured_at"`
	Basis           string                  `json:"basis"`
	NormalizedQuery OperatingQuery          `json:"normalized_query"`
	Totals          OperatingSummary        `json:"totals"`
	Groups          []OperatingGroup        `json:"groups"`
	Items           []OperatingRow          `json:"items"`
	NextCursor      *string                 `json:"next_cursor"`
	Guard           OperatingGuard          `json:"-"`
}
type OperatingReportExport struct {
	Report        OperatingReport
	GeneratedAt   OperatingTime
	RevalidatedAt OperatingTime
}
type OperatingLimits struct {
	MaxPeriodDays int `json:"max_period_days"`
	MaxWells      int `json:"max_wells"`
	MaxIntervals  int `json:"max_intervals"`
	MaxPageSize   int `json:"max_page_size"`
}
type OperatingCapabilities struct {
	Enabled       bool            `json:"enabled"`
	SchemaVersion string          `json:"schema_version"`
	CanRead       bool            `json:"can_read"`
	CanUpdate     bool            `json:"can_update"`
	CanExport     bool            `json:"can_export"`
	Timezone      string          `json:"timezone"`
	Limits        OperatingLimits `json:"limits"`
	Reason        string          `json:"reason,omitempty"`
}
