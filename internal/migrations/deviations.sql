CREATE TABLE deviation_pair (
 pair_id text PRIMARY KEY,
 source_id text NOT NULL REFERENCES telemetry_source(id),
 config jsonb NOT NULL,
 enabled boolean NOT NULL DEFAULT true,
 CHECK(jsonb_typeof(config)='object')
);
CREATE TABLE telemetry_setpoint (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 source_id text NOT NULL REFERENCES telemetry_source(id),
 profile_version integer NOT NULL,
 well_id bigint NOT NULL REFERENCES well(id),
 field_id text NOT NULL,
 valid_from timestamptz NOT NULL,
 value double precision,
 quality text NOT NULL,
 UNIQUE(source_id,well_id,field_id,valid_from),
 CHECK(value IS NULL OR (value > '-Infinity'::float8 AND value < 'Infinity'::float8))
);
CREATE INDEX telemetry_setpoint_history ON telemetry_setpoint(source_id,well_id,field_id,valid_from DESC);
CREATE TABLE deviation_context (
 token text PRIMARY KEY,
 actor_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE CASCADE,
 app_scope text NOT NULL,
 cohort_version text NOT NULL,
 snapshot jsonb NOT NULL,
 expires_at timestamptz NOT NULL,
 CHECK(jsonb_typeof(snapshot)='object')
);
CREATE INDEX deviation_context_expiry ON deviation_context(expires_at);

CREATE INDEX deviation_context_actor_expiry ON deviation_context(actor_id,expires_at DESC);
