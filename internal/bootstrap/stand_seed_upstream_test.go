package bootstrap

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

func standUpstreamTestPlan(t *testing.T) domain.StandSeedPlan {
	t.Helper()
	raw, e := os.ReadFile("../../configs/stand-seed-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var c domain.StandSeedConfig
	if e = json.Unmarshal(raw, &c); e != nil {
		t.Fatal(e)
	}
	p, e := service.PlanStandSeed(c)
	if e != nil {
		t.Fatal(e)
	}
	return p
}
func standUpstreamTestActor() context.Context {
	id := int64(90)
	keys := []domain.Permission{}
	for _, p := range domain.PermissionCatalog() {
		keys = append(keys, p.Key)
	}
	a := domain.AuthorizationSnapshot{AccountID: id, Active: true, Epoch: 1, Permissions: keys, Organization: &domain.OrganizationScope{Kind: "organization"}, LegacyScope: domain.AccessScope{Funds: []string{"operational", "presentation"}}}
	return domain.WithRBACMode(domain.WithPrincipal(domain.WithUASessionDigest(context.Background(), strings.Repeat("f", 64)), domain.Principal{AccountID: &id, Authorization: &a, Authenticated: true, Mechanism: "session"}), domain.RBACEnforce)
}
func TestStandUpstreamFactoryRequiresActualPersonalContext(t *testing.T) {
	plan := standUpstreamTestPlan(t)
	opts := StandSeedUpstreamOptions{HandoffDirectory: t.TempDir(), DataEndpointURI: "postgres://127.0.0.1:56796/pulse_standseed_test?sslmode=disable", RecipeSHA256: strings.Repeat("a", 64)}
	if e := os.Chmod(opts.HandoffDirectory, 0700); e != nil {
		t.Fatal(e)
	}
	store := postgres.New(nil)
	for _, ctx := range []context.Context{context.Background(), domain.WithSystemPrincipal(context.Background()), domain.WithRBACMode(context.Background(), domain.RBACEnforce)} {
		if _, e := NewStandSeedUpstream(ctx, store, nil, "00000000-0000-4000-8000-000000000001", plan, opts); e == nil {
			t.Fatal("non-personal context accepted")
		}
	}
	if _, err := NewStandSeedUpstream(standUpstreamTestActor(), store, standTestPublisher{store: postgres.New(nil)}, "00000000-0000-4000-8000-000000000001", plan, opts); err == nil {
		t.Fatal("publisher for a different app accepted")
	}
	if _, e := NewStandSeedUpstream(standUpstreamTestActor(), store, standTestPublisher{store: store}, "00000000-0000-4000-8000-000000000001", plan, opts); e != nil {
		t.Fatal(e)
	}
}
func TestStandUpstreamPrivateBundleRejectsReplacementAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	if e := os.Chmod(dir, 0700); e != nil {
		t.Fatal(e)
	}
	b := domain.StandSeedBinding{TargetID: "00000000-0000-4000-8000-000000000001", RecipeSHA256: strings.Repeat("a", 64), PlanSHA256: strings.Repeat("b", 64)}
	opts := StandSeedUpstreamOptions{HandoffDirectory: dir, DataEndpointURI: "postgres://127.0.0.1:56796/pulse_standseed_test?sslmode=disable", RecipeSHA256: b.RecipeSHA256}
	first, e := standUpstreamBundle(opts, b)
	if e != nil {
		t.Fatal(e)
	}
	second, e := standUpstreamBundle(opts, b)
	if e != nil || first.Reader != second.Reader || first.Writer != second.Writer {
		t.Fatal("retry rotated private credential", e)
	}
	for _, name := range []string{"reader.dsn", "writer.dsn", "pending.json"} {
		info, e := os.Lstat(filepath.Join(dir, name))
		if e != nil || info.Mode().Perm() != 0600 {
			t.Fatal(name, e)
		}
		raw, _ := os.ReadFile(filepath.Join(dir, name))
		if strings.Contains(string(raw), "do-not-export") || strings.Contains(string(raw), "admin:") {
			t.Fatal("admin credential leaked")
		}
	}
	b.PlanSHA256 = strings.Repeat("c", 64)
	if _, e = standUpstreamBundle(opts, b); e == nil {
		t.Fatal("different binding reused existing credentials")
	}
	if e = os.Remove(filepath.Join(dir, "reader.dsn")); e != nil {
		t.Fatal(e)
	}
	if e = os.Symlink(filepath.Join(dir, "writer.dsn"), filepath.Join(dir, "reader.dsn")); e != nil {
		t.Fatal(e)
	}
	if _, e = standUpstreamBundle(opts, first.Binding); e == nil {
		t.Fatal("symlink credential accepted")
	}
}

type standTestPublisher struct{ store *postgres.Repository }

func (standTestPublisher) PublishStandSeedUpstreamCredentials(context.Context, domain.StandSeedBinding, postgres.StandSeedCredential, postgres.StandSeedCredential) error {
	return nil
}
func TestStandUpstreamEndpointRejectsCredentialsAndOverrides(t *testing.T) {
	for _, raw := range []string{"postgres://user:secret@localhost:5432/db?sslmode=disable", "postgres://localhost:5432/db?sslmode=disable&host=elsewhere", "postgres://localhost:5432/db?sslmode=disable&options=x", "postgres://localhost:5432/db?sslmode=disable&sslmode=require"} {
		if _, e := standUpstreamEndpoint(raw); e == nil {
			t.Fatalf("unsafe endpoint accepted: %s", raw)
		}
	}
}

func (p standTestPublisher) standSeedPublisherFor(app *postgres.Repository, target, plan, recipe string) bool {
	return p.store == app
}

func TestStandUpstreamFactoryRejectsPartialCatalogAuthority(t *testing.T) {
	ctx := standUpstreamTestActor()
	p, _ := domain.CurrentPrincipal(ctx)
	a := *p.Authorization
	a.Permissions = []domain.Permission{"integrations.create", "integrations.update", "integrations.status", "integrations.collect", "integrations.read", "telemetry.import", "telemetry.read", "wells.read"}
	p.Authorization = &a
	ctx = domain.WithPrincipal(ctx, p)
	if requireStandUpstreamActor(ctx) == nil {
		t.Fatal("eight-permission collector admitted as canonical operator")
	}
}
