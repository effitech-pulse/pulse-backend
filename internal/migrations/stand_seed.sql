-- Additive30: no seed data, activation, account or live-target writes.
ALTER TABLE app_cohort ADD COLUMN expected_count integer NOT NULL DEFAULT 100 CHECK(expected_count BETWEEN 1 AND 10000);
CREATE TABLE stand_seed_manifest (
 target_id uuid PRIMARY KEY,
 dataset_version text NOT NULL UNIQUE CHECK(dataset_version='stand-seed-v1'),
 fingerprint text NOT NULL CHECK(fingerprint ~ '^[0-9a-f]{64}$'),
 plan jsonb NOT NULL CHECK(jsonb_typeof(plan)='object'),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TRIGGER stand_seed_manifest_immutable BEFORE UPDATE OR DELETE ON stand_seed_manifest FOR EACH ROW EXECUTE FUNCTION reject_cohort_mutation();
CREATE TABLE stand_seed_operation (
 target_id uuid NOT NULL REFERENCES stand_seed_manifest(target_id),
 operation_key text NOT NULL,
 request_id uuid NOT NULL UNIQUE,
 commitment text NOT NULL CHECK(commitment ~ '^[0-9a-f]{64}$'),
 request jsonb NOT NULL,
 state text NOT NULL DEFAULT 'pending' CHECK(state IN ('pending','completed')),
 receipt jsonb,
 PRIMARY KEY(target_id,operation_key),
 CHECK((state='completed')=(receipt IS NOT NULL))
);
CREATE TABLE stand_seed_object (
 target_id uuid NOT NULL,
 kind text NOT NULL,
 object_key text NOT NULL,
 object_id bigint NOT NULL CHECK(object_id>0),
 original_sha256 text NOT NULL CHECK(original_sha256 ~ '^[0-9a-f]{64}$'),
 original_revision bigint NOT NULL CHECK(original_revision>=0),
 operation_key text NOT NULL,
 PRIMARY KEY(target_id,kind,object_key),
 UNIQUE(kind,object_id),
 FOREIGN KEY(target_id,operation_key) REFERENCES stand_seed_operation(target_id,operation_key)
);
CREATE TRIGGER stand_seed_object_immutable BEFORE UPDATE OR DELETE ON stand_seed_object FOR EACH ROW EXECUTE FUNCTION reject_cohort_mutation();
CREATE TABLE stand_seed_source_binding (
 target_id uuid NOT NULL REFERENCES stand_seed_manifest(target_id),
 active_version text NOT NULL REFERENCES app_cohort(version),
 source_version text NOT NULL REFERENCES app_cohort(version),
 source_sha256 text NOT NULL CHECK(source_sha256 ~ '^[0-9a-f]{64}$'),
 active_sha256 text NOT NULL CHECK(active_sha256 ~ '^[0-9a-f]{64}$'),
 operation_key text NOT NULL,
 PRIMARY KEY(active_version,source_version),
 UNIQUE(target_id,active_version,source_version),
 FOREIGN KEY(target_id,operation_key) REFERENCES stand_seed_operation(target_id,operation_key),
 CHECK(source_version='dev100-v1' AND active_version='stand-fleet-v1')
);
CREATE TABLE stand_seed_context_binding (
 target_id uuid NOT NULL,
 active_version text NOT NULL,
 source_version text NOT NULL,
 actor_id bigint NOT NULL REFERENCES auth_user(id),
 PRIMARY KEY(active_version,actor_id),
 FOREIGN KEY(target_id,active_version,source_version) REFERENCES stand_seed_source_binding(target_id,active_version,source_version)
);
CREATE TRIGGER stand_seed_source_immutable BEFORE UPDATE OR DELETE ON stand_seed_source_binding FOR EACH ROW EXECUTE FUNCTION reject_cohort_mutation();
CREATE TRIGGER stand_seed_context_immutable BEFORE UPDATE OR DELETE ON stand_seed_context_binding FOR EACH ROW EXECUTE FUNCTION reject_cohort_mutation();
CREATE TABLE stand_seed_model_checkpoint (
 target_id uuid NOT NULL REFERENCES stand_seed_manifest(target_id),
 well_id bigint NOT NULL REFERENCES well(id),
 request_id uuid NOT NULL UNIQUE,
 input_sha256 text NOT NULL CHECK(input_sha256 ~ '^[0-9a-f]{64}$'),
 receipt jsonb,
 PRIMARY KEY(target_id,well_id)
);
CREATE FUNCTION guard_stand_seed_operation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' OR OLD.state='completed' OR NEW.target_id<>OLD.target_id OR NEW.operation_key<>OLD.operation_key OR NEW.request_id<>OLD.request_id OR NEW.commitment<>OLD.commitment OR NEW.request<>OLD.request THEN
  RAISE EXCEPTION 'stand seed operations are immutable except first completion';
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER stand_seed_operation_guard BEFORE UPDATE OR DELETE ON stand_seed_operation FOR EACH ROW EXECUTE FUNCTION guard_stand_seed_operation();

-- Task4 upstream identity is independent from immutable UA source context.
CREATE TABLE stand_seed_upstream_binding (
 target_id uuid PRIMARY KEY REFERENCES stand_seed_manifest(target_id),
 source_id text NOT NULL UNIQUE REFERENCES telemetry_source(id),
 binding jsonb NOT NULL CHECK(jsonb_typeof(binding)='object'),
 source_config jsonb NOT NULL CHECK(jsonb_typeof(source_config)='object'),
 collection_mode text NOT NULL DEFAULT 'backfill' CHECK(collection_mode IN ('backfill','live')),
 publication_receipt jsonb NOT NULL,
 handoff_receipt jsonb,
 retention_receipt jsonb,
 CHECK((collection_mode='live')=(handoff_receipt IS NOT NULL))
);
CREATE FUNCTION guard_stand_upstream_binding() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='DELETE' OR NEW.target_id<>OLD.target_id OR NEW.source_id<>OLD.source_id OR NEW.binding<>OLD.binding OR NEW.source_config<>OLD.source_config OR NEW.publication_receipt<>OLD.publication_receipt OR (OLD.collection_mode='live' AND NEW.collection_mode<>'live') OR (OLD.handoff_receipt IS NOT NULL AND NEW.handoff_receipt IS DISTINCT FROM OLD.handoff_receipt) OR (OLD.retention_receipt IS NOT NULL AND NEW.retention_receipt IS DISTINCT FROM OLD.retention_receipt) THEN RAISE EXCEPTION 'immutable stand upstream binding'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER stand_seed_upstream_guard BEFORE UPDATE OR DELETE ON stand_seed_upstream_binding FOR EACH ROW EXECUTE FUNCTION guard_stand_upstream_binding();
ALTER TABLE telemetry_measurement ADD COLUMN stand_seed_target_id uuid REFERENCES stand_seed_manifest(target_id),
 ADD COLUMN stand_seed_recipe_sha256 text,
 ADD COLUMN stand_seed_content_sha256 text,
 ADD CONSTRAINT telemetry_stand_seed_attribution CHECK (
  (stand_seed_target_id IS NULL AND stand_seed_recipe_sha256 IS NULL AND stand_seed_content_sha256 IS NULL) OR
  (stand_seed_target_id IS NOT NULL AND stand_seed_recipe_sha256 IS NOT NULL AND stand_seed_content_sha256 IS NOT NULL AND stand_seed_recipe_sha256 ~ '^[0-9a-f]{64}$' AND stand_seed_content_sha256 ~ '^[0-9a-f]{64}$')
 );
DO $stand_ddl$
BEGIN
 IF current_schema()='dev_stand' THEN
 EXECUTE $ddl$
 CREATE SCHEMA stand_seed_ingress;
 CREATE SCHEMA stand_seed_dataset;
 REVOKE ALL ON SCHEMA stand_seed_ingress,stand_seed_dataset FROM PUBLIC;
 CREATE TABLE stand_seed_ingress.member (
  target_id uuid NOT NULL REFERENCES dev_stand.stand_seed_manifest(target_id),
  ordinal integer NOT NULL CHECK(ordinal BETWEEN 0 AND 999),
  well_id bigint NOT NULL REFERENCES dev_stand.well(id),
  unitek_id bigint NOT NULL,armits_id bigint NOT NULL,
  PRIMARY KEY(target_id,well_id),UNIQUE(target_id,ordinal),UNIQUE(target_id,unitek_id),
  CHECK(unitek_id=-920000-ordinal AND armits_id=unitek_id)
 );
 CREATE TABLE stand_seed_ingress.live_state (
  target_id uuid PRIMARY KEY REFERENCES dev_stand.stand_seed_manifest(target_id),
  recipe_hash text NOT NULL CHECK(recipe_hash ~ '^[0-9a-f]{64}$'),
  cohort_hash text NOT NULL CHECK(cohort_hash ~ '^[0-9a-f]{64}$'),
  plan_hash text NOT NULL CHECK(plan_hash ~ '^[0-9a-f]{64}$'),
  epoch timestamptz NOT NULL,seed_cutoff timestamptz NOT NULL,
  committed_until timestamptz NOT NULL,last_tick_at timestamptz,
  status text NOT NULL DEFAULT 'paused' CHECK(status IN ('paused','running','error')),
  error_code text,
  UNIQUE(target_id,recipe_hash),CHECK(epoch=seed_cutoff-interval '2160 hours'),
  CHECK(date_trunc('minute',seed_cutoff)=seed_cutoff)
 );
 CREATE TABLE stand_seed_ingress.live_measurement (
  target_id uuid NOT NULL,recipe_hash text NOT NULL,
  well_id bigint NOT NULL,measured_at timestamptz NOT NULL,
  values jsonb NOT NULL,quality text NOT NULL DEFAULT '' CHECK(quality=''),
  content_sha256 text NOT NULL CHECK(content_sha256 ~ '^[0-9a-f]{64}$'),
  PRIMARY KEY(target_id,well_id,measured_at),
  FOREIGN KEY(target_id,recipe_hash) REFERENCES stand_seed_ingress.live_state(target_id,recipe_hash),
  FOREIGN KEY(target_id,well_id) REFERENCES stand_seed_ingress.member(target_id,well_id)
 );
 CREATE INDEX stand_seed_measurement_time ON stand_seed_ingress.live_measurement(target_id,measured_at,well_id);
 CREATE TABLE stand_seed_ingress.measurement_ack (
  target_id uuid NOT NULL,well_id bigint NOT NULL,measured_at timestamptz NOT NULL,
  acknowledged_at timestamptz NOT NULL DEFAULT clock_timestamp(),
  acknowledged_content_sha256 bytea NOT NULL CHECK(octet_length(acknowledged_content_sha256)=32),
  PRIMARY KEY(target_id,well_id,measured_at),
  FOREIGN KEY(target_id,well_id,measured_at) REFERENCES stand_seed_ingress.live_measurement(target_id,well_id,measured_at) ON DELETE CASCADE
 );
 CREATE FUNCTION stand_seed_ingress.guard_ack() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $guard$
 BEGIN
  IF TG_OP='UPDATE' THEN RAISE EXCEPTION 'immutable stand acknowledgement';END IF;
  IF TG_OP='DELETE' THEN
   IF EXISTS(SELECT 1 FROM stand_seed_ingress.live_measurement WHERE target_id=OLD.target_id AND well_id=OLD.well_id AND measured_at=OLD.measured_at) THEN RAISE EXCEPTION 'stand acknowledgement requires parent deletion';END IF;
   RETURN OLD;
  END IF;
  IF NOT EXISTS(SELECT 1 FROM stand_seed_ingress.live_measurement u JOIN stand_seed_ingress.live_state s ON s.target_id=u.target_id AND s.recipe_hash=u.recipe_hash WHERE u.target_id=NEW.target_id AND u.well_id=NEW.well_id AND u.measured_at=NEW.measured_at AND u.content_sha256=encode(NEW.acknowledged_content_sha256,'hex')) THEN RAISE EXCEPTION 'stand acknowledgement content mismatch';END IF;
  RETURN NEW;
 END $guard$;
 CREATE TRIGGER stand_seed_ack_guard BEFORE INSERT OR UPDATE OR DELETE ON stand_seed_ingress.measurement_ack FOR EACH ROW EXECUTE FUNCTION stand_seed_ingress.guard_ack();
 ALTER TABLE stand_seed_ingress.measurement_ack ENABLE ROW LEVEL SECURITY;
 CREATE TABLE stand_seed_ingress.input_hold (
  target_id uuid NOT NULL,hold_id uuid NOT NULL,well_id bigint NOT NULL,
  start_at timestamptz NOT NULL,end_at timestamptz NOT NULL,
  capture_sha256 text CHECK(capture_sha256 ~ '^[0-9a-f]{64}$'),released_at timestamptz,
  PRIMARY KEY(target_id,hold_id),FOREIGN KEY(target_id,well_id) REFERENCES stand_seed_ingress.member(target_id,well_id),
  CHECK(start_at<end_at),CHECK(released_at IS NULL OR capture_sha256 IS NOT NULL)
 );
 CREATE INDEX stand_seed_active_hold ON stand_seed_ingress.input_hold(target_id,well_id,start_at,end_at) WHERE released_at IS NULL;
 CREATE FUNCTION stand_seed_ingress.guard_input_hold() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $guard$
 BEGIN
  IF TG_OP='DELETE' THEN RAISE EXCEPTION 'immutable stand input hold';END IF;
  PERFORM pg_advisory_xact_lock(hashtextextended('stand-seed:'||NEW.target_id::text,0));
  IF TG_OP='INSERT' AND (NEW.capture_sha256 IS NOT NULL OR NEW.released_at IS NOT NULL) THEN RAISE EXCEPTION 'active hold must precede capture';END IF;
  IF TG_OP='UPDATE' AND (NEW.capture_sha256 IS DISTINCT FROM OLD.capture_sha256 OR NEW.released_at IS DISTINCT FROM OLD.released_at) THEN RAISE EXCEPTION 'immutable capture receipt adapter required before hold release';END IF;
  IF TG_OP='UPDATE' AND ((NEW.target_id,NEW.hold_id,NEW.well_id,NEW.start_at,NEW.end_at) IS DISTINCT FROM (OLD.target_id,OLD.hold_id,OLD.well_id,OLD.start_at,OLD.end_at) OR (OLD.capture_sha256 IS NOT NULL AND NEW.capture_sha256 IS DISTINCT FROM OLD.capture_sha256) OR (OLD.released_at IS NOT NULL AND NEW IS DISTINCT FROM OLD)) THEN RAISE EXCEPTION 'immutable stand input hold identity';END IF;
  RETURN NEW;
 END $guard$;
 CREATE TRIGGER stand_seed_hold_guard BEFORE INSERT OR UPDATE OR DELETE ON stand_seed_ingress.input_hold FOR EACH ROW EXECUTE FUNCTION stand_seed_ingress.guard_input_hold();
 ALTER TABLE stand_seed_ingress.live_state ENABLE ROW LEVEL SECURITY;
 ALTER TABLE stand_seed_ingress.live_measurement ENABLE ROW LEVEL SECURITY;
 REVOKE ALL ON ALL TABLES IN SCHEMA stand_seed_ingress FROM PUBLIC;
 CREATE FUNCTION stand_seed_ingress.guard_state() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $guard$
 DECLARE next_slot timestamptz;
 BEGIN
  IF TG_OP='INSERT' THEN
   IF NEW.committed_until<>NEW.epoch-interval '1 microsecond' OR NEW.last_tick_at IS NOT NULL OR NEW.status<>'paused' THEN RAISE EXCEPTION 'invalid initial stand state'; END IF;
   RETURN NEW;
  END IF;
  IF (NEW.target_id,NEW.recipe_hash,NEW.cohort_hash,NEW.plan_hash,NEW.epoch,NEW.seed_cutoff) IS DISTINCT FROM (OLD.target_id,OLD.recipe_hash,OLD.cohort_hash,OLD.plan_hash,OLD.epoch,OLD.seed_cutoff) THEN RAISE EXCEPTION 'immutable stand state identity'; END IF;
  IF OLD.committed_until=OLD.epoch-interval '1 microsecond' THEN next_slot:=OLD.epoch;
  ELSIF OLD.committed_until<OLD.seed_cutoff-interval '24 hours' THEN next_slot:=OLD.committed_until+interval '1 hour';
  ELSE next_slot:=OLD.committed_until+interval '1 minute';END IF;
  IF NEW.committed_until<>OLD.committed_until AND (NEW.committed_until<>next_slot OR NEW.committed_until>date_trunc('minute',clock_timestamp())) THEN RAISE EXCEPTION 'invalid stand watermark transition';END IF;
  IF NEW.last_tick_at>clock_timestamp() THEN RAISE EXCEPTION 'future stand tick'; END IF;
  RETURN NEW;
 END $guard$;
 CREATE TRIGGER stand_seed_state_guard BEFORE INSERT OR UPDATE ON stand_seed_ingress.live_state FOR EACH ROW EXECUTE FUNCTION stand_seed_ingress.guard_state();
 CREATE FUNCTION stand_seed_ingress.guard_measurement() RETURNS trigger LANGUAGE plpgsql SET search_path=pg_catalog AS $guard$
 DECLARE s stand_seed_ingress.live_state; v record; expected text[]:=ARRAY['F_out','Ia','Ib','Ic','Ped_load','CosF','R_izol','Motor_winding_temperature','Pump_intake_pressure_kgs','Annulus_pressure','Vibration_X','Vibration_Y','Vibration_Z','I_disbalance','U_disbalance','DHS_state','Pump_discharge_pressure','Pump_intake_temperature','Pump_discharge_flow'];
 BEGIN
  SELECT * INTO STRICT s FROM stand_seed_ingress.live_state WHERE target_id=NEW.target_id AND recipe_hash=NEW.recipe_hash;
  IF NEW.measured_at<s.epoch OR NEW.measured_at>date_trunc('minute',clock_timestamp()) OR date_trunc('minute',NEW.measured_at)<>NEW.measured_at OR (NEW.measured_at<s.seed_cutoff-interval '24 hours' AND mod(extract(epoch FROM NEW.measured_at-s.epoch)::numeric,3600)<>0) THEN RAISE EXCEPTION 'invalid stand measurement time'; END IF;
  IF jsonb_typeof(NEW.values)<>'object' OR (SELECT count(*) FROM jsonb_object_keys(NEW.values))<>19 OR NOT NEW.values ?& expected THEN RAISE EXCEPTION 'exact19 values required';END IF;
  FOR v IN SELECT * FROM jsonb_each(NEW.values) LOOP
   IF jsonb_typeof(v.value) NOT IN ('null','number') OR (jsonb_typeof(v.value)='number' AND ((v.value::text)::float8 IN ('Infinity'::float8,'-Infinity'::float8,'NaN'::float8))) THEN RAISE EXCEPTION 'finite numeric stand value required'; END IF;
  END LOOP;
  IF NEW.values->'R_izol'='9999'::jsonb THEN RAISE EXCEPTION 'uncleaned stand marker';END IF;
  IF TG_OP='UPDATE' THEN RAISE EXCEPTION 'immutable stand measurement';END IF;
  RETURN NEW;
 END $guard$;
 CREATE TRIGGER stand_seed_measurement_guard BEFORE INSERT OR UPDATE ON stand_seed_ingress.live_measurement FOR EACH ROW EXECUTE FUNCTION stand_seed_ingress.guard_measurement();
 $ddl$;
 END IF;
END $stand_ddl$;
CREATE INDEX telemetry_stand_seed_owned ON telemetry_measurement(stand_seed_target_id,measured_at,well_id) WHERE stand_seed_target_id IS NOT NULL;
