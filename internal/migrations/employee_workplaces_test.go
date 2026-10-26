package migrations

import (
	"context"
	"testing"
)

func TestEmployeeWorkplacesMigrationAndConstraints(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `INSERT INTO ngdu(id,name) VALUES(0,'Zero'),(-1,'Negative');INSERT INTO department(id,name) VALUES(-1,'CDNG');INSERT INTO auth_user(login,name,password_hash,role,scope,workplace_division) VALUES('workplace','Person','hash','viewer','{"funds":[]}','Legacy')`); e != nil {
		t.Fatal(e)
	}
	var ngdu, dept *int64
	if e := p.QueryRow(ctx, `SELECT workplace_ngdu_id,workplace_department_id FROM auth_user WHERE login='workplace'`).Scan(&ngdu, &dept); e != nil || ngdu != nil || dept != nil {
		t.Fatal(ngdu, dept, e)
	}
	for _, q := range []string{`UPDATE auth_user SET workplace_department_id=-1`, `UPDATE auth_user SET workplace_ngdu_id=999`, `UPDATE auth_user SET workplace_ngdu_id=0,workplace_department_id=999`} {
		if _, e := p.Exec(ctx, q); e == nil {
			t.Fatal("invalid reference accepted", q)
		}
	}
	if _, e := p.Exec(ctx, `UPDATE auth_user SET workplace_ngdu_id=0,workplace_department_id=-1`); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	for _, q := range []string{`DELETE FROM ngdu WHERE id=0`, `DELETE FROM department WHERE id=-1`} {
		if _, e := p.Exec(ctx, q); e == nil {
			t.Fatal("used reference deleted")
		}
	}
	if e := p.QueryRow(ctx, `SELECT workplace_ngdu_id,workplace_department_id FROM auth_user WHERE login='workplace'`).Scan(&ngdu, &dept); e != nil || ngdu == nil || *ngdu != 0 || dept == nil || *dept != -1 {
		t.Fatal(ngdu, dept, e)
	}
}

func TestEmployeeWorkplaces19To20Atomic(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
	if _, e := p.Exec(ctx, `ALTER TABLE auth_user DROP COLUMN workplace_ngdu_id,DROP COLUMN workplace_department_id;DELETE FROM backend_schema_migration WHERE version=20;CREATE TABLE auth_user_workplace_ngdu_idx(block boolean)`); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e == nil {
		t.Fatal("index conflict accepted")
	}
	var partial bool
	if e := p.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='auth_user' AND column_name='workplace_ngdu_id') OR EXISTS(SELECT 1 FROM backend_schema_migration WHERE version=20)`).Scan(&partial); e != nil || partial {
		t.Fatal("partial DDL", partial, e)
	}
	if _, e := p.Exec(ctx, `DROP TABLE auth_user_workplace_ngdu_idx`); e != nil {
		t.Fatal(e)
	}
	if e := Apply(ctx, p); e != nil {
		t.Fatal(e)
	}
}
