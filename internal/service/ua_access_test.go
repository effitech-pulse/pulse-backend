package service

import (
	"context"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

func TestUASessionBarrier(t *testing.T) {
	s := &UAAccess{authMode: "local"}
	for _, mechanism := range []string{"legacy", "system", "shared"} {
		p := domain.TrustedLegacyPrincipal("test")
		p.Mechanism = mechanism
		if _, e := s.readScope(domain.WithRBACMode(domain.WithPrincipal(context.Background(), p), domain.RBACEnforce)); e == nil {
			t.Fatal(mechanism)
		}
	}
}
func TestUAPolicyValidation(t *testing.T) {
	if e := (domain.UAPolicy{Approved: true, Version: "v1", ContactText: "TODO"}).Validate(); e == nil {
		t.Fatal("fake policy accepted")
	}
	a := domain.AuthorizationSnapshot{Active: true, Permissions: domain.BuiltinAccessPermissions("admin")}
	if a.Require(domain.UATasksSelf) == nil {
		t.Fatal("builtin UA autogrant")
	}
	a.Permissions = []domain.Permission{domain.UATasksEmployeeManage}
	if a.Require(domain.UATasksEmployeeManage) == nil {
		t.Fatal("missing prerequisite")
	}
}
