package domain

import (
	"slices"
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
	Kind       string          `json:"kind"`
	Conclusion *TaskConclusion `json:"conclusion,omitempty"`
	Note       *string         `json:"note"`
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
	ResultReview        UATaskResultReview     `json:"result_review"`
	DeviationContext    *DeviationContext      `json:"deviation_context,omitempty"`
	Observations        []TelemetryObservation `json:"observations,omitempty"`
	Priority            TaskPriority           `json:"priority"`
	SourceKind          TaskSourceKind         `json:"source_kind"`
	AssignmentRequired  bool                   `json:"assignment_required"`
	Source              *ModelTaskSource       `json:"source"`
	SourceCohortVersion string                 `json:"-"`
	ID                  int64                  `json:"task_id,string"`
	Revision            int64                  `json:"revision,string"`
	Visibility          string                 `json:"visibility"`
	Title               string                 `json:"title"`
	Description         string                 `json:"description"`
	Creator             *UAEmployee            `json:"creator"`
	Assignee            *UAEmployee            `json:"assignee"`
	DueDate             string                 `json:"due_date"`
	Timezone            string                 `json:"timezone"`
	Overdue             bool                   `json:"overdue"`
	Status              string                 `json:"status"`
	WellLocations       []UATaskWellLocation   `json:"well_locations"`
	Wells               []UATaskWell           `json:"wells"`
	Well                *UATaskWell            `json:"well"`
	WellUnavailable     bool                   `json:"well_unavailable"`
	CreatedAt           string                 `json:"created_at"`
	UpdatedAt           string                 `json:"updated_at"`
	StartedAt           *string                `json:"started_at"`
	TerminalAt          *string                `json:"terminal_at"`
	Completion          *UATaskCompletion      `json:"completion"`
	Links               []UAResultLink         `json:"links"`
	Actions             UATaskActions          `json:"actions"`
	CreatorID           int64                  `json:"-"`
	AssigneeID          int64                  `json:"-"`
	WellID              *int64                 `json:"-"`
	Organization        OrganizationScope      `json:"-"`
	AppScope            string                 `json:"-"`
	CohortVersion       string                 `json:"-"`
}
type UATaskCreate struct {
	RequestID   string
	Visibility  string
	AssigneeID  *int64
	Title       string
	Description string
	DueDate     string
	WellID      *int64
	WellIDs     []int64 `json:"-"`
	WellsInput  bool    `json:"-"`
}
type UATaskCommand struct {
	RequestID            string
	ExpectedRevision     int64
	Action               string
	Title                string
	Description          string
	DueDate              string
	WellID               *int64
	AssigneeID           *int64
	CompletionConclusion *string `json:",omitempty"`
	CompletionNote       *string
	Reason               string
	ResultToken          string
	LinkID               int64
	WellIDs              []int64 `json:"-"`
	WellsInput           bool    `json:"-"`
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
	WellSearch string
	NGDUID     *int64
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
	Search     string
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
	Priority           TaskPriority      `json:"priority"`
	SourceKind         TaskSourceKind    `json:"source_kind"`
	AssignmentRequired bool              `json:"assignment_required"`
	Wells              []UATaskWell      `json:"wells"`
	WellsUnavailable   bool              `json:"wells_unavailable"`
	Status             string            `json:"status"`
	Assignee           *UAEmployee       `json:"assignee"`
	DueDate            string            `json:"due_date"`
	Title              string            `json:"title"`
	Description        string            `json:"description"`
	WellID             *int64            `json:"well_id,string"`
	Completion         *UATaskCompletion `json:"completion"`
	Links              []UAResultLink    `json:"links"`
}
type UATaskHistoryEvent struct {
	ActorKind    string              `json:"actor_kind"`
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
	return UATaskHistoryState{Priority: t.Priority, SourceKind: t.SourceKind, AssignmentRequired: t.AssignmentRequired, Status: t.Status, Assignee: t.Assignee, DueDate: t.DueDate, Title: t.Title, Description: t.Description, WellID: t.WellID, Completion: t.Completion, Links: links, Wells: slices.Clone(t.Wells)}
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
	if in.CompletionConclusion != nil && (in.Action != "complete" || !ValidTaskConclusion(*in.CompletionConclusion)) {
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
		if _, e := NormalizeUATaskWellIDs(UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput)); e != nil {
			return e
		}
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
	return UATaskActions{Start: self && !t.AssignmentRequired && t.Status == "assigned", Complete: self && !t.AssignmentRequired && t.Status == "in_progress", Cancel: open && (self || (a.Manage && a.ActorID == t.CreatorID)), Reopen: !open && (self || a.Manage), Edit: open && edit, Reassign: open && t.Visibility == "managed" && a.Manage, Link: self || a.Manage, Unlink: self || a.Manage}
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
		if (t.DeviationContext != nil || !a.AvailableResult) && (in.CompletionNote == nil || strings.TrimSpace(*in.CompletionNote) == "") {
			return UATaskChange{}, UAErrorf(Invalid, "invalid_request")
		}
		kind := "self_reported"
		if a.AvailableResult {
			kind = "result"
		}
		t.Status = "completed"
		t.TerminalAt = &stamp
		if t.SourceKind == TaskSourceModelAlert && (in.CompletionConclusion == nil || in.CompletionNote == nil || strings.TrimSpace(*in.CompletionNote) == "") {
			return UATaskChange{}, UAErrorf(Invalid, "invalid_request")
		}
		t.Completion = &UATaskCompletion{Kind: kind, Note: in.CompletionNote}
		if in.CompletionConclusion != nil {
			v := TaskConclusion(*in.CompletionConclusion)
			t.Completion.Conclusion = &v
		}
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
		changed = t.Title != in.Title || t.Description != in.Description || t.DueDate != in.DueDate || !slices.Equal(UATaskWellIDs(t), UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput))
		t.Title = in.Title
		t.Description = in.Description
		t.DueDate = in.DueDate
		ids := UATaskInputIDs(in.WellID, in.WellIDs, in.WellsInput)
		t.WellID = UATaskSingleton(ids)
		t.Wells = make([]UATaskWell, len(ids))
		for i, id := range ids {
			t.Wells[i] = UATaskWell{WellID: id}
		}
	case "reassign":
		changed = t.AssignmentRequired || t.AssigneeID != *in.AssigneeID || t.DueDate != in.DueDate
		t.AssignmentRequired = false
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

