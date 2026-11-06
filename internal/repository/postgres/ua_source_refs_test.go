package postgres

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"testing"
)

func TestUASourceAttributionDoesNotInferPersonal(t *testing.T) {
	id := int64(7)
	auth := domain.AuthorizationSnapshot{AccountID: id, Active: true}
	person := domain.Principal{AccountID: &id, Authenticated: true, Mechanism: "session", Authorization: &auth}
	for _, v := range []struct {
		name     string
		ctx      context.Context
		kind     string
		personal bool
	}{
		{"personal enforce", domain.WithRBACMode(domain.WithPrincipal(context.Background(), person), domain.RBACEnforce), "personal", true},
		{"compat session", domain.WithRBACMode(domain.WithPrincipal(context.Background(), person), domain.RBACCompat), "shared", false},
		{"trusted compat enforce", domain.WithRBACMode(domain.WithPrincipal(context.Background(), domain.TrustedCompatibilityPrincipal(person)), domain.RBACEnforce), "shared", false},
		{"shared", domain.WithPrincipal(context.Background(), domain.Principal{Authenticated: true, Mechanism: "shared"}), "shared", false},
		{"worker", domain.WithSystemPrincipal(context.Background()), "system", false},
		{"unknown", context.Background(), "unknown", false},
	} {
		t.Run(v.name, func(t *testing.T) {
			kind, actor, at := uaSourceAttribution(v.ctx)
			if kind != v.kind || (actor != nil) != v.personal || at.IsZero() {
				t.Fatal(kind, actor, at)
			}
		})
	}
}
