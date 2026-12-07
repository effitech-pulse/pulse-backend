package migrations

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

// featureMigration применяется по собственному ID независимо от max(version).
type featureMigration struct {
	Version  int
	SQL      string
	Validate func(context.Context, pgx.Tx) error
}

const operatingStatesMarker = "INSERT INTO backend_schema_migration(version) VALUES(27);\n"

var featureMigrations = []featureMigration{
	{Version: 27, SQL: strings.TrimSuffix(operatingStatesSchema, operatingStatesMarker), Validate: validateOperatingStatesSchema},
	{Version: 28, SQL: uaSchema, Validate: validateUASchema},
	{Version: 29, SQL: uaTaskWellsSchema, Validate: validateUATaskWellsSchema},
	{Version: 30, SQL: standSeedSchema, Validate: validateStandSeedSchema},
	{Version: 31, SQL: modelAlertTasksSchema, Validate: validateModelAlertTasksSchema},
	{Version: 32, SQL: deviationsSchema, Validate: validateDeviationsSchema},
	{Version: 33, SQL: uaDeviationTasksSchema, Validate: validateUADeviationTasksSchema},
	{Version: 34, SQL: sourceFieldsSchema, Validate: validateSourceFieldsSchema},
	{Version: 35, SQL: sourceCollisionsSchema, Validate: validateSourceCollisionsSchema},
	{Version: 36, SQL: teamReportSchema, Validate: validateTeamReportSchema},
	{Version: 37, SQL: taskReviewsSchema, Validate: validateTaskReviewsSchema},
	{Version: 38, SQL: telemetryLabelsSchema, Validate: validateTelemetryLabelsSchema},
}

// RegisteredVersions возвращает точные ID миграций текущего checkout, включая разрывы.
func RegisteredVersions() []int {
	versions := make([]int, 26, 26+len(featureMigrations))
	for i := range versions {
		versions[i] = i + 1
	}
	for _, migration := range featureMigrations {
		versions = append(versions, migration.Version)
	}
	slices.Sort(versions)
	return versions
}

