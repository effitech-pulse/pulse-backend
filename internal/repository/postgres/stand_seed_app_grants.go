package postgres

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// StandSeedDatabaseIdentity связывает две actual connections; credentials здесь отсутствуют.
type StandSeedDatabaseIdentity struct{ Database, Schema, LeftRole, RightRole string }
type standDatabaseFacts struct {
	Database, Schema, Role, Session, Owner string
	DatabaseOID, SchemaOID                 uint32
}

// ValidateStandSeedDatabaseIdentity доказывает общий database lock domain, а не сходство DSN.
func ValidateStandSeedDatabaseIdentity(ctx context.Context, left, right *Repository, want StandSeedDatabaseIdentity) error {
	if left == nil || right == nil || left.pool == nil || right.pool == nil || left.pool == right.pool || want.Database == "" || want.Schema != "dev_stand" || want.LeftRole == "" || want.RightRole == "" || want.LeftRole == want.RightRole {
		return fmt.Errorf("distinct explicit stand database connections required")
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	l, e := left.pool.Acquire(ctx)
	if e != nil {
		return fmt.Errorf("stand app identity unavailable")
	}
	defer l.Release()
	r, e := right.pool.Acquire(ctx)
	if e != nil {
		return fmt.Errorf("stand owner identity unavailable")
	}
	defer r.Release()
	facts := func(q interface {
		QueryRow(context.Context, string, ...any) pgx.Row
	}) (f standDatabaseFacts, err error) {
		err = q.QueryRow(ctx, `SELECT current_database(),current_schema(),current_user::text,session_user::text,pg_get_userbyid(n.nspowner),d.oid,n.oid FROM pg_database d JOIN pg_namespace n ON n.nspname=current_schema() WHERE d.datname=current_database()`).Scan(&f.Database, &f.Schema, &f.Role, &f.Session, &f.Owner, &f.DatabaseOID, &f.SchemaOID)
		return
	}
	a, e := facts(l)
	if e != nil {
		return fmt.Errorf("stand app facts unavailable")
	}
	b, e := facts(r)
	if e != nil {
		return fmt.Errorf("stand owner facts unavailable")
	}
	if a.Database != want.Database || a.Schema != want.Schema || a.Role != want.LeftRole || a.Session != a.Role || b.Role != want.RightRole || b.Session != b.Role || a.Database != b.Database || a.Schema != b.Schema || a.Owner != b.Owner || a.DatabaseOID != b.DatabaseOID || a.SchemaOID != b.SchemaOID {
		return fmt.Errorf("stand database identity mismatch")
	}
	var entropy [8]byte
	if _, e = rand.Read(entropy[:]); e != nil {
		return fmt.Errorf("stand identity nonce unavailable")
	}
	key := int64(binary.BigEndian.Uint64(entropy[:]))
	owner, e := r.Begin(ctx)
	if e != nil {
		return e
	}
	defer owner.Rollback(ctx)
	var held bool
	if e = owner.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, key).Scan(&held); e != nil || !held {
		return fmt.Errorf("stand identity nonce collision")
	}
	app, e := l.Begin(ctx)
	if e != nil {
		return e
	}
	defer app.Rollback(ctx)
	var acquired bool
	if e = app.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, key).Scan(&acquired); e != nil || acquired {
		return fmt.Errorf("stand connections are not the same database")
	}
	if e = owner.Rollback(ctx); e != nil {
		return e
	}
	if e = app.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock($1)`, key).Scan(&acquired); e != nil || !acquired {
		return fmt.Errorf("stand identity nonce release failed")
	}
	return app.Rollback(ctx)
}

// StandSeedApplicationProfile содержит только bounded provisioning identity.
type StandSeedApplicationProfile struct {
	Database, Schema, OwnerRole, AppRole, MaintenanceRole, PolicyVersion, TargetID, PlanSHA256, RecipeSHA256 string
	ActivationGeneration                                                                                     int64
}

// ValidateStandSeedApplicationBoundary не создаёт principal и не включает UA gates.
func (r *Repository) ValidateStandSeedApplicationBoundary(ctx context.Context, app *Repository, p StandSeedApplicationProfile) error {
	if p.Schema != "dev_stand" || !standSeedUUID(p.TargetID) || !devRecipeHash.MatchString(p.PlanSHA256) || !devRecipeHash.MatchString(p.RecipeSHA256) || p.PolicyVersion == "" || p.ActivationGeneration < 1 || p.OwnerRole == p.MaintenanceRole || p.AppRole == p.MaintenanceRole {
		return fmt.Errorf("explicit stand application profile required")
	}
	if e := ValidateStandSeedDatabaseIdentity(ctx, app, r, StandSeedDatabaseIdentity{p.Database, p.Schema, p.AppRole, p.OwnerRole}); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return e
	}
	if e = standApplicationBoundaryTx(ctx, tx, p); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
func standApplicationBoundaryTx(ctx context.Context, tx pgx.Tx, p StandSeedApplicationProfile) error {
	var safe bool
	e := tx.QueryRow(ctx, `SELECT current_database()=$1 AND current_schema()='dev_stand' AND session_user::text=$2 AND current_user::text=$2
 AND EXISTS(SELECT 1 FROM pg_namespace WHERE nspname='dev_stand' AND nspowner=(SELECT oid FROM pg_roles WHERE rolname=$2))
 AND EXISTS(SELECT 1 FROM pg_roles a WHERE a.rolname=$3 AND NOT(a.rolsuper OR a.rolcreatedb OR a.rolcreaterole OR a.rolbypassrls) AND NOT pg_has_role(a.oid,$2,'MEMBER') AND NOT pg_has_role(a.oid,$4,'MEMBER') AND NOT has_function_privilege(a.oid,'dev_stand.ua_maintenance_authority()','EXECUTE') AND NOT has_database_privilege(a.oid,current_database(),'CREATE') AND NOT has_schema_privilege(a.oid,'stand_seed_dataset','CREATE') AND NOT has_schema_privilege(a.oid,'dev_stand','CREATE') AND NOT has_schema_privilege(a.oid,'stand_seed_ingress','CREATE') AND NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname IN('dev_stand','stand_seed_ingress','stand_seed_dataset') AND c.relowner=a.oid))
 AND EXISTS(SELECT 1 FROM pg_roles WHERE rolname=$4 AND has_function_privilege(oid,'dev_stand.ua_maintenance_authority()','EXECUTE'))
 AND EXISTS(SELECT 1 FROM ua_activation WHERE id AND generation=$5 AND policy_approved AND restore_ready AND policy_version=$6)
 AND EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=30)`, p.Database, p.OwnerRole, p.AppRole, p.MaintenanceRole, p.ActivationGeneration, p.PolicyVersion).Scan(&safe)
	if e != nil {
		return e
	}
	if !safe {
		return fmt.Errorf("stand owner/application boundary mismatch")
	}
	return nil
}

type standAppGrant struct {
	Schema, Table                               string
	Select, Delete                              bool
	Insert, Update                              []string
	Predicate, InsertPredicate, UpdatePredicate string
}

func standApplicationGrants(p StandSeedApplicationProfile) []standAppGrant {
	target := `target_id='` + p.TargetID + `'::uuid`
	recipe := target + ` AND recipe_hash='` + p.RecipeSHA256 + `'`
	ownerKeys := target + ` AND operation_key NOT IN ('upstream:credentials-v1','upstream:stand-seed-v1')`
	owned := target + ` AND EXISTS(SELECT 1 FROM stand_seed_ingress.member m WHERE m.target_id=input_hold.target_id AND m.well_id=input_hold.well_id)`
	return []standAppGrant{
		{"dev_stand", "stand_seed_manifest", true, false, []string{"target_id", "dataset_version", "fingerprint", "plan"}, []string{"target_id"}, target + ` AND fingerprint='` + p.PlanSHA256 + `'`, "", ""},
		{"dev_stand", "stand_seed_operation", true, false, []string{"target_id", "operation_key", "request_id", "commitment", "request"}, []string{"state", "receipt"}, target, ownerKeys, ownerKeys},
		{"dev_stand", "stand_seed_object", true, false, []string{"target_id", "kind", "object_key", "object_id", "original_sha256", "original_revision", "operation_key"}, []string{"target_id"}, target, "", ""},
		{"dev_stand", "stand_seed_source_binding", true, false, []string{"target_id", "active_version", "source_version", "source_sha256", "active_sha256", "operation_key"}, nil, target, "", ""},
		{"dev_stand", "stand_seed_context_binding", true, false, []string{"target_id", "active_version", "source_version", "actor_id"}, nil, target, "", ""},
		{"dev_stand", "stand_seed_upstream_binding", true, false, nil, []string{"collection_mode", "handoff_receipt", "retention_receipt"}, target, "", ""},
		{"stand_seed_ingress", "member", true, false, nil, nil, target, "", ""},
		{"stand_seed_ingress", "live_state", true, false, nil, nil, recipe, "", ""},
		{"stand_seed_ingress", "live_measurement", true, true, nil, []string{"target_id"}, recipe, "", ""},
		{"stand_seed_ingress", "measurement_ack", true, false, []string{"target_id", "well_id", "measured_at", "acknowledged_content_sha256"}, nil, target + ` AND EXISTS(SELECT 1 FROM stand_seed_ingress.live_measurement m WHERE m.target_id=measurement_ack.target_id AND m.well_id=measurement_ack.well_id AND m.measured_at=measurement_ack.measured_at AND m.recipe_hash='` + p.RecipeSHA256 + `')`, "", ""},
		{"stand_seed_ingress", "input_hold", true, false, []string{"target_id", "hold_id", "well_id", "start_at", "end_at"}, []string{"capture_sha256", "released_at"}, owned, "", ""},
		{"dev_stand", "stand_seed_model_checkpoint", true, false, []string{"target_id", "well_id", "request_id", "input_sha256", "receipt"}, nil, target + ` AND EXISTS(SELECT 1 FROM dev_stand.stand_seed_upstream_binding b JOIN dev_stand.app_cohort_member m ON m.version=b.binding->>'active_cohort_version' WHERE b.target_id=stand_seed_model_checkpoint.target_id AND m.well_id=stand_seed_model_checkpoint.well_id)`, "", ""},
	}
}

// ProvisionStandSeedApplication выдаёт только утверждённые column grants и literal RLS.
func (r *Repository) ProvisionStandSeedApplication(ctx context.Context, app *Repository, p StandSeedApplicationProfile) error {
	if e := r.ValidateStandSeedApplicationBoundary(ctx, app, p); e != nil {
		return e
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('stand-seed:'||$1::text,0))`, p.TargetID); e != nil {
		return e
	}
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return e
	}
	if e = standApplicationBoundaryTx(ctx, tx, p); e != nil {
		return e
	}
	role := pgx.Identifier{p.AppRole}.Sanitize()
	for _, g := range standApplicationGrants(p) {
		if e = standApplyGrantTx(ctx, tx, g, p.AppRole, role); e != nil {
			return e
		}
	}
	if _, e = tx.Exec(ctx, `GRANT USAGE ON SCHEMA dev_stand,stand_seed_ingress TO `+role); e != nil {
		return e
	}
	if e = standApplicationBoundaryTx(ctx, tx, p); e != nil {
		return e
	}
	if e = standUpstreamOperatorTx(ctx, tx); e != nil {
		return e
	}
	return tx.Commit(ctx)
}

