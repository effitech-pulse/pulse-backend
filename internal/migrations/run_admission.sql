ALTER TABLE ml_run ADD COLUMN enqueued_at timestamptz;
ALTER TABLE ml_run ADD COLUMN execution_started_at timestamptz;
ALTER TABLE ml_run ADD COLUMN failure_reason_code text;
UPDATE ml_run SET enqueued_at=started_at AT TIME ZONE 'UTC',execution_started_at=started_at AT TIME ZONE 'UTC';
INSERT INTO backend_schema_migration(version) VALUES(24);
