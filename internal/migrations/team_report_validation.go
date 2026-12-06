package migrations

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
)

//go:embed team_report.sql
var teamReportSchema string

func validateTeamReportSchema(ctx context.Context, tx pgx.Tx) error {
	for _, column := range []struct{ name, kind, nullable string }{
		{"source_id", "text", "NO"}, {"event_id", "text", "NO"}, {"occurred_at", "timestamp with time zone", "NO"}, {"recorded_at", "timestamp with time zone", "NO"},
		{"actor_account_id", "bigint", "NO"}, {"actor_kind", "text", "NO"}, {"action", "text", "NO"}, {"object_id", "text", "NO"}, {"app_scope", "text", "NO"},
		{"cohort_version", "text", "NO"}, {"org_kind", "text", "NO"}, {"payload_hash", "bytea", "NO"}, {"synthetic", "boolean", "NO"},
		{"task_id", "bigint", "YES"}, {"ngdu_id", "bigint", "YES"}, {"department_id", "bigint", "YES"},
	} {
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='employee_work_event' AND column_name=$1 AND data_type=$2 AND is_nullable=$3)`, column.name, column.kind, column.nullable).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("invalid employee work event column %s", column.name)
		}
	}
	var valid bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='employee_work_event' AND column_name='recorded_at' AND column_default='now()')`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("invalid employee work event registration default")
	}
	for _, index := range []struct {
		name    string
		columns []string
		options []int16
		primary bool
	}{
		{"employee_work_event_pkey", []string{"source_id", "event_id"}, []int16{0, 0}, true},
		{"employee_work_event_actor_time", []string{"actor_account_id", "occurred_at", "source_id", "event_id"}, []int16{0, 3, 0, 0}, false},
		{"employee_work_event_retention", []string{"occurred_at"}, []int16{0}, false},
	} {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index i JOIN pg_class c ON c.oid=i.indexrelid JOIN pg_am am ON am.oid=c.relam WHERE i.indexrelid=to_regclass($1) AND i.indrelid='employee_work_event'::regclass AND i.indisvalid AND i.indisready AND i.indislive AND i.indimmediate AND i.indisprimary=$4 AND i.indisunique=$4 AND i.indpred IS NULL AND i.indexprs IS NULL AND i.indnatts=i.indnkeyatts AND am.amname='btree' AND ARRAY(SELECT a.attname::text FROM unnest(i.indkey)WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.num ORDER BY k.ord)=$2::text[] AND ARRAY(SELECT o FROM unnest(i.indoption)o)=$3::smallint[])`, index.name, index.columns, index.options, index.primary).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("invalid employee work event index %s", index.name)
		}
	}
	for _, foreign := range []struct{ column, table, target, deleteAction string }{
		{"actor_account_id", "auth_user", "id", "r"}, {"task_id", "ua_task", "task_id", "n"},
	} {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid='employee_work_event'::regclass AND c.contype='f' AND c.convalidated AND NOT c.condeferrable AND c.confrelid=to_regclass($2) AND c.confdeltype::text=$4 AND c.confupdtype='a' AND c.confmatchtype='s' AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey)WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.num ORDER BY k.ord)=ARRAY[$1]::text[] AND ARRAY(SELECT a.attname::text FROM unnest(c.confkey)WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.confrelid AND a.attnum=k.num ORDER BY k.ord)=ARRAY[$3]::text[])`, foreign.column, foreign.table, foreign.target, foreign.deleteAction).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("invalid employee work event foreign key %s", foreign.column)
		}
	}
	for _, predicate := range []string{
		"CHECK (((char_length(source_id) >= 1) AND (char_length(source_id) <= 160)))",
		"CHECK (((char_length(event_id) >= 1) AND (char_length(event_id) <= 160)))",
		"CHECK ((actor_kind = 'personal'::text))",
		"CHECK ((action = ANY (ARRAY['create'::text, 'start'::text, 'complete'::text, 'cancel'::text, 'reopen'::text, 'reassign'::text, 'edit'::text, 'link'::text, 'unlink'::text])))",
		"CHECK (((char_length(object_id) >= 1) AND (char_length(object_id) <= 500)))",
		"CHECK ((app_scope = ANY (ARRAY['research'::text, 'cohort'::text])))",
		"CHECK ((org_kind = ANY (ARRAY['organization'::text, 'ngdu'::text, 'department'::text])))",
		"CHECK ((octet_length(payload_hash) = 32))",
		"CHECK ((((app_scope = 'research'::text) AND (cohort_version = ''::text)) OR ((app_scope = 'cohort'::text) AND (cohort_version <> ''::text))))",
		"CHECK ((((org_kind = 'organization'::text) AND (ngdu_id IS NULL) AND (department_id IS NULL)) OR ((org_kind = 'ngdu'::text) AND (ngdu_id IS NOT NULL) AND (department_id IS NULL)) OR ((org_kind = 'department'::text) AND (ngdu_id IS NOT NULL) AND (department_id IS NOT NULL))))",
	} {
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='employee_work_event'::regclass AND contype='c' AND convalidated AND pg_get_constraintdef(oid)=$1)`, predicate).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("invalid employee work event check %s", predicate)
		}
	}
	return nil
}
