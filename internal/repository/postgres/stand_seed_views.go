package postgres

import (
	"context"
	"fmt"

	"github.com/effitech-pulse/pulse-backend/internal/domain"
	"github.com/jackc/pgx/v5"
)

func publishStandViewsTx(ctx context.Context, tx pgx.Tx, b domain.StandSeedBinding, reader, writer string) error {
	var foreign bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='stand_seed_dataset' AND (c.relname NOT IN ('registry','live_binding','identity','telemetry','producer_budget') OR c.relkind<>'v')) OR EXISTS(SELECT 1 FROM stand_seed_ingress.live_state WHERE target_id<>$1 OR recipe_hash<>$2)`, b.TargetID, b.RecipeSHA256).Scan(&foreign); e != nil {
		return e
	}
	if foreign {
		return fmt.Errorf("foreign stand publication")
	}
	var literal string
	if e := tx.QueryRow(ctx, `SELECT quote_literal($1::text)`, b.TargetID).Scan(&literal); e != nil {
		return e
	}
	// All views fail closed when source configuration or immutable/current external binding drifts.
	sql := `CREATE OR REPLACE VIEW stand_seed_dataset.live_binding WITH(security_barrier=true) AS
 SELECT u.target_id,u.binding->>'dataset_version' AS dataset_version,u.binding->>'owned_cohort_version' AS cohort_version,u.binding->>'owned_cohort_sha256' AS cohort_hash,
 u.binding->>'active_cohort_version' AS active_cohort_version,u.binding->>'active_cohort_sha256' AS active_cohort_hash,u.binding->>'recipe_sha256' AS recipe_hash,u.binding->>'plan_sha256' AS plan_hash,
 (u.binding->>'epoch')::timestamptz AS epoch,(u.binding->>'t0')::timestamptz AS seed_cutoff,1000::integer AS expected_count,u.source_id,(u.binding->>'source_profile_version')::integer AS source_profile_version,u.binding->>'source_config_sha256' AS source_config_sha256
 FROM dev_stand.stand_seed_upstream_binding u JOIN dev_stand.telemetry_source s ON s.id=u.source_id
 JOIN dev_stand.app_cohort c ON c.version=u.binding->>'owned_cohort_version' JOIN dev_stand.app_cohort a ON a.version=u.binding->>'active_cohort_version'
 WHERE u.target_id=` + literal + `::uuid AND s.archived_at IS NULL AND s.config=u.source_config AND s.config->>'status'='running'
 AND c.expected_count=1000 AND c.manifest_sha256=u.binding->>'owned_cohort_sha256' AND a.expected_count=1100 AND a.manifest_sha256=u.binding->>'active_cohort_sha256'
 AND (SELECT count(*)=1000 AND bool_and(w.unitek_id=m.unitek_id AND w.armits_id=m.armits_id AND cm.unitek_id=m.unitek_id AND cm.armits_id=m.armits_id AND am.unitek_id=m.unitek_id AND am.armits_id=m.armits_id) FROM stand_seed_ingress.member m JOIN dev_stand.well w ON w.id=m.well_id JOIN dev_stand.app_cohort_member cm ON cm.version=c.version AND cm.well_id=m.well_id JOIN dev_stand.app_cohort_member am ON am.version=a.version AND am.well_id=m.well_id WHERE m.target_id=u.target_id);
 CREATE OR REPLACE VIEW stand_seed_dataset.registry WITH(security_barrier=true) AS
 WITH registry AS MATERIALIZED (SELECT m.ordinal,m.well_id,m.unitek_id,m.armits_id,w.ngdu,w.department,w.well_number AS number,w.active,w.archived_at FROM stand_seed_ingress.member m JOIN dev_stand.well w ON w.id=m.well_id JOIN stand_seed_dataset.live_binding b ON b.target_id=m.target_id) SELECT * FROM registry;
 CREATE OR REPLACE VIEW stand_seed_dataset.identity WITH(security_barrier=true) AS
 SELECT b.*,b.seed_cutoff AS as_of,'stand_seed_v1'::text AS origin,s.committed_until AS available_until,'stand_live_v1'::text AS live_origin,s.status AS live_status,s.last_tick_at,s.error_code FROM stand_seed_dataset.live_binding b JOIN stand_seed_ingress.live_state s ON s.target_id=b.target_id AND s.recipe_hash=b.recipe_hash AND s.cohort_hash=b.cohort_hash AND s.plan_hash=b.plan_hash;
 CREATE OR REPLACE VIEW stand_seed_dataset.telemetry WITH(security_barrier=true) AS
 WITH binding AS MATERIALIZED(SELECT * FROM stand_seed_dataset.identity)
 SELECT m.well_id,r.unitek_id,m.measured_at,m.values,m.quality,m.content_sha256 FROM stand_seed_ingress.live_measurement m JOIN stand_seed_ingress.member r ON r.target_id=m.target_id AND r.well_id=m.well_id JOIN binding b ON b.target_id=m.target_id AND b.recipe_hash=m.recipe_hash WHERE m.measured_at<=b.available_until;
 CREATE OR REPLACE VIEW stand_seed_dataset.producer_budget WITH(security_barrier=true) AS
 SELECT b.target_id,b.recipe_hash,(SELECT count(*) FROM stand_seed_ingress.live_measurement m WHERE m.target_id=b.target_id AND m.recipe_hash=b.recipe_hash) AS measurement_rows,pg_total_relation_size('stand_seed_ingress.live_measurement'::regclass)+pg_total_relation_size('stand_seed_ingress.measurement_ack'::regclass) AS upstream_bytes FROM stand_seed_dataset.live_binding b;
 REVOKE ALL ON ALL TABLES IN SCHEMA stand_seed_dataset FROM PUBLIC;`
	if _, e := tx.Exec(ctx, sql); e != nil {
		return e
	}
	for _, role := range []string{reader, writer} {
		if role == "" {
			continue
		}
		var safe bool
		e := tx.QueryRow(ctx, `SELECT NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolbypassrls AND NOT has_database_privilege(pg_roles.oid,current_database(),'CREATE') AND NOT EXISTS(SELECT 1 FROM pg_auth_members WHERE member=pg_roles.oid) AND NOT EXISTS(SELECT 1 FROM pg_namespace n WHERE n.nspname !~ '^pg_' AND n.nspname<>'information_schema' AND has_schema_privilege(pg_roles.oid,n.oid,'CREATE')) AND NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname !~ '^pg_' AND n.nspname NOT IN ('information_schema','stand_seed_dataset','stand_seed_ingress') AND c.relkind IN ('r','p','v','m') AND (has_table_privilege(pg_roles.oid,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege(pg_roles.oid,c.oid,'SELECT,INSERT,UPDATE,REFERENCES'))) FROM pg_roles WHERE rolname=$1`, role).Scan(&safe)
		if e != nil || !safe {
			return fmt.Errorf("dedicated nonprivileged stand roles required")
		}
	}
	// A dedicated role cannot inherit unrelated sequence access or broad view grants.
	for _, role := range []string{reader, writer} {
		if role == "" {
			continue
		}
		var safe bool
		e := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname !~ '^pg_' AND n.nspname<>'information_schema' AND CASE WHEN c.relkind='S' THEN has_sequence_privilege($1,c.oid,'USAGE,SELECT,UPDATE') ELSE false END)
 AND NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='stand_seed_dataset' AND c.relkind='v' AND (has_table_privilege($1,c.oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege($1,c.oid,'INSERT,UPDATE,REFERENCES')))
 AND ($1<>$2 OR NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p','v','m') AND ((n.nspname='stand_seed_ingress' AND c.relname NOT IN ('live_state','live_measurement')) OR (n.nspname='stand_seed_dataset' AND c.relname NOT IN ('registry','live_binding','producer_budget'))) AND (has_table_privilege($1,c.oid,'SELECT') OR has_any_column_privilege($1,c.oid,'SELECT'))))`, role, writer).Scan(&safe)
		if e != nil {
			return fmt.Errorf("check dedicated stand privileges: %w", e)
		}
		if !safe {
			return fmt.Errorf("dedicated stand role has unrelated privileges")
		}
	}
	if reader != "" {
		var safe bool
		e := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='stand_seed_ingress' AND c.relkind='r' AND (has_table_privilege($1,c.oid,'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege($1,c.oid,'SELECT,INSERT,UPDATE,REFERENCES'))) AND NOT has_table_privilege($1,'stand_seed_dataset.producer_budget','SELECT') AND NOT has_any_column_privilege($1,'stand_seed_dataset.producer_budget','SELECT')`, reader).Scan(&safe)
		if e != nil || !safe {
			return fmt.Errorf("reader has ingress privileges")
		}
		name := pgx.Identifier{reader}.Sanitize()
		if _, e = tx.Exec(ctx, "GRANT USAGE ON SCHEMA stand_seed_dataset TO "+name+";GRANT SELECT ON stand_seed_dataset.registry,stand_seed_dataset.live_binding,stand_seed_dataset.identity,stand_seed_dataset.telemetry TO "+name+";ALTER ROLE "+name+" SET default_transaction_read_only=on"); e != nil {
			return e
		}
	}
	if writer != "" {
		var safe bool
		e := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='stand_seed_ingress' AND c.relkind='r' AND (has_table_privilege($1,c.oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR EXISTS(SELECT 1 FROM pg_attribute a WHERE a.attrelid=c.oid AND a.attnum>0 AND NOT a.attisdropped AND (has_column_privilege($1,c.oid,a.attnum,'INSERT') AND NOT(c.relname='live_measurement' AND a.attname IN ('target_id','recipe_hash','well_id','measured_at','values','quality','content_sha256')) OR has_column_privilege($1,c.oid,a.attnum,'UPDATE') AND NOT(c.relname='live_state' AND a.attname IN ('committed_until','last_tick_at','status','error_code'))))))`, writer).Scan(&safe)
		if e != nil {
			return fmt.Errorf("check stand writer privileges: %w", e)
		}
		if !safe {
			return fmt.Errorf("writer has broader stand privileges")
		}
		for _, table := range []string{"live_state", "live_measurement"} {
			name := pgx.Identifier{"stand_writer_" + table}.Sanitize()
			if _, e = tx.Exec(ctx, "DROP POLICY IF EXISTS "+name+" ON stand_seed_ingress."+table); e != nil {
				return e
			}
			var ddl string
			if e = tx.QueryRow(ctx, `SELECT format('CREATE POLICY %I ON stand_seed_ingress.%I TO %I USING(target_id=%L::uuid AND recipe_hash=%L) WITH CHECK(target_id=%L::uuid AND recipe_hash=%L)',$1::text,$2::text,$3::text,$4::text,$5::text,$4::text,$5::text)`, "stand_writer_"+table, table, writer, b.TargetID, b.RecipeSHA256).Scan(&ddl); e != nil {
				return e
			}
			if _, e = tx.Exec(ctx, ddl); e != nil {
				return e
			}
		}
		name := pgx.Identifier{writer}.Sanitize()
		if _, e = tx.Exec(ctx, "GRANT USAGE ON SCHEMA stand_seed_dataset,stand_seed_ingress TO "+name+";GRANT SELECT ON stand_seed_dataset.live_binding,stand_seed_dataset.registry,stand_seed_dataset.producer_budget,stand_seed_ingress.live_state,stand_seed_ingress.live_measurement TO "+name+";GRANT INSERT(target_id,recipe_hash,well_id,measured_at,values,quality,content_sha256) ON stand_seed_ingress.live_measurement TO "+name+";GRANT UPDATE(committed_until,last_tick_at,status,error_code) ON stand_seed_ingress.live_state TO "+name); e != nil {
			return e
		}
	}
	return nil
}
