package service

import (
	"context"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaFeedbackCaptureStore struct {
	UAUsageStore
	calls int
	input domain.UAFeedbackInput
}

func (f *uaFeedbackCaptureStore) SubmitUAFeedback(_ context.Context, _ domain.UAScope, in domain.UAFeedbackInput) (domain.UAFeedbackReceipt, error) {
	f.calls++
	f.input = in
	return domain.UAFeedbackReceipt{FeedbackID: 1}, nil
}
func TestUAFeedbackServiceExplicitContactAndBoundary(t *testing.T) {
	s, _, ctx := uaProductServiceFixture(t)
	f := &uaFeedbackCaptureStore{}
	s.store = f
	contact := "login-is-not-contact"
	in := domain.UAFeedbackInput{RequestID: "6e201904-7599-4b1c-a9a1-000000000001", Category: "missing", Feature: "wells", Description: " Полезное предложение ", ContactText: &contact}
	if _, e := s.SubmitFeedback(ctx, in); e != nil || f.calls != 1 || f.input.ContactText != nil || f.input.Description != "Полезное предложение" {
		t.Fatal("contact auto retained", e)
	}
	in.AllowContact = true
	in.ContactText = nil
	if _, e := s.SubmitFeedback(ctx, in); e == nil || f.calls != 1 {
		t.Fatal("missing explicit contact")
	}
	in.ContactText = &contact
	in.Description = strings.Repeat("я", 501)
	if _, e := s.SubmitFeedback(ctx, in); e == nil {
		t.Fatal("description501")
	}
	in.Description = "Текст"
	in.Feature = "task_id"
	if _, e := s.SubmitFeedback(ctx, in); e == nil {
		t.Fatal("arbitrary context")
	}
}
