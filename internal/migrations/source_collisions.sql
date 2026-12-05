-- Preserve losing observations from distinct registered sources while leaving
-- the historic merged/ML first-writer table untouched. No guessed backfill.
CREATE TABLE telemetry_source_collision (
 source_id text NOT NULL REFERENCES telemetry_source(id) ON DELETE RESTRICT,
 well_id text NOT NULL,
 measured_at timestamptz NOT NULL,
 values jsonb NOT NULL CHECK(jsonb_typeof(values)='object' AND values<>'{}'::jsonb),
 quality text NOT NULL DEFAULT '',
 profile_version integer NOT NULL CHECK(profile_version>=0),
 recorded_at timestamptz NOT NULL DEFAULT clock_timestamp(),
 PRIMARY KEY(source_id,well_id,measured_at)
);
CREATE VIEW telemetry_source_measurement AS
 SELECT well_id,measured_at,values,quality,source_id FROM telemetry_measurement
 UNION ALL
 SELECT c.well_id,c.measured_at,c.values,c.quality,c.source_id
 FROM telemetry_source_collision c
 WHERE NOT EXISTS(SELECT 1 FROM telemetry_measurement m
  WHERE m.well_id=c.well_id AND m.measured_at=c.measured_at AND m.source_id=c.source_id);
