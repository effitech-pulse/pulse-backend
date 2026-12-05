-- EXT-01: словарь хранится в immutable source profiles; типизированные атрибуты
-- не добавляются в numeric telemetry_measurement и ML.
CREATE TABLE source_attribute (
 source_id text NOT NULL REFERENCES telemetry_source(id) ON DELETE RESTRICT,
 profile_version integer NOT NULL CHECK(profile_version>0),
 well_id bigint NOT NULL REFERENCES well(id) ON DELETE RESTRICT,
 field_id text NOT NULL,
 measured_at timestamptz NOT NULL,
 value_type text NOT NULL CHECK(value_type IN('number','string','boolean','datetime')),
 value jsonb NOT NULL,
 quality text NOT NULL DEFAULT '',
 PRIMARY KEY(source_id,well_id,field_id,measured_at),
 CHECK(jsonb_typeof(value)='null' OR (value_type='number' AND jsonb_typeof(value)='number') OR (value_type IN('string','datetime') AND jsonb_typeof(value)='string') OR (value_type='boolean' AND jsonb_typeof(value)='boolean'))
);
CREATE INDEX source_attribute_history ON source_attribute(source_id,well_id,field_id,measured_at DESC);
CREATE INDEX telemetry_measurement_source_well_time ON telemetry_measurement(source_id,well_id,measured_at DESC);
