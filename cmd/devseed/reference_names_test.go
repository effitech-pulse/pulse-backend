package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

func TestReferenceNamesMaintenanceRetainsKeysAndReceipts(t *testing.T) {
	dsn := os.Getenv("DEV_REFERENCE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("dedicated reference maintenance test database required")
	}
	ctx := context.Background()
	admin, e := pgxpool.New(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	defer admin.Close()
	if _, e = admin.Exec(ctx, "CREATE SCHEMA dev_stand"); e != nil {
		t.Fatal(e)
	}
	defer admin.Exec(ctx, "DROP SCHEMA IF EXISTS dev_dataset CASCADE;DROP SCHEMA IF EXISTS dev_ingress CASCADE;DROP SCHEMA dev_stand CASCADE")
	cfg, e := pgxpool.ParseConfig(dsn)
	if e != nil {
		t.Fatal(e)
	}
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	p, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer p.Close()
	if e = migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	plan, e := service.PlanDevSeed(domain.DefaultDevSeedOptions())
	if e != nil {
		t.Fatal(e)
	}
	target := uuid.NewString()
	raw, _ := json.Marshal(plan)
	if _, e = p.Exec(ctx, `INSERT INTO dev_seed_manifest(dataset_version,target_id,recipe_version,fingerprint,options,state)VALUES('dev100-v1',$1,'dev-manual-v2',$2,$3,'ready')`, target, plan.Fingerprint, raw); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO app_cohort(version,manifest_sha256)VALUES('dev100-v1',$1)`, plan.CohortHash); e != nil {
		t.Fatal(e)
	}
	for _, id := range []int{9101, 9102} {
		if _, e = p.Exec(ctx, `INSERT INTO ngdu VALUES($1,$2)`, id, "ДЕМО НГДУ "+strconv.Itoa(id)); e != nil {
			t.Fatal(e)
		}
	}
	for _, id := range []int{9111, 9112, 9113, 9121, 9122, 9123} {
		if _, e = p.Exec(ctx, `INSERT INTO department VALUES($1,$2)`, id, "ДЕМО ЦДНГ "+strconv.Itoa(id)); e != nil {
			t.Fatal(e)
		}
	}
	for _, w := range plan.Members {
		if _, e = p.Exec(ctx, `INSERT INTO well(id,unitek_id,armits_id,ngdu,department,fund_type)OVERRIDING SYSTEM VALUE VALUES($1,$2,$3,$4,$5,'presentation')`, w.WellID, w.UnitekID, w.ArmitsID, w.NGDU, w.Department); e != nil {
			t.Fatal(e)
		}
		if _, e = p.Exec(ctx, `INSERT INTO app_cohort_member(version,well_id,unitek_id,armits_id,revision)VALUES('dev100-v1',$1,$2,$3,1)`, w.WellID, w.UnitekID, w.ArmitsID); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_user(id,login,name,password_hash,role,scope,organization_scope)OVERRIDING SYSTEM VALUE VALUES(1,'demo.admin','Actor','unchanged','admin','{"funds":["operational","presentation"]}','{"kind":"organization","ngdu_id":null,"department_id":null}');INSERT INTO auth_user_role SELECT 1,id FROM auth_role WHERE builtin_key='admin'`); e != nil {
		t.Fatal(e)
	}
	r := postgres.New(p)
	a, e := r.Authorization(ctx, 1)
	if e != nil {
		t.Fatal(e)
	}
	id := int64(1)
	actor := domain.WithRBACMode(domain.WithPrincipal(ctx, domain.Principal{Authenticated: true, AccountID: &id, Authorization: &a}), domain.RBACEnforce)
	if _, e = renameDevReferences(actor, r, plan, uuid.NewString()); e == nil {
		t.Fatal("foreign target renamed")
	}
	if _, e = p.Exec(ctx, `CREATE FUNCTION reference_receipt_fault() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'controlled receipt fault';END $$;CREATE TRIGGER reference_receipt_fault BEFORE INSERT ON action_log FOR EACH ROW EXECUTE FUNCTION reference_receipt_fault()`); e != nil {
		t.Fatal(e)
	}
	if _, e = renameDevReferences(actor, r, plan, target); e == nil {
		t.Fatal("controlled receipt fault ignored")
	}
	if _, e = p.Exec(ctx, "DROP TRIGGER reference_receipt_fault ON action_log"); e != nil {
		t.Fatal(e)
	}
	result, e := renameDevReferences(actor, r, plan, target)
	if e != nil || result.Renamed != 7 || result.Replayed != 1 {
		t.Fatal(result, e)
	}
	again, e := renameDevReferences(actor, r, plan, target)
	if e != nil || again.Renamed != 0 || again.Replayed != 8 {
		t.Fatal(again, e)
	}
	var receipts, audits, keys int
	var password string
	if e = p.QueryRow(ctx, `SELECT (SELECT count(*) FROM dev_seed_operation WHERE operation_key LIKE 'feedback27-reference-%' AND state='completed'),(SELECT count(*) FROM action_log WHERE method='MAINT'),(SELECT count(*) FROM well WHERE id BETWEEN 2001 AND 2100),(SELECT password_hash FROM auth_user WHERE id=1)`).Scan(&receipts, &audits, &keys, &password); e != nil || receipts != 8 || audits != 8 || keys != 100 || password != "unchanged" {
		t.Fatal(receipts, audits, keys, password, e)
	}
	if _, e = p.Exec(ctx, `UPDATE ngdu SET name='Manual preserved' WHERE id=9101`); e != nil {
		t.Fatal(e)
	}
	if _, e = renameDevReferences(actor, r, plan, target); e == nil {
		t.Fatal("manual drift overwritten")
	}
	var name string
	if e = p.QueryRow(ctx, "SELECT name FROM ngdu WHERE id=9101").Scan(&name); e != nil || name != "Manual preserved" {
		t.Fatal(name, e)
	}
}

func TestExistingReferenceCredentialsNeverCreateOrReplace(t *testing.T) {
	plan, e := service.PlanDevSeed(domain.DefaultDevSeedOptions())
	if e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(t.TempDir(), "accounts.json")
	if _, e = existingDevCredentials(path, plan); e == nil {
		t.Fatal("missing credentials accepted")
	}
	if _, e = os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("credential file created", e)
	}
	values := make([]domain.DevCredential, 10)
	for i, p := range plan.Personas {
		values[i] = domain.DevCredential{Login: p.Login, Password: "Synthetic reference test password"}
	}
	raw, _ := json.Marshal(values)
	if e = os.WriteFile(path, raw, 0600); e != nil {
		t.Fatal(e)
	}
	if got, e := existingDevCredentials(path, plan); e != nil || len(got) != 10 {
		t.Fatal(e)
	}
	after, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(raw, after) {
		t.Fatal("credential file changed", e)
	}
	link := filepath.Join(filepath.Dir(path), "link.json")
	if e = os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}
	if _, e = existingDevCredentials(link, plan); e == nil {
		t.Fatal("symlink credentials accepted")
	}
	if e = os.Chmod(path, 0644); e != nil {
		t.Fatal(e)
	}
	if _, e = existingDevCredentials(path, plan); e == nil {
		t.Fatal("public credentials accepted")
	}
}