func applyFeatureMigrations(ctx context.Context, tx pgx.Tx, registry []featureMigration) error {
	registry = slices.Clone(registry)
	slices.SortFunc(registry, func(a, b featureMigration) int { return a.Version - b.Version })
	previous := 26
	for _, m := range registry {
		if m.Version <= previous || m.Validate == nil {
			return fmt.Errorf("invalid additive migration registry")
		}
		previous = m.Version
		var marked bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=$1)`, m.Version).Scan(&marked); e != nil {
			return e
		}
		if !marked {
			if _, e := tx.Exec(ctx, m.SQL); e != nil {
				return fmt.Errorf("feature migration %d: %w", m.Version, e)
			}
			if _, e := tx.Exec(ctx, `INSERT INTO backend_schema_migration(version)VALUES($1)`, m.Version); e != nil {
				return e
			}
		}
		if e := m.Validate(ctx, tx); e != nil {
			return fmt.Errorf("feature lineage %d: %w", m.Version, e)
		}
	}
	return nil
}
func validateUASchema(ctx context.Context, tx pgx.Tx) error {
	for _, table := range []string{"ua_activation", "ua_policy_notice", "ua_enrollment", "ua_employee_grant", "ua_admin_event", "ua_task", "ua_task_event", "ua_task_command", "ua_task_result_link", "ua_source_fact", "ua_intent", "ua_intent_delivery", "ua_ingest_day", "ua_ingest_rate", "ua_outcome", "ua_eligibility_day", "ua_coverage_day", "ua_capture_outbox", "ua_feedback", "ua_feedback_close", "ua_erasure_work", "ua_erasure_task", "ua_operator_command", "ua_restore_checkpoint", "ua_subject_erasure", "ua_collector_state"} {
		var exists bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=current_schema() AND table_name=$1)`, table).Scan(&exists); e != nil {
			return e
		}
		if !exists {
			return fmt.Errorf("missing UA table %s", table)
		}
	}
	for table, columns := range map[string][]string{
		"manual_check":               {"actor_kind", "actor_account_id", "source_recorded_at", "ua_origin"},
		"review_event":               {"actor_kind", "actor_account_id", "source_recorded_at", "ua_origin"},
		"well_event":                 {"actor_kind", "actor_account_id", "source_recorded_at", "ua_origin"},
		"file_job":                   {"ua_actor_kind", "ua_origin"},
		"equipment_passport_receipt": {"ua_origin"},
		"ua_task_command":            {"ua_origin"},
		"ua_capture_outbox":          {"outcome_kind", "outcome_code", "origin_accepted_at", "source_actor_id", "policy_version", "app_scope", "cohort_version"},
		"ua_outcome":                 {"source_actor_id", "app_scope", "cohort_version"},
		"ua_eligibility_day":         {"app_scope", "cohort_version"},
		"ua_collector_state":         {"producer_role", "app_scope", "cohort_version", "process_id", "heartbeat_at"},
		"ua_intent":                  {"session_digest", "authz_epoch", "policy_version", "activation_generation", "app_scope", "cohort_version"},
		"ua_feedback":                {"app_scope", "cohort_version"},
		"ua_activation":              {"ledger_digest"},
		"ua_erasure_work":            {"subject_id", "request_id", "requested_at", "fingerprint", "ledger_sequence", "ledger_digest", "completed_at"},
		"ua_erasure_task":            {"subject_id", "task_id"},
		"ua_operator_command":        {"request_id", "action", "fingerprint", "receipt", "operator_id", "recorded_at"},
		"ua_restore_checkpoint":      {"restore_id", "generation", "policy_version", "ledger_sequence", "ledger_digest", "proof_digest", "prepared_at", "reconcile_done"},
		"ua_admin_event":             {"operator_id"},
		"ua_feedback_close":          {"actor_id", "request_id", "feedback_id", "closed_at"},
		"ua_coverage_day":            {"quota_gap", "degraded", "read_gap", "eligibility_gap"},
	} {
		for _, column := range columns {
			var exists bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name=$2)`, table, column).Scan(&exists); e != nil {
				return e
			}
			if !exists {
				return fmt.Errorf("missing UA source metadata %s.%s", table, column)
			}
		}
	}
	for _, index := range []string{"ua_feedback_actor_day", "ua_feedback_close_target", "ua_capture_actor", "ua_outcome_actor", "manual_check_ua_recover", "review_event_ua_recover", "well_event_ua_recover", "passport_receipt_ua_recover", "task_command_ua_recover", "file_job_ua_recover", "file_job_ua_final_recover"} {
		var exists bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname=$1)`, index).Scan(&exists); e != nil {
			return e
		}
		if !exists {
			return fmt.Errorf("missing UA capture index %s", index)
		}
	}
	// Receipt identity is bounded to the first close; aliases cannot grow per target.
	for _, key := range []struct {
		kind    string
		columns []string
	}{
		{"p", []string{"feedback_id"}}, {"u", []string{"actor_id", "request_id"}},
	} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid='ua_feedback_close'::regclass AND c.contype::text=$1 AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.num ORDER BY k.ord)=$2::text[])`, key.kind, key.columns).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("missing UA first-close identity bound")
		}
	}

	var maintenanceValid bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname=current_schema() AND p.proname='ua_maintenance_authority' AND NOT EXISTS(SELECT 1 FROM aclexplode(COALESCE(p.proacl,acldefault('f',p.proowner)))a WHERE a.grantee=0 AND a.privilege_type='EXECUTE'))AND EXISTS(SELECT 1 FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname=current_schema()AND p.proname='ua_origin_forget')AND EXISTS(SELECT 1 FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid WHERE t.tgrelid='equipment_passport_receipt'::regclass AND t.tgname='equipment_passport_receipt_immutable'AND t.tgenabled='O'AND p.proname='ua_receipt_origin_guard')AND EXISTS(SELECT 1 FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid WHERE t.tgrelid='ua_task_event'::regclass AND t.tgname='ua_task_event_immutable'AND t.tgenabled='O'AND p.proname='ua_task_history_guard')AND EXISTS(SELECT 1 FROM pg_trigger t WHERE t.tgrelid='auth_user'::regclass AND t.tgname='ua_reject_subject_reuse'AND t.tgenabled='O')`).Scan(&maintenanceValid); e != nil {
		return e
	}
	if !maintenanceValid {
		return fmt.Errorf("incomplete UA maintenance authority/origin lineage")
	}
	var valid bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='ua_activation' AND column_name='restore_ready') AND EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname='ua_employee_grant_viewer') AND EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname='ua_task_result_live') AND EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='ua_employee_grant'::regclass AND contype='c')`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("incomplete UA columns/indexes/constraints")
	}
	return nil
}
