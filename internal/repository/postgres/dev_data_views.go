package postgres

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// PublishDevReadViews публикует только три read-only проекции готового собственного набора.
func (r *Repository) PublishDevReadViews(ctx context.Context, target, reader string) error {
	tx, e := r.pool.Begin(ctx)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	var schema string
	var ready bool
	if e = tx.QueryRow(ctx, `SELECT current_schema(),EXISTS(SELECT 1 FROM dev_seed_manifest WHERE target_id=$1 AND state='ready')`, target).Scan(&schema, &ready); e != nil || schema != "dev_stand" || !ready {
		return fmt.Errorf("ready dev target required")
	}

	var foreign bool
	if e = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='dev_dataset' AND (c.relname NOT IN ('registry','telemetry','identity','live_binding') OR c.relkind<>'v'))`).Scan(&foreign); e != nil {
		return e
	}
	if foreign {
		return fmt.Errorf("unexpected dev_dataset relation; refusing publication")
	}
	if reader != "" {
		var safe bool
		if e = tx.QueryRow(ctx, `SELECT NOT rolsuper AND NOT rolcreatedb AND NOT rolcreaterole AND NOT rolbypassrls AND NOT EXISTS(SELECT 1 FROM pg_auth_members WHERE member=pg_roles.oid) AND NOT EXISTS(SELECT 1 FROM pg_tables WHERE schemaname='dev_stand' AND (has_table_privilege(pg_roles.oid,format('%I.%I',schemaname,tablename),'SELECT,INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege(pg_roles.oid,format('%I.%I',schemaname,tablename),'SELECT,INSERT,UPDATE,REFERENCES'))) AND NOT EXISTS(SELECT 1 FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='dev_dataset' AND (has_table_privilege(pg_roles.oid,c.oid,'INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER') OR has_any_column_privilege(pg_roles.oid,c.oid,'INSERT,UPDATE,REFERENCES'))) FROM pg_roles WHERE rolname=$1`, reader).Scan(&safe); e != nil || !safe {
			return fmt.Errorf("dedicated nonprivileged reader role required")
		}
	}
	if _, e = tx.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS dev_dataset;
 CREATE OR REPLACE VIEW dev_dataset.registry AS SELECT w.id AS well_id,w.unitek_id,w.armits_id,w.ngdu,w.department,w.well_number AS number,w.active,w.archived_at FROM dev_stand.app_cohort_member m JOIN dev_stand.well w ON w.id=m.well_id WHERE m.version='dev100-v1';
 CREATE OR REPLACE VIEW dev_dataset.telemetry AS SELECT r.well_id,r.unitek_id,t.measured_at,t.values FROM dev_stand.telemetry_measurement t JOIN dev_dataset.registry r ON t.well_id='pulse:'||r.well_id::text WHERE t.source_id='dev_seed_v2';
 CREATE OR REPLACE VIEW dev_dataset.identity AS SELECT target_id,dataset_version,options->>'cohort_hash' AS cohort_hash,(options->'options'->>'as_of')::timestamptz AS as_of,'dev_seed_v2'::text AS origin,(options->'options'->>'as_of')::timestamptz AS available_until,NULL::text AS live_origin,NULL::text AS recipe_hash,'frozen'::text AS live_status FROM dev_stand.dev_seed_manifest WHERE state='ready';
 REVOKE ALL ON SCHEMA dev_dataset FROM PUBLIC;REVOKE ALL ON dev_dataset.registry,dev_dataset.telemetry,dev_dataset.identity FROM PUBLIC`); e != nil {
		return e
	}
	if reader != "" {
		if _, e = tx.Exec(ctx, "GRANT USAGE ON SCHEMA dev_dataset TO "+pgx.Identifier{reader}.Sanitize()+"; GRANT SELECT ON dev_dataset.registry,dev_dataset.telemetry,dev_dataset.identity TO "+pgx.Identifier{reader}.Sanitize()); e != nil {
			return e
		}
	}
	return tx.Commit(ctx)
}

// ValidateDevReady запрещает запуск публичного API до завершения CLI bootstrap.
func (r *Repository) ValidateDevReady(ctx context.Context, target string) error {
	var ready bool
	if target == "" {
		return fmt.Errorf("DEV_DATASET_TARGET_ID required")
	}
	e := r.pool.QueryRow(ctx, `SELECT current_schema()='dev_stand' AND EXISTS(SELECT 1 FROM dev_seed_manifest WHERE dataset_version='dev100-v1' AND recipe_version='dev-manual-v2' AND target_id=$1 AND state='ready')`, target).Scan(&ready)
	if e != nil || !ready {
		return fmt.Errorf("ready canonical dev dataset target required")
	}
	return nil
}
