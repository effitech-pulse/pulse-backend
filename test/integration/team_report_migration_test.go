package integration

import (
	"context"
	"testing"

	"github.com/effitech-pulse/pulse-backend/internal/migrations"
)

func TestTeamReportMigrationRejectsIdentityAndConstraintDrift(t *testing.T) {
	for _, tc := range []struct{ name, change string }{
		{"identity_extra_column", `ALTER TABLE employee_work_event DROP CONSTRAINT employee_work_event_pkey; ALTER TABLE employee_work_event ADD PRIMARY KEY(source_id,event_id,occurred_at)`},
		{"actor_index_wrong_order", `DROP INDEX employee_work_event_actor_time; CREATE INDEX employee_work_event_actor_time ON employee_work_event(occurred_at DESC,actor_account_id,source_id,event_id)`},
		{"actor_fk_cascade", `ALTER TABLE employee_work_event DROP CONSTRAINT employee_work_event_actor_account_id_fkey; ALTER TABLE employee_work_event ADD FOREIGN KEY(actor_account_id) REFERENCES auth_user(id) ON DELETE CASCADE`},
		{"payload_check_weakened", `ALTER TABLE employee_work_event DROP CONSTRAINT employee_work_event_payload_hash_check; ALTER TABLE employee_work_event ADD CHECK(octet_length(payload_hash)>=0)`},
		{"optional_column_wrong_type", `ALTER TABLE employee_work_event ALTER COLUMN ngdu_id TYPE text`},
		{"missing_recorded_default", `ALTER TABLE employee_work_event ALTER COLUMN recorded_at DROP DEFAULT`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testDB(t)
			ctx := context.Background()
			if err := migrations.Apply(ctx, p); err != nil {
				t.Fatal("ordinary retry", err)
			}
			if _, err := p.Exec(ctx, tc.change); err != nil {
				t.Fatal(err)
			}
			if err := migrations.Apply(ctx, p); err == nil {
				t.Fatal("marked migration36 accepted incompatible schema")
			}
		})
	}
}
