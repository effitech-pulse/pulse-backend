package migrations

import (
	"context"
	"testing"
)

func TestEmployeePersonalMigration25To26RepeatAndLineage(t *testing.T) {
	p := rbacMigrationDB(t)
	ctx := context.Background()
	if err := Apply(ctx, p); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Exec(ctx, `ALTER TABLE auth_user DROP COLUMN first_name,DROP COLUMN last_name,DROP COLUMN middle_name,DROP COLUMN birth_date; DELETE FROM backend_schema_migration WHERE version=26; INSERT INTO auth_user(login,name,password_hash,role,scope)VALUES('personal','Legacy unparsed name','hash','viewer','{"funds":["operational"],"ngdus":null,"departments":null}')`); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := p.QueryRow(ctx, `SELECT to_jsonb(u)::text FROM auth_user u WHERE login='personal'`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, p); err != nil {
		t.Fatal(err)
	}
	var unchanged, empty bool
	if err := p.QueryRow(ctx, `SELECT (to_jsonb(u)-'first_name'-'last_name'-'middle_name'-'birth_date')=$1::jsonb, first_name IS NULL AND last_name IS NULL AND middle_name IS NULL AND birth_date IS NULL FROM auth_user u WHERE login='personal'`, before).Scan(&unchanged, &empty); err != nil || !unchanged || !empty {
		t.Fatal(unchanged, empty, err)
	}
	if _, err := p.Exec(ctx, `UPDATE auth_user SET first_name='Иван',birth_date='2000-02-29' WHERE login='personal'`); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, p); err != nil {
		t.Fatal(err)
	}
	var date string
	if err := p.QueryRow(ctx, `SELECT to_char(birth_date,'YYYY-MM-DD') FROM auth_user WHERE login='personal'`).Scan(&date); err != nil || date != "2000-02-29" {
		t.Fatal(date, err)
	}
	if _, err := p.Exec(ctx, `ALTER TABLE auth_user DROP COLUMN birth_date`); err != nil {
		t.Fatal(err)
	}
	if err := Apply(ctx, p); err == nil {
		t.Fatal("marked schema26 with missing column accepted")
	}
}
