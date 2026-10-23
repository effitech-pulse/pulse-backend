package service

import (
	"context"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestAnalyticsPolicyUsesServerPrincipalAndNamespace(t *testing.T) {
	id := int64(7)
	for _, tc := range []struct {
		name      string
		p         *domain.Principal
		legacy    bool
		enabled   bool
		namespace string
		allowed   bool
		wantError bool
	}{
		{name: "anonymous", enabled: true, wantError: true},
		{name: "admin", p: &domain.Principal{AccountID: &id, Authenticated: true, Role: "admin", Mechanism: "session"}, enabled: true, namespace: "account", allowed: true},
		{name: "technologist", p: &domain.Principal{AccountID: &id, Authenticated: true, Role: "technologist", Mechanism: "session"}, enabled: true, namespace: "account", allowed: true},
		{name: "viewer", p: &domain.Principal{AccountID: &id, Authenticated: true, Role: "viewer", Mechanism: "session"}, enabled: true, namespace: "account"},
		{name: "disabled", p: &domain.Principal{AccountID: &id, Authenticated: true, Role: "admin", Mechanism: "session"}, namespace: "account"},
		{name: "legacy", p: &domain.Principal{Role: "admin", Mechanism: "legacy"}, legacy: true, enabled: true, namespace: "legacy_workspace", allowed: true},
		{name: "legacy cannot enter local", p: &domain.Principal{Role: "admin", Mechanism: "legacy"}, enabled: true, wantError: true},
		{name: "local cannot enter legacy", p: &domain.Principal{AccountID: &id, Authenticated: true, Role: "admin", Mechanism: "session"}, legacy: true, enabled: true, wantError: true},
		{name: "worker cannot enter local", p: &domain.Principal{AccountID: &id, Authenticated: true, Role: "admin", Mechanism: "worker"}, enabled: true, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			if tc.p != nil {
				ctx = domain.WithPrincipal(ctx, *tc.p)
			}
			a, e := (AnalyticsPolicy{Enabled: tc.enabled, Legacy: tc.legacy}).Resolve(ctx)
			if (e != nil) != tc.wantError {
				t.Fatalf("error %v", e)
			}
			if e != nil {
				return
			}
			if a.Namespace != tc.namespace || a.Enabled != tc.allowed || a.CanRead != tc.allowed || a.CanQuery != tc.allowed || a.CanPreview != tc.allowed || a.CanCreate != tc.allowed || a.CanEdit != tc.allowed || a.CanDelete != tc.allowed || a.ScopeRevision == "" {
				t.Fatalf("access %+v", a)
			}
			if a.Namespace == "account" && (a.OwnerAccountID == nil || *a.OwnerAccountID != 7) {
				t.Fatal("owner not from server")
			}
			if a.Namespace == "legacy_workspace" && a.OwnerAccountID != nil {
				t.Fatal("fake legacy owner")
			}
		})
	}
}
func TestAnalyticsPolicyPreservesNilAndEmptyScope(t *testing.T) {
	id := int64(1)
	p := domain.Principal{AccountID: &id, Authenticated: true, Role: "technologist", Mechanism: "session"}
	ctx := domain.WithPrincipal(context.Background(), p)
	a, e := (AnalyticsPolicy{Enabled: true}).Resolve(ctx)
	if e != nil {
		t.Fatal(e)
	}
	empty := []int64{}
	p.Scope.NGDUs = &empty
	b, e := (AnalyticsPolicy{Enabled: true}).Resolve(domain.WithPrincipal(context.Background(), p))
	if e != nil {
		t.Fatal(e)
	}
	if a.Scope.NGDUs != nil || b.Scope.NGDUs == nil || len(*b.Scope.NGDUs) != 0 || a.ScopeRevision == b.ScopeRevision {
		t.Fatal("nil/empty scope collapsed")
	}
}
