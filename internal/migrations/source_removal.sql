ALTER TABLE telemetry_source ADD COLUMN archived_at timestamptz;
ALTER TABLE telemetry_source ADD COLUMN archived_by bigint REFERENCES auth_user(id) ON DELETE RESTRICT;
CREATE INDEX telemetry_source_live ON telemetry_source(id) WHERE archived_at IS NULL;
INSERT INTO backend_schema_migration(version) VALUES(23);
