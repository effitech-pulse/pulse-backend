// Package migrations управляет явным принятием схемы PostgreSQL.
package migrations

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed schema.sql
var initialSchema string

//go:embed integrations.sql
var integrationSchema string

//go:embed well_identity.sql
var wellIdentitySchema string

//go:embed manual_checks.sql
var manualChecksSchema string

//go:embed reviews.sql
var reviewsSchema string

//go:embed fund_type.sql
var fundTypeSchema string

//go:embed access.sql
var accessSchema string

//go:embed well_lifecycle.sql
var wellLifecycleSchema string

//go:embed cohort.sql
var cohortSchema string

//go:embed ml_snapshot.sql
var snapshotSchema string

//go:embed run_scope.sql
var runScopeSchema string

//go:embed file_inputs.sql
var fileInputsSchema string

//go:embed file_jobs.sql
var fileJobsSchema string

//go:embed cohort_jobs.sql
var cohortJobsSchema string

//go:embed collection_jobs.sql
var collectionJobsSchema string

//go:embed rbac.sql
var rbacSchema string

//go:embed employee_profiles.sql
var employeeProfilesSchema string

//go:embed equipment_passports.sql
var equipmentPassportsSchema string

//go:embed notifications.sql
var notificationsSchema string

//go:embed work_records.sql
var workRecordsSchema string

//go:embed employee_workplaces.sql
var employeeWorkplacesSchema string

//go:embed dev_seed.sql
var devSeedSchema string

//go:embed source_removal.sql
var sourceRemovalSchema string

//go:embed run_admission.sql
var runAdmissionSchema string

//go:embed dev_live.sql
var devLiveSchema string

//go:embed employee_personal.sql
var employeePersonalSchema string

//go:embed operating_states.sql
var operatingStatesSchema string

//go:embed ua.sql
var uaSchema string

//go:embed ua_task_wells.sql
var uaTaskWellsSchema string

//go:embed stand_seed.sql
var standSeedSchema string

//go:embed model_alert_tasks.sql
var modelAlertTasksSchema string

//go:embed deviations.sql
var deviationsSchema string

//go:embed ua_deviation_tasks.sql
var uaDeviationTasksSchema string

// CurrentVersion соответствует последней additive migration.
const CurrentVersion = 35

// Apply создаёт схему новой БД или принимает БД на проверенном Alembic head.
func Apply(ctx context.Context, pool *pgxpool.Pool) error {
	return applyWithFeatures(ctx, pool, featureMigrations)
}

func applyWithFeatures(ctx context.Context, pool *pgxpool.Pool, features []featureMigration) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "SELECT pg_advisory_xact_lock(74019322)"); err != nil {
		return err
	}
	if err = validateLineage(ctx, tx); err != nil {
		return err
	}
	var present bool
	if err = tx.QueryRow(ctx, "SELECT to_regclass('well') IS NOT NULL").Scan(&present); err != nil {
		return err
	}
	if present {
		var hasVersion bool
		if err = tx.QueryRow(ctx, "SELECT to_regclass('alembic_version') IS NOT NULL").Scan(&hasVersion); err != nil {
			return err
		}
		if !hasVersion {
			return fmt.Errorf("existing database has no Alembic version; refusing automatic adoption")
		}
		var version string
		if err = tx.QueryRow(ctx, "SELECT version_num FROM alembic_version").Scan(&version); err != nil {
			return err
		}
		if version != "0012_ml_run_drift" {
			return fmt.Errorf("database is at unsupported revision %s", version)
		}
	} else {
		if _, err = tx.Exec(ctx, initialSchema); err != nil {
			return err
		}
	}
	const recordMigration = `
		CREATE TABLE IF NOT EXISTS backend_schema_migration (
			version integer PRIMARY KEY,
			applied_at timestamptz NOT NULL DEFAULT now()
		);
		INSERT INTO backend_schema_migration(version)
		VALUES (1) ON CONFLICT DO NOTHING`
	if _, err = tx.Exec(ctx, recordMigration); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, integrationSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, wellIdentitySchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, manualChecksSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, reviewsSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, fundTypeSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, accessSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, wellLifecycleSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, cohortSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, snapshotSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, runScopeSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, fileInputsSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, fileJobsSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, cohortJobsSchema); err != nil {
		return err
	}
	if _, err = tx.Exec(ctx, collectionJobsSchema); err != nil {
		return err
	}
	var hasRBAC bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=16)").Scan(&hasRBAC); err != nil {
		return err
	}
	if !hasRBAC {
		if _, err = tx.Exec(ctx, rbacSchema); err != nil {
			return err
		}
	}
	var hasProfiles bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=17)").Scan(&hasProfiles); err != nil {
		return err
	}
	if !hasProfiles {
		if _, err = tx.Exec(ctx, employeeProfilesSchema); err != nil {
			return err
		}
	}
	var hasPassports bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=18)").Scan(&hasPassports); err != nil {
		return err
	}
	if !hasPassports {
		if _, err = tx.Exec(ctx, equipmentPassportsSchema); err != nil {
			return err
		}
	}
	var hasNotifications bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=19)").Scan(&hasNotifications); err != nil {
		return err
	}
	if !hasNotifications {
		if _, err = tx.Exec(ctx, notificationsSchema); err != nil {
			return err
		}
	}
	var hasWorks bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=20)").Scan(&hasWorks); err != nil {
		return err
	}
	if !hasWorks {
		if _, err = tx.Exec(ctx, workRecordsSchema); err != nil {
			return err
		}
	}
	var hasWorkplaces bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=21)").Scan(&hasWorkplaces); err != nil {
		return err
	}
	if !hasWorkplaces {
		if _, err = tx.Exec(ctx, employeeWorkplacesSchema); err != nil {
			return err
		}
	}
	var hasDev bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=22)").Scan(&hasDev); err != nil {
		return err
	}
	if !hasDev {
		if _, err = tx.Exec(ctx, devSeedSchema); err != nil {
			return err
		}
	}
	var hasRemoval bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=23)").Scan(&hasRemoval); err != nil {
		return err
	}
	if !hasRemoval {
		if _, err = tx.Exec(ctx, sourceRemovalSchema); err != nil {
			return err
		}
	}
	var hasAdmission bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=24)").Scan(&hasAdmission); err != nil {
		return err
	}
	if !hasAdmission {
		if _, err = tx.Exec(ctx, runAdmissionSchema); err != nil {
			return err
		}
	}
	var hasLive bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=25)").Scan(&hasLive); err != nil {
		return err
	}
	if !hasLive {
		if _, err = tx.Exec(ctx, devLiveSchema); err != nil {
			return err
		}
	}
	var hasPersonal bool
	if err = tx.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=26)").Scan(&hasPersonal); err != nil {
		return err
	}
	if !hasPersonal {
		if _, err = tx.Exec(ctx, employeePersonalSchema); err != nil {
			return err
		}
	}
	if err = applyFeatureMigrations(ctx, tx, features); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// validateLineage проверяет известные маркеры до выполнения любых DDL.
