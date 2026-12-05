package migrations

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func validateUADeviationTasksSchema(ctx context.Context, tx pgx.Tx) error {
	for _, table := range []string{"ua_deviation_case", "ua_deviation_task", "telemetry_observation", "ua_deviation_observation"} {
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, table).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("missing deviation table %s", table)
		}
	}
	// The open-case slot and observation identities are concurrency constraints.
	for _, index := range []string{"ua_deviation_case_pkey", "ua_deviation_case_open_task_id_key", "ua_deviation_task_pkey", "telemetry_observation_author_id_request_id_key", "ua_deviation_observation_live"} {
		var valid bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_index WHERE indexrelid=to_regclass($1) AND indisunique AND indisvalid AND indisready)`, index).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return fmt.Errorf("missing unique deviation-task index %s", index)
		}
	}
	var valid bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_trigger WHERE tgrelid='ua_task'::regclass AND tgname='ua_deviation_state' AND tgenabled='O')`).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return fmt.Errorf("missing deviation state guard")
	}
	return nil
}
