package domain

import (
	"encoding/json"
	"time"
)

// AnalyticsScalar preserves null, booleans, finite numbers and decimal-string IDs.
type AnalyticsScalar = json.RawMessage
type AnalyticsTarget struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}
type AnalyticsTimeRange struct {
	Kind string `json:"kind"`
	From string `json:"from,omitempty"`
	To   string `json:"to,omitempty"`
	Days int    `json:"days,omitempty"`
}
type AnalyticsFilter struct {
	Op     string              `json:"op"`
	Values []AnalyticsScalar   `json:"values,omitempty"`
	Range  *AnalyticsTimeRange `json:"range,omitempty"`
}
type AnalyticsPredicate struct {
	Target AnalyticsTarget `json:"target"`
	Filter AnalyticsFilter `json:"filter"`
}
type AnalyticsSort struct {
	Target    AnalyticsTarget `json:"target"`
	Direction string          `json:"direction"`
}
type AnalyticsMetric struct {
	ID      string `json:"id"`
	Op      string `json:"op"`
	FieldID string `json:"field_id,omitempty"`
}
type AnalyticsDimension struct {
	FieldID string `json:"field_id"`
	Bucket  string `json:"bucket,omitempty"`
}
type AnalyticsHistogram struct {
	FieldID  string `json:"field_id"`
	BinCount int    `json:"bin_count"`
}
type AnalyticsQueryDefinition struct {
	DatasetID   string               `json:"dataset_id"`
	ReadProfile string               `json:"read_profile,omitempty"`
	Mode        string               `json:"mode"`
	Columns     []string             `json:"columns"`
	GroupBy     []AnalyticsDimension `json:"group_by"`
	Metrics     []AnalyticsMetric    `json:"metrics"`
	Where       []AnalyticsPredicate `json:"where"`
	Having      []AnalyticsPredicate `json:"having"`
	Histogram   *AnalyticsHistogram  `json:"histogram,omitempty"`
}
type AnalyticsInteraction struct {
	Target        AnalyticsTarget  `json:"target"`
	CanFilter     bool             `json:"can_filter"`
	CanSort       bool             `json:"can_sort"`
	DefaultFilter *AnalyticsFilter `json:"default_filter,omitempty"`
}
type WidgetDefinition struct {
	ID           string                   `json:"id"`
	Title        string                   `json:"title"`
	Kind         string                   `json:"kind"`
	Query        AnalyticsQueryDefinition `json:"query"`
	Interactions []AnalyticsInteraction   `json:"interactions"`
	DefaultSort  []AnalyticsSort          `json:"default_sort"`
}
type AnalyticsRunRef struct {
	Kind  string `json:"kind"`
	RunID string `json:"run_id,omitempty"`
}
type AnalyticsGridItem struct {
	WidgetID string `json:"widget_id"`
	X        int    `json:"x"`
	Y        int    `json:"y"`
	W        int    `json:"w"`
	H        int    `json:"h"`
}
type AnalyticsLayouts struct {
	LG []AnalyticsGridItem `json:"lg"`
	MD []AnalyticsGridItem `json:"md"`
	SM []AnalyticsGridItem `json:"sm"`
}
type DashboardDefinition struct {
	SchemaVersion int                `json:"schema_version"`
	Title         string             `json:"title"`
	Description   string             `json:"description"`
	Timezone      string             `json:"timezone"`
	CohortRun     AnalyticsRunRef    `json:"cohort_run"`
	Widgets       []WidgetDefinition `json:"widgets"`
	Layouts       AnalyticsLayouts   `json:"layouts"`
}
type AnalyticsRuntimeFilter struct {
	Target AnalyticsTarget  `json:"target"`
	Filter *AnalyticsFilter `json:"filter"`
}
type AnalyticsRuntime struct {
	Filters []AnalyticsRuntimeFilter `json:"filters"`
	Sorts   *[]AnalyticsSort         `json:"sorts,omitempty"`
}

