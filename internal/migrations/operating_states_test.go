package migrations

import (
	"context"
	"testing"
)

func TestOperatingMigrationFrom26(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var found bool
	if e := p.QueryRow(ctx, `SELECT to_regclass('operating_interval') IS NOT NULL`).Scan(&found); e != nil || !found {
		t.Fatalf("schema27 missing: %v", e)
	}
	if _, e := p.Exec(ctx, `DROP TABLE operating_event,operating_receipt,operating_interval,operating_timeline;DELETE FROM backend_schema_migration WHERE version=27`); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	var grants int
	if e := p.QueryRow(ctx, `SELECT count(*) FROM auth_role_permission WHERE permission_key LIKE 'operating_%'`).Scan(&grants); e != nil || grants != 0 {
		t.Fatalf("auto grants: %d %v", grants, e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO well(ngdu,department)VALUES(0,0);INSERT INTO operating_timeline(well_id,revision)VALUES(1,-1)`); e == nil {
		t.Fatal("negative revision accepted")
	}
}
