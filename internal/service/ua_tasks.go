package service

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type UATasks struct {
	store  UATaskStore
	access *UAAccess
	aead   cipher.AEAD
}

func NewUATasks(store UATaskStore, opts UAOptions) (*UATasks, error) {
	access, e := NewUAAccess(store, opts)
	if e != nil {
		return nil, e
	}
	key := opts.CursorKey
	if len(key) == 0 {
		key = make([]byte, 32)
		if _, e = io.ReadFull(rand.Reader, key); e != nil {
			return nil, e
		}
	}
	access.cursorKey = append([]byte(nil), key...)
	b, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	a, e := cipher.NewGCM(b)
	if e != nil {
		return nil, e
	}
	return &UATasks{store, access, a}, nil
}
func (s *UATasks) scope(ctx context.Context) (domain.UAScope, error) {
	if !s.access.policy.Approved {
		return domain.UAScope{}, domain.UAErrorf(domain.Forbidden, "feature_off")
	}
	v, e := s.access.readScope(ctx)
	v.Now = s.access.now().UTC()
	v.TokenKey = s.access.cursorKey
	return v, e
}
func (s *UATasks) Create(ctx context.Context, in domain.UATaskCreate) (domain.UATaskCommandResult, error) {
	if in.WellsInput {
		ids, e := domain.NormalizeUATaskWellIDs(in.WellIDs)
		if e != nil {
			return domain.UATaskCommandResult{}, e
		}
		in.WellIDs = ids
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	if !uaUUID(in.RequestID) || !domain.UATaskText(in.Title, 1, 160) || !domain.UATaskText(in.Description, 0, 2000) || !domain.UATaskDate(in.DueDate) || in.WellID != nil && *in.WellID <= 0 || in.Visibility != "personal" && in.Visibility != "managed" || in.Visibility == "personal" && in.AssigneeID != nil || in.Visibility == "managed" && (in.AssigneeID == nil || *in.AssigneeID <= 0) {
		return domain.UATaskCommandResult{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	scope, e := s.scope(ctx)
	if e != nil {
		return domain.UATaskCommandResult{}, e
	}
	return s.store.CreateTask(ctx, scope, in)
}
func (s *UATasks) Command(ctx context.Context, id int64, in domain.UATaskCommand) (domain.UATaskCommandResult, error) {
	if in.WellsInput {
		ids, e := domain.NormalizeUATaskWellIDs(in.WellIDs)
		if e != nil {
			return domain.UATaskCommandResult{}, e
		}
		in.WellIDs = ids
	}
	in.Title = strings.TrimSpace(in.Title)
	in.Description = strings.TrimSpace(in.Description)
	in.Reason = strings.TrimSpace(in.Reason)
	if in.CompletionNote != nil {
		note := strings.TrimSpace(*in.CompletionNote)
		in.CompletionNote = &note
	}
	if id <= 0 || in.ExpectedRevision <= 0 || !uaUUID(in.RequestID) {
		return domain.UATaskCommandResult{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	if e := domain.ValidateUATaskCommand(in); e != nil {
		return domain.UATaskCommandResult{}, e
	}
	scope, e := s.scope(ctx)
	if e != nil {
		return domain.UATaskCommandResult{}, e
	}
	return s.store.ApplyTaskCommand(ctx, scope, id, in)
}
func (s *UATasks) Get(ctx context.Context, id int64) (domain.UATask, error) {
	if id <= 0 {
		return domain.UATask{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	scope, e := s.scope(ctx)
	if e != nil {
		return domain.UATask{}, e
	}
	return s.store.GetTask(ctx, scope, id)
}

type uaTaskCursor struct {
	Purpose     string
	Fingerprint string
	Actor       int64
	Epoch       int64
	Generation  int64
	Expires     int64
	ID          int64
	Date        string
}

func (s *UATasks) pageScope(ctx context.Context, purpose string, filter any, raw string) (domain.UAScope, uaTaskCursor, error) {
	scope, e := s.scope(ctx)
	if e != nil {
		return scope, uaTaskCursor{}, e
	}
	state, e := s.store.UAAccessState(ctx, scope)
	if e != nil {
		return scope, uaTaskCursor{}, e
	}
	scope.Generation = state.Activation.Generation
	b, e := json.Marshal(filter)
	if e != nil {
		return scope, uaTaskCursor{}, e
	}
	h := sha256.Sum256(b)
	cur := uaTaskCursor{Purpose: purpose, Fingerprint: hex.EncodeToString(h[:]), Actor: *scope.Principal.AccountID, Epoch: scope.Principal.Authorization.Epoch, Generation: scope.Generation, Expires: scope.Now.Add(30 * time.Minute).Unix()}
	if raw == "" {
		return scope, cur, nil
	}
	bad := func() (domain.UAScope, uaTaskCursor, error) {
		return scope, cur, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
	}
	if len(raw) > 2048 {
		return bad()
	}
	encoded, e := base64.RawURLEncoding.DecodeString(raw)
	if e != nil || len(encoded) < s.aead.NonceSize() {
		return bad()
	}
	payload, e := s.aead.Open(nil, encoded[:s.aead.NonceSize()], encoded[s.aead.NonceSize():], []byte("ua-task-cursor-v1"))
	if e != nil {
		return bad()
	}
	var old uaTaskCursor
	if e = json.Unmarshal(payload, &old); e != nil || old.Purpose != cur.Purpose || old.Fingerprint != cur.Fingerprint || old.Actor != cur.Actor || old.Epoch != cur.Epoch || old.Generation != cur.Generation || old.Expires <= scope.Now.Unix() || old.ID <= 0 {
		return bad()
	}
	return scope, old, nil
}
func (s *UATasks) seal(cur uaTaskCursor, id int64, date string) (*string, error) {
	if id == 0 {
		return nil, nil
	}
	cur.ID = id
	cur.Date = date
	b, e := json.Marshal(cur)
	if e != nil {
		return nil, e
	}
	nonce := make([]byte, s.aead.NonceSize())
	if _, e = io.ReadFull(rand.Reader, nonce); e != nil {
		return nil, e
	}
	raw := s.aead.Seal(nonce, nonce, b, []byte("ua-task-cursor-v1"))
	out := base64.RawURLEncoding.EncodeToString(raw)
	return &out, nil
}
func uaLimit(n int) (int, error) {
	if n == 0 {
		n = 25
	}
	if n < 1 || n > 100 {
		return 0, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	return n, nil
}
func (s *UATasks) List(ctx context.Context, q domain.UATaskQuery) (domain.UATaskPage, error) {
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil {
		return domain.UATaskPage{}, e
	}
	if q.Due == "" {
		q.Due = "all"
	}
	if q.View != "self" && q.View != "manager" || q.View == "self" && q.EmployeeID != nil || q.EmployeeID != nil && *q.EmployeeID <= 0 || q.Due != "all" && q.Due != "overdue" || q.Status != "" && q.Status != "assigned" && q.Status != "in_progress" && q.Status != "completed" && q.Status != "cancelled" {
		return domain.UATaskPage{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	raw := q.Cursor
	q.Cursor = ""
	q.AfterID = 0
	q.AfterDate = ""
	q.Generation = 0
	q.WellSearch, e = uaSearch(q.WellSearch)
	if e != nil {
		return domain.UATaskPage{}, e
	}
	scope, cur, e := s.pageScope(ctx, "tasks", uaTaskListFilter(q), raw)
	if e != nil {
		return domain.UATaskPage{}, e
	}
	q.AfterID = cur.ID
	q.AfterDate = cur.Date
	q.Generation = scope.Generation
	page, e := s.store.ListTasks(ctx, scope, q)
	if e != nil {
		return page, e
	}
	page.NextCursor, e = s.seal(cur, page.AfterID, page.AfterDate)
	return page, e
}
func (s *UATasks) History(ctx context.Context, id int64, q domain.UAPageQuery) (domain.UATaskHistoryPage, error) {
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil || id <= 0 {
		if e == nil {
			e = domain.UAErrorf(domain.Invalid, "invalid_request")
		}
		return domain.UATaskHistoryPage{}, e
	}
	scope, cur, e := s.pageScope(ctx, fmt.Sprint("history:", id), q.Limit, q.Cursor)
	if e != nil {
		return domain.UATaskHistoryPage{}, e
	}
	q.AfterID = cur.ID
	q.Generation = scope.Generation
	page, e := s.store.TaskHistory(ctx, scope, id, q)
	if e != nil {
		return page, e
	}
	page.NextCursor, e = s.seal(cur, page.AfterID, "")
	return page, e
}
func (s *UATasks) Employees(ctx context.Context, q domain.UAEmployeeQuery) (domain.UAEmployeePage, error) {
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil {
		return domain.UAEmployeePage{}, e
	}
	if q.Purpose != "assign" && q.Purpose != "work" && q.Purpose != "usage" {
		return domain.UAEmployeePage{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	q.Search, e = uaSearch(q.Search)
	if e != nil {
		return domain.UAEmployeePage{}, e
	}
	var filter any = struct {
		Purpose string
		Limit   int
	}{q.Purpose, q.Limit}
	if q.Search != "" {
		filter = struct {
			Purpose string
			Limit   int
			Search  string
		}{q.Purpose, q.Limit, q.Search}
	}
	scope, cur, e := s.pageScope(ctx, "employees", filter, q.Cursor)
	if e != nil {
		return domain.UAEmployeePage{}, e
	}
	q.AfterID = cur.ID
	q.Generation = scope.Generation
	page, e := s.store.ListUAEmployees(ctx, scope, q)
	if e != nil {
		return page, e
	}
	page.NextCursor, e = s.seal(cur, page.AfterID, "")
	return page, e
}

func uaSearch(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if !utf8.ValidString(s) || utf8.RuneCountInString(s) > 100 {
		return "", domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	for _, r := range raw {
		if unicode.IsControl(r) {
			return "", domain.UAErrorf(domain.Invalid, "invalid_request")
		}
	}
	return s, nil
}
func (s *UATasks) Wells(ctx context.Context, q domain.UATaskWellQuery) (domain.UATaskWellPage, error) {
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil {
		return domain.UATaskWellPage{}, e
	}
	q.Search, e = uaSearch(q.Search)
	if e != nil {
		return domain.UATaskWellPage{}, e
	}
	if q.Visibility != "personal" && q.Visibility != "managed" || q.Visibility == "personal" && q.AssigneeID != nil || q.Visibility == "managed" && (q.AssigneeID == nil || *q.AssigneeID <= 0) {
		return domain.UATaskWellPage{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	raw := q.Cursor
	q.Cursor = ""
	q.AfterID = 0
	q.Generation = 0
	scope, cur, e := s.pageScope(ctx, "task-wells", q, raw)
	if e != nil {
		return domain.UATaskWellPage{}, e
	}
	q.AfterID = cur.ID
	q.Generation = scope.Generation
	page, e := s.store.ListUATaskWells(ctx, scope, q)
	if e != nil {
		return page, e
	}
	page.NextCursor, e = s.seal(cur, page.AfterID, "")
	return page, e
}

// uaTaskListFilter сохраняет byte-compatible projection прежних no-filter cursors.
func uaTaskListFilter(q domain.UATaskQuery) any {
	old := struct {
		View       string
		EmployeeID *int64
		Status     string
		Due        string
		Limit      int
		Cursor     string
		AfterID    int64
		AfterDate  string
		Generation int64
	}{q.View, q.EmployeeID, q.Status, q.Due, q.Limit, q.Cursor, q.AfterID, q.AfterDate, q.Generation}
	if q.WellSearch == "" && q.NGDUID == nil {
		return old
	}
	return struct {
		Version    string
		Context    any
		WellSearch string
		NGDUID     *int64
	}{"ua-task-filters-v1", old, q.WellSearch, q.NGDUID}
}

// uaReferenceCursor не меняет encoding/валидацию прежних positive-task cursors.
type uaReferenceCursor struct {
	Context     uaTaskCursor
	ReferenceID *int64
}

func (s *UATasks) TaskNGDUs(ctx context.Context, q domain.UATaskNGDUQuery) (domain.UATaskNGDUPage, error) {
	var e error
	q.Limit, e = uaLimit(q.Limit)
	if e != nil {
		return domain.UATaskNGDUPage{}, e
	}
	q.Search, e = uaSearch(q.Search)
	if e != nil {
		return domain.UATaskNGDUPage{}, e
	}
	if q.View != "self" && q.View != "manager" || q.View == "self" && q.EmployeeID != nil || q.EmployeeID != nil && *q.EmployeeID <= 0 {
		return domain.UATaskNGDUPage{}, domain.UAErrorf(domain.Invalid, "invalid_request")
	}
	raw := q.Cursor
	q.Cursor = ""
	q.AfterID = nil
	q.Generation = 0
	scope, cur, e := s.pageScope(ctx, "task-ngdus", q, "")
	if e != nil {
		return domain.UATaskNGDUPage{}, e
	}
	if raw != "" {
		bad := func() (domain.UATaskNGDUPage, error) {
			return domain.UATaskNGDUPage{}, domain.UAErrorf(domain.Invalid, "cursor_restart_required")
		}
		if len(raw) > 2048 {
			return bad()
		}
		encoded, err := base64.RawURLEncoding.DecodeString(raw)
		if err != nil || len(encoded) < s.aead.NonceSize() {
			return bad()
		}
		payload, err := s.aead.Open(nil, encoded[:s.aead.NonceSize()], encoded[s.aead.NonceSize():], []byte("ua-task-reference-cursor-v1"))
		if err != nil {
			return bad()
		}
		var old uaReferenceCursor
		if json.Unmarshal(payload, &old) != nil || old.ReferenceID == nil || old.Context.Purpose != cur.Purpose || old.Context.Fingerprint != cur.Fingerprint || old.Context.Actor != cur.Actor || old.Context.Epoch != cur.Epoch || old.Context.Generation != cur.Generation || old.Context.Expires <= scope.Now.Unix() {
			return bad()
		}
		q.AfterID = old.ReferenceID
		cur = old.Context
	}
	q.Generation = scope.Generation
	page, e := s.store.ListUATaskNGDUs(ctx, scope, q)
	if e != nil {
		return page, e
	}
	if page.AfterID != nil {
		b, err := json.Marshal(uaReferenceCursor{cur, page.AfterID})
		if err != nil {
			return page, err
		}
		nonce := make([]byte, s.aead.NonceSize())
		if _, err = io.ReadFull(rand.Reader, nonce); err != nil {
			return page, err
		}
		sealed := base64.RawURLEncoding.EncodeToString(s.aead.Seal(nonce, nonce, b, []byte("ua-task-reference-cursor-v1")))
		page.NextCursor = &sealed
	}
	return page, nil
}
