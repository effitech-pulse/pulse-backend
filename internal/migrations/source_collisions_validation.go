package migrations

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
)

//go:embed source_collisions.sql
var sourceCollisionsSchema string

func validateSourceCollisionsSchema(ctx context.Context, tx pgx.Tx) error {
	for _, column := range []struct{ name, kind string }{{"source_id", "text"}, {"well_id", "text"}, {"measured_at", "timestamp with time zone"}, {"values", "jsonb"}, {"quality", "text"}, {"profile_version", "integer"}, {"recorded_at", "timestamp with time zone"}} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='telemetry_source_collision' AND column_name=$1 AND data_type=$2 AND is_nullable='NO')`, column.name, column.kind).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("invalid source collision column %s", column.name)
		}
	}
	var valid bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('telemetry_source_collision_pkey') AND indisprimary AND indisvalid AND indisready)AND EXISTS(SELECT 1 FROM pg_class WHERE oid=to_regclass('telemetry_source_measurement')AND relkind='v')`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("invalid source collision identity/view")
	}
	return nil
}
