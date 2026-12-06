package integration

import (
	"context"
	"github.com/effitech-pulse/pulse-backend/internal/migrations"
	"testing"
)

func TestUATaskReviewMigrationRejectsDrift(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"reason_policy", `ALTER TABLE ua_task_submission_resolution DROP CONSTRAINT ua_task_submission_resolution_check`},
		{"guard_body", `CREATE OR REPLACE FUNCTION ua_task_review_history_guard()RETURNS trigger LANGUAGE plpgsql AS $$BEGIN IF TG_OP='DELETE' THEN RETURN OLD;END IF;RETURN NEW;END$$`},
		{"attempt_identity", `ALTER TABLE ua_task_submission DROP CONSTRAINT ua_task_submission_task_id_attempt_no_key`},
		{"resolution_identity", `ALTER TABLE ua_task_submission_resolution DROP CONSTRAINT ua_task_submission_resolution_pkey`},
		{"snapshot_type", `ALTER TABLE ua_task_submission ALTER COLUMN snapshot TYPE text`},
		{"immutable_guard", `DROP TRIGGER ua_task_submission_immutable ON ua_task_submission`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := testDB(t)
			ctx := context.Background()
			if _, e := p.Exec(ctx, tc.sql); e != nil {
				t.Fatal(e)
			}
			if e := migrations.Apply(ctx, p); e == nil {
				t.Fatal("schema37 accepted incompatible review schema")
			}
		})
	}
}

func TestUATaskReviewMigrationStartsWithoutBackfill(t *testing.T) {
	p := testDB(t)
	ctx := context.Background()
	if _, e := p.Exec(ctx, `DROP TABLE ua_task_submission_resolution,ua_task_submission,ua_task_review_tracking;DROP FUNCTION ua_task_review_history_guard();DELETE FROM backend_schema_migration WHERE version=37;INSERT INTO ua_task(visibility,status,title,due_date,org_kind,app_scope,cohort_version,terminal_at)VALUES('managed','completed','Историческое','2026-11-05','organization','research','',now())`); e != nil {
		t.Fatal(e)
	}
	if e := migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var initial string
	if e := p.QueryRow(ctx, `SELECT started_at::text FROM ua_task_review_tracking`).Scan(&initial); e != nil {
		t.Fatal(e)
	}
	if e := migrations.Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var n int
	var retried string
	if e := p.QueryRow(ctx, `SELECT count(*) FROM ua_task_submission`).Scan(&n); e != nil || n != 0 {
		t.Fatal(n, e)
	}
	if e := p.QueryRow(ctx, `SELECT started_at::text FROM ua_task_review_tracking`).Scan(&retried); e != nil || retried != initial {
		t.Fatal(initial, retried, e)
	}
}
