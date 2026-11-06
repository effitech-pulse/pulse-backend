package domain

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

type UAResultLocator struct {
	Kind     string `json:"kind"`
	Key      string `json:"key"`
	Revision int64  `json:"revision"`
}
type UAResultQuery struct {
	View       string
	EmployeeID *int64
	TaskID     *int64
	WindowDays int
	Limit      int
	Cursor     string
	BeforeAt   *time.Time
	BeforeKey  string
}
type UAResolvedResult struct {
	Locator    UAResultLocator
	Summary    UAResultSummary
	Target     UAOpenTarget
	ActorID    int64
	RecordedAt time.Time
	Key        string
	Voided     bool
}
type UAResultRecords struct {
	Items []UAResolvedResult
	More  bool
}
type UAResultPage struct {
	Items      []UAResultSummary `json:"items"`
	NextCursor *string           `json:"next_cursor"`
}
type UAOpenInput struct {
	OpenToken string `json:"open_token"`
}
type UAOpenTarget struct {
	Kind           string `json:"kind"`
	EventID        string `json:"event_id,omitempty"`
	WellID         int64  `json:"well_id,string,omitempty"`
	Tab            string `json:"tab,omitempty"`
	CheckID        string `json:"check_id,omitempty"`
	JobID          string `json:"job_id,omitempty"`
	ReviewRevision int64  `json:"review_revision,string,omitempty"`
	ReceiptID      int64  `json:"receipt_id,string,omitempty"`
	WorkID         int64  `json:"work_id,string,omitempty"`
	Revision       int64  `json:"revision,string,omitempty"`
}
type UAOpenResponse struct {
	Target UAOpenTarget `json:"target"`
}
type UAFileReviewEvent struct {
	WellID         int64       `json:"well_id,string"`
	JobID          string      `json:"job_id"`
	ReviewRevision int64       `json:"review_revision,string"`
	Event          ReviewEvent `json:"event"`
}

var uaBareJob = regexp.MustCompile(`^[0-9a-f]{32}$`)

func ValidateUAOpenTarget(t UAOpenTarget) error {
	valid := false
	shape := UAOpenTarget{Kind: t.Kind}
	switch t.Kind {
	case "event":
		shape.WellID = t.WellID
		shape.EventID = t.EventID
		shape.Tab = t.Tab
		valid = t.WellID > 0 && strings.HasPrefix(t.EventID, "e1.") && (t.Tab == "checks" || t.Tab == "history")
	case "file_check":
		shape.WellID = t.WellID
		shape.CheckID = t.CheckID
		valid = t.WellID > 0 && len(t.CheckID) == 35 && t.CheckID[:3] == "q1_" && uaBareJob.MatchString(t.CheckID[3:])
	case "file_check_review":
		shape.WellID = t.WellID
		shape.JobID = t.JobID
		shape.ReviewRevision = t.ReviewRevision
		valid = t.WellID > 0 && uaBareJob.MatchString(t.JobID) && t.ReviewRevision > 0
	case "passport_receipt":
		shape.ReceiptID = t.ReceiptID
		valid = t.ReceiptID > 0
	case "work_event":
		shape.WellID = t.WellID
		shape.WorkID = t.WorkID
		shape.EventID = t.EventID
		shape.Revision = t.Revision
		id, e := strconv.ParseInt(t.EventID, 10, 64)
		valid = t.WellID > 0 && t.WorkID > 0 && e == nil && id > 0 && strconv.FormatInt(id, 10) == t.EventID && t.Revision > 0
	}
	if !valid || shape != t {
		return UAErrorf(Invalid, "invalid_request")
	}
	return nil
}

type UAResultToken struct {
	AppScope      string
	CohortVersion string
	TaskID        int64
	LinkID        int64
	Purpose       string
	ActorID       int64
	Epoch         int64
	Generation    int64
	Expires       int64
	Locator       UAResultLocator
}
