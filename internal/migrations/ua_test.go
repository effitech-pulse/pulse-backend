package migrations

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestUAMigrationSparseRegistry(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if e := applyWithFeatures(ctx, p, nil); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var off, empty bool
	if e := p.QueryRow(ctx, `SELECT NOT(tasks OR self_history OR collection OR manager_usage OR product OR feedback OR restore_ready),(SELECT count(*)=0 FROM ua_employee_grant) FROM ua_activation`).Scan(&off, &empty); e != nil || !off || !empty {
		t.Fatal(off, empty, e)
	}
	// Simulate late registration of an independent feature, not a production schema27.
	late := featureMigration{Version: 27, SQL: `CREATE TABLE ua_test_late27(id integer PRIMARY KEY); INSERT INTO ua_test_late27 VALUES(1)`, Validate: func(ctx context.Context, tx pgx.Tx) error {
		var n int
		return tx.QueryRow(ctx, `SELECT count(*) FROM ua_test_late27`).Scan(&n)
	}}
	registry := append(append([]featureMigration{}, featureMigrations...), late)
	for i := 0; i < 2; i++ {
		if e := applyWithFeatures(ctx, p, registry); e != nil {
			t.Fatal(e)
		}
	}
	var n int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM backend_schema_migration WHERE version IN(27,28)`).Scan(&n); e != nil || n != 2 {
		t.Fatal(n, e)
	}
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `ALTER TABLE ua_activation DROP COLUMN restore_ready`); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e == nil {
		t.Fatal("marked invalid UA lineage accepted")
	}
}

func TestUAMigration26WithEarlier27AndRepeat(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if e := applyWithFeatures(ctx, p, nil); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `CREATE TABLE ua_test_earlier27(id integer PRIMARY KEY); INSERT INTO ua_test_earlier27 VALUES(1);INSERT INTO backend_schema_migration(version) VALUES(27)`); e != nil {
		t.Fatal(e)
	}
	for i := 0; i < 2; i++ {
		if e := Apply(ctx, p); e != nil {
			t.Fatal(e)
		}
	}
	var n int
	var grants int
	var version int
	if e := p.QueryRow(ctx, `SELECT (SELECT count(*) FROM ua_test_earlier27),(SELECT count(*) FROM auth_role_permission WHERE permission_key LIKE 'ua.%'),(SELECT max(version) FROM backend_schema_migration)`).Scan(&n, &grants, &version); e != nil || n != 1 || grants != 0 || version != 28 {
		t.Fatal(n, grants, version, e)
	}
}

func TestUAMigrationRejectsMissingMandatorySourceMetadata(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `ALTER TABLE review_event DROP COLUMN source_recorded_at CASCADE`); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e == nil {
		t.Fatal("applied schema28 accepted without mandatory source attribution")
	}
}

func TestUAMigrationRejectsMissingCaptureMetadataAndIndex(t *testing.T) {
	for _, ddl := range []string{`ALTER TABLE file_job DROP COLUMN ua_origin CASCADE`, `DROP INDEX ua_capture_actor`, `ALTER TABLE ua_collector_state DROP COLUMN producer_role CASCADE`} {
		t.Run(ddl, func(t *testing.T) {
			p := rbacMigrationDB(t)
			ctx := context.Background()
			if e := Apply(ctx, p); e != nil {
				t.Fatal(e)
			}
			if _, e := p.Exec(ctx, ddl); e != nil {
				t.Fatal(e)
			}
			if e := Apply(ctx, p); e == nil {
				t.Fatal("invalid capture lineage accepted")
			}
		})
	}
}

func TestUAFeedbackMigrationRejectsIncompleteReceiptLineage(t *testing.T) {
	for _, ddl := range []string{"DROP TABLE ua_feedback_close", "ALTER TABLE ua_feedback DROP COLUMN app_scope", "ALTER TABLE ua_feedback_close DROP CONSTRAINT ua_feedback_close_pkey"} {
		t.Run(ddl, func(t *testing.T) {
			p := rbacMigrationDB(t)
			ctx := context.Background()
			if e := Apply(ctx, p); e != nil {
				t.Fatal(e)
			}
			if _, e := p.Exec(ctx, ddl); e != nil {
				t.Fatal(e)
			}
			if e := Apply(ctx, p); e == nil {
				t.Fatal("marked UA28 accepted incomplete feedback lineage")
			}
		})
	}
}

func TestUAMigrationRejectsMaintenanceAuthorityDrift(t *testing.T) {
	for _, ddl := range []string{"GRANT EXECUTE ON FUNCTION ua_maintenance_authority()TO PUBLIC", "DROP TABLE ua_erasure_work", "ALTER TABLE ua_activation DROP COLUMN ledger_digest CASCADE", "ALTER TABLE equipment_passport_receipt DISABLE TRIGGER equipment_passport_receipt_immutable"} {
		t.Run(ddl, func(t *testing.T) {
			p := rbacMigrationDB(t)
			ctx := context.Background()
			if e := Apply(ctx, p); e != nil {
				t.Fatal(e)
			}
			if _, e := p.Exec(ctx, ddl); e != nil {
				t.Fatal(e)
			}
			if e := Apply(ctx, p); e == nil {
				t.Fatal("unsafe maintenance lineage accepted")
			}
		})
	}
}