func validateLineage(ctx context.Context, tx pgx.Tx) error {
	var present bool
	if err := tx.QueryRow(ctx, "SELECT to_regclass('backend_schema_migration') IS NOT NULL").Scan(&present); err != nil {
		return err
	}
	if !present {
		return nil
	}
	var version int
	if err := tx.QueryRow(ctx, "SELECT COALESCE(max(version),0) FROM backend_schema_migration").Scan(&version); err != nil {
		return err
	}
	if version > CurrentVersion {
		return fmt.Errorf("unsupported backend schema version %d", version)
	}
	checks := []struct {
		version       int
		table, column string
	}{
		{27, "operating_timeline", "revision"}, {27, "operating_interval", "work_ref"}, {27, "operating_event", "after_payload"}, {27, "operating_receipt", "payload"}, {26, "auth_user", "first_name"}, {26, "auth_user", "last_name"}, {26, "auth_user", "middle_name"}, {26, "auth_user", "birth_date"}, {17, "auth_user", "profile_revision"}, {18, "equipment_passport_preview", "id"},
		{19, "notification_fact", "id"}, {20, "work_record", "id"}, {20, "work_receipt", "id"},
		{20, "equipment_passport_preview", "work_generation"}, {21, "auth_user", "workplace_ngdu_id"},
		{21, "auth_user", "workplace_department_id"}, {22, "dev_seed_manifest", "target_id"}, {22, "dev_seed_operation", "request_id"}, {23, "telemetry_source", "archived_at"}, {24, "ml_run", "execution_started_at"},
	}
	for _, c := range checks {
		var marked, valid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=$1), EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$2 AND column_name=$3)`, c.version, c.table, c.column).Scan(&marked, &valid); err != nil {
			return err
		}
		if marked && !valid {
			return fmt.Errorf("incompatible schema lineage at %d: missing %s.%s; use a fresh dev database or compatible restore", c.version, c.table, c.column)
		}
	}
	var markedLive, validLive bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=25),current_schema()<>'dev_stand' OR (to_regclass('dev_ingress.live_state') IS NOT NULL AND to_regclass('dev_ingress.live_measurement') IS NOT NULL)`).Scan(&markedLive, &validLive); err != nil {
		return err
	}
	if markedLive && !validLive {
		return fmt.Errorf("incompatible schema25 live ingress lineage")
	}
	return nil
}

