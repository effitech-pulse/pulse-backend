package postgres

import (
	"context"
	"fmt"
	"strings"
)

// InstallStandSeedCaptureGuard is an explicit, independently reviewed Task6
// adapter installation. Migration30 remains strict on every fresh/reapply path.
func (r *Repository) InstallStandSeedCaptureGuard(ctx context.Context) error {
	tx, e := standSeedTx(ctx, r)
	if e != nil {
		return e
	}
	defer tx.Rollback(ctx)
	if e = RequireStandSeedOwnerAuthority(ctx, tx); e != nil {
		return e
	}
	var source string
	if e = tx.QueryRow(ctx, `SELECT prosrc FROM pg_proc WHERE oid='stand_seed_ingress.guard_input_hold()'::regprocedure`).Scan(&source); e != nil {
		return e
	}
	if !strings.Contains(source, "immutable capture receipt adapter required before hold release") && !strings.Contains(source, "stand_capture_receipt_v1") {
		return fmt.Errorf("unknown existing input hold guard")
	}
	schema := r.pool.Config().ConnConfig.RuntimeParams["search_path"]
	// SQL identifiers come only from the established application schema, not flags.
	if schema == "" {
		schema = "public"
	}
	for _, c := range schema {
		if !(c == '_' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9') {
			return fmt.Errorf("single application schema required for guard installation")
		}
	}
	sql := `CREATE OR REPLACE FUNCTION stand_seed_ingress.guard_input_hold() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $guard$
 BEGIN
  IF TG_OP='DELETE' THEN RAISE EXCEPTION 'immutable stand input hold'; END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('stand-seed:'||NEW.target_id::text,0));
  IF TG_OP='INSERT' AND (NEW.capture_sha256 IS NOT NULL OR NEW.released_at IS NOT NULL) THEN RAISE EXCEPTION 'active hold must precede capture';END IF;
  IF TG_OP='UPDATE' THEN
   IF (NEW.target_id,NEW.hold_id,NEW.well_id,NEW.start_at,NEW.end_at) IS DISTINCT FROM (OLD.target_id,OLD.hold_id,OLD.well_id,OLD.start_at,OLD.end_at) OR (OLD.capture_sha256 IS NOT NULL AND NEW.capture_sha256 IS DISTINCT FROM OLD.capture_sha256) OR (OLD.released_at IS NOT NULL AND NEW IS DISTINCT FROM OLD) THEN RAISE EXCEPTION 'immutable stand input hold identity';END IF;
   IF NEW.capture_sha256 IS DISTINCT FROM OLD.capture_sha256 OR NEW.released_at IS DISTINCT FROM OLD.released_at THEN
    -- stand_capture_receipt_v1: the completed original operation attests actual
    -- archive readback; raw and prepared commitments remain separately visible.
    IF NEW.capture_sha256 IS NULL OR NEW.released_at IS NULL OR NOT EXISTS(
     SELECT 1 FROM "SCHEMA".stand_seed_operation o
      JOIN "SCHEMA".stand_seed_object w ON w.target_id=o.target_id AND w.kind='well' AND w.object_id=NEW.well_id
      WHERE o.target_id=NEW.target_id AND o.request_id=NEW.hold_id AND o.operation_key='model-capture/'||NEW.well_id::text AND o.state='completed'
      AND o.request->'body'->'well'->>'id'=NEW.well_id::text
      AND (o.request->'body'->>'start')::timestamptz=NEW.start_at AND (o.request->'body'->>'end')::timestamptz=NEW.end_at
      AND o.receipt->'payload'->>'status'='captured'
      AND o.receipt->'payload'->'input'->>'canonical_sha256'='sha256:'||NEW.capture_sha256
      AND o.receipt->'payload'->>'raw19_sha256' ~ '^[0-9a-f]{64}$'
      AND o.receipt->'payload'->>'raw_gzip_sha256' ~ '^[0-9a-f]{64}$'
      AND o.receipt->'payload'->>'gzip_sha256' ~ '^[0-9a-f]{64}$'
    ) THEN RAISE EXCEPTION 'durable owned capture receipt required before hold release';END IF;
   END IF;
  END IF;
  RETURN NEW;
 END $guard$;`
	sql = strings.ReplaceAll(sql, "SCHEMA", schema)
	if _, e = tx.Exec(ctx, sql); e != nil {
		return e
	}
	if e = RequireStandSeedOwnerAuthority(ctx, tx); e != nil {
		return e
	}
	return tx.Commit(ctx)
}