// AnalyticsPlan contains validated identifiers only. Scope is applied by the server adapter.
type AnalyticsPlan struct {
	// TelemetryChannels retains all trusted canonical refs, including inactive interactions.
	TelemetryChannels []string
	Kind              string
	Timezone          string
	Query             AnalyticsQueryDefinition
	Sorts             []AnalyticsSort
	Grain             []string
}
type AnalyticsField struct {
	ID                  string   `json:"id"`
	Label               string   `json:"label"`
	Type                string   `json:"type"`
	Unit                string   `json:"unit"`
	Nullable            bool     `json:"nullable"`
	Role                string   `json:"role"`
	AllowedAggregations []string `json:"allowed_aggregations"`
	FilterOps           []string `json:"filter_ops"`
	Groupable           bool     `json:"groupable"`
	Sortable            bool     `json:"sortable"`
	TimeSemantics       string   `json:"time_semantics"`
	IsSet               bool     `json:"is_set"`
	Buckets             []string `json:"buckets,omitempty"`
}
type AnalyticsReadProfile struct {
	ID               string `json:"id"`
	Label            string `json:"label"`
	InputResolution  string `json:"input_resolution"`
	AggregationBasis string `json:"aggregation_basis"`
	Lineage          string `json:"lineage"`
	Availability     string `json:"availability"`
}
type AnalyticsConstraints struct {
	MaxDays     int    `json:"max_days"`
	SingleWell  bool   `json:"single_well"`
	MinChannels int    `json:"min_channels"`
	MaxChannels int    `json:"max_channels"`
	TimeField   string `json:"time_field"`
}
type AnalyticsDataset struct {
	ID                   string                 `json:"id"`
	Label                string                 `json:"label"`
	Grain                []string               `json:"grain"`
	Availability         string                 `json:"availability"`
	Reason               string                 `json:"reason"`
	Fields               []AnalyticsField       `json:"fields"`
	ReadProfiles         []AnalyticsReadProfile `json:"read_profiles"`
	MandatoryConstraints AnalyticsConstraints   `json:"mandatory_constraints"`
}
type AnalyticsLimits struct {
	Boards             int           `json:"boards"`
	Widgets            int           `json:"widgets"`
	Title              int           `json:"title"`
	Description        int           `json:"description"`
	DefinitionBytes    int           `json:"definition_bytes"`
	Columns            int           `json:"columns"`
	Dimensions         int           `json:"dimensions"`
	Metrics            int           `json:"metrics"`
	Predicates         int           `json:"predicates"`
	InValues           int           `json:"in_values"`
	Sorts              int           `json:"sorts"`
	CandidateRows      int           `json:"candidate_rows"`
	InputBytes         int           `json:"input_bytes"`
	ArchiveBytes       int           `json:"archive_bytes"`
	OutputBytes        int           `json:"output_bytes"`
	PageDefault        int           `json:"page_default"`
	PageMax            int           `json:"page_max"`
	BoardPageDefault   int           `json:"board_page_default"`
	BoardPageMax       int           `json:"board_page_max"`
	LinePoints         int           `json:"line_points"`
	Groups             int           `json:"groups"`
	Categories         int           `json:"categories"`
	HistogramMin       int           `json:"histogram_min"`
	HistogramMax       int           `json:"histogram_max"`
	HistogramDefault   int           `json:"histogram_default"`
	QueryTimeout       time.Duration `json:"query_timeout"`
	PGTimeout          time.Duration `json:"pg_timeout"`
	ArchiveTimeout     time.Duration `json:"archive_timeout"`
	LockTimeout        time.Duration `json:"lock_timeout"`
	ActorConcurrency   int           `json:"actor_concurrency"`
	ProcessConcurrency int           `json:"process_concurrency"`
	RetryAfter         int           `json:"retry_after"`
	PreviewDebounceMS  int           `json:"preview_debounce_ms"`
}
type AnalyticsCatalog struct {
	Revision string             `json:"catalog_revision"`
	Datasets []AnalyticsDataset `json:"datasets"`
	Limits   AnalyticsLimits    `json:"limits"`
}
type AnalyticsAccess struct {
	Enabled         bool        `json:"enabled"`
	Namespace       string      `json:"namespace"`
	OwnerAccountID  *int64      `json:"-"`
	Principal       Principal   `json:"-"`
	Scope           AccessScope `json:"-"`
	WellIDs         []int64     `json:"-"`
	CohortVersion   string      `json:"-"`
	ScopeRevision   string      `json:"scope_revision"`
	CanCreate       bool        `json:"can_create"`
	CanRead         bool        `json:"can_read"`
	CanEdit         bool        `json:"can_edit"`
	CanDelete       bool        `json:"can_delete"`
	CanPreview      bool        `json:"can_preview"`
	CanQuery        bool        `json:"can_query"`
	DisabledReasons []string    `json:"disabled_reasons"`
}
type AnalyticsPage struct {
	Size   int    `json:"size"`
	Cursor string `json:"cursor,omitempty"`
}
type AnalyticsExecutionContext struct {
	Token              string     `json:"token"`
	EvaluatedAt        time.Time  `json:"evaluated_at"`
	ExpiresAt          time.Time  `json:"expires_at"`
	CohortRunID        *string    `json:"cohort_run_id"`
	CohortAsOf         *time.Time `json:"cohort_as_of"`
	DefinitionRevision string     `json:"definition_revision"`
	ScopeRevision      string     `json:"scope_revision"`
}
type AnalyticsBoard struct {
	ID         string              `json:"id"`
	Revision   string              `json:"revision"`
	Namespace  string              `json:"namespace"`
	Definition DashboardDefinition `json:"definition"`
	CreatedAt  time.Time           `json:"created_at"`
	UpdatedAt  time.Time           `json:"updated_at"`
}
type AnalyticsBoardSummary struct {
	ID          string    `json:"id"`
	Title       string    `json:"title"`
	UpdatedAt   time.Time `json:"updated_at"`
	Revision    string    `json:"revision"`
	WidgetCount int       `json:"widget_count"`
}
type AnalyticsMutationReceipt struct {
	BoardID   string    `json:"board_id"`
	Revision  string    `json:"revision"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
	Deleted   bool      `json:"deleted"`
}
type AnalyticsResultColumn struct {
	ID           string `json:"id"`
	Label        string `json:"label"`
	Type         string `json:"type"`
	Unit         string `json:"unit"`
	Nullable     bool   `json:"nullable"`
	SemanticRole string `json:"semantic_role"`
	WireEncoding string `json:"wire_encoding"`
}
type AnalyticsQualityCounts struct {
	Channel     string `json:"channel"`
	ValidCount  int64  `json:"valid_count"`
	NullCount   int64  `json:"null_count"`
	AbsentCount int64  `json:"absent_count"`
	MarkerCount int64  `json:"marker_count"`
}
type AnalyticsQueryMeta struct {
	GeneratedAt               time.Time                `json:"generated_at"`
	DatasetID                 string                   `json:"dataset_id"`
	ReadProfile               string                   `json:"read_profile"`
	CatalogRevision           string                   `json:"catalog_revision"`
	DefinitionRevision        *string                  `json:"definition_revision"`
	ScopeRevision             string                   `json:"scope_revision"`
	SourceVersion             string                   `json:"source_version"`
	InputResolution           string                   `json:"input_resolution"`
	AggregationBasis          string                   `json:"aggregation_basis"`
	Lineage                   string                   `json:"lineage"`
	InputCount                int64                    `json:"input_count"`
	ValidCount                int64                    `json:"valid_count"`
	NullCount                 int64                    `json:"null_count"`
	AbsentCount               int64                    `json:"absent_count"`
	MarkerCount               int64                    `json:"marker_count"`
	Completeness              string                   `json:"completeness"`
	Warnings                  []string                 `json:"warnings"`
	CohortRunID               *string                  `json:"cohort_run_id"`
	CohortAsOf                *time.Time               `json:"cohort_as_of"`
	MetadataTemporalSemantics string                   `json:"metadata_temporal_semantics"`
	Channels                  []AnalyticsQualityCounts `json:"channels"`
}
type AnalyticsQueryResult struct {
	Columns    []AnalyticsResultColumn `json:"columns"`
	Rows       [][]AnalyticsScalar     `json:"rows"`
	NextCursor *string                 `json:"next_cursor"`
	Meta       AnalyticsQueryMeta      `json:"meta"`
}

// AnalyticsKeyValue is a tagged ordered key. DecimalID never passes through float64.
type AnalyticsKeyValue struct {
	Kind    string
	String  string
	Number  json.Number
	Boolean bool
	Time    time.Time
}
type AnalyticsKeyset struct{ Values []AnalyticsKeyValue }
type AnalyticsQueryPage struct {
	Size  int
	After *AnalyticsKeyset
}
type AnalyticsQueryBatch struct {
	Columns []AnalyticsResultColumn
	Rows    [][]AnalyticsScalar
	NextKey *AnalyticsKeyset
	Meta    AnalyticsQueryMeta
}
type AnalyticsBoardListKey struct {
	UpdatedAt time.Time
	ID        string
}
type AnalyticsBoardListPage struct {
	Limit int
	After *AnalyticsBoardListKey
}
type AnalyticsBoardListBatch struct {
	Items   []AnalyticsBoardSummary
	NextKey *AnalyticsBoardListKey
}
type AnalyticsExecutionPin struct {
	DefinitionRevision string
	CohortRunID        *string
	CohortAsOf         *time.Time
	EvaluatedAt        time.Time
}

// AnalyticsOptionRequest is the closed field/cohort_run wire union. Only the
// branch selected by Kind may have selectors; values is a batch label lookup.
type AnalyticsOptionRequest struct {
	Kind      string    `json:"kind"`
	DatasetID *string   `json:"dataset_id,omitempty"`
	FieldID   *string   `json:"field_id,omitempty"`
	Search    *string   `json:"search,omitempty"`
	Limit     int       `json:"limit,omitempty"`
	Cursor    string    `json:"cursor,omitempty"`
	Values    *[]string `json:"values,omitempty"`
}
type AnalyticsOption struct {
	Value string     `json:"value"`
	Label string     `json:"label"`
	AsOf  *time.Time `json:"as_of,omitempty"`
}
type AnalyticsOptionResponse struct {
	Kind            string            `json:"kind"`
	Items           []AnalyticsOption `json:"items"`
	NextCursor      *string           `json:"next_cursor"`
	ScopeRevision   string            `json:"scope_revision"`
	CatalogRevision string            `json:"catalog_revision"`
}
type AnalyticsOptionsKey struct{ ID string }
type AnalyticsOptionsPage struct {
	Limit int
	After *AnalyticsOptionsKey
}
type AnalyticsOptionsBatch struct {
	Items   []AnalyticsOption
	NextKey *AnalyticsOptionsKey
}
type AnalyticsCapabilities struct {
	AnalyticsAccess
	Datasets []AnalyticsDataset `json:"datasets"`
	Limits   AnalyticsLimits    `json:"limits"`
}
type AnalyticsCreateRequest struct {
	RequestID  string              `json:"request_id"`
	Definition DashboardDefinition `json:"definition"`
}
type AnalyticsUpdateRequest struct {
	RequestID        string              `json:"request_id"`
	ExpectedRevision string              `json:"expected_revision"`
	Definition       DashboardDefinition `json:"definition"`
}
type AnalyticsDeleteRequest struct {
	RequestID        string `json:"request_id"`
	ExpectedRevision string `json:"expected_revision"`
}
type AnalyticsPreviewRequest struct {
	Widget    WidgetDefinition `json:"widget"`
	Timezone  string           `json:"timezone"`
	CohortRun AnalyticsRunRef  `json:"cohort_run"`
}
type AnalyticsSavedQueryRequest struct {
	DefinitionRevision string           `json:"definition_revision"`
	ContextToken       string           `json:"context_token"`
	Runtime            AnalyticsRuntime `json:"runtime"`
	Page               AnalyticsPage    `json:"page"`
}
type AnalyticsBoardResponse struct {
	Board            AnalyticsBoard            `json:"board"`
	ExecutionContext AnalyticsExecutionContext `json:"execution_context"`
}

// AnalyticsMutation is an internal prepared write, never an HTTP body. Identity
// and ownership are supplied separately through server AnalyticsAccess.
type AnalyticsMutation struct {
	Operation        string
	BoardID          string
	RequestID        string
	ExpectedRevision string
	Definition       *DashboardDefinition
}

// AnalyticsHistogramBin is computed from complete, finite input only.
type AnalyticsHistogramBin struct {
	Lower      float64
	Upper      float64
	Count      int64
	Degenerate bool
}

// AnalyticsOptionsQuery is a validated selector descriptor, never an HTTP body.
type AnalyticsOptionsQuery struct {
	Kind      string
	DatasetID string
	FieldID   string
	Search    string
	Values    []string
}

// These bindings are trusted application data, never decoded from HTTP requests.
type AnalyticsContextBinding struct {
	Actor           string
	Namespace       string
	BoardID         string
	Revision        string
	ScopeRevision   string
	CohortVersion   string
	CatalogRevision string
}
type AnalyticsContextClaims struct {
	Binding   AnalyticsContextBinding
	Pin       AnalyticsExecutionPin
	ExpiresAt time.Time
}
type AnalyticsCursorBinding struct {
	Context       AnalyticsContextBinding
	WidgetID      string
	ContextDigest string
	QueryDigest   string
	ExpiresAt     time.Time
}
type AnalyticsListBinding struct {
	Actor         string
	Namespace     string
	ScopeRevision string
	CohortVersion string
	ExpiresAt     time.Time
}
type AnalyticsOptionsBinding struct {
	List            AnalyticsListBinding
	CatalogRevision string
	RequestDigest   string
}
type AnalyticsBoardListResponse struct {
	Items      []AnalyticsBoardSummary `json:"items"`
	NextCursor *string                 `json:"next_cursor"`
}
