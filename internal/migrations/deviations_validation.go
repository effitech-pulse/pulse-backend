package migrations

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func validateDeviationsSchema(ctx context.Context, tx pgx.Tx) error {
	for table, columns := range map[string]map[string]string{
		"deviation_pair":     {"pair_id": "text", "source_id": "text", "config": "jsonb", "enabled": "boolean"},
		"telemetry_setpoint": {"id": "bigint", "source_id": "text", "profile_version": "integer", "well_id": "bigint", "field_id": "text", "valid_from": "timestamp with time zone", "value": "double precision", "quality": "text"},
		"deviation_context":  {"token": "text", "actor_id": "bigint", "app_scope": "text", "cohort_version": "text", "snapshot": "jsonb", "expires_at": "timestamp with time zone"},
	} {
		for name, typ := range columns {
			var valid bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name=$2 AND data_type=$3 AND (is_nullable='NO' OR ($1='telemetry_setpoint' AND $2='value')))`, table, name, typ).Scan(&valid); e != nil {
				return e
			}
			if !valid {
				return fmt.Errorf("invalid deviation column %s.%s", table, name)
			}
		}
	}
	for _, index := range []string{"deviation_pair_pkey", "telemetry_setpoint_pkey", "telemetry_setpoint_source_id_well_id_field_id_valid_from_key", "telemetry_setpoint_history", "deviation_context_pkey", "deviation_context_expiry", "deviation_context_actor_expiry"} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_indexes WHERE schemaname=current_schema() AND indexname=$1)`, index).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("missing deviation index %s", index)
		}
	}
	for _, fk := range []struct{ table, column, target string }{{"deviation_pair", "source_id", "telemetry_source"}, {"telemetry_setpoint", "source_id", "telemetry_source"}, {"telemetry_setpoint", "well_id", "well"}, {"deviation_context", "actor_id", "auth_user"}} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid=to_regclass($1) AND c.contype='f' AND c.convalidated AND c.confrelid=to_regclass($3) AND c.conkey=ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid=c.conrelid AND attname=$2)])`, fk.table, fk.column, fk.target).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("invalid deviation foreign key %s.%s", fk.table, fk.column)
		}
	}
	return nil
}
