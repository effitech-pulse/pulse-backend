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
	for _, column := range []struct{ name, kind string }{
		{"source_id", "text"}, {"event_id", "text"}, {"occurred_at", "timestamp with time zone"}, {"recorded_at", "timestamp with time zone"},
		{"actor_account_id", "bigint"}, {"actor_kind", "text"}, {"action", "text"}, {"object_id", "text"}, {"app_scope", "text"},
		{"cohort_version", "text"}, {"org_kind", "text"}, {"payload_hash", "bytea"}, {"synthetic", "boolean"},
	} {
		var present bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='employee_work_event' AND column_name=$1 AND data_type=$2 AND is_nullable='NO')`, column.name, column.kind).Scan(&present); err != nil {
			return err
		}
		if !present {
			return fmt.Errorf("invalid employee work event column %s", column.name)
		}
	}
	var valid bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('employee_work_event_pkey') AND indisprimary AND indisvalid AND indisready) AND EXISTS(SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('employee_work_event_actor_time') AND indisvalid AND indisready) AND EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='employee_work_event' AND column_name='payload_hash' AND data_type='bytea' AND is_nullable='NO') AND (SELECT count(*) FROM pg_constraint WHERE conrelid='employee_work_event'::regclass AND contype='c' AND convalidated)>=10`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("invalid employee work event schema")
	}
	return nil
}
