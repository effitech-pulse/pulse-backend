package migrations

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// featureMigration применяется по собственному ID независимо от max(version).
type featureMigration struct {
	Version  int
	SQL      string
	Validate func(context.Context, pgx.Tx) error
}

var featureMigrations = []featureMigration{{Version: 28, SQL: uaSchema, Validate: validateUASchema}}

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
	for _, table := range []string{"ua_activation", "ua_policy_notice", "ua_enrollment", "ua_employee_grant", "ua_admin_event", "ua_task", "ua_task_event", "ua_task_command", "ua_task_result_link", "ua_source_fact", "ua_intent", "ua_intent_delivery", "ua_ingest_day", "ua_ingest_rate", "ua_outcome", "ua_eligibility_day", "ua_coverage_day", "ua_capture_outbox", "ua_feedback", "ua_feedback_close", "ua_subject_erasure", "ua_collector_state"} {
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
	var valid bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='ua_activation' AND column_name='restore_ready') AND EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname='ua_employee_grant_viewer') AND EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname='ua_task_result_live') AND EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='ua_employee_grant'::regclass AND contype='c')`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("incomplete UA columns/indexes/constraints")
	}
	return nil
}