// NormalizeUATaskWellIDs проверяет конечное множество и возвращает числовой порядок.
func NormalizeUATaskWellIDs(ids []int64) ([]int64, error) {
	if len(ids) > 100 {
		return nil, UAErrorf(Invalid, "invalid_request")
	}
	out := append([]int64{}, ids...)
	slices.Sort(out)
	for i, id := range out {
		if id <= 0 || i > 0 && id == out[i-1] {
			return nil, UAErrorf(Invalid, "invalid_request")
		}
	}
	return out, nil
}
func UATaskInputIDs(legacy *int64, ids []int64, newInput bool) []int64 {
	if !newInput {
		if legacy == nil {
			return []int64{}
		}
		return []int64{*legacy}
	}
	out := append([]int64{}, ids...)
	slices.Sort(out)
	return out
}
func UATaskWellIDs(t UATask) []int64 {
	if t.Wells == nil {
		return UATaskInputIDs(t.WellID, nil, false)
	}
	out := make([]int64, len(t.Wells))
	for i, w := range t.Wells {
		out[i] = w.WellID
	}
	slices.Sort(out)
	return out
}
func UATaskSingleton(ids []int64) *int64 {
	if len(ids) != 1 {
		return nil
	}
	id := ids[0]
	return &id
}

type UATaskWellQuery struct {
	Visibility string
	AssigneeID *int64
	Search     string
	Limit      int
	Cursor     string
	AfterID    int64
	Generation int64
}
type UATaskWellOption struct {
	WellID         int64   `json:"well_id,string"`
	Number         *string `json:"number"`
	NGDUName       *string `json:"ngdu_name"`
	DepartmentName *string `json:"department_name"`
	Active         bool    `json:"active"`
	Archived       bool    `json:"archived"`
}
type UATaskWellPage struct {
	Items      []UATaskWellOption `json:"items"`
	NextCursor *string            `json:"next_cursor"`
	AfterID    int64              `json:"-"`
}

// UATaskWellLocation описывает только текущие разрешённые объекты, не историю задания.
type UATaskWellLocation struct {
	WellID         int64   `json:"well_id,string"`
	NGDUID         int64   `json:"ngdu_id,string"`
	NGDUName       *string `json:"ngdu_name"`
	DepartmentID   int64   `json:"department_id,string"`
	DepartmentName *string `json:"department_name"`
}
type UATaskNGDUQuery struct {
	View       string
	EmployeeID *int64
	Search     string
	Limit      int
	Cursor     string
	AfterID    *int64
	Generation int64
}
type UATaskNGDUOption struct {
	NGDUID int64   `json:"ngdu_id,string"`
	Name   *string `json:"name"`
}
type UATaskNGDUPage struct {
	Items      []UATaskNGDUOption `json:"items"`
	NextCursor *string            `json:"next_cursor"`
	AfterID    *int64             `json:"-"`
}
