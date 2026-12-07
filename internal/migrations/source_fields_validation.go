package migrations

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
)

//go:embed source_fields.sql
var sourceFieldsSchema string

func validateSourceFieldsSchema(ctx context.Context, tx pgx.Tx) error {
	for _, column := range []struct{ name, kind, nullable string }{{"source_id", "text", "NO"}, {"profile_version", "integer", "NO"}, {"well_id", "bigint", "NO"}, {"field_id", "text", "NO"}, {"measured_at", "timestamp with time zone", "NO"}, {"value_type", "text", "NO"}, {"value", "jsonb", "NO"}, {"quality", "text", "NO"}} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='source_attribute' AND column_name=$1 AND data_type=$2 AND is_nullable=$3)`, column.name, column.kind, column.nullable).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("invalid source_attribute column %s", column.name)
		}
	}
	for _, index := range []string{"source_attribute_pkey", "source_attribute_history", "telemetry_measurement_source_well_time"} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index WHERE indexrelid=to_regclass($1) AND indisvalid AND indisready)`, index).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("missing source field index %s", index)
		}
	}
	var valid bool
	if e := tx.QueryRow(ctx, `SELECT count(*)=2 FROM pg_constraint WHERE conrelid='source_attribute'::regclass AND contype='f' AND convalidated`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("invalid source attribute foreign keys")
	}
	return nil
}
