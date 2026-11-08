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
