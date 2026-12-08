package bootstrap

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// This uses the real production catalog-admission helper with actual owner/app
// LOGIN roles. It stops after manifest admission; no1000 catalog writes occur.
func TestStandSeedCatalogAdmissionActualApplicationRole(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("isolated domain-test DSN required")
	}
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil || cfg.ConnConfig.Database != "pulse_standseed_domain_test" || cfg.ConnConfig.Host != "127.0.0.1" || cfg.ConnConfig.Port != 56796 {
		// CI exports TEST_DATABASE_URL for the shared integration database; this
		// test only ever runs against its own dedicated database.
		t.Skip("exact own domain test database required")
	}
	ctx := context.Background()
	admin, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(admin.Close)
	var occupied bool
	if e = admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname IN('dev_stand','stand_seed_ingress','stand_seed_dataset','dev_ingress','dev_dataset'))`).Scan(&occupied); e != nil || occupied {
		t.Fatal("fresh fixture schemas required", e)
	}
	if _, e = admin.Exec(ctx, `CREATE SCHEMA dev_stand`); e != nil {
		t.Fatal(e)
	}
	cfg = cfg.Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	cfg.MaxConns = 3
	pool, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	role := "catalog_app_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	maint := role + "_maint"
	t.Cleanup(func() {
		pool.Close()
		if _, e := admin.Exec(context.Background(), `DROP SCHEMA IF EXISTS stand_seed_dataset CASCADE;DROP SCHEMA IF EXISTS stand_seed_ingress CASCADE;DROP SCHEMA IF EXISTS dev_dataset CASCADE;DROP SCHEMA IF EXISTS dev_ingress CASCADE;DROP SCHEMA dev_stand CASCADE`); e != nil {
			t.Error("fixture schema cleanup", e)
		}
		for _, r := range []string{role, maint} {
			if _, e := admin.Exec(context.Background(), `DROP ROLE `+pgx.Identifier{r}.Sanitize()); e != nil {
				t.Error("fixture role cleanup", e)
			}
		}
	})
	if e = migrations.Apply(ctx, pool); e != nil {
		t.Fatal(e)
	}
	secret := "catalog-admission-fixture-password"
	var ddl string
	if e = pool.QueryRow(ctx, `SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT PASSWORD %L',$1::text,$2::text)`, role, secret).Scan(&ddl); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, ddl+`;CREATE ROLE `+pgx.Identifier{maint}.Sanitize()+` NOLOGIN`); e != nil {
		t.Fatal(e)
	}
	rows, e := pool.Query(ctx, `SELECT relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='dev_stand' AND c.relkind='r' AND c.relname NOT LIKE 'stand_seed_%'`)
	if e != nil {
		t.Fatal(e)
	}
	var tables []string
	for rows.Next() {
		var name string
		if e = rows.Scan(&name); e != nil {
			t.Fatal(e)
		}
		tables = append(tables, name)
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		t.Fatal(e)
	}
	for _, table := range tables {
		if _, e = pool.Exec(ctx, `GRANT SELECT,INSERT,UPDATE,DELETE ON `+pgx.Identifier{"dev_stand", table}.Sanitize()+` TO `+pgx.Identifier{role}.Sanitize()); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = pool.Exec(ctx, `GRANT USAGE ON SCHEMA dev_stand TO `+pgx.Identifier{role}.Sanitize()+`;GRANT USAGE ON ALL SEQUENCES IN SCHEMA dev_stand TO `+pgx.Identifier{role}.Sanitize()+`;GRANT EXECUTE ON FUNCTION dev_stand.ua_maintenance_authority() TO `+pgx.Identifier{maint}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	owner := postgres.New(pool).WithExecutionProfile("local", "cohort")
	ownerAccess, e := service.NewAccess(owner, true)
	if e != nil {
		t.Fatal(e)
	}
	account, e := ownerAccess.Bootstrap(ctx, domain.AccountInput{Login: "catalog.operator", Name: "Synthetic fixture operator", Password: &secret, Scope: domain.AccessScope{Funds: []string{"operational", "presentation"}}})
	if e != nil {
		t.Fatal(e)
	}
	for _, permission := range domain.PermissionCatalog() {
		if _, e = pool.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, account.ID, permission.Key); e != nil {
			t.Fatal(e)
		}
	}
	appCfg := cfg.Copy()
	appCfg.ConnConfig.User = role
	appCfg.ConnConfig.Password = secret
	appPool, e := pgxpool.NewWithConfig(ctx, appCfg)
	if e != nil {
		t.Fatal(e)
	}
	defer appPool.Close()
	app := postgres.New(appPool).WithExecutionProfile("local", "cohort")
	access, e := service.NewAccess(app, true)
	if e != nil {
		t.Fatal(e)
	}
	access = access.WithRBACMode(domain.RBACEnforce)
	_, token, e := access.Login(ctx, account.Login, secret, "catalog-admission")
	if e != nil {
		t.Fatal(e)
	}
	defer access.Logout(ctx, token)
	principal, e := access.Identify(ctx, token)
	if e != nil {
		t.Fatal(e)
	}
	digest := sha256.Sum256([]byte(token))
	actor := domain.WithUASessionDigest(domain.WithRBACMode(domain.WithPrincipal(ctx, principal), domain.RBACEnforce), hex.EncodeToString(digest[:]))
	p := standBootstrapPlan(t)
	target := uuid.NewString()
	profile := postgres.StandSeedApplicationProfile{Schema: "dev_stand", AppRole: role, MaintenanceRole: maint, PolicyVersion: "catalog-admission-fixture", TargetID: target, PlanSHA256: p.Fingerprint, RecipeSHA256: strings.Repeat("a", 64)}
	if e = pool.QueryRow(ctx, `SELECT current_database(),session_user::text,(SELECT generation FROM ua_activation WHERE id)`).Scan(&profile.Database, &profile.OwnerRole, &profile.ActivationGeneration); e != nil {
		t.Fatal(e)
	}
	if _, e = pool.Exec(ctx, `UPDATE ua_activation SET policy_approved=true,restore_ready=true,policy_version=$1 WHERE id`, profile.PolicyVersion); e != nil {
		t.Fatal(e)
	}
	var pgError *pgconn.PgError
	e = app.ValidateStandRetainedActors(actor, []int64{account.ID})
	if !errors.As(e, &pgError) || pgError.Code != "42501" {
		t.Fatal("initial app new-table access must be denied", e)
	}
	s := &StandSeedOperator{repository: app, access: access, token: token, options: StandSeedOperatorOptions{TargetID: target}, evidence: StandSeedExternalEvidence{RetainedActorIDs: []int64{account.ID}}}
	admitted := 0
	admission := func() error {
		return app.WithDevSeedLock(ctx, func() error {
			fresh, e := s.actor(ctx)
			if e != nil {
				return e
			}
			return s.admitStandSeedCatalog(fresh, p, func(current context.Context) error {
				admitted++
				return owner.ProvisionStandSeedApplication(current, app, profile)
			})
		})
	}
	if e = admission(); e != nil {
		t.Fatal("real production catalog admission before first app journal access", e)
	}
	if admitted != 1 {
		t.Fatal("owner provision not called")
	}
	if e = admission(); e != nil {
		t.Fatal("same identity resume", e)
	}
	var manifests, objects int
	if e = pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM stand_seed_manifest WHERE target_id=$1),(SELECT count(*) FROM stand_seed_object WHERE target_id=$1)`, target).Scan(&manifests, &objects); e != nil || manifests != 1 || objects != 0 {
		t.Fatal("bounded admission must stop after one actual manifest", e, manifests, objects)
	}
	if _, e = pool.Exec(ctx, `DELETE FROM auth_session WHERE token_hash=$1`, hex.EncodeToString(digest[:])); e != nil {
		t.Fatal(e)
	}
	before := admitted
	if e = admission(); e == nil || admitted != before {
		t.Fatal("revoked session reached owner provision", e)
	}
}
