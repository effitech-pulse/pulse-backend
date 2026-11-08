package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaTaskCaptureStore struct {
	UATaskStore
	input domain.UATaskCreate
	scope domain.UAScope
	calls int
}

func (s *uaTaskCaptureStore) CreateTask(_ context.Context, scope domain.UAScope, in domain.UATaskCreate) (domain.UATaskCommandResult, error) {
	s.calls++
	s.input = in
	s.scope = scope
	return domain.UATaskCommandResult{}, nil
}
func TestUATaskServiceBoundary(t *testing.T) {
	store := &uaTaskCaptureStore{}
	now := time.Date(2026, 11, 4, 12, 0, 0, 0, time.UTC)
	s, e := NewUATasks(store, UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Отдел поддержки организации", NoticeText: "Данные заданий", EmployeeRecipients: []string{"Уполномоченный руководитель"}}, Now: func() time.Time { return now }})
	if e != nil {
		t.Fatal(e)
	}
	id := int64(7)
	ctx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{Authenticated: true, Mechanism: "session", AccountID: &id, Authorization: &domain.AuthorizationSnapshot{AccountID: id, Active: true, Epoch: 1}}), domain.RBACEnforce)
	in := domain.UATaskCreate{RequestID: "4c34e78d-d218-4bc6-aa05-94e171bddc99", Visibility: "personal", Title: "  Дело  ", Description: " текст ", DueDate: "2026-11-05"}
	if _, e = s.Create(ctx, in); e != nil || store.calls != 1 || store.input.Title != "Дело" || store.input.Description != "текст" || !store.scope.Now.Equal(now) {
		t.Fatal(store, e)
	}
	in.AssigneeID = &id
	if _, e = s.Create(ctx, in); e == nil || store.calls != 1 {
		t.Fatal("personal assignee accepted")
	}
	in.AssigneeID = nil
	in.Title = strings.Repeat("я", 161)
	if _, e = s.Create(ctx, in); e == nil {
		t.Fatal("long Unicode title")
	}
}

func TestUATaskSearchBoundaries(t *testing.T) {
	for _, valid := range []string{"", "  имя  ", "%_\\", strings.Repeat("я", 100)} {
		if _, e := uaSearch(valid); e != nil {
			t.Fatal(valid, e)
		}
	}
	for _, bad := range []string{strings.Repeat("я", 101), "a\nb", "\tname", string([]byte{0xff})} {
		if _, e := uaSearch(bad); e == nil {
			t.Fatal("invalid search accepted", bad)
		}
	}
}

type uaBoardCursorStore struct{ UATaskStore }

func (*uaBoardCursorStore) UAAccessState(context.Context, domain.UAScope) (domain.UAAccessState, error) {
	return domain.UAAccessState{Activation: domain.UAActivation{Generation: 3}}, nil
}
func TestUATaskBoardOldCursorFingerprint(t *testing.T) {
	old := `{"View":"self","EmployeeID":null,"Status":"","Due":"all","Limit":25,"Cursor":"","AfterID":0,"AfterDate":"","Generation":0}`
	raw, e := json.Marshal(uaTaskListFilter(domain.UATaskQuery{View: "self", Due: "all", Limit: 25}))
	if e != nil || string(raw) != old {
		t.Fatalf("legacy fingerprint changed: %s %v", raw, e)
	}
	now := time.Date(2026, 11, 8, 12, 0, 0, 0, time.UTC)
	s, e := NewUATasks(&uaBoardCursorStore{}, UAOptions{AuthMode: "local", Now: func() time.Time { return now }, CursorKey: bytes.Repeat([]byte{1}, 32), Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Поддержка", NoticeText: "Работа", EmployeeRecipients: []string{"Руководитель"}}})
	if e != nil {
		t.Fatal(e)
	}
	id := int64(7)
	ctx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{Authenticated: true, Mechanism: "session", AccountID: &id, Authorization: &domain.AuthorizationSnapshot{AccountID: id, Active: true, Epoch: 1}}), domain.RBACEnforce)
	hash := sha256.Sum256([]byte(old))
	cur := uaTaskCursor{Purpose: "tasks", Fingerprint: hex.EncodeToString(hash[:]), Actor: 7, Epoch: 1, Generation: 3, Expires: now.Add(time.Minute).Unix()}
	token, e := s.seal(cur, 9, "2026-11-20")
	if e != nil {
		t.Fatal(e)
	}
	_, decoded, e := s.pageScope(ctx, "tasks", uaTaskListFilter(domain.UATaskQuery{View: "self", Due: "all", Limit: 25}), *token)
	if e != nil || decoded.ID != 9 {
		t.Fatal(decoded, e)
	}
	zero := int64(0)
	if _, _, e = s.pageScope(ctx, "tasks", uaTaskListFilter(domain.UATaskQuery{View: "self", Due: "all", Limit: 25, NGDUID: &zero}), *token); e == nil {
		t.Fatal("changed filter accepted old cursor")
	}
}
