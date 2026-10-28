package migrations

import (
	"context"
	"fmt"
	"testing"
)

func TestDevLineageRejectsForeignBeforeDDL(t *testing.T) {
	for _, tc := range []struct{ name, sql string }{
		{"org-only20", `INSERT INTO backend_schema_migration(version) VALUES(20)`},
		{"demo17", `INSERT INTO backend_schema_migration(version) VALUES(17)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := rbacMigrationDB(t)
			ctx := context.Background()
			if _, e := p.Exec(ctx, tc.sql); e != nil {
				t.Fatal(e)
			}
			var before, after string
			const snapshot = `SELECT string_agg(table_name,',' ORDER BY table_name) FROM information_schema.tables WHERE table_schema=current_schema()`
			if e := p.QueryRow(ctx, snapshot).Scan(&before); e != nil {
				t.Fatal(e)
			}
			if e := Apply(ctx, p); e == nil {
				t.Fatal("foreign lineage accepted")
			}
			if e := p.QueryRow(ctx, snapshot).Scan(&after); e != nil || before != after {
				t.Fatal("DDL changed", before, after, e)
			}
		})
	}
}

func TestDevSchemaCanonicalAndIdempotent(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	for i := 0; i < 2; i++ {
		if e := Apply(ctx, p); e != nil {
			t.Fatal(e)
		}
	}
	var ready bool
	if e := p.QueryRow(ctx, `SELECT to_regclass('work_record') IS NOT NULL AND to_regclass('dev_seed_manifest') IS NOT NULL AND EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=22) AND EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='auth_user' AND column_name='workplace_ngdu_id')`).Scan(&ready); e != nil || !ready {
		t.Fatal(ready, e)
	}
}

func TestDevUpgrade19AndWorks20PreservesExistingProfiles(t *testing.T) {
	for _, version := range []int{19, 20} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			p := rbacMigrationDB(t)
			ctx := context.Background()
			schemas := []string{rbacSchema, employeeProfilesSchema, equipmentPassportsSchema, notificationsSchema}
			if version == 20 {
				schemas = append(schemas, workRecordsSchema)
			}
			for _, s := range schemas {
				if _, e := p.Exec(ctx, s); e != nil {
					t.Fatal(e)
				}
			}
			if _, e := p.Exec(ctx, `INSERT INTO auth_user(login,name,password_hash,role,scope,workplace_division)VALUES('preserved','Старый профиль','hash','viewer','{"funds":["presentation"]}','Legacy')`); e != nil {
				t.Fatal(e)
			}
			var before, after string
			const fingerprint = `SELECT md5((to_jsonb(u)-'first_name'-'last_name'-'middle_name'-'birth_date'-'workplace_ngdu_id'-'workplace_department_id')::text) FROM auth_user u WHERE login='preserved'`
			if e := p.QueryRow(ctx, fingerprint).Scan(&before); e != nil {
				t.Fatal(e)
			}
			for i := 0; i < 2; i++ {
				if e := Apply(ctx, p); e != nil {
					t.Fatal(e)
				}
			}
			if e := p.QueryRow(ctx, fingerprint).Scan(&after); e != nil || before != after {
				t.Fatal(before, after, e)
			}
		})
	}
}
