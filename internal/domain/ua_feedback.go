package domain

import "time"

type UAFeedbackInput struct {
	RequestID    string    `json:"request_id"`
	Category     string    `json:"category"`
	Feature      UAFeature `json:"feature"`
	Description  string    `json:"description"`
	AllowContact bool      `json:"allow_contact"`
	ContactText  *string   `json:"contact_text"`
}
type UAFeedbackReceipt struct {
	FeedbackID int64  `json:"feedback_id,string"`
	RecordedAt string `json:"recorded_at"`
	Replay     bool   `json:"-"`
}
type UAFeedbackContact struct {
	DisplayName string `json:"display_name"`
	ContactText string `json:"contact_text"`
}
type UAFeedback struct {
	FeedbackID  int64              `json:"feedback_id,string"`
	Category    string             `json:"category"`
	Feature     UAFeature          `json:"feature"`
	Description string             `json:"description"`
	RecordedAt  string             `json:"recorded_at"`
	Contact     *UAFeedbackContact `json:"contact"`
	State       string             `json:"state"`
}
type UAFeedbackCloseInput struct {
	RequestID string `json:"request_id"`
}
type UAFeedbackCloseReceipt struct {
	FeedbackID int64  `json:"feedback_id,string"`
	State      string `json:"state"`
	ClosedAt   string `json:"closed_at"`
}
type UAFeedbackQuery struct {
	Limit       int
	Cursor      string
	AfterID     int64
	AfterAt     time.Time
	Generation  int64
	BoundCohort string
}
type UAFeedbackPage struct {
	Items      []UAFeedback `json:"items"`
	NextCursor *string      `json:"next_cursor"`
	AfterID    int64        `json:"-"`
	AfterAt    time.Time    `json:"-"`
	Generation int64        `json:"-"`
	CohortID   string       `json:"-"`
}
