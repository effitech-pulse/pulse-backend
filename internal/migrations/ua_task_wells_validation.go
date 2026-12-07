package migrations

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

func validateUATaskWellsSchema(ctx context.Context, tx pgx.Tx) error {
	var valid bool
	if e := tx.QueryRow(ctx, `SELECT to_regclass('ua_task_well') IS NOT NULL`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("missing UA task membership")
	}
	for _, c := range []struct{ name, typ string }{{"task_id", "bigint"}, {"well_id", "bigint"}, {"position", "smallint"}} {
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='ua_task_well' AND column_name=$1 AND data_type=$2 AND is_nullable='NO')`, c.name, c.typ).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("invalid task membership column %s", c.name)
		}
	}
	for _, key := range []struct {
		kind    string
		columns []string
	}{{"p", []string{"task_id", "well_id"}}, {"u", []string{"task_id", "position"}}} {
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid='ua_task_well'::regclass AND c.contype::text=$1 AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.num ORDER BY k.ord)=$2::text[])`, key.kind, key.columns).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("missing task membership key")
		}
	}
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='ua_task_well'::regclass AND contype='f' AND convalidated AND confrelid='ua_task'::regclass AND confdeltype='r' AND conkey=ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid='ua_task_well'::regclass AND attname='task_id')] AND confkey=ARRAY[(SELECT attnum FROM pg_attribute WHERE attrelid='ua_task'::regclass AND attname='task_id')])`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("invalid task membership foreign key")
	}
	for _, expr := range []string{"CHECK ((well_id > 0))", "CHECK (((position >= 1) AND (position <= 100)))"} {
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid='ua_task_well'::regclass AND contype='c' AND convalidated AND replace(pg_get_constraintdef(oid),'"','')=$1)`, expr).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("missing task membership check %s", expr)
		}
	}
	if e := tx.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM ua_task t LEFT JOIN (SELECT task_id,count(*) n,min(well_id) well_id FROM ua_task_well GROUP BY task_id)m USING(task_id) WHERE (t.terminal_at IS NULL OR t.terminal_at>=now()-interval '365 days') AND NOT(t.visibility='personal' AND EXISTS(SELECT 1 FROM ua_subject_erasure e WHERE e.subject_id=t.creator_id OR e.subject_id=t.assignee_id)) AND t.well_id IS DISTINCT FROM CASE WHEN m.n=1 THEN m.well_id END)`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("inconsistent task membership projection")
	}
	return nil
}
