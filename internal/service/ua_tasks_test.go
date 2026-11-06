package service

import (
	"context"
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
