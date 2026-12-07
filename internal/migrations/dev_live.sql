-- Upstream is dev-only: ordinary application schemas receive only the migration marker.
DO $migration$ BEGIN
 IF current_schema()='dev_stand' THEN
  CREATE SCHEMA dev_ingress;
  REVOKE ALL ON SCHEMA dev_ingress FROM PUBLIC;
  CREATE TABLE dev_ingress.live_state (
   target_id uuid PRIMARY KEY REFERENCES dev_stand.dev_seed_manifest(target_id) ON DELETE RESTRICT,
   cohort_hash text NOT NULL CHECK(cohort_hash ~ '^[0-9a-f]{64}$'),
   recipe_hash text NOT NULL CHECK(recipe_hash ~ '^[0-9a-f]{64}$'),
   seed_cutoff timestamptz NOT NULL,
   committed_until timestamptz NOT NULL,
   last_tick_at timestamptz,
   status text NOT NULL DEFAULT 'running',
   error_code text,
   skipped_until timestamptz,
   backfill_from timestamptz,
   UNIQUE(target_id,recipe_hash),
   CHECK(committed_until>=seed_cutoff),
   CHECK(backfill_from IS NULL OR backfill_from>=seed_cutoff-interval '14 days')
  );
  CREATE TABLE dev_ingress.live_measurement (
   target_id uuid NOT NULL,
   recipe_hash text NOT NULL,
   well_id bigint NOT NULL CHECK(well_id BETWEEN 2001 AND 2100),
   measured_at timestamptz NOT NULL,
   values jsonb NOT NULL CHECK(jsonb_typeof(values)='object'),
   quality jsonb NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(quality)='object'),
   PRIMARY KEY(target_id,well_id,measured_at),
   FOREIGN KEY(target_id,recipe_hash) REFERENCES dev_ingress.live_state(target_id,recipe_hash) ON DELETE RESTRICT
  );
  CREATE INDEX dev_live_time ON dev_ingress.live_measurement(target_id,measured_at,well_id);
  ALTER TABLE dev_ingress.live_state ENABLE ROW LEVEL SECURITY;
  ALTER TABLE dev_ingress.live_measurement ENABLE ROW LEVEL SECURITY;
  REVOKE ALL ON dev_ingress.live_state,dev_ingress.live_measurement FROM PUBLIC;
CREATE OR REPLACE FUNCTION dev_ingress.validate_live_state() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $$ BEGIN
 IF ROW(NEW.target_id,NEW.cohort_hash,NEW.recipe_hash,NEW.seed_cutoff) IS DISTINCT FROM ROW(OLD.target_id,OLD.cohort_hash,OLD.recipe_hash,OLD.seed_cutoff) OR NEW.committed_until<OLD.committed_until OR NEW.committed_until>clock_timestamp()+interval '5 seconds' THEN RAISE EXCEPTION 'invalid live state'; END IF;RETURN NEW;END $$;
DROP TRIGGER IF EXISTS dev_live_state_guard ON dev_ingress.live_state;
CREATE TRIGGER dev_live_state_guard BEFORE UPDATE ON dev_ingress.live_state FOR EACH ROW EXECUTE FUNCTION dev_ingress.validate_live_state();
CREATE OR REPLACE FUNCTION dev_ingress.validate_live_measurement() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path=pg_catalog AS $$ BEGIN
 IF NEW.measured_at>clock_timestamp()+interval '5 seconds' OR NOT EXISTS(SELECT 1 FROM dev_dataset.live_binding b JOIN dev_ingress.live_state s ON s.target_id=b.target_id WHERE b.target_id=NEW.target_id AND b.recipe_hash=NEW.recipe_hash AND NEW.measured_at>=COALESCE(s.backfill_from,b.seed_cutoff)) THEN RAISE EXCEPTION 'invalid live measurement';END IF;RETURN NEW;END $$;
REVOKE ALL ON FUNCTION dev_ingress.validate_live_state(),dev_ingress.validate_live_measurement() FROM PUBLIC;
DROP TRIGGER IF EXISTS dev_live_measurement_guard ON dev_ingress.live_measurement;
CREATE TRIGGER dev_live_measurement_guard BEFORE INSERT OR UPDATE ON dev_ingress.live_measurement FOR EACH ROW EXECUTE FUNCTION dev_ingress.validate_live_measurement();
 END IF;
END $migration$;
INSERT INTO backend_schema_migration(version) VALUES(25);
