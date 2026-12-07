package domain

type OperatingInterval struct {
	ID              PassportID       `json:"id"`
	WellID          PassportID       `json:"well_id"`
	State           OperatingState   `json:"state"`
	EffectiveFrom   OperatingTime    `json:"effective_from"`
	EffectiveTo     *OperatingTime   `json:"effective_to"`
	Revision        PassportRevision `json:"revision"`
	Validity        string           `json:"validity"`
	RecordedAt      OperatingTime    `json:"recorded_at"`
	LastConfirmedAt OperatingTime    `json:"last_confirmed_at"`
	Source          string           `json:"source"`
	Reason          string           `json:"reason"`
	WorkRef         **PassportID     `json:"work_ref,omitempty"`
	WorkRefRedacted bool             `json:"work_ref_redacted"`
}
type OperatingActor struct {
	ID          PassportID `json:"id"`
	DisplayName string     `json:"display_name"`
}
type OperatingChange struct {
	Before *OperatingInterval `json:"before"`
	After  OperatingInterval  `json:"after"`
}
type OperatingEvent struct {
	ID               PassportID         `json:"id"`
	WellID           PassportID         `json:"well_id"`
	IntervalID       PassportID         `json:"interval_id"`
	Action           string             `json:"action"`
	Revision         PassportRevision   `json:"revision"`
	TimelineRevision PassportRevision   `json:"timeline_revision"`
	EffectiveAt      OperatingTime      `json:"effective_at"`
	RecordedAt       OperatingTime      `json:"recorded_at"`
	Actor            OperatingActor     `json:"actor"`
	Reason           string             `json:"reason"`
	Before           *OperatingInterval `json:"before"`
	After            OperatingInterval  `json:"after"`
	RequestID        string             `json:"request_id"`
}
type OperatingCommandData struct {
	State             Field[OperatingState] `json:"state"`
	EffectiveFrom     Field[OperatingTime]  `json:"effective_from"`
	EffectiveTo       Field[OperatingTime]  `json:"effective_to"`
	EffectiveAt       Field[OperatingTime]  `json:"effective_at"`
	WorkRef           Field[PassportID]     `json:"work_ref"`
	ConfirmContinuing Field[bool]           `json:"confirm_continuing"`
}
type OperatingCommand struct {
	Action                   string               `json:"action"`
	RequestID                string               `json:"request_id"`
	ExpectedTimelineRevision PassportRevision     `json:"expected_timeline_revision"`
	IntervalID               *PassportID          `json:"interval_id,omitempty"`
	ExpectedIntervalRevision *PassportRevision    `json:"expected_interval_revision,omitempty"`
	Reason                   string               `json:"reason"`
	Data                     OperatingCommandData `json:"data"`
}
type OperatingReceipt struct {
	RequestID        string            `json:"request_id"`
	WellID           PassportID        `json:"well_id"`
	TimelineRevision PassportRevision  `json:"timeline_revision"`
	RecordedAt       OperatingTime     `json:"recorded_at"`
	Changes          []OperatingChange `json:"changes"`
	EventIDs         []PassportID      `json:"event_ids"`
}
type OperatingReportContext struct {
	Query          OperatingQuery `json:"query"`
	ExpectedViewID string         `json:"expected_view_id"`
}
type OperatingTimelineRequest struct {
	From          OperatingTime           `json:"from"`
	To            OperatingTime           `json:"to"`
	PageSize      int                     `json:"page_size,omitempty"`
	Cursor        string                  `json:"cursor,omitempty"`
	ReportContext *OperatingReportContext `json:"report_context,omitempty"`
}
type OperatingSegment struct {
	From     OperatingTime      `json:"from"`
	To       OperatingTime      `json:"to"`
	State    OperatingState     `json:"state"`
	Kind     string             `json:"kind"`
	Interval *OperatingInterval `json:"interval,omitempty"`
}
type OperatingTimeline struct {
	WellID           PassportID         `json:"well_id"`
	TimelineRevision PassportRevision   `json:"timeline_revision"`
	ArchivedAt       *OperatingTime     `json:"archived_at"`
	CurrentInterval  *OperatingInterval `json:"current_interval"`
	Items            []OperatingSegment `json:"items"`
	NextCursor       *string            `json:"next_cursor"`
	TimelineViewID   string             `json:"timeline_view_id"`
}
type OperatingTimelineSnapshot struct {
	Snapshot        OperatingSnapshot
	Well            OperatingWell
	CurrentInterval *OperatingInterval
}
type OperatingHistoryRequest struct {
	PageSize int
	Cursor   string
}
type OperatingHistoryPage struct {
	Items      []OperatingEvent `json:"items"`
	NextCursor *string          `json:"next_cursor"`
	Guard      OperatingGuard   `json:"-"`
}

func OperatingError(kind Kind, code string) error { return NewPassportError(kind, code, code, nil) }