func standApplyGrantTx(ctx context.Context, tx pgx.Tx, g standAppGrant, app, role string) error {
	table := pgx.Identifier{g.Schema, g.Table}.Sanitize()
	var grantable bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class c CROSS JOIN LATERAL aclexplode(c.relacl) a WHERE c.oid=$1::regclass AND a.is_grantable AND CASE WHEN a.grantee=0 THEN true ELSE pg_has_role($2,a.grantee,'MEMBER') END) OR EXISTS(SELECT 1 FROM pg_attribute c CROSS JOIN LATERAL aclexplode(c.attacl) a WHERE c.attrelid=$1::regclass AND a.is_grantable AND CASE WHEN a.grantee=0 THEN true ELSE pg_has_role($2,a.grantee,'MEMBER') END)`, g.Schema+"."+g.Table, app).Scan(&grantable); err != nil {
		return err
	}
	if grantable {
		return fmt.Errorf("stand application grant option refused")
	}
	// Existing effective grants must be a subset of this exact target layout; do not revoke or normalize foreign grants.
	expected := map[string]map[string]bool{}
	add := func(priv string, cols []string) {
		expected[priv] = map[string]bool{}
		for _, c := range cols {
			expected[priv][c] = true
		}
	}
	if g.Select {
		add("SELECT", []string{"*"})
	}
	if g.Delete {
		add("DELETE", []string{"*"})
	}
	add("INSERT", g.Insert)
	add("UPDATE", g.Update)
	rows, e := tx.Query(ctx, `SELECT a.attname,has_column_privilege($1,c.oid,a.attnum,'SELECT'),has_column_privilege($1,c.oid,a.attnum,'INSERT'),has_column_privilege($1,c.oid,a.attnum,'UPDATE'),has_column_privilege($1,c.oid,a.attnum,'REFERENCES') FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace JOIN pg_attribute a ON a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped WHERE n.nspname=$2 AND c.relname=$3`, app, g.Schema, g.Table)
	if e != nil {
		return e
	}
	for rows.Next() {
		var col string
		var sel, ins, upd, ref bool
		if e = rows.Scan(&col, &sel, &ins, &upd, &ref); e != nil {
			rows.Close()
			return e
		}
		for priv, has := range map[string]bool{"SELECT": sel, "INSERT": ins, "UPDATE": upd, "REFERENCES": ref} {
			if has && !expected[priv]["*"] && !expected[priv][col] {
				rows.Close()
				return fmt.Errorf("unexpected existing stand application column grant")
			}
		}
	}
	rows.Close()
	if e = rows.Err(); e != nil {
		return e
	}
	var foreign bool
	if e = tx.QueryRow(ctx, `SELECT has_table_privilege($1,$2,'TRUNCATE,REFERENCES,TRIGGER') OR ($3=false AND has_table_privilege($1,$2,'DELETE'))`, app, g.Schema+"."+g.Table, g.Delete).Scan(&foreign); e != nil {
		return e
	}
	if foreign {
		return fmt.Errorf("unexpected existing stand application table grant")
	}
	// Reject inherited/PUBLIC/app policies outside our exact named per-command policies.
	commands := map[string]string{"select": "SELECT"}
	if len(g.Insert) > 0 {
		commands["insert"] = "INSERT"
	}
	if len(g.Update) > 0 {
		commands["update"] = "UPDATE"
	}
	if g.Delete {
		commands["delete"] = "DELETE"
	}
	allowed := []string{}
	for suffix := range commands {
		allowed = append(allowed, "stand_app_"+suffix)
	}
	var unwanted bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_policy p WHERE p.polrelid=$1::regclass AND EXISTS(SELECT 1 FROM unnest(p.polroles) r(role) WHERE CASE WHEN r.role=0 THEN true ELSE pg_has_role($2,r.role,'MEMBER') END) AND p.polname<>ALL($3::text[]))`, g.Schema+"."+g.Table, app, allowed).Scan(&unwanted); e != nil {
		return e
	}
	if unwanted {
		return fmt.Errorf("foreign stand application policy")
	}
	if _, e = tx.Exec(ctx, `ALTER TABLE `+table+` ENABLE ROW LEVEL SECURITY`); e != nil {
		return e
	}
	for suffix, command := range commands {
		name := "stand_app_" + suffix
		pred := g.Predicate
		if suffix == "insert" && g.InsertPredicate != "" {
			pred = g.InsertPredicate
		}
		if suffix == "update" && g.UpdatePredicate != "" {
			pred = g.UpdatePredicate
		}
		// Build a temporary sibling policy against the same relation, then compare canonical expressions and role/command flags. Comments alone are not proof.
		expectedName := "stand_app_expected_" + suffix
		ddl := `CREATE POLICY ` + pgx.Identifier{expectedName}.Sanitize() + ` ON ` + table + ` FOR ` + command + ` TO ` + role
		if suffix != "insert" {
			ddl += ` USING (` + pred + `)`
		}
		if suffix == "insert" || suffix == "update" {
			ddl += ` WITH CHECK (` + pred + `)`
		}
		if _, e = tx.Exec(ctx, ddl); e != nil {
			return e
		}
		var exists, same bool
		if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_policy WHERE polrelid=$1::regclass AND polname=$2),EXISTS(SELECT 1 FROM pg_policy a JOIN pg_policy b ON a.polrelid=b.polrelid WHERE a.polrelid=$1::regclass AND a.polname=$2 AND b.polname=$3 AND a.polroles=b.polroles AND a.polcmd=b.polcmd AND a.polpermissive=b.polpermissive AND pg_get_expr(a.polqual,a.polrelid) IS NOT DISTINCT FROM pg_get_expr(b.polqual,b.polrelid) AND pg_get_expr(a.polwithcheck,a.polrelid) IS NOT DISTINCT FROM pg_get_expr(b.polwithcheck,b.polrelid))`, g.Schema+"."+g.Table, name, expectedName).Scan(&exists, &same); e != nil {
			return e
		}
		if exists && !same {
			return fmt.Errorf("stand application policy identity mismatch")
		}
		if exists {
			if _, e = tx.Exec(ctx, `DROP POLICY `+pgx.Identifier{expectedName}.Sanitize()+` ON `+table); e != nil {
				return e
			}
		} else {
			if _, e = tx.Exec(ctx, `ALTER POLICY `+pgx.Identifier{expectedName}.Sanitize()+` ON `+table+` RENAME TO `+pgx.Identifier{name}.Sanitize()); e != nil {
				return e
			}
		}

	}
	privileges := []string{"SELECT"}
	if g.Delete {
		privileges = append(privileges, "DELETE")
	}
	cols := func(v []string) string {
		out := ""
		for i, c := range v {
			if i > 0 {
				out += ","
			}
			out += pgx.Identifier{c}.Sanitize()
		}
		return out
	}
	if len(g.Insert) > 0 {
		privileges = append(privileges, "INSERT("+cols(g.Insert)+")")
	}
	if len(g.Update) > 0 {
		privileges = append(privileges, "UPDATE("+cols(g.Update)+")")
	}
	for _, priv := range privileges {
		if _, e = tx.Exec(ctx, `GRANT `+priv+` ON `+table+` TO `+role); e != nil {
			return e
		}
	}
	return nil
}

// StandSeedRetentionReady исключает prune до exact live handoff и approval receipt.
func (r *Repository) StandSeedRetentionReady(ctx context.Context, target string) (bool, error) {
	if !standSeedUUID(target) {
		return false, fmt.Errorf("exact stand retention target required")
	}
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return false, e
	}
	defer tx.Rollback(ctx)
	if e = standCollectionAuthorityTx(ctx, tx); e != nil {
		return false, e
	}
	var ready bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM stand_seed_upstream_binding b JOIN telemetry_source s ON s.id=b.source_id JOIN stand_seed_operation h ON h.target_id=b.target_id AND h.operation_key='collection:backfill-to-live' JOIN stand_seed_operation p ON p.target_id=b.target_id AND p.operation_key='retention:stand-retention-v1' WHERE b.target_id=$1 AND b.collection_mode='live' AND b.handoff_receipt IS NOT NULL AND b.retention_receipt IS NOT NULL AND h.state='completed' AND h.receipt=b.handoff_receipt AND p.state='completed' AND p.receipt=b.retention_receipt AND s.config=b.source_config AND s.archived_at IS NULL AND s.config->>'status'='running')`, target).Scan(&ready)
	if e != nil {
		return false, e
	}
	return ready, tx.Commit(ctx)
}
