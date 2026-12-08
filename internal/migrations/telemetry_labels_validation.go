package migrations

import (
	"context"
	_ "embed"
	"fmt"

	"github.com/jackc/pgx/v5"
)

//go:embed telemetry_labels.sql
var telemetryLabelsSchema string

func validateTelemetryLabelsSchema(ctx context.Context, tx pgx.Tx) error {
	var valid bool
	if err := tx.QueryRow(ctx, `SELECT
 (SELECT count(*)=3 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='telemetry_observation' AND column_name IN ('label','confidence','supersedes_id'))
 AND (SELECT count(*)=2 FROM pg_constraint WHERE conrelid=to_regclass('telemetry_observation') AND contype='c' AND convalidated AND conname IN ('telemetry_observation_comment_check','telemetry_observation_label_check'))
 AND EXISTS(SELECT 1 FROM pg_index WHERE indexrelid=to_regclass('telemetry_observation_successor') AND indisunique AND indisvalid AND indisready)
 AND EXISTS(SELECT 1 FROM pg_index WHERE indrelid=to_regclass('telemetry_observation_withdrawal') AND indisprimary AND indisvalid)`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("invalid telemetry label schema")
	}
	return nil
}
