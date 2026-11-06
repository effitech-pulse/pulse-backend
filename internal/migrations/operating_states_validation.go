package migrations

import (
	"context"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
)

// validateOperatingStatesSchema verifies the published operating-state catalog.
func validateOperatingStatesSchema(ctx context.Context, tx pgx.Tx) error {
	columns := map[string]string{
		"operating_timeline": "well_id:int8 revision:int8",
		"operating_interval": "id:int8 well_id:int8 revision:int8 state:text effective_from:timestamptz effective_to:timestamptz validity:text source:text recorded_at:timestamptz last_confirmed_at:timestamptz actor_account_id:int8 reason:text work_ref:int8",
		"operating_event":    "id:int8 well_id:int8 interval_id:int8 action:text revision:int8 timeline_revision:int8 effective_at:timestamptz recorded_at:timestamptz actor:jsonb reason:text before_payload:jsonb after_payload:jsonb request_id:uuid",
		"operating_receipt":  "actor_account_id:int8 request_id:uuid digest:text payload:jsonb recorded_at:timestamptz",
	}
	for table, fields := range columns {
		for _, field := range strings.Fields(fields) {
			name, kind, _ := strings.Cut(field, ":")
			var found bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=current_schema() AND table_name=$1 AND column_name=$2 AND udt_name=$3)`, table, name, kind).Scan(&found); err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("missing/wrong WO27 column %s.%s", table, name)
			}
		}
	}
	indexes := []struct{ name, table, pattern string }{
		{"operating_interval_range", "operating_interval", "%(well_id, effective_from, id)%WHERE%validity%recorded%"},
		{"operating_interval_recorded", "operating_interval", "%(well_id, recorded_at, id)%"},
		{"operating_event_history", "operating_event", "%(interval_id, revision DESC, id DESC)%"},
		{"operating_event_well", "operating_event", "%(well_id, recorded_at DESC, id DESC)%"},
	}
	for _, index := range indexes {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_index i JOIN pg_class x ON x.oid=i.indexrelid JOIN pg_class t ON t.oid=i.indrelid JOIN pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname=current_schema() AND x.relname=$1 AND t.relname=$2 AND i.indisvalid AND pg_get_indexdef(i.indexrelid) LIKE $3)`, index.name, index.table, index.pattern).Scan(&found); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("missing/wrong WO27 index %s", index.name)
		}
	}
	for _, table := range []string{"operating_event", "operating_receipt"} {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_trigger g JOIN pg_class t ON t.oid=g.tgrelid JOIN pg_namespace n ON n.oid=t.relnamespace JOIN pg_proc p ON p.oid=g.tgfoid WHERE n.nspname=current_schema() AND t.relname=$1 AND g.tgname=$1||'_immutable' AND g.tgenabled='O' AND g.tgtype=27 AND NOT g.tgisinternal AND p.proname='reject_equipment_passport_history_mutation' AND p.pronamespace=n.oid)`, table).Scan(&found); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("missing/disabled WO27 immutable trigger %s", table)
		}
	}
	for _, fk := range []struct {
		table, target string
		keys, refs    []string
	}{
		{"operating_interval", "work_record", []string{"work_ref", "well_id"}, []string{"id", "well_id"}},
		{"operating_event", "operating_interval", []string{"interval_id", "well_id"}, []string{"id", "well_id"}},
	} {
		var found bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c JOIN pg_class t ON t.oid=c.conrelid JOIN pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname=current_schema() AND t.relname=$1 AND c.contype='f' AND c.confrelid=to_regclass(current_schema()||'.'||$2) AND c.confdeltype='r' AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.num ORDER BY k.ord)=$3::text[] AND ARRAY(SELECT a.attname::text FROM unnest(c.confkey) WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.confrelid AND a.attnum=k.num ORDER BY k.ord)=$4::text[])`, fk.table, fk.target, fk.keys, fk.refs).Scan(&found); err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("missing WO27 composite FK %s", fk.table)
		}
	}
	var receiptPK bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_constraint c JOIN pg_class t ON t.oid=c.conrelid JOIN pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname=current_schema() AND t.relname='operating_receipt' AND c.contype='p' AND ARRAY(SELECT a.attname::text FROM unnest(c.conkey) WITH ORDINALITY k(num,ord) JOIN pg_attribute a ON a.attrelid=c.conrelid AND a.attnum=k.num ORDER BY k.ord)=ARRAY['actor_account_id','request_id']::text[])`).Scan(&receiptPK); err != nil {
		return err
	}
	if !receiptPK {
		return fmt.Errorf("missing WO27 receipt identity")
	}
	for _, check := range []struct {
		table     string
		fragments []string
	}{
		{"operating_interval", []string{"state", "'operating'", "'repair'", "'idle'", "'unknown'"}},
		{"operating_interval", []string{"effective_from", "effective_to", "<"}},
		{"operating_receipt", []string{"digest", "~", "^[0-9a-f]{64}$"}},
	} {
		var defs []string
		if err := tx.QueryRow(ctx, `SELECT COALESCE(array_agg(pg_get_constraintdef(c.oid)),'{}'::text[]) FROM pg_constraint c JOIN pg_class t ON t.oid=c.conrelid JOIN pg_namespace n ON n.oid=t.relnamespace WHERE n.nspname=current_schema() AND t.relname=$1 AND c.contype='c'`, check.table).Scan(&defs); err != nil {
			return err
		}
		found := false
		for _, def := range defs {
			all := true
			for _, fragment := range check.fragments {
				all = all && strings.Contains(def, fragment)
			}
			found = found || all
		}
		if !found {
			return fmt.Errorf("missing WO27 check %s", check.table)
		}
	}
	return nil
}
