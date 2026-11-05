package service

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

type uaProductTestStore struct {
	UAUsageStore
	family domain.UAProductFamily
	calls  int
}

func (f *uaProductTestStore) ReadUAProductFamily(_ context.Context, _ domain.UAScope, at time.Time) (domain.UAProductFamily, error) {
	f.calls++
	if at != f.family.AsOf {
		return domain.UAProductFamily{}, errors.New("not UTC midnight")
	}
	return f.family, nil
}
func uaProductServiceFixture(t *testing.T) (*UAUsage, *uaProductTestStore, context.Context) {
	t.Helper()
	at := time.Date(2026, 11, 4, 0, 0, 0, 0, time.UTC)
	f := &uaProductTestStore{}
	f.family.AsOf = at
	f.family.SubjectCount = 5
	for w, days := range []int{7, 28, 90} {
		window := &f.family.Windows[w]
		window.Days = days
		window.Coverage.Complete = true
		window.Eligible.Raw = domain.UAProductRawCell{Count: 5, Contributors: domain.UAContributorBitset{31, 0}}
		for i, feature := range domain.UAFeatures() {
			v := &window.Features[i]
			v.Feature = feature
			v.Availability = "available"
			v.Coverage.Complete = true
			v.Eligible.Raw = window.Eligible.Raw
		}
	}
	s, e := NewUAUsage(f, UAOptions{AuthMode: "local", Policy: domain.UAPolicy{Approved: true, Version: "p1", Purpose: "Работа", ContactText: "Поддержка", NoticeText: "Работа Pulse", EmployeeRecipients: []string{"Руководитель"}}, Now: func() time.Time { return at.Add(12 * time.Hour) }})
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	ctx := domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.Principal{Authenticated: true, Mechanism: "session", AccountID: &id, Authorization: &domain.AuthorizationSnapshot{AccountID: id, Active: true, Epoch: 1}}), domain.RBACEnforce)
	return s, f, ctx
}
func TestUAProductServiceMasksWholeFamilyAndWire(t *testing.T) {
	s, _, ctx := uaProductServiceFixture(t)
	a, e := s.Product(ctx, 28)
	if e != nil {
		t.Fatal(e)
	}
	for _, days := range []int{7, 90} {
		if _, e = s.Product(ctx, days); e != nil {
			t.Fatal(e)
		}
	}
	b, e := s.Product(ctx, 0)
	if e != nil {
		t.Fatal(e)
	}
	raw, _ := json.Marshal(a)
	again, _ := json.Marshal(b)
	if string(raw) != string(again) {
		t.Fatal("read order changed28")
	}
	if len(a.Features) != 8 || a.Features[0].State != "low_use" || a.Features[0].Outcomes != nil || a.Features[0].UseCount.Value != nil {
		t.Fatal("hidden zero leaked")
	}
	for _, key := range []string{"Raw", "Contributors", "SubjectCount", "TimeBands", "Ready", "subject_id", "actor_id", "intent_id"} {
		if strings.Contains(string(raw), `"`+key+`"`) {
			t.Fatal("private field leaked", key)
		}
	}
}
func TestUAProductServiceRejectsMalformedBeforeWire(t *testing.T) {
	s, f, ctx := uaProductServiceFixture(t)
	f.family.SubjectCount = 101
	_, e := s.Product(ctx, 28)
	var ue *domain.UAError
	if !errors.As(e, &ue) || ue.Kind != domain.Unavailable {
		t.Fatal("malformed family not503", e)
	}
	if _, e = s.Product(ctx, 8); e == nil {
		t.Fatal("arbitrary window")
	}
}
