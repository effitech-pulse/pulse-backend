package domain

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type UAEmployee struct {
	AccountID   int64  `json:"account_id,string"`
	DisplayName string `json:"display_name"`
	Active      bool   `json:"active"`
}
type UATaskWell struct {
	WellID int64   `json:"well_id,string"`
	Number *string `json:"number"`
}
type UATaskCompletion struct {
	Kind string  `json:"kind"`
	Note *string `json:"note"`
}
type UATaskActions struct {
	Start    bool `json:"start"`
	Complete bool `json:"complete"`
	Cancel   bool `json:"cancel"`
	Reopen   bool `json:"reopen"`
	Edit     bool `json:"edit"`
	Reassign bool `json:"reassign"`
	Link     bool `json:"link"`
	Unlink   bool `json:"unlink"`
}

// UAResultLink раскрывает typed source summary только после текущей проверки source ACL.
type UAResultLink struct {
	LinkID       int64            `json:"link_id,string"`
	Availability string           `json:"availability"`
	Result       *UAResultSummary `json:"result"`
}
type UAResultSummary struct {
	ResultToken      string      `json:"result_token"`
	Kind             string      `json:"kind"`
	RecordedAt       string      `json:"recorded_at"`
	Actor            UAEmployee  `json:"actor"`
	Well             *UATaskWell `json:"well"`
	ExactRevision    *string     `json:"exact_revision"`
	Outcome          string      `json:"outcome"`
	Label            string      `json:"label"`
	ClaimedPerformer *string     `json:"claimed_performer"`
	CanLink          bool        `json:"can_link"`
	OpenToken        string      `json:"open_token"`
}
type UATask struct {
	ID              int64             `json:"task_id,string"`
	Revision        int64             `json:"revision,string"`
	Visibility      string            `json:"visibility"`
	Title           string            `json:"title"`
	Description     string            `json:"description"`
	Creator         *UAEmployee       `json:"creator"`
	Assignee        *UAEmployee       `json:"assignee"`
	DueDate         string            `json:"due_date"`
	Timezone        string            `json:"timezone"`
	Overdue         bool              `json:"overdue"`
	Status          string            `json:"status"`
	Well            *UATaskWell       `json:"well"`
	WellUnavailable bool              `json:"well_unavailable"`
	CreatedAt       string            `json:"created_at"`
	UpdatedAt       string            `json:"updated_at"`
	StartedAt       *string           `json:"started_at"`
	TerminalAt      *string           `json:"terminal_at"`
	Completion      *UATaskCompletion `json:"completion"`
	Links           []UAResultLink    `json:"links"`
	Actions         UATaskActions     `json:"actions"`
	CreatorID       int64             `json:"-"`
	AssigneeID      int64             `json:"-"`
	WellID          *int64            `json:"-"`
	Organization    OrganizationScope `json:"-"`
	AppScope        string            `json:"-"`
	CohortVersion   string            `json:"-"`
}
type UATaskCreate struct {
	RequestID   string
	Visibility  string
	AssigneeID  *int64
	Title       string
	Description string
	DueDate     string
	WellID      *int64
}
type UATaskCommand struct {
	RequestID        string
	ExpectedRevision int64
	Action           string
	Title            string
	Description      string
	DueDate          string
	WellID           *int64
	AssigneeID       *int64
	CompletionNote   *string
	Reason           string
	ResultToken      string
	LinkID           int64
}
type UATaskAuthority struct {
	ActorID         int64
	Self            bool
	Manage          bool
	AssigneeActive  bool
	AvailableResult bool
}
type UATaskChange struct {
	Task    UATask
	Changed bool
}
type UATaskReceipt struct {
	RequestID       string `json:"request_id"`
	TaskID          int64  `json:"task_id,string"`
	AppliedRevision int64  `json:"applied_revision,string"`
	RecordedAt      string `json:"recorded_at"`
	Action          string `json:"action"`
	Changed         bool   `json:"changed"`
}
type UATaskCommandResult struct {
	Receipt UATaskReceipt `json:"receipt"`
	Task    UATask        `json:"task"`
	Replay  bool          `json:"-"`
}
type UAPageQuery struct {
	Limit      int
	Cursor     string
	AfterID    int64
	AfterDate  string
	Generation int64
}
type UATaskQuery struct {
	View       string
	EmployeeID *int64
	Status     string
	Due        string
	Limit      int
	Cursor     string
	AfterID    int64
	AfterDate  string
	Generation int64
}
type UATaskPage struct {
	Items      []UATask `json:"items"`
	NextCursor *string  `json:"next_cursor"`
	AfterID    int64    `json:"-"`
	AfterDate  string   `json:"-"`
}
type UAEmployeeQuery struct {
	Purpose    string
	Limit      int
	Cursor     string
	AfterID    int64
	Generation int64
}
type UAEmployeePage struct {
	Items      []UAEmployee `json:"items"`
	NextCursor *string      `json:"next_cursor"`
	AfterID    int64        `json:"-"`
}
type UATaskHistoryState struct {
	Status      string            `json:"status"`
	Assignee    *UAEmployee       `json:"assignee"`
	DueDate     string            `json:"due_date"`
	Title       string            `json:"title"`
	Description string            `json:"description"`
	WellID      *int64            `json:"well_id,string"`
	Completion  *UATaskCompletion `json:"completion"`
	Links       []UAResultLink    `json:"links"`
}
type UATaskHistoryEvent struct {
	EventID      int64               `json:"event_id,string"`
	TaskRevision int64               `json:"task_revision,string"`
	Action       string              `json:"action"`
	RecordedAt   string              `json:"recorded_at"`
	Actor        *UAEmployee         `json:"actor"`
	Before       *UATaskHistoryState `json:"before"`
	After        UATaskHistoryState  `json:"after"`
	Reason       *string             `json:"reason"`
}
type UATaskHistoryPage struct {
	Items      []UATaskHistoryEvent `json:"items"`
	NextCursor *string              `json:"next_cursor"`
	AfterID    int64                `json:"-"`
}

