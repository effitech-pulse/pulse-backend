package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
)

// TestStandSeedOperatorCaptureVerify uses fast test-only initial catalog state;
// current authority, original fund capture, resume and RO observer are real APIs.
func TestStandSeedOperatorCaptureVerify(t *testing.T) {
	pool := testDB(t)
	ctx := context.Background()
	r := postgres.New(pool)
	plan := standDomainFixturePlan(t)
	if e := r.RegisterStandSeedManifest(ctx, standSeedTarget, plan); e != nil {
		t.Fatal(e)
	}
	access, e := service.NewAccess(r, true)
	if e != nil {
		t.Fatal(e)
	}
	access = access.WithRBACMode(domain.RBACEnforce)
	password := "trusted-only-operator-fixture-password"
	account, e := access.Bootstrap(ctx, domain.AccountInput{Login: "operator.capture", Name: "Synthetic operator", Scope: domain.AccessScope{Funds: []string{"operational", "presentation"}}, Password: &password})
	if e != nil {
		t.Fatal(e)
	}
	for _, permission := range domain.PermissionCatalog() {
		if _, e = pool.Exec(ctx, `INSERT INTO auth_role_permission SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, account.ID, string(permission.Key)); e != nil {
			t.Fatal(e)
		}
	}
	_, token, e := access.Login(ctx, account.Login, password, "fixture")
	if e != nil {
		t.Fatal(e)
	}
	defer access.Logout(ctx, token)
	actor, e := access.Identify(ctx, token)
	if e != nil {
		t.Fatal(e)
	}
	ctx = domain.WithRBACMode(domain.WithPrincipal(ctx, actor), domain.RBACEnforce)
	if e = r.StandSeedFreshOperatorContext(ctx); e != nil {
		t.Fatal(e)
	}
	if e = r.ValidateStandRetainedActors(ctx, []int64{account.ID}); e != nil {
		t.Fatal(e)
	}
	if e = r.ValidateStandRetainedActors(ctx, []int64{account.ID + 1}); e == nil {
		t.Fatal("missing retained actor accepted")
	}
	standDomainCatalogSetup(t, pool, plan)
	if _, e = pool.Exec(ctx, `INSERT INTO well(well_number,unitek_id,armits_id,ngdu,department,fund_type,active) SELECT 'OLD-'||i,-910000-i,-910000-i,0,0,'presentation',true FROM generate_series(0,99) i`); e != nil {
		t.Fatal(e)
	}
	all, e := r.Wells(ctx, false)
	if e != nil {
		t.Fatal(e)
	}
	old := []domain.Well{}
	for _, w := range all {
		if w.UnitekID != nil && *w.UnitekID >= -910099 && *w.UnitekID <= -910000 {
			old = append(old, w)
		}
	}
	if _, e = r.CaptureFund(ctx, standSeedCaptureInput(t, ctx, r, "dev100-v1", old)); e != nil {
		t.Fatal(e)
	}
	if e = r.CaptureStandSeedFunds(ctx, standSeedTarget, plan, []int64{account.ID}); e != nil {
		t.Fatal(e)
	}
	if e = r.VerifyStandSeedPhase(ctx, standSeedTarget, plan, "catalog"); e != nil {
		t.Fatal(e)
	}
	if e = r.CaptureStandSeedFunds(ctx, standSeedTarget, plan, []int64{account.ID}); e != nil {
		t.Fatal("capture resume", e)
	}
	if e = r.CaptureStandSeedFunds(ctx, standSeedTarget, plan, []int64{account.ID, account.ID + 1}); e == nil {
		t.Fatal("saved context identity rewritten")
	}
	var cohortCount, contexts int
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM app_cohort`).Scan(&cohortCount)
	_ = pool.QueryRow(ctx, `SELECT count(*) FROM stand_seed_context_binding`).Scan(&contexts)
	if cohortCount != 3 || contexts != 1 {
		t.Fatal(cohortCount, contexts)
	}
	observed, e := r.ObserveStandSeedDatabase(ctx, "stand-fleet-v1")
	if e != nil {
		t.Fatal(e)
	}
	active, _, e := r.CohortMembers(ctx, "stand-fleet-v1")
	if e != nil || observed.CohortSHA256 != active.ManifestSHA256 || observed.SchemaVersion != migrations.CurrentVersion || observed.DatabaseIdentity == "" {
		t.Fatal(observed, e)
	}
	raw, _ := json.Marshal([]struct {
		ID     string `json:"id"`
		SHA256 string `json:"sha256"`
	}{})
	sum := sha256.Sum256(raw)
	if observed.SourceProfilesSHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("source canonical identity mismatch")
	}
	if e = r.VerifyStandSeedPhase(ctx, standSeedTarget, plan, "people"); e == nil {
		t.Fatal("catalog mistaken for people completion")
	}
	if _, e = pool.Exec(ctx, `DELETE FROM auth_role_permission WHERE role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1) AND permission_key IN('users.read','wells.create')`, account.ID); e != nil {
		t.Fatal(e)
	}
	if e = r.StandSeedFreshOperatorContext(ctx); e == nil {
		t.Fatal("revoked operator accepted")
	}
	if e = r.CaptureStandSeedFunds(ctx, standSeedTarget, plan, []int64{account.ID}); e == nil {
		t.Fatal("completed capture bypassed revoked authority")
	}
	if e = r.VerifyStandSeedPhase(ctx, standSeedTarget, plan, "catalog"); e == nil {
		t.Fatal("verification bypassed revoked authority")
	}
}
