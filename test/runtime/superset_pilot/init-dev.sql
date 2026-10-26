-- Only pulse_dev_bi. Executed transactionally by dev_data.py as own BI owner.
CREATE SCHEMA IF NOT EXISTS dev_private;
CREATE SCHEMA IF NOT EXISTS curated;
REVOKE ALL ON SCHEMA public FROM PUBLIC;
REVOKE ALL ON SCHEMA dev_private FROM PUBLIC;
CREATE TABLE IF NOT EXISTS dev_private.snapshot (
 snapshot_id uuid PRIMARY KEY, manifest jsonb NOT NULL, catalog jsonb NOT NULL
);
CREATE TABLE IF NOT EXISTS dev_private.current_snapshot (
 singleton boolean PRIMARY KEY CHECK(singleton), snapshot_id uuid NOT NULL REFERENCES dev_private.snapshot
);
CREATE TABLE IF NOT EXISTS dev_private.wells_registry (
 snapshot_id uuid NOT NULL REFERENCES dev_private.snapshot, well_id bigint NOT NULL,
 well_number text, ngdu bigint NOT NULL, ngdu_name text, department bigint NOT NULL,
 department_name text, fund_type text NOT NULL, active boolean NOT NULL, archived_at timestamptz,
 telemetry_loaded boolean NOT NULL, PRIMARY KEY(snapshot_id,well_id)
);
CREATE TABLE IF NOT EXISTS dev_private.telemetry_hourly (
 snapshot_id uuid NOT NULL, well_id bigint NOT NULL, param text NOT NULL,
 bucket_start timestamptz NOT NULL, bucket_end timestamptz NOT NULL, event_at timestamptz,
 value double precision, unit text NOT NULL, quality text NOT NULL,
 aggregation text NOT NULL CHECK(aggregation='sampled_hourly'),
 origin text NOT NULL CHECK(origin='dev_seed_v2'),
 PRIMARY KEY(snapshot_id,well_id,param,bucket_end),
 FOREIGN KEY(snapshot_id,well_id) REFERENCES dev_private.wells_registry
);
CREATE INDEX IF NOT EXISTS telemetry_hourly_period ON dev_private.telemetry_hourly(snapshot_id,bucket_end);
CREATE TABLE IF NOT EXISTS dev_private.incidents_journal (
 snapshot_id uuid NOT NULL, incident_id bigint NOT NULL, well_id bigint NOT NULL,
 failure_date date NOT NULL, failure_type text NOT NULL, days_before integer,
 is_future boolean NOT NULL CHECK(NOT is_future), provenance text NOT NULL CHECK(provenance='dev_test_unverified'),
 as_of_date date NOT NULL, PRIMARY KEY(snapshot_id,incident_id),
 FOREIGN KEY(snapshot_id,well_id) REFERENCES dev_private.wells_registry
);
CREATE INDEX IF NOT EXISTS incidents_journal_scope ON dev_private.incidents_journal(snapshot_id,well_id,failure_date);
