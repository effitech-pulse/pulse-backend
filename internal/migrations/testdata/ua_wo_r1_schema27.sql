-- Additive schema27. No grants, automatic classification or work backfill.
CREATE TABLE operating_timeline (
 well_id bigint PRIMARY KEY REFERENCES well(id) ON DELETE RESTRICT,
 revision bigint NOT NULL DEFAULT 0 CHECK(revision>=0)
);
CREATE TABLE operating_interval (
 id bigserial PRIMARY KEY,
 well_id bigint NOT NULL REFERENCES well(id) ON DELETE RESTRICT,
 revision bigint NOT NULL CHECK(revision>=1),
 state text NOT NULL CHECK(state IN ('operating','repair','idle','unknown')),
 effective_from timestamptz NOT NULL, effective_to timestamptz,
 validity text NOT NULL CHECK(validity IN ('recorded','voided')),
 source text NOT NULL CHECK(source='manual'),
 recorded_at timestamptz NOT NULL, last_confirmed_at timestamptz NOT NULL,
 actor_account_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE RESTRICT,
 reason text NOT NULL CHECK(char_length(reason) BETWEEN 1 AND 2000 AND octet_length(reason)<=8000 AND btrim(reason)<>''),
 work_ref bigint,
 CHECK(effective_to IS NULL OR effective_from<effective_to),
 UNIQUE(id,well_id),
 FOREIGN KEY(work_ref,well_id) REFERENCES work_record(id,well_id) ON DELETE RESTRICT
);
CREATE INDEX operating_interval_range ON operating_interval(well_id,effective_from,id) WHERE validity='recorded';
CREATE INDEX operating_interval_recorded ON operating_interval(well_id,recorded_at,id);
CREATE TABLE operating_event (
 id bigserial PRIMARY KEY,
 well_id bigint NOT NULL REFERENCES well(id) ON DELETE RESTRICT,
 interval_id bigint NOT NULL, action text NOT NULL CHECK(action IN ('create','transition','close','correct','void')),
 revision bigint NOT NULL CHECK(revision>0),timeline_revision bigint NOT NULL CHECK(timeline_revision>0),
 effective_at timestamptz NOT NULL,recorded_at timestamptz NOT NULL,
 actor jsonb NOT NULL CHECK(jsonb_typeof(actor)='object'),
 reason text NOT NULL CHECK(char_length(reason) BETWEEN 1 AND 2000 AND octet_length(reason)<=8000),
 before_payload jsonb,after_payload jsonb NOT NULL CHECK(jsonb_typeof(after_payload)='object'),
 request_id uuid NOT NULL,
 UNIQUE(interval_id,revision),
 FOREIGN KEY(interval_id,well_id) REFERENCES operating_interval(id,well_id) ON DELETE RESTRICT
);
CREATE INDEX operating_event_history ON operating_event(interval_id,revision DESC,id DESC);
CREATE INDEX operating_event_well ON operating_event(well_id,recorded_at DESC,id DESC);
CREATE TABLE operating_receipt (
 actor_account_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE RESTRICT,
 request_id uuid NOT NULL,digest text NOT NULL CHECK(digest ~ '^[0-9a-f]{64}$'),
 payload jsonb NOT NULL CHECK(jsonb_typeof(payload)='object'),recorded_at timestamptz NOT NULL,
 PRIMARY KEY(actor_account_id,request_id)
);
CREATE TRIGGER operating_event_immutable BEFORE UPDATE OR DELETE ON operating_event FOR EACH ROW EXECUTE FUNCTION reject_equipment_passport_history_mutation();
CREATE TRIGGER operating_receipt_immutable BEFORE UPDATE OR DELETE ON operating_receipt FOR EACH ROW EXECUTE FUNCTION reject_equipment_passport_history_mutation();
INSERT INTO backend_schema_migration(version) VALUES(27);
