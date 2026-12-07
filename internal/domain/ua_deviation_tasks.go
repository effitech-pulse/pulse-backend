package domain

import (
	"slices"
	"strings"
	"time"
)

type DeviationTaskCreate struct {
	RequestID    string `json:"request_id"`
	ContextToken string `json:"context_token"`
	AssigneeID   int64  `json:"assignee_id,string"`
	DueDate      string `json:"due_date"`
	Title        string `json:"title"`
	Description  string `json:"description"`
}
type DeviationTaskResult struct {
	UATaskCommandResult
	Disposition string `json:"disposition"`
}
type DeviationTaskResults struct {
	Open            *UATask `json:"open"`
	LatestCompleted *UATask `json:"latest_completed"`
}
type DeviationObservationCommand struct {
	RequestID        string `json:"request_id"`
	ExpectedRevision int64  `json:"expected_revision,string"`
	Action           string `json:"action"`
	ObservationID    int64  `json:"observation_id,string"`
	Reason           string `json:"reason,omitempty"`
}
type TelemetryObservationCreate struct {
	RequestID string    `json:"request_id"`
	WellID    int64     `json:"well_id,string"`
	SourceID  string    `json:"source_id"`
	Channels  []string  `json:"channels"`
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	Comment   string    `json:"comment"`
}
type TelemetryObservation struct {
	ID         int64     `json:"observation_id,string"`
	WellID     int64     `json:"well_id,string"`
	SourceID   string    `json:"source_id"`
	Channels   []string  `json:"channels"`
	From       time.Time `json:"from"`
	To         time.Time `json:"to"`
	Comment    string    `json:"comment"`
	AuthorID   int64     `json:"author_id,string"`
	RecordedAt time.Time `json:"recorded_at"`
}
type TelemetryObservationPage struct {
	Items []TelemetryObservation `json:"items"`
}

func ValidateTelemetryObservation(in TelemetryObservationCreate) error {
	if in.WellID <= 0 || !UATaskText(in.SourceID, 1, 160) || len(in.Channels) < 1 || len(in.Channels) > 50 || in.From.IsZero() || !in.To.After(in.From) || in.To.Sub(in.From) > 90*24*time.Hour || !UATaskText(strings.TrimSpace(in.Comment), 1, 2000) {
		return UAErrorf(Invalid, "invalid_request")
	}
	seen := []string{}
	for _, channel := range in.Channels {
		if !UATaskText(channel, 1, 160) || slices.Contains(seen, channel) {
			return UAErrorf(Invalid, "invalid_request")
		}
		seen = append(seen, channel)
	}
	return nil
}
