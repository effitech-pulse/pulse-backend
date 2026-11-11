package migrations

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

func validateModelAlertTasksSchema(ctx context.Context, tx pgx.Tx) error {
	for table, columns := range map[string][]struct{ name, typ, nullable, defaultValue string }{
		"ua_task":             {{"source_kind", "text", "NO", "'manual'::text"}, {"priority", "text", "NO", "'normal'::text"}, {"assignment_required", "boolean", "NO", "false"}, {"completion_conclusion", "text", "YES", ""}, {"source_cohort_version", "text", "YES", ""}},
		"ua_task_event":       {{"actor_kind", "text", "NO", "'personal'::text"}},
		"ua_model_task_state": {{"app_scope", "text", "NO", ""}, {"cohort_version", "text", "NO", ""}, {"source_cohort_version", "text", "NO", ""}, {"well_id", "bigint", "NO", ""}, {"last_run_id", "bigint", "NO", "0"}, {"last_alert_id", "bigint", "YES", ""}, {"open_task_id", "bigint", "YES", ""}, {"pending_from_run_id", "bigint", "YES", ""}, {"routing_reason", "text", "YES", ""}, {"updated_at", "timestamp with time zone", "NO", "now()"}},
		"ua_model_task_alert": {{"alert_id", "bigint", "NO", ""}, {"task_id", "bigint", "YES", ""}, {"run_id", "bigint", "NO", ""}, {"well_id", "bigint", "NO", ""}, {"app_scope", "text", "NO", ""}, {"cohort_version", "text", "NO", ""}, {"source_cohort_version", "text", "NO", ""}, {"verdict", "text", "NO", ""}, {"recorded_at", "timestamp with time zone", "NO", "now()"}},
	} {
		for _, column := range columns {
			var ok bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name=$2 AND data_type=$3 AND is_nullable=$4 AND coalesce(column_default,'')=$5)`, table, column.name, column.typ, column.nullable, column.defaultValue).Scan(&ok); e != nil {
				return e
			}
			if !ok {
				return fmt.Errorf("invalid model task column %s.%s", table, column.name)
			}
		}
	}
	for _, fk := range []struct{ table, column, target, targetColumn, deleteAction string }{
		{"ua_model_task_state", "last_alert_id", "ml_alert", "id", "r"}, {"ua_model_task_state", "open_task_id", "ua_task", "task_id", "n"}, {"ua_model_task_alert", "alert_id", "ml_alert", "id", "r"}, {"ua_model_task_alert", "task_id", "ua_task", "task_id", "n"}, {"ua_model_task_alert", "run_id", "ml_run", "id", "r"},
	} {
		var ok bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid=to_regclass($1) AND c.contype='f' AND c.convalidated AND c.confrelid=to_regclass($3) AND c.confdeltype::text=$5 AND c.conkey=ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid=c.conrelid AND attname=$2)] AND c.confkey=ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid=c.confrelid AND attname=$4)])`, fk.table, fk.column, fk.target, fk.targetColumn, fk.deleteAction).Scan(&ok); e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("invalid model task foreign key %s.%s", fk.table, fk.column)
		}
	}
	for name, terms := range map[string][]string{
		"ua_model_task_open":       {"UNIQUE INDEX", "(app_scope, cohort_version, source_cohort_version, well_id)", "source_kind = 'model_alert'::text", "assigned", "in_progress", "assignee_id IS NOT NULL"},
		"ua_model_task_alert_task": {"(task_id, alert_id)"}, "ua_model_task_pending": {"(app_scope, cohort_version, source_cohort_version, well_id, run_id)", "task_id IS NULL"},
	} {
		var definition string
		if e := tx.QueryRow(ctx, `SELECT indexdef FROM pg_indexes WHERE schemaname=current_schema() AND indexname=$1`, name).Scan(&definition); e != nil {
			return e
		}
		for _, term := range terms {
			if !strings.Contains(definition, term) {
				return fmt.Errorf("invalid model task index %s", name)
			}
		}
	}
	for _, key := range []struct{ table, name, kind string }{
		{"ua_model_task_state", "ua_model_task_state_pkey", "p"}, {"ua_model_task_state", "ua_model_task_state_open_task_id_key", "u"}, {"ua_model_task_alert", "ua_model_task_alert_pkey", "p"},
		{"ua_task", "ua_model_task_source", "c"}, {"ua_task", "ua_task_source_kind_check", "c"}, {"ua_task", "ua_task_priority_check", "c"}, {"ua_task", "ua_task_completion_conclusion_check", "c"}, {"ua_task_event", "ua_task_event_actor_kind_check", "c"}, {"ua_task_event", "ua_task_event_action_check", "c"}, {"ua_model_task_alert", "ua_model_task_alert_verdict_check", "c"}, {"ua_model_task_state", "ua_model_task_state_routing_reason_check", "c"},
	} {
		var ok bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass($1) AND conname=$2 AND contype::text=$3 AND convalidated)`, key.table, key.name, key.kind).Scan(&ok); e != nil {
			return e
		}
		if !ok {
			return fmt.Errorf("missing model task constraint %s", key.name)
		}
	}

	for _, enum := range []struct {
		table, column, constraint string
		values                    []string
	}{
		{"ua_task", "source_kind", "ua_task_source_kind_check", []string{"manual", "model_alert"}},
		{"ua_task", "priority", "ua_task_priority_check", []string{"normal", "high"}},
		{"ua_task", "completion_conclusion", "ua_task_completion_conclusion_check", []string{"confirmed", "not_confirmed", "inconclusive"}},
		{"ua_task_event", "actor_kind", "ua_task_event_actor_kind_check", []string{"personal", "system", "unknown"}},
		{"ua_task_event", "action", "ua_task_event_action_check", []string{"create", "start", "complete", "cancel", "reopen", "reassign", "edit", "link", "unlink", "source_update"}},
		{"ua_model_task_alert", "verdict", "ua_model_task_alert_verdict_check", []string{"watch", "alert"}},
		{"ua_model_task_state", "routing_reason", "ua_model_task_state_routing_reason_check", []string{"owner_missing", "owner_ambiguous", "owner_inactive", "owner_out_of_scope", "manager_missing", "manager_ambiguous", "permissions_missing", "subject_erased"}},
	} {
		var expression string
		if e := tx.QueryRow(ctx, `SELECT pg_get_constraintdef(oid) FROM pg_constraint WHERE conrelid=to_regclass($1) AND conname=$2`, enum.table, enum.constraint).Scan(&expression); e != nil {
			return e
		}
		literals := make([]string, len(enum.values))
		for i, value := range enum.values {
			literals[i] = "'" + value + "'::text"
		}
		expected := "CHECK ((" + enum.column + " = ANY (ARRAY[" + strings.Join(literals, ", ") + "])))"
		if expression != expected {
			return fmt.Errorf("invalid model task enum %s", enum.constraint)
		}
	}
	var valid bool
	if e := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM ua_task t WHERE t.source_kind='model_alert' AND(t.terminal_at IS NULL OR t.terminal_at>=now()-interval '365 days') AND (t.well_id IS NULL OR (SELECT count(*) FROM ua_task_well w WHERE w.task_id=t.task_id)<>1))`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("invalid model task membership")
	}
	var binding bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid WHERE t.tgrelid='ua_model_task_alert'::regclass AND t.tgname='ua_model_task_alert_binding' AND t.tgenabled='O' AND p.proname='ua_model_task_alert_guard')`).Scan(&binding); e != nil {
		return e
	}
	if !binding {
		return fmt.Errorf("missing model task binding guard")
	}
	return nil
}