func UATaskSnapshot(t UATask) UATaskHistoryState {
	links := make([]UAResultLink, len(t.Links))
	for i, l := range t.Links {
		links[i] = UAResultLink{LinkID: l.LinkID, Availability: "unavailable"}
	}
	return UATaskHistoryState{t.Status, t.Assignee, t.DueDate, t.Title, t.Description, t.WellID, t.Completion, links}
}
func UATaskText(s string, min, max int) bool {
	if !utf8.ValidString(s) {
		return false
	}
	n := utf8.RuneCountInString(s)
	if n < min || n > max {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return false
		}
	}
	return true
}
func UATaskDate(s string) bool {
	d, e := time.Parse("2006-01-02", s)
	return e == nil && d.Format("2006-01-02") == s && s >= "2000-01-01" && s <= "2100-12-31"
}
func ValidateUATaskCommand(in UATaskCommand) error {
	invalid := func() error { return UAErrorf(Invalid, "invalid_request") }
	if in.CompletionNote != nil && !UATaskText(*in.CompletionNote, 1, 1000) {
		return invalid()
	}
	switch in.Action {
	case "start":
	case "complete":
	case "cancel":
		if !UATaskText(in.Reason, 1, 1000) {
			return invalid()
		}
	case "reopen", "reassign":
		if !UATaskText(in.Reason, 1, 1000) || !UATaskDate(in.DueDate) {
			return invalid()
		}
		if in.Action == "reassign" && (in.AssigneeID == nil || *in.AssigneeID <= 0) {
			return invalid()
		}
	case "edit":
		if !UATaskText(in.Title, 1, 160) || !UATaskText(in.Description, 0, 2000) || !UATaskDate(in.DueDate) {
			return invalid()
		}
	case "link":
		if len(in.ResultToken) == 0 || len(in.ResultToken) > 2048 {
			return invalid()
		}
	case "unlink":
		if in.LinkID <= 0 || !UATaskText(in.Reason, 1, 1000) {
			return invalid()
		}
	default:
		return invalid()
	}
	return nil
}
func UATaskOverdue(t UATask, now time.Time) bool {
	return (t.Status == "assigned" || t.Status == "in_progress") && now.In(time.FixedZone("Europe/Moscow", 3*3600)).Format("2006-01-02") > t.DueDate
}
func UATaskCurrentActions(t UATask, a UATaskAuthority) UATaskActions {
	self := a.Self && a.ActorID == t.AssigneeID && a.AssigneeActive
	open := t.Status == "assigned" || t.Status == "in_progress"
	edit := (t.Visibility == "personal" && self) || (t.Visibility == "managed" && a.Manage)
	return UATaskActions{Start: self && t.Status == "assigned", Complete: self && t.Status == "in_progress", Cancel: open && (self || (a.Manage && a.ActorID == t.CreatorID)), Reopen: !open && (self || a.Manage), Edit: open && edit, Reassign: open && t.Visibility == "managed" && a.Manage, Link: self || a.Manage, Unlink: self || a.Manage}
}
func TransitionUATask(t UATask, in UATaskCommand, a UATaskAuthority, now time.Time) (UATaskChange, error) {
	if e := ValidateUATaskCommand(in); e != nil {
		return UATaskChange{}, e
	}
	act := UATaskCurrentActions(t, a)
	allowed := false
	switch in.Action {
	case "start":
		allowed = act.Start
	case "complete":
		allowed = act.Complete
	case "cancel":
		allowed = act.Cancel
	case "reopen":
		allowed = act.Reopen
	case "edit":
		allowed = act.Edit
	case "reassign":
		allowed = act.Reassign
	case "link":
		allowed = act.Link
	case "unlink":
		allowed = act.Unlink
	}
	if !allowed {
		if (in.Action == "start" || in.Action == "complete") && a.ActorID == t.AssigneeID && a.AssigneeActive {
			return UATaskChange{}, UAErrorf(Duplicate, "invalid_transition")
		}
		return UATaskChange{}, UAErrorf(Forbidden, "permission_required")
	}
	changed := true
	stamp := UATimestamp(now)
	switch in.Action {
	case "start":
		t.Status = "in_progress"
		t.StartedAt = &stamp
	case "complete":
		if !a.AvailableResult && (in.CompletionNote == nil || strings.TrimSpace(*in.CompletionNote) == "") {
			return UATaskChange{}, UAErrorf(Invalid, "invalid_request")
		}
		kind := "self_reported"
		if a.AvailableResult {
			kind = "result"
		}
		t.Status = "completed"
		t.TerminalAt = &stamp
		t.Completion = &UATaskCompletion{kind, in.CompletionNote}
	case "cancel":
		t.Status = "cancelled"
		t.TerminalAt = &stamp
	case "reopen":
		t.Status = "assigned"
		t.DueDate = in.DueDate
		t.Completion = nil
		t.StartedAt = nil
		t.TerminalAt = nil
	case "edit":
		changed = t.Title != in.Title || t.Description != in.Description || t.DueDate != in.DueDate || !uaSameID(t.WellID, in.WellID)
		t.Title = in.Title
		t.Description = in.Description
		t.DueDate = in.DueDate
		t.WellID = in.WellID
	case "reassign":
		changed = t.AssigneeID != *in.AssigneeID || t.DueDate != in.DueDate
		if t.AssigneeID != *in.AssigneeID {
			t.Status = "assigned"
			t.StartedAt = nil
			t.AssigneeID = *in.AssigneeID
		}
		t.DueDate = in.DueDate
	case "link", "unlink":
		// The repository validates and mutates exact links in the same transaction.
	}
	if changed {
		t.Revision++
		t.UpdatedAt = stamp
	}
	t.Overdue = UATaskOverdue(t, now)
	return UATaskChange{t, changed}, nil
}
func uaSameID(a, b *int64) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }
