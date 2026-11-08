package integration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"github.com/effitech-pulse/pulse-backend/internal/repository/postgres"
	"github.com/effitech-pulse/pulse-backend/internal/service"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/crypto/bcrypt"
)

// TestStandSeedActualApplicationRole exercises actual app LOGIN connections, never SET ROLE.
func TestStandSeedActualApplicationRole(t *testing.T) {
	rawDSN := os.Getenv("TEST_DATABASE_URL")
	if rawDSN == "" {
		t.Skip("isolated exact TEST_DATABASE_URL required")
	}
	if !standSeedDSNAllowed(rawDSN, "/pulse_standseed_app_role_test") {
		t.Fatal("exact own backend test database required")
	}
	ctx := context.Background()
	cfg, e := pgxpool.ParseConfig(rawDSN)
	if e != nil {
		t.Fatal(e)
	}
	admin, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(admin.Close)
	var occupied bool
	if e = admin.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_namespace WHERE nspname IN('dev_stand','stand_seed_ingress','stand_seed_dataset','dev_ingress','dev_dataset'))`).Scan(&occupied); e != nil || occupied {
		t.Fatal("fresh own namespace required", e)
	}
	if _, e = admin.Exec(ctx, `CREATE SCHEMA dev_stand`); e != nil {
		t.Fatal(e)
	}
	cfg = cfg.Copy()
	cfg.ConnConfig.RuntimeParams["search_path"] = "dev_stand"
	p, e := pgxpool.NewWithConfig(ctx, cfg)
	if e != nil {
		t.Fatal(e)
	}
	appRole := "stand_app_test_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	maintRole := appRole + "_maint"
	password := strings.Repeat("d", 64)
	t.Cleanup(func() {
		p.Close()
		_, _ = admin.Exec(context.Background(), `DROP SCHEMA IF EXISTS stand_seed_dataset CASCADE;DROP SCHEMA IF EXISTS stand_seed_ingress CASCADE;DROP SCHEMA IF EXISTS dev_dataset CASCADE;DROP SCHEMA IF EXISTS dev_ingress CASCADE;DROP SCHEMA dev_stand CASCADE`)
		for _, role := range []string{appRole, maintRole} {
			_, _ = admin.Exec(context.Background(), `REVOKE CONNECT ON DATABASE `+pgx.Identifier{cfg.ConnConfig.Database}.Sanitize()+` FROM `+pgx.Identifier{role}.Sanitize())
			_, _ = admin.Exec(context.Background(), `DROP ROLE `+pgx.Identifier{role}.Sanitize())
		}
	})
	if e = migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var ownerRole, db string
	if e = p.QueryRow(ctx, `SELECT session_user::text,current_database()`).Scan(&ownerRole, &db); e != nil {
		t.Fatal(e)
	}

	// Actual dev revokes PUBLIC CONNECT; fixture must not hide missing dedicated-role grants.
	var publicConnect bool
	if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_database d CROSS JOIN LATERAL aclexplode(coalesce(d.datacl,acldefault('d',d.datdba))) a WHERE d.datname=current_database() AND a.grantee=0 AND a.privilege_type='CONNECT')`).Scan(&publicConnect); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `REVOKE CONNECT ON DATABASE `+pgx.Identifier{db}.Sanitize()+` FROM PUBLIC`); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		if publicConnect {
			_, _ = admin.Exec(context.Background(), `GRANT CONNECT ON DATABASE `+pgx.Identifier{cfg.ConnConfig.Database}.Sanitize()+` TO PUBLIC`)
		}
	})
	var ddl string
	if e = p.QueryRow(ctx, `SELECT format('CREATE ROLE %I LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS NOINHERIT PASSWORD %L', $1::text,$2::text)`, appRole, password).Scan(&ddl); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, ddl+`;CREATE ROLE `+pgx.Identifier{maintRole}.Sanitize()+` NOLOGIN`); e != nil {
		t.Fatal(e)
	}
	// Existing production app admission is independent of the new dedicated roles.
	if _, e = p.Exec(ctx, `GRANT CONNECT ON DATABASE `+pgx.Identifier{db}.Sanitize()+` TO `+pgx.Identifier{appRole}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	// Existing pre30 application permissions are fixture-only setup. New30 objects are deliberately absent.
	tables, e := p.Query(ctx, `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='dev_stand' AND c.relkind='r' AND c.relname NOT LIKE 'stand_seed_%'`)
	if e != nil {
		t.Fatal(e)
	}
	var names []string
	for tables.Next() {
		var name string
		if e = tables.Scan(&name); e != nil {
			t.Fatal(e)
		}
		names = append(names, name)
	}
	tables.Close()
	for _, name := range names {
		if _, e = p.Exec(ctx, `GRANT SELECT,INSERT,UPDATE,DELETE ON `+pgx.Identifier{"dev_stand", name}.Sanitize()+` TO `+pgx.Identifier{appRole}.Sanitize()); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = p.Exec(ctx, `GRANT USAGE ON SCHEMA dev_stand TO `+pgx.Identifier{appRole}.Sanitize()+`;GRANT USAGE ON ALL SEQUENCES IN SCHEMA dev_stand TO `+pgx.Identifier{appRole}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `GRANT EXECUTE ON FUNCTION dev_stand.ua_maintenance_authority() TO `+pgx.Identifier{maintRole}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	owner := postgres.New(p)
	permissions := []string{"integrations.create", "integrations.update", "integrations.status", "integrations.collect", "integrations.read", "telemetry.import", "telemetry.read", "wells.read"}
	uid := rbacReadUser(t, p, "stand-owner-operator", `{"kind":"organization","ngdu_id":null,"department_id":null}`, permissions...)
	if _, e = p.Exec(ctx, `UPDATE auth_user SET scope='{"funds":["operational","presentation"]}' WHERE id=$1`, uid); e != nil {
		t.Fatal(e)
	}
	appCfg := cfg.Copy()
	appCfg.ConnConfig.User = appRole
	appCfg.ConnConfig.Password = password
	ap, e := pgxpool.NewWithConfig(ctx, appCfg)
	if e != nil {
		t.Fatal(e)
	}
	t.Cleanup(ap.Close)
	app := postgres.New(ap)
	secret := "stand-owner-regression-password"
	passwordHash, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.MinCost)
	if err != nil {
		t.Fatal(err)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET password_hash=$2 WHERE id=$1`, uid, string(passwordHash)); e != nil {
		t.Fatal(e)
	}
	access, err := service.NewAccess(app, true)
	if err != nil {
		t.Fatal(err)
	}
	access = access.WithRBACMode(domain.RBACEnforce)
	var sessionDigest string
	refreshActor := func() context.Context {
		_, token, err := access.Login(ctx, "stand-owner-operator", secret, "owner-review-test-"+uuid.NewString())
		if err != nil {
			t.Fatal(err)
		}
		principal, err := access.Identify(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256([]byte(token))
		sessionDigest = hex.EncodeToString(digest[:])
		return domain.WithRBACMode(domain.WithPrincipal(domain.WithUASessionDigest(ctx, sessionDigest), principal), domain.RBACEnforce)
	}
	actor := refreshActor()

	if e = ap.QueryRow(ctx, `SELECT session_user::text`).Scan(&db); e != nil || db != appRole {
		t.Fatal("ordinary SQL principal is not app", e)
	}
	planRaw, e := os.ReadFile("../../configs/stand-seed-v1.json")
	if e != nil {
		t.Fatal(e)
	}
	var config domain.StandSeedConfig
	if e = json.Unmarshal(planRaw, &config); e != nil {
		t.Fatal(e)
	}
	config.T0 = time.Now().UTC().Truncate(time.Hour).Add(-12*time.Hour + 45*time.Minute)
	plan, e := service.PlanStandSeed(config)
	if e != nil {
		t.Fatal(e)
	}
	target := uuid.NewString()
	recipe := strings.Repeat("a", 64)
	var database string
	if e = p.QueryRow(ctx, `SELECT current_database()`).Scan(&database); e != nil {
		t.Fatal(e)
	}
	profile := postgres.StandSeedApplicationProfile{Database: database, Schema: "dev_stand", OwnerRole: ownerRole, AppRole: appRole, MaintenanceRole: maintRole, PolicyVersion: "app-boundary-test", ActivationGeneration: 1, TargetID: target, PlanSHA256: plan.Fingerprint, RecipeSHA256: recipe}
	if _, e = p.Exec(ctx, `UPDATE ua_activation SET policy_approved=true,restore_ready=true,policy_version=$1 WHERE id`, profile.PolicyVersion); e != nil {
		t.Fatal(e)
	}
	if err := postgres.ValidateStandSeedDatabaseIdentity(actor, owner, owner, postgres.StandSeedDatabaseIdentity{Database: database, Schema: "dev_stand", LeftRole: ownerRole, RightRole: ownerRole}); err == nil {
		t.Fatal("same pool/role admitted")
	}
	badProfile := profile
	badProfile.ActivationGeneration++
	if err := owner.ProvisionStandSeedApplication(actor, app, badProfile); err == nil {
		t.Fatal("stale activation profile admitted")
	}
	if e = app.RegisterStandSeedManifest(actor, target, plan); e == nil {
		t.Fatal("app wrote journal before explicit owner provisioning")
	}

	if e = owner.ProvisionStandSeedApplication(actor, app, profile); e == nil {
		t.Fatal("OWNER-01 eight-permission operator provisioned")
	}
	var effects int
	if err := p.QueryRow(ctx, `SELECT count(*) FROM pg_policy WHERE polname LIKE 'stand_app_%'`).Scan(&effects); err != nil || effects != 0 {
		t.Fatal("partial operator leaked policy effects", err)
	}
	for _, permission := range domain.PermissionCatalog() {
		if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key) SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1 ON CONFLICT DO NOTHING`, uid, permission.Key); e != nil {
			t.Fatal(e)
		}
	}
	actor = refreshActor()
	// Actual current89 authority is rejected even for a permission unrelated to collection.
	missing := domain.Permission("equipment_passports.export")
	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key=$2 AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)`, uid, missing); e != nil {
		t.Fatal(e)
	}
	partialActor := refreshActor()
	if e = owner.ProvisionStandSeedApplication(partialActor, app, profile); e == nil {
		t.Fatal("OWNER-01 89-key operator provisioned")
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1`, uid, missing); e != nil {
		t.Fatal(e)
	}
	actor = refreshActor()
	// Session presence/expiry and snapshot epoch are checked inside the same privileged transaction.
	for _, change := range []string{`UPDATE auth_session SET expires_at=clock_timestamp()-interval '1 second' WHERE token_hash=$1`, `UPDATE auth_session SET authz_epoch=authz_epoch+1 WHERE token_hash=$1`} {
		if _, e = p.Exec(ctx, change, sessionDigest); e != nil {
			t.Fatal(e)
		}
		if e = owner.ValidateStandSeedApplicationBoundary(actor, app, profile); e == nil {
			t.Fatal("expired/stale-epoch session admitted")
		}
		actor = refreshActor()
	}
	if _, e = p.Exec(ctx, `DELETE FROM auth_session WHERE token_hash=$1`, sessionDigest); e != nil {
		t.Fatal(e)
	}
	if e = owner.ValidateStandSeedApplicationBoundary(actor, app, profile); e == nil {
		t.Fatal("revoked actual session admitted")
	}
	actor = refreshActor()
	for range 2 {
		if e = owner.ProvisionStandSeedApplication(actor, app, profile); e != nil {
			t.Fatal("pre-manifest provision/reapply", e)
		}
	}

	grantRole := appRole + "_grant"
	if _, e = p.Exec(ctx, `CREATE ROLE `+pgx.Identifier{grantRole}.Sanitize()+` NOLOGIN;GRANT `+pgx.Identifier{grantRole}.Sanitize()+` TO `+pgx.Identifier{appRole}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), `REVOKE `+pgx.Identifier{grantRole}.Sanitize()+` FROM `+pgx.Identifier{appRole}.Sanitize())
		_, _ = admin.Exec(context.Background(), `DROP OWNED BY `+pgx.Identifier{grantRole}.Sanitize())
		_, _ = admin.Exec(context.Background(), `DROP ROLE IF EXISTS `+pgx.Identifier{grantRole}.Sanitize())
	})
	for _, test := range []struct{ role, grant, revoke, check string }{
		{appRole, "SELECT ON stand_seed_ingress.member", "SELECT ON stand_seed_ingress.member", `SELECT has_table_privilege($1,'stand_seed_ingress.member','SELECT WITH GRANT OPTION')`},
		{appRole, "INSERT(target_id) ON stand_seed_ingress.measurement_ack", "INSERT(target_id) ON stand_seed_ingress.measurement_ack", `SELECT has_column_privilege($1,'stand_seed_ingress.measurement_ack','target_id','INSERT WITH GRANT OPTION')`},
		{grantRole, "SELECT ON stand_seed_ingress.member", "SELECT ON stand_seed_ingress.member", `SELECT has_table_privilege($1,'stand_seed_ingress.member','SELECT WITH GRANT OPTION')`},
		{grantRole, "INSERT(target_id) ON stand_seed_ingress.measurement_ack", "INSERT(target_id) ON stand_seed_ingress.measurement_ack", `SELECT has_column_privilege($1,'stand_seed_ingress.measurement_ack','target_id','INSERT WITH GRANT OPTION')`},
	} {
		if _, e = p.Exec(ctx, `GRANT `+test.grant+` TO `+pgx.Identifier{test.role}.Sanitize()+` WITH GRANT OPTION`); e != nil {
			t.Fatal(e)
		}
		for _, inherit := range []string{"NOINHERIT", "INHERIT"} {
			if _, e = p.Exec(ctx, `ALTER ROLE `+pgx.Identifier{appRole}.Sanitize()+` `+inherit); e != nil {
				t.Fatal(e)
			}
			if e = owner.ProvisionStandSeedApplication(actor, app, profile); e == nil {
				t.Fatal("OWNER-02 direct/inherited/SET ROLE grant option accepted")
			}
			var retained bool
			if e = p.QueryRow(ctx, test.check, test.role).Scan(&retained); e != nil || !retained {
				t.Fatal("foreign grant option was automatically revoked", e)
			}
		}
		if _, e = p.Exec(ctx, `REVOKE GRANT OPTION FOR `+test.revoke+` FROM `+pgx.Identifier{test.role}.Sanitize()); e != nil {
			t.Fatal(e)
		}
	}
	if _, e = p.Exec(ctx, `ALTER ROLE `+pgx.Identifier{appRole}.Sanitize()+` NOINHERIT;REVOKE `+pgx.Identifier{grantRole}.Sanitize()+` FROM `+pgx.Identifier{appRole}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	if e = owner.ProvisionStandSeedApplication(actor, app, profile); e != nil {
		t.Fatal("ordinary non-grantable reapply rejected", e)
	}
	if e = app.RegisterStandSeedManifest(actor, target, plan); e != nil {
		t.Fatal("first actual-app manifest", e)
	}
	if e = app.RegisterStandSeedManifest(actor, uuid.NewString(), plan); e == nil {
		t.Fatal("foreign target accepted")
	}
	// Existing catalog fixture data is persisted through ordinary completed app journal.
	if _, e = p.Exec(ctx, `INSERT INTO well(id,unitek_id,armits_id,ngdu,department,fund_type,active) OVERRIDING SYSTEM VALUE SELECT n,-920000-(n-70001),-920000-(n-70001),0,0,'operational',true FROM generate_series(70001,71000)n;INSERT INTO well(id,unitek_id,armits_id,ngdu,department,fund_type,active) OVERRIDING SYSTEM VALUE SELECT n,-910000-(n-80001),-910000-(n-80001),0,0,'operational',true FROM generate_series(80001,80100)n`); e != nil {
		t.Fatal(e)
	}
	request := domain.StandSeedRequest{RequestID: uuid.NewString(), Body: json.RawMessage(`{"fixture":"catalog"}`)}
	hash, _ := domain.StandSeedRequestCommitment(request)
	op, e := app.BeginStandSeedOperation(actor, target, "catalog", request, hash)
	if e != nil {
		t.Fatal(e)
	}
	receipt := domain.StandSeedReceipt{ReceiptID: uuid.NewString(), Payload: json.RawMessage(`{"fixture":true}`)}
	ownedIDs := []int64{}
	allIDs := []int64{}
	for i, m := range plan.Members {
		id := int64(70001 + i)
		ownedIDs = append(ownedIDs, id)
		allIDs = append(allIDs, id)
		receipt.Objects = append(receipt.Objects, domain.StandSeedObject{Kind: "well", Key: m.Number, ObjectID: id, OriginalSHA256: strings.Repeat("b", 64), OriginalRevision: 0})
	}
	for i := int64(80001); i <= 80100; i++ {
		allIDs = append(allIDs, i)
	}
	if e = app.CompleteStandSeedOperation(actor, op, receipt); e != nil {
		t.Fatal(e)
	}
	for _, fund := range []struct {
		version string
		ids     []int64
	}{{"stand-seed-v1", ownedIDs}, {"stand-fleet-v1", allIDs}} {
		wells := []domain.Well{}
		for _, id := range fund.ids {
			var w domain.Well
			if err := p.QueryRow(ctx, `SELECT id,unitek_id,armits_id,revision FROM well WHERE id=$1`, id).Scan(&w.ID, &w.UnitekID, &w.ArmitsID, &w.Revision); err != nil {
				t.Fatal(err)
			}
			wells = append(wells, w)
		}
		if _, e = app.CaptureFund(actor, standSeedCaptureInput(t, actor, app, fund.version, wells)); e != nil {
			t.Fatal("app fund", e)
		}
	}
	b, e := app.PrepareStandSeedUpstream(actor, target, plan, recipe)
	if e != nil {
		t.Fatal("ordinary source prepare", e)
	}
	again, e := app.PrepareStandSeedUpstream(actor, target, plan, recipe)
	if e != nil || again.SourceID != b.SourceID {
		t.Fatal("source preparation retry", e)
	}
	reader := postgres.StandSeedCredential{Role: "stand_seed_ro_" + strings.ReplaceAll(uuid.NewString(), "-", ""), Password: strings.Repeat("e", 64)}
	writer := postgres.StandSeedCredential{Role: "stand_seed_rw_" + strings.ReplaceAll(uuid.NewString(), "-", ""), Password: strings.Repeat("f", 64)}
	defer func() {
		for _, c := range []postgres.StandSeedCredential{reader, writer} {
			_, _ = p.Exec(ctx, `DROP OWNED BY `+pgx.Identifier{c.Role}.Sanitize())
			_, _ = p.Exec(ctx, `DROP ROLE IF EXISTS `+pgx.Identifier{c.Role}.Sanitize())
		}
	}()

	if _, e = p.Exec(ctx, `DELETE FROM auth_role_permission WHERE permission_key=$2 AND role_id IN(SELECT role_id FROM auth_user_role WHERE user_id=$1)`, uid, missing); e != nil {
		t.Fatal(e)
	}
	partialActor = refreshActor()
	if e = owner.PublishStandSeedUpstreamCredentials(partialActor, b, reader, writer); e == nil {
		t.Fatal("OWNER-01 89-key operator published")
	}
	var publicationLeaks bool
	if e = p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1 OR rolname=$2) OR EXISTS(SELECT 1 FROM stand_seed_operation WHERE operation_key IN('upstream:credentials-v1','upstream:stand-seed-v1'))`, reader.Role, writer.Role).Scan(&publicationLeaks); e != nil || publicationLeaks {
		t.Fatal("partial publication leaked roles/receipts", e)
	}
	if _, e = p.Exec(ctx, `INSERT INTO auth_role_permission(role_id,permission_key)SELECT role_id,$2 FROM auth_user_role WHERE user_id=$1`, uid, missing); e != nil {
		t.Fatal(e)
	}
	actor = refreshActor()
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=false WHERE id=$1`, uid); e != nil {
		t.Fatal(e)
	}
	if err := owner.PublishStandSeedUpstreamCredentials(actor, b, reader, writer); err == nil {
		t.Fatal("revoked personal operator published roles")
	}
	var leaked bool
	if err := p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$1 OR rolname=$2)`, reader.Role, writer.Role).Scan(&leaked); err != nil || leaked {
		t.Fatal("revoked publication leaked roles", err)
	}
	if _, e = p.Exec(ctx, `UPDATE auth_user SET active=true WHERE id=$1`, uid); e != nil {
		t.Fatal(e)
	}
	actor = refreshActor()
	for range 2 {
		if e = owner.PublishStandSeedUpstreamCredentials(actor, b, reader, writer); e != nil {
			t.Fatal("owner atomic publish/replay", e)
		}
	}

	for _, credential := range []postgres.StandSeedCredential{reader, writer} {
		fresh := cfg.Copy()
		fresh.ConnConfig.User = credential.Role
		fresh.ConnConfig.Password = credential.Password
		connection, err := pgx.ConnectConfig(ctx, fresh.ConnConfig)
		if err != nil {
			t.Fatal("dedicated role lacks actual database CONNECT", err)
		}
		if err = connection.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	// Reconcile only the missing owned CONNECT grant on original-receipt replay.
	var beforeSource, beforeBinding string
	if e = p.QueryRow(ctx, `SELECT row_to_json(s)::text,row_to_json(u)::text FROM telemetry_source s JOIN stand_seed_upstream_binding u ON u.source_id=s.id WHERE u.target_id=$1`, target).Scan(&beforeSource, &beforeBinding); e != nil {
		t.Fatal(e)
	}
	for _, credential := range []postgres.StandSeedCredential{reader, writer} {
		if _, e = p.Exec(ctx, `REVOKE CONNECT ON DATABASE `+pgx.Identifier{cfg.ConnConfig.Database}.Sanitize()+` FROM `+pgx.Identifier{credential.Role}.Sanitize()); e != nil {
			t.Fatal(e)
		}
	}
	if e = owner.PublishStandSeedUpstreamCredentials(actor, b, reader, writer); e != nil {
		t.Fatal("original receipt missing CONNECT reconciliation", e)
	}
	var afterSource, afterBinding string
	if e = p.QueryRow(ctx, `SELECT row_to_json(s)::text,row_to_json(u)::text FROM telemetry_source s JOIN stand_seed_upstream_binding u ON u.source_id=s.id WHERE u.target_id=$1`, target).Scan(&afterSource, &afterBinding); e != nil || beforeSource != afterSource || beforeBinding != afterBinding {
		t.Fatal("CONNECT replay changed source/cursor/binding/receipts", e)
	}
	for _, credential := range []postgres.StandSeedCredential{reader, writer} {
		var connectOnly bool
		if e = p.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(a.privilege_type='CONNECT' AND NOT a.is_grantable) FROM pg_database d CROSS JOIN LATERAL aclexplode(d.datacl) a JOIN pg_roles r ON r.oid=a.grantee WHERE d.datname=current_database() AND r.rolname=$1`, credential.Role).Scan(&connectOnly); e != nil || !connectOnly {
			t.Fatal("dedicated database ACL expanded beyond CONNECT", e)
		}
		fresh := cfg.Copy()
		fresh.ConnConfig.User = credential.Role
		fresh.ConnConfig.Password = credential.Password
		connection, err := pgx.ConnectConfig(ctx, fresh.ConnConfig)
		if err != nil {
			t.Fatal("original credential no longer connects after replay", err)
		}
		if err = connection.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	readerCfg := cfg.Copy()
	readerCfg.ConnConfig.User = reader.Role
	readerCfg.ConnConfig.Password = reader.Password
	readerCfg.ConnConfig.RuntimeParams["search_path"] = "stand_seed_dataset"
	readerPool, err := pgxpool.NewWithConfig(ctx, readerCfg)
	if err != nil {
		t.Fatal(err)
	}
	defer readerPool.Close()
	var cohortVersion string
	if err = readerPool.QueryRow(ctx, `SELECT cohort_version FROM stand_seed_dataset.live_binding`).Scan(&cohortVersion); err != nil || cohortVersion != "stand-seed-v1" {
		t.Fatal("actual reader canonical binding", cohortVersion, err)
	}
	if _, err = readerPool.Exec(ctx, `SELECT * FROM stand_seed_ingress.measurement_ack`); err == nil {
		t.Fatal("dedicated reader escaped four views")
	}
	if e = app.VerifyStandSeedUpstreamPublication(actor, b); e != nil {
		t.Fatal("actual app publication readback", e)
	}
	for _, statement := range []string{`UPDATE stand_seed_manifest SET target_id=target_id`, `UPDATE stand_seed_object SET target_id=target_id`, `UPDATE stand_seed_ingress.member SET ordinal=ordinal`, `INSERT INTO stand_seed_operation(target_id,operation_key,request_id,commitment,request)SELECT target_id,'upstream:credentials-v1',gen_random_uuid(),repeat('a',64),'{}'::jsonb FROM stand_seed_manifest`} {
		if _, e = ap.Exec(ctx, statement); e == nil {
			t.Fatalf("app escaped immutable/owner boundary: %s", statement)
		}
	}
	values := map[string]*float64{}
	zero := 0.
	for _, k := range domain.StandSeedChannels() {
		values[k] = &zero
	}
	raw, _ := json.Marshal(values)
	well := b.Members[0].WellID
	pointHash, _ := domain.StandSeedContentSHA256(target, recipe, well, b.Epoch, values, "")
	if _, e = p.Exec(ctx, `INSERT INTO stand_seed_ingress.live_measurement(target_id,recipe_hash,well_id,measured_at,values,content_sha256)VALUES($1,$2,$3,$4,$5,$6)`, target, recipe, well, b.Epoch, raw, pointHash); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `UPDATE stand_seed_ingress.live_state SET committed_until=$2 WHERE target_id=$1`, target, b.Epoch); e != nil {
		t.Fatal(e)
	}
	point := domain.Measurement{WellID: service.PulseTelemetryID(well), Timestamp: b.Epoch, Values: values}
	for attempt := 0; attempt < 2; attempt++ {
		lease, err := app.ClaimSource(actor, b.SourceID, false)
		if err != nil || lease == nil {
			t.Fatal("app claim", err)
		}
		log, err := app.CommitTelemetry(actor, domain.TelemetryWrite{SourceID: b.SourceID, ProfileVersion: b.SourceProfileVersion, Lease: lease, Release: true, Points: []domain.Measurement{point}})
		if err != nil || attempt == 0 && log.Accepted != 1 || attempt == 1 && log.Duplicates != 1 {
			t.Fatal("app atomic ACK/replay", log, err)
		}
	}
	for _, statement := range []string{`UPDATE stand_seed_ingress.live_measurement SET target_id=target_id`, `UPDATE stand_seed_ingress.measurement_ack SET acknowledged_at=acknowledged_at`} {
		if _, e = ap.Exec(ctx, statement); e == nil {
			t.Fatal("app mutated immutable payload/ACK")
		}
	}
	// Input hold and retained100 checkpoint are app-owned writes with narrow INSERT columns.
	holdID := uuid.NewString()
	if _, e = ap.Exec(ctx, `INSERT INTO stand_seed_ingress.input_hold(target_id,hold_id,well_id,start_at,end_at)VALUES($1,$2,$3,$4,$5)`, target, holdID, well, b.Epoch, b.Epoch.Add(time.Hour)); e != nil {
		t.Fatal("app hold", e)
	}
	if _, e = ap.Exec(ctx, `UPDATE stand_seed_ingress.input_hold SET capture_sha256=repeat('a',64),released_at=clock_timestamp() WHERE target_id=$1`, target); e == nil {
		t.Fatal("released hold without immutable capture adapter")
	}
	if _, e = ap.Exec(ctx, `INSERT INTO stand_seed_model_checkpoint(target_id,well_id,request_id,input_sha256,receipt)VALUES($1,80001,$2,repeat('a',64),'{}')`, target, uuid.NewString()); e != nil {
		t.Fatal("retained100 checkpoint scope", e)
	}
	// Existing exact retention path locks parent, reads immutable ACK, and cascades it.
	retentionPointFixture(t, p, b, 1, b.T0.Add(-24*time.Hour+time.Minute), "own", "acked")
	retentionAdvanceFixture(t, p, b)
	policy := domain.StandSeedRetentionPolicy{TargetID: target, RecipeSHA256: recipe, Policy: "stand-retention-v1"}
	body, _ := json.Marshal(policy)
	req := domain.StandSeedRequest{RequestID: uuid.NewString(), Body: body}
	commitment, _ := domain.StandSeedRequestCommitment(req)
	policyOp, e := app.BeginStandSeedOperation(actor, target, "retention:stand-retention-v1", req, commitment)
	if e != nil {
		t.Fatal(e)
	}
	if e = app.ApproveStandSeedRetention(actor, policyOp, policy); e != nil {
		t.Fatal(e)
	}
	report, e := app.RetainStandSeed(actor, target, 1000)
	if e != nil || report.UpstreamDeleted != 1 || report.OperationalDeleted != 1 {
		t.Fatal("actual app parent/ACK retention", report, e)
	}
	if e = owner.ProvisionStandSeedApplication(actor, app, profile); e != nil {
		t.Fatal("exact provision after publication", e)
	}
	foreignPolicyRole := appRole + "_policy"
	if _, e = p.Exec(ctx, `CREATE ROLE `+pgx.Identifier{foreignPolicyRole}.Sanitize()+` NOLOGIN;GRANT `+pgx.Identifier{foreignPolicyRole}.Sanitize()+` TO `+pgx.Identifier{appRole}.Sanitize()+`;CREATE POLICY stand_foreign ON stand_seed_ingress.member TO `+pgx.Identifier{foreignPolicyRole}.Sanitize()+` USING(true)`); e != nil {
		t.Fatal(e)
	}
	if e = owner.ProvisionStandSeedApplication(actor, app, profile); e == nil {
		t.Fatal("inherited foreign policy accepted")
	}
	if _, e = p.Exec(ctx, `DROP POLICY stand_foreign ON stand_seed_ingress.member;REVOKE `+pgx.Identifier{foreignPolicyRole}.Sanitize()+` FROM `+pgx.Identifier{appRole}.Sanitize()+`;DROP ROLE `+pgx.Identifier{foreignPolicyRole}.Sanitize()); e != nil {
		t.Fatal(e)
	}
	if _, e = p.Exec(ctx, `ALTER POLICY stand_app_select ON stand_seed_ingress.member USING (true)`); e != nil {
		t.Fatal(e)
	}
	if e = owner.ProvisionStandSeedApplication(actor, app, profile); e == nil {
		t.Fatal("foreign policy was normalized")
	}
}
