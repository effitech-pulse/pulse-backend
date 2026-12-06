package migrations

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

//go:embed task_reviews.sql
var taskReviewsSchema string

func validateTaskReviewsSchema(ctx context.Context, tx pgx.Tx) error {
	for table, columns := range map[string][]struct{ name, kind, nullable string }{
		"ua_task_review_tracking":       {{"id", "boolean", "NO"}, {"started_at", "timestamp with time zone", "NO"}},
		"ua_task_submission":            {{"submission_id", "bigint", "NO"}, {"task_id", "bigint", "NO"}, {"attempt_no", "bigint", "NO"}, {"attempt_number", "bigint", "YES"}, {"completion_revision", "bigint", "NO"}, {"submitted_at", "timestamp with time zone", "NO"}, {"submitted_by", "bigint", "YES"}, {"assignee_id", "bigint", "YES"}, {"snapshot", "jsonb", "NO"}},
		"ua_task_submission_resolution": {{"submission_id", "bigint", "NO"}, {"kind", "text", "NO"}, {"actor_id", "bigint", "YES"}, {"recorded_at", "timestamp with time zone", "NO"}, {"reason", "text", "YES"}, {"task_revision", "bigint", "NO"}, {"request_id", "uuid", "YES"}},
	} {
		for _, c := range columns {
			var valid bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name=$2 AND data_type=$3 AND is_nullable=$4)`, table, c.name, c.kind, c.nullable).Scan(&valid); e != nil {
				return e
			}
			if !valid {
				return fmt.Errorf("invalid task review column %s.%s", table, c.name)
			}
		}
	}
	for _, i := range []struct {
		name, table string
		columns     []string
		unique      bool
	}{
		{"ua_task_review_tracking_pkey", "ua_task_review_tracking", []string{"id"}, true},
		{"ua_task_submission_pkey", "ua_task_submission", []string{"submission_id"}, true},
		{"ua_task_submission_task_id_attempt_no_key", "ua_task_submission", []string{"task_id", "attempt_no"}, true},
		{"ua_task_submission_task_id_completion_revision_key", "ua_task_submission", []string{"task_id", "completion_revision"}, true},
		{"ua_task_submission_resolution_pkey", "ua_task_submission_resolution", []string{"submission_id"}, true},
		{"ua_task_submission_pending", "ua_task_submission", []string{"submitted_at", "submission_id"}, false},
		{"ua_task_submission_assignee", "ua_task_submission", []string{"assignee_id", "submitted_at", "submission_id"}, false},
		{"ua_task_submission_history", "ua_task_submission", []string{"task_id", "submission_id"}, false},
		{"ua_task_resolution_time", "ua_task_submission_resolution", []string{"recorded_at", "submission_id"}, false},
		{"ua_task_resolution_actor", "ua_task_submission_resolution", []string{"actor_id"}, false},
	} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index i WHERE i.indexrelid=to_regclass($1) AND i.indrelid=to_regclass($2) AND i.indisvalid AND i.indisready AND i.indisunique=$4 AND i.indpred IS NULL AND i.indexprs IS NULL AND ARRAY(SELECT a.attname::text FROM unnest(i.indkey)WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=i.indrelid AND a.attnum=k.num ORDER BY k.ord)=$3::text[])`, i.name, i.table, i.columns, i.unique).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("invalid task review identity/index %s", i.name)
		}
	}
	for _, f := range []struct{ table, column, target, targetColumn string }{
		{"ua_task_submission", "task_id", "ua_task", "task_id"}, {"ua_task_submission", "submitted_by", "auth_user", "id"}, {"ua_task_submission", "assignee_id", "auth_user", "id"}, {"ua_task_submission_resolution", "submission_id", "ua_task_submission", "submission_id"}, {"ua_task_submission_resolution", "actor_id", "auth_user", "id"},
	} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c WHERE c.conrelid=to_regclass($1) AND c.contype='f' AND c.convalidated AND NOT c.condeferrable AND c.confrelid=to_regclass($3) AND c.confdeltype='r' AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey)k(num) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.num)=ARRAY[$2]::text[] AND ARRAY(SELECT a.attname::text FROM unnest(c.confkey)k(num) JOIN pg_attribute a ON a.attrelid=c.confrelid AND a.attnum=k.num)=ARRAY[$4]::text[])`, f.table, f.column, f.target, f.targetColumn).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("invalid task review foreign key %s.%s", f.table, f.column)
		}
	}
	for _, g := range []struct{ table, trigger string }{{"ua_task_submission", "ua_task_submission_immutable"}, {"ua_task_submission_resolution", "ua_task_resolution_immutable"}} {
		var valid bool
		if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid WHERE t.tgrelid=to_regclass($1) AND t.tgname=$2 AND t.tgenabled='O' AND t.tgtype=27 AND p.oid=to_regprocedure('ua_task_review_history_guard()'))`, g.table, g.trigger).Scan(&valid); e != nil {
			return e
		}
		if !valid {
			return fmt.Errorf("invalid task review immutable guard %s", g.table)
		}
	}
	for table, checks := range map[string][]string{
		"ua_task_review_tracking":       {"CHECK (id)"},
		"ua_task_submission":            {"CHECK ((attempt_no > 0))", "CHECK ((attempt_number > 0))", "CHECK ((completion_revision > 0))"},
		"ua_task_submission_resolution": {"CHECK ((kind = ANY (ARRAY['accepted'::text, 'returned'::text, 'withdrawn'::text])))", "CHECK ((task_revision > 0))", "CHECK ((char_length(reason) <= 1000))", "CHECK ((((kind = 'accepted'::text) AND (reason IS NULL)) OR ((kind = ANY (ARRAY['returned'::text, 'withdrawn'::text])) AND (reason IS NOT NULL) AND (char_length(btrim(reason)) > 0)) OR ((actor_id IS NULL) AND (reason IS NULL))))"},
	} {
		for _, check := range checks {
			var valid bool
			if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint WHERE conrelid=to_regclass($1) AND contype='c' AND convalidated AND pg_get_constraintdef(oid)=$2)`, table, check).Scan(&valid); e != nil {
				return e
			}
			if !valid {
				return fmt.Errorf("invalid task review check %s: %s", table, check)
			}
		}
	}
	// Compare trusted source body as well as trigger wiring: a same-named no-op
	// function would otherwise silently remove the maintenance-only boundary.
	_, guardSource, found := strings.Cut(taskReviewsSchema, "CREATE FUNCTION ua_task_review_history_guard()RETURNS trigger LANGUAGE plpgsql AS $$")
	guardBody, _, closed := strings.Cut(guardSource, "$$;")
	if !found || !closed {
		return fmt.Errorf("invalid task review guard source")
	}
	var valid bool
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_proc p JOIN pg_language l ON l.oid=p.prolang WHERE p.oid=to_regprocedure('ua_task_review_history_guard()') AND p.prosrc=$1 AND NOT p.prosecdef AND p.proconfig IS NULL AND p.prorettype='trigger'::regtype AND l.lanname='plpgsql')`, guardBody).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("invalid task review maintenance guard body")
	}
	if e := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name='ua_task_submission' AND column_name='submission_id' AND is_identity='YES' AND identity_generation='ALWAYS')`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("invalid task review generated identity")
	}
	if e := tx.QueryRow(ctx, `SELECT count(*)=1 FROM ua_task_review_tracking WHERE id`).Scan(&valid); e != nil {
		return e
	}
	if !valid {
		return fmt.Errorf("missing task review tracking boundary")
	}
	return nil
}
