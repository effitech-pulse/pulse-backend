package postgres

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
)

var devRecipeHash = regexp.MustCompile(`^[0-9a-f]{64}$`)

// PublishDevLiveViews подключает единственный exact synthetic upstream к RO reader.
// Имена ролей экранируются как identifiers, target/recipe передаются параметрами.
func (r *Repository) PublishDevLiveViews(ctx context.Context, target, reader, writer, recipe string, bindings ...domain.DevLiveConnectorBinding) error {
	if len(bindings) > 1 {
		return fmt.Errorf("one exact Connector binding required")
	}
	if !devRecipeHash.MatchString(recipe) || reader != "" && reader == writer {
		return fmt.Errorf("dedicated live recipe/roles required")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, e := r.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if _, e = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(74019399)"); e != nil {
		return e
	}
	var valid bool
	var cohort string
	var cutoff time.Time
	e = tx.QueryRow(ctx, `SELECT current_schema()='dev_stand' AND m.dataset_version='dev100-v1' AND m.recipe_version='dev-manual-v2' AND m.state='ready' AND m.options->>'cohort_hash'=c.manifest_sha256 AND (SELECT count(*)=100 AND bool_and(w.id BETWEEN 2001 AND 2100 AND w.unitek_id=-910000-(w.id-2001) AND w.armits_id=w.unitek_id AND cm.unitek_id=w.unitek_id AND cm.armits_id=w.armits_id) FROM dev_stand.app_cohort_member cm JOIN dev_stand.well w ON w.id=cm.well_id WHERE cm.version=m.dataset_version), m.options->>'cohort_hash',(m.options->'options'->>'as_of')::timestamptz FROM dev_stand.dev_seed_manifest m JOIN dev_stand.app_cohort c ON c.version=m.dataset_version WHERE m.target_id=$1`, target).Scan(&valid, &cohort, &cutoff)
	if e != nil || !valid {
		return fmt.Errorf("ready exact dev100 target required")
	}
	var foreign bool
	e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='dev_dataset' AND (c.relname NOT IN ('registry','telemetry','identity','live_binding') OR c.relkind<>'v'))`).Scan(&foreign)
	if e != nil {
		return e
	}
	if foreign {
		return fmt.Errorf("unexpected dev_dataset relation")
	}
	if _, e = tx.Exec(ctx, "CREATE SCHEMA IF NOT EXISTS dev_dataset;REVOKE ALL ON SCHEMA dev_dataset FROM PUBLIC"); e != nil {
		return e
	}
	for _, role := range []string{reader, writer} {
		if role == "" {
			continue
		}
		var safe bool
		e = tx.QueryRow(ctx, `SELECT NOT has_schema_privilege(pg_roles.oid,'dev_stand','CREATE') AND NOT has_schema_privilege(pg_roles.oid,'dev_dataset','CREATE') AND NOT has_schema_privilege(pg_roles.oid,'dev_ingress','CREATE') AND NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolbypassrls AND NOT EXISTS(SELECT 1 FROM pg_auth_members WHERE member=pg_roles.oid) AND NOT EXISTS(SELECT 1 FROM pg_tables WHERE schemaname='dev_stand' AND (has_table_privilege(pg_roles.oid,format('%I.%I',schemaname,tablename),'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege(pg_roles.oid,format('%I.%I',schemaname,tablename),'SELECT,INSERT,UPDATE,REFERENCES'))) AND NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='dev_dataset' AND (has_table_privilege(pg_roles.oid,c.oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege(pg_roles.oid,c.oid,'INSERT,UPDATE,REFERENCES'))) FROM pg_roles WHERE rolname=$1`, role).Scan(&safe)
		if e != nil || !safe {
			return fmt.Errorf("dedicated nonprivileged live roles required")
		}
	}
	if _, e = tx.Exec(ctx, `INSERT INTO dev_ingress.live_state(target_id,cohort_hash,recipe_hash,seed_cutoff,committed_until)VALUES($1,$2,$3,$4,$4) ON CONFLICT DO NOTHING`, target, cohort, recipe, cutoff); e != nil {
		return e
	}
	if e = tx.QueryRow(ctx, `SELECT count(*)=1 AND bool_and(target_id=$1 AND cohort_hash=$2 AND recipe_hash=$3 AND seed_cutoff=$4) FROM dev_ingress.live_state`, target, cohort, recipe, cutoff).Scan(&valid); e != nil || !valid {
		return fmt.Errorf("live binding conflict")
	}
	if _, e = tx.Exec(ctx, devLiveViewsSQL); e != nil {
		return e
	}
	if reader != "" {
		name := pgx.Identifier{reader}.Sanitize()
		var safe bool
		if e = tx.QueryRow(ctx, `SELECT NOT has_schema_privilege($1,'dev_ingress','CREATE') AND NOT has_table_privilege($1,'dev_ingress.live_state','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') AND NOT has_any_column_privilege($1,'dev_ingress.live_state','SELECT,INSERT,UPDATE,REFERENCES') AND NOT has_table_privilege($1,'dev_ingress.live_measurement','SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') AND NOT has_any_column_privilege($1,'dev_ingress.live_measurement','SELECT,INSERT,UPDATE,REFERENCES')`, reader).Scan(&safe); e != nil || !safe {
			return fmt.Errorf("reader has upstream rights")
		}
		if _, e = tx.Exec(ctx, "GRANT USAGE ON SCHEMA dev_dataset TO "+name+";GRANT SELECT ON dev_dataset.registry,dev_dataset.telemetry,dev_dataset.identity TO "+name+";ALTER ROLE "+name+" SET default_transaction_read_only=on"); e != nil {
			return e
		}
	}
	if writer != "" {
		name := pgx.Identifier{writer}.Sanitize()
		var safe bool
		e = tx.QueryRow(ctx, `SELECT NOT has_table_privilege($1,'dev_ingress.live_measurement','UPDATE,TRUNCATE,REFERENCES,TRIGGER') AND NOT has_any_column_privilege($1,'dev_ingress.live_measurement','UPDATE,REFERENCES') AND NOT has_table_privilege($1,'dev_ingress.live_state','INSERT,DELETE,TRUNCATE,REFERENCES,TRIGGER') AND NOT has_any_column_privilege($1,'dev_ingress.live_state','INSERT,REFERENCES') AND NOT EXISTS(SELECT 1 FROM pg_attribute a WHERE a.attrelid='dev_ingress.live_state'::regclass AND a.attnum>0 AND NOT a.attisdropped AND a.attname NOT IN ('committed_until','last_tick_at','status','error_code','skipped_until') AND has_column_privilege($1,a.attrelid,a.attnum,'UPDATE'))`, writer).Scan(&safe)
		if e != nil {
			return fmt.Errorf("check legacy writer privileges: %w", e)
		}
		if !safe {
			return fmt.Errorf("writer has broader upstream rights")
		}

		// Policies bind the writer to provisioned identity, independent of session settings.
		for _, table := range []string{"live_state", "live_measurement"} {
			policy := pgx.Identifier{"dev_writer_" + table}.Sanitize()
			if _, e = tx.Exec(ctx, "DROP POLICY IF EXISTS "+policy+" ON dev_ingress."+table); e != nil {
				return e
			}
			var ddl string
			if e = tx.QueryRow(ctx, `SELECT format('CREATE POLICY %I ON dev_ingress.%I TO %I USING(target_id=%L::uuid AND recipe_hash=%L) WITH CHECK(target_id=%L::uuid AND recipe_hash=%L)',$1::text,$2::text,$3::text,$4::text,$5::text,$4::text,$5::text)`, "dev_writer_"+table, table, writer, target, recipe).Scan(&ddl); e != nil {
				return e
			}
			if _, e = tx.Exec(ctx, ddl); e != nil {
				return e
			}
		}
		if _, e = tx.Exec(ctx, "GRANT USAGE ON SCHEMA dev_dataset,dev_ingress TO "+name+";GRANT SELECT ON dev_dataset.live_binding,dev_ingress.live_state,dev_ingress.live_measurement TO "+name+";GRANT INSERT,DELETE ON dev_ingress.live_measurement TO "+name+";GRANT UPDATE(committed_until,last_tick_at,status,error_code,skipped_until) ON dev_ingress.live_state TO "+name); e != nil {
			return e
		}
	}
	if len(bindings) == 1 {
		if e = initializeDevLiveCheckpoint(ctx, tx, target, recipe, cutoff, bindings[0]); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}

const devLiveViewsSQL = `
CREATE SCHEMA IF NOT EXISTS dev_dataset;
CREATE OR REPLACE VIEW dev_dataset.registry AS SELECT w.id AS well_id,w.unitek_id,w.armits_id,w.ngdu,w.department,w.well_number AS number,w.active,w.archived_at FROM dev_stand.app_cohort_member m JOIN dev_stand.well w ON w.id=m.well_id WHERE m.version='dev100-v1';
CREATE OR REPLACE VIEW dev_dataset.live_binding AS SELECT s.target_id,m.dataset_version,s.cohort_hash,s.seed_cutoff,s.recipe_hash FROM dev_ingress.live_state s JOIN dev_stand.dev_seed_manifest m ON m.target_id=s.target_id JOIN dev_stand.app_cohort c ON c.version=m.dataset_version WHERE m.state='ready' AND m.dataset_version='dev100-v1' AND m.recipe_version='dev-manual-v2' AND m.options->>'cohort_hash'=s.cohort_hash AND c.manifest_sha256=s.cohort_hash AND (m.options->'options'->>'as_of')::timestamptz=s.seed_cutoff AND (SELECT count(*)=100 AND bool_and(w.id BETWEEN 2001 AND 2100 AND w.unitek_id=-910000-(w.id-2001) AND w.armits_id=w.unitek_id AND cm.unitek_id=w.unitek_id AND cm.armits_id=w.armits_id) FROM dev_stand.app_cohort_member cm JOIN dev_stand.well w ON w.id=cm.well_id WHERE cm.version=m.dataset_version);
CREATE OR REPLACE VIEW dev_dataset.telemetry AS SELECT r.well_id,r.unitek_id,t.measured_at,t.values FROM dev_stand.telemetry_measurement t JOIN dev_dataset.registry r ON t.well_id='pulse:'||r.well_id::text JOIN dev_dataset.live_binding b ON true WHERE t.source_id='dev_seed_v2' AND t.measured_at<b.seed_cutoff UNION ALL SELECT r.well_id,r.unitek_id,t.measured_at,t.values FROM dev_ingress.live_measurement t JOIN dev_dataset.registry r ON r.well_id=t.well_id JOIN dev_dataset.live_binding b ON (t.target_id,t.recipe_hash)=(b.target_id,b.recipe_hash) JOIN dev_ingress.live_state s ON s.target_id=t.target_id WHERE t.measured_at<=s.committed_until AND NOT EXISTS(SELECT 1 FROM dev_stand.telemetry_measurement old WHERE old.well_id='pulse:'||r.well_id::text AND old.measured_at=t.measured_at AND old.source_id='dev_seed_v2');
CREATE OR REPLACE VIEW dev_dataset.identity AS SELECT m.target_id,m.dataset_version,m.options->>'cohort_hash' AS cohort_hash,(m.options->'options'->>'as_of')::timestamptz AS as_of,'dev_seed_v2'::text AS origin,GREATEST(s.seed_cutoff,s.committed_until) AS available_until,'dev_live_v1'::text AS live_origin,s.recipe_hash,s.status AS live_status FROM dev_stand.dev_seed_manifest m JOIN dev_dataset.live_binding b ON b.target_id=m.target_id JOIN dev_ingress.live_state s ON s.target_id=b.target_id WHERE m.state='ready';
REVOKE ALL ON SCHEMA dev_dataset FROM PUBLIC;
REVOKE ALL ON dev_dataset.registry,dev_dataset.telemetry,dev_dataset.identity,dev_dataset.live_binding FROM PUBLIC;

`
