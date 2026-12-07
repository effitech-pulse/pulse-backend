-- Additive22: no dataset or credentials are created by migration.
CREATE TABLE dev_seed_manifest (
 dataset_version text PRIMARY KEY,
 target_id uuid NOT NULL UNIQUE,
 recipe_version text NOT NULL,
 fingerprint text NOT NULL CHECK(fingerprint ~ '^[0-9a-f]{64}$'),
 options jsonb NOT NULL CHECK(jsonb_typeof(options)='object'),
 phase text NOT NULL DEFAULT 'scaffold',
 state text NOT NULL CHECK(state IN ('planned','pending','ready','failed')),
 counts jsonb NOT NULL DEFAULT '{}' CHECK(jsonb_typeof(counts)='object'),
 created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp()
);
CREATE TABLE dev_seed_operation (
 dataset_version text NOT NULL REFERENCES dev_seed_manifest(dataset_version) ON DELETE RESTRICT,
 operation_key text NOT NULL,
 kind text NOT NULL,
 request_id uuid NOT NULL UNIQUE,
 entity_id bigint, preview_id bigint, digest text,
 receipt jsonb,
 state text NOT NULL CHECK(state IN ('planned','pending','completed','failed')),
 updated_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(dataset_version,operation_key),
 CHECK(state<>'completed' OR receipt IS NOT NULL)
);
INSERT INTO backend_schema_migration(version) VALUES(22);
