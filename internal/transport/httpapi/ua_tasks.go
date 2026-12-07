package httpapi

import (
	"encoding/json"
	"net/url"
	"slices"
	"strconv"

	"github.com/gin-gonic/gin"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaTaskMutationDTO struct {
	RequestID            *string                    `json:"request_id"`
	ExpectedRevision     *uaID                      `json:"expected_revision"`
	Action               *string                    `json:"action"`
	Visibility           *string                    `json:"visibility"`
	AssigneeID           *uaID                      `json:"assignee_id"`
	Title                *string                    `json:"title"`
	Description          *string                    `json:"description"`
	DueDate              *string                    `json:"due_date"`
	WellIDs              []uaID                     `json:"well_ids"`
	WellID               *uaID                      `json:"well_id"`
	CompletionConclusion *string                    `json:"completion_conclusion"`
	CompletionNote       *string                    `json:"completion_note"`
	Reason               *string                    `json:"reason"`
	ResultToken          *string                    `json:"result_token"`
	LinkID               *uaID                      `json:"link_id"`
	Fields               map[string]json.RawMessage `json:"-"`
}

func (v *uaTaskMutationDTO) UnmarshalJSON(b []byte) error {
	type plain uaTaskMutationDTO
	var value plain
	if e := json.Unmarshal(b, &value); e != nil {
		return e
	}
	*v = uaTaskMutationDTO(value)
	return json.Unmarshal(b, &v.Fields)
}
func (v *uaTaskMutationDTO) uaFields() []string {
	return []string{"request_id", "expected_revision", "action", "visibility", "assignee_id", "title", "description", "due_date", "well_id", "well_ids", "completion_note", "completion_conclusion", "reason", "result_token", "link_id"}
}
func (v *uaTaskMutationDTO) validateUA() error {
	bad := func() error { return domain.UAErrorf(domain.Invalid, "invalid_request") }
	if v.RequestID == nil {
		return bad()
	}
	required := []string{"request_id"}
	wellField := "well_id"
	if _, ok := v.Fields["well_ids"]; ok {
		if _, both := v.Fields["well_id"]; both {
			return bad()
		}
		wellField = "well_ids"
		ids := v.wellIDs()
		if _, err := domain.NormalizeUATaskWellIDs(ids); err != nil {
			return bad()
		}
	}
	nullable := []string{"well_id", "completion_note"}
	if v.Action == nil {
		if v.Visibility == nil {
			return bad()
		}
		required = append(required, "visibility", "title", "description", "due_date", wellField)
		if *v.Visibility == "managed" {
			required = append(required, "assignee_id")
		} else if *v.Visibility != "personal" {
			return bad()
		}
	} else {
		required = append(required, "expected_revision", "action")
		switch *v.Action {
		case "start":
		case "complete":
			required = append(required, "completion_note")
		case "cancel":
			required = append(required, "reason")
		case "reopen":
			required = append(required, "reason", "due_date")
		case "edit":
			required = append(required, "title", "description", "due_date", wellField)
		case "reassign":
			required = append(required, "assignee_id", "due_date", "reason")
		case "link":
			required = append(required, "result_token")
		case "unlink":
			required = append(required, "link_id", "reason")
		default:
			return bad()
		}
	}
	for key, b := range v.Fields {
		if key == "completion_conclusion" && v.Action != nil && *v.Action == "complete" && v.CompletionConclusion != nil {
			continue
		}
		if !slices.Contains(required, key) || string(b) == "null" && !slices.Contains(nullable, key) {
			return bad()
		}
	}
	for _, key := range required {
		if _, ok := v.Fields[key]; !ok {
			return bad()
		}
	}
	return nil
}
func uaString(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
func uaInt(p *uaID) *int64 {
	if p == nil {
		return nil
	}
	n := int64(*p)
	return &n
}
func (s *Server) uaTasksReady(c *gin.Context) error {
	if e := s.uaService(c); e != nil {
		return e
	}
	if s.UATasks == nil {
		return domain.UAErrorf(domain.Unavailable, "ua_unavailable")
	}
	return nil
}
func uaTaskID(c *gin.Context) (int64, error) {
	var id uaID
	raw, _ := json.Marshal(c.Param("task_id"))
	if e := id.UnmarshalJSON(raw); e != nil {
		return 0, e
	}
	return int64(id), nil
}
func uaTaskQuery(c *gin.Context, allowed ...string) (url.Values, error) {
	q, e := url.ParseQuery(c.Request.URL.RawQuery)
	bad := domain.UAErrorf(domain.Invalid, "invalid_request")
	if e != nil || len(c.Request.URL.EscapedPath())+len(c.Request.URL.RawQuery)+1 > 4096 {
		return nil, bad
	}
	for k, v := range q {
		if !slices.Contains(allowed, k) || len(v) != 1 || v[0] == "" {
			return nil, bad
		}
	}
	return q, nil
}
func uaPageLimit(q url.Values) (int, error) {
	if q.Get("limit") == "" {
		return 25, nil
	}
	n, e := strconv.Atoi(q.Get("limit"))
	if e != nil || n < 1 || n > 100 {
		return 0, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return n, nil
}
func (s *Server) uaTaskCreate(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	var v uaTaskMutationDTO
	if e := decodeUAJSON(c, &v, 16384); e != nil {
		return e
	}
	if v.Action != nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	out, e := s.UATasks.Create(c.Request.Context(), domain.UATaskCreate{RequestID: uaString(v.RequestID), Visibility: uaString(v.Visibility), AssigneeID: uaInt(v.AssigneeID), Title: uaString(v.Title), Description: uaString(v.Description), DueDate: uaString(v.DueDate), WellID: uaInt(v.WellID), WellIDs: v.wellIDs(), WellsInput: v.Fields["well_ids"] != nil})
	status := 201
	if out.Replay {
		status = 200
	}
	return respond(c, status, out, e)
}
func (s *Server) uaTaskCommand(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaNoQuery(c); e != nil {
		return e
	}
	id, e := uaTaskID(c)
	if e != nil {
		return e
	}
	var v uaTaskMutationDTO
	if e = decodeUAJSON(c, &v, 16384); e != nil {
		return e
	}
	if v.Action == nil || v.ExpectedRevision == nil {
		return domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	link := int64(0)
	if v.LinkID != nil {
		link = int64(*v.LinkID)
	}
	s.uaRequestOrigin(c, domain.UAActionID("ua_tasks."+uaString(v.Action)))
	out, e := s.UATasks.Command(c.Request.Context(), id, domain.UATaskCommand{RequestID: uaString(v.RequestID), ExpectedRevision: int64(*v.ExpectedRevision), Action: uaString(v.Action), Title: uaString(v.Title), Description: uaString(v.Description), DueDate: uaString(v.DueDate), WellID: uaInt(v.WellID), WellIDs: v.wellIDs(), WellsInput: v.Fields["well_ids"] != nil, AssigneeID: uaInt(v.AssigneeID), CompletionNote: v.CompletionNote, CompletionConclusion: v.CompletionConclusion, Reason: uaString(v.Reason), ResultToken: uaString(v.ResultToken), LinkID: link})
	return respond(c, 200, out, e)
}
func (s *Server) uaTaskGet(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	if e := uaReadRequest(c); e != nil {
		return e
	}
	id, e := uaTaskID(c)
	if e != nil {
		return e
	}
	v, e := s.UATasks.Get(c.Request.Context(), id)
	return respond(c, 200, v, e)
}
func (s *Server) uaTaskList(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, ngdu, search, e := uaTaskBoardQuery(c)
	if e != nil {
		return e
	}
	limit, e := uaPageLimit(q)
	if e != nil {
		return e
	}
	var employee *int64
	if q.Has("employee_id") {
		var id uaID
		raw, _ := json.Marshal(q.Get("employee_id"))
		if e = id.UnmarshalJSON(raw); e != nil {
			return e
		}
		employee = uaInt(&id)
	}
	out, e := s.UATasks.List(c.Request.Context(), domain.UATaskQuery{NGDUID: ngdu, WellSearch: search, View: q.Get("view"), EmployeeID: employee, Status: q.Get("status"), Due: q.Get("due"), Limit: limit, Cursor: q.Get("cursor")})
	return respond(c, 200, out, e)
}
func (s *Server) uaTaskHistory(c *gin.Context) error {
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "limit", "cursor")
	if e != nil {
		return e
	}
	id, e := uaTaskID(c)
	if e != nil {
		return e
	}
	limit, e := uaPageLimit(q)
	if e != nil {
		return e
	}
	v, e := s.UATasks.History(c.Request.Context(), id, domain.UAPageQuery{Limit: limit, Cursor: q.Get("cursor")})
	return respond(c, 200, v, e)
}
func (s *Server) uaEmployees(c *gin.Context) (err error) {
	if c.Request.URL.Query().Has("search") {
		defer func() { err = uaBadRequest(err) }()
	}
	if e := s.uaTasksReady(c); e != nil {
		return e
	}
	q, e := uaTaskQuery(c, "purpose", "limit", "cursor", "search")
	if e != nil {
		return e
	}
	limit, e := uaPageLimit(q)
	if e != nil {
		return e
	}
	v, e := s.UATasks.Employees(c.Request.Context(), domain.UAEmployeeQuery{Search: q.Get("search"), Purpose: q.Get("purpose"), Limit: limit, Cursor: q.Get("cursor")})
	return respond(c, 200, v, e)
}

func (v *uaTaskMutationDTO) wellIDs() []int64 {
	ids := make([]int64, len(v.WellIDs))
	for i, id := range v.WellIDs {
		ids[i] = int64(id)
	}
	return ids
}

// uaTaskWellsInvalid ограничивает HTTP400 дефектами нового массива/union;
// остальные ошибки DTO сохраняют прежний статус422.
func uaTaskWellsInvalid(fields map[string]json.RawMessage) bool {
	raw, array := fields["well_ids"]
	_, legacy := fields["well_id"]
	var action string
	actionErr := json.Unmarshal(fields["action"], &action)
	_, hasAction := fields["action"]
	composition := !hasAction || actionErr == nil && action == "edit"
	if array {
		nonEdit := slices.Contains([]string{"start", "complete", "cancel", "reopen", "reassign", "link", "unlink"}, action)
		if legacy || actionErr == nil && nonEdit {
			return true
		}
		var ids []uaID
		if string(raw) == "null" || json.Unmarshal(raw, &ids) != nil {
			return true
		}
		values := make([]int64, len(ids))
		for i, id := range ids {
			values[i] = int64(id)
		}
		_, e := domain.NormalizeUATaskWellIDs(values)
		return e != nil
	}
	return composition && !legacy
}