func validateStandSeedSchema(ctx context.Context, tx pgx.Tx) error {
	var valid bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='app_cohort' AND column_name='expected_count' AND is_nullable='NO') AND to_regclass('stand_seed_manifest') IS NOT NULL AND to_regclass('stand_seed_object') IS NOT NULL AND to_regclass('stand_seed_operation') IS NOT NULL AND to_regclass('stand_seed_context_binding') IS NOT NULL AND to_regclass('stand_seed_source_binding') IS NOT NULL AND to_regclass('stand_seed_model_checkpoint') IS NOT NULL AND to_regclass('stand_seed_upstream_binding') IS NOT NULL AND EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid='app_cohort'::regclass AND tgname='app_cohort_immutable' AND tgenabled='O')`).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("invalid stand seed schema lineage")
	}
	for _, key := range []struct {
		table, kind string
		columns     []string
	}{
		{"stand_seed_operation", "p", []string{"target_id", "operation_key"}},
		{"stand_seed_operation", "u", []string{"request_id"}},
		{"stand_seed_object", "p", []string{"target_id", "kind", "object_key"}},
		{"stand_seed_object", "u", []string{"kind", "object_id"}},
		{"stand_seed_context_binding", "p", []string{"active_version", "actor_id"}},
		{"stand_seed_upstream_binding", "p", []string{"target_id"}},
		{"stand_seed_upstream_binding", "u", []string{"source_id"}},
	} {
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid=to_regclass($1) AND c.contype::text=$2 AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.num ORDER BY k.ord)=$3::text[])`, key.table, key.kind, key.columns).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("missing stand seed identity key %s", key.table)
		}
	}
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='app_cohort' AND column_name='expected_count' AND data_type='integer' AND column_default='100') AND EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='app_cohort'::regclass AND contype='c' AND convalidated AND pg_get_constraintdef(oid)='CHECK (((expected_count >= 1) AND (expected_count <= 10000)))')`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("invalid stand seed expected count constraint")
	}
	for _, table := range []string{"stand_seed_manifest", "stand_seed_object", "stand_seed_source_binding", "stand_seed_context_binding", "stand_seed_operation", "stand_seed_upstream_binding"} {
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid=to_regclass($1) AND NOT tgisinternal AND tgenabled='O')`, table).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("missing stand seed mutation guard %s", table)
		}
	}
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='telemetry_measurement'::regclass AND conname='telemetry_stand_seed_attribution' AND contype='c' AND convalidated) AND (current_schema()<>'dev_stand' OR (to_regclass('stand_seed_ingress.member') IS NOT NULL AND to_regclass('stand_seed_ingress.live_state') IS NOT NULL AND to_regclass('stand_seed_ingress.live_measurement') IS NOT NULL AND to_regclass('stand_seed_ingress.input_hold') IS NOT NULL))`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("invalid stand seed upstream lineage")
	}
	if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('telemetry_stand_seed_owned') AND indisvalid AND indisready)
 AND (current_schema()<>'dev_stand' OR (
 (SELECT count(*)=2 FROM pg_index WHERE indexrelid IN(to_regclass('stand_seed_ingress.stand_seed_measurement_time'),to_regclass('stand_seed_ingress.stand_seed_active_hold')) AND indisvalid AND indisready)
 AND (SELECT count(*)=3 FROM pg_trigger WHERE NOT tgisinternal AND tgenabled='O' AND (tgrelid,tgname) IN ((to_regclass('stand_seed_ingress.live_state'),'stand_seed_state_guard'),(to_regclass('stand_seed_ingress.live_measurement'),'stand_seed_measurement_guard'),(to_regclass('stand_seed_ingress.input_hold'),'stand_seed_hold_guard')))))`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("incomplete stand seed ownership/retention indexes or guards")
	}
	if err = tx.QueryRow(ctx, `SELECT current_schema()<>'dev_stand' OR (
 to_regclass('stand_seed_ingress.measurement_ack') IS NOT NULL
 AND NOT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema='stand_seed_ingress' AND table_name='live_measurement' AND column_name IN ('acknowledged_at','acknowledged_content_sha256'))
 AND (SELECT count(*)=5 FROM information_schema.columns WHERE table_schema='stand_seed_ingress' AND table_name='measurement_ack' AND is_nullable='NO' AND ((column_name='target_id' AND data_type='uuid') OR (column_name='well_id' AND data_type='bigint') OR (column_name IN ('measured_at','acknowledged_at') AND data_type='timestamp with time zone') OR (column_name='acknowledged_content_sha256' AND data_type='bytea')))
 AND EXISTS(SELECT 1 FROM pg_class WHERE oid=to_regclass('stand_seed_ingress.measurement_ack') AND relrowsecurity)
 AND EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('stand_seed_ingress.measurement_ack') AND contype='p' AND convalidated AND pg_get_constraintdef(oid)='PRIMARY KEY (target_id, well_id, measured_at)')
 AND EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('stand_seed_ingress.measurement_ack') AND contype='f' AND convalidated AND confrelid=to_regclass('stand_seed_ingress.live_measurement') AND confdeltype='c' AND pg_get_constraintdef(oid)='FOREIGN KEY (target_id, well_id, measured_at) REFERENCES stand_seed_ingress.live_measurement(target_id, well_id, measured_at) ON DELETE CASCADE')
 AND EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass('stand_seed_ingress.measurement_ack') AND contype='c' AND convalidated AND pg_get_constraintdef(oid)='CHECK ((octet_length(acknowledged_content_sha256) = 32))')
 AND EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid=to_regclass('stand_seed_ingress.measurement_ack') AND tgname='stand_seed_ack_guard' AND tgenabled='O' AND tgtype=31 AND tgfoid=to_regprocedure('stand_seed_ingress.guard_ack()')))`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("incompatible stand seed storage layout: compact ACK ledger required")
	}

	return nil
}
