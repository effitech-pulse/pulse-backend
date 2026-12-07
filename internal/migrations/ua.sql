ALTER TABLE file_job ADD COLUMN ua_actor_kind text CHECK(ua_actor_kind IN('personal','shared','system','unknown'));
ALTER TABLE manual_check ADD COLUMN actor_kind text, ADD COLUMN actor_account_id bigint, ADD COLUMN source_recorded_at timestamptz;
ALTER TABLE manual_check ADD CONSTRAINT manual_check_ua_actor_shape CHECK(COALESCE((actor_kind IS NULL AND actor_account_id IS NULL AND source_recorded_at IS NULL) OR (actor_kind IN('personal','shared','system','unknown') AND source_recorded_at IS NOT NULL AND ((actor_kind='personal' AND actor_account_id>0) OR (actor_kind<>'personal' AND actor_account_id IS NULL))),false));
CREATE INDEX manual_check_ua_actor ON manual_check(actor_account_id,source_recorded_at DESC) WHERE actor_kind='personal';
ALTER TABLE review_event ADD COLUMN actor_kind text, ADD COLUMN actor_account_id bigint, ADD COLUMN source_recorded_at timestamptz;
ALTER TABLE review_event ADD CONSTRAINT review_event_ua_actor_shape CHECK(COALESCE((actor_kind IS NULL AND actor_account_id IS NULL AND source_recorded_at IS NULL) OR (actor_kind IN('personal','shared','system','unknown') AND source_recorded_at IS NOT NULL AND ((actor_kind='personal' AND actor_account_id>0) OR (actor_kind<>'personal' AND actor_account_id IS NULL))),false));
CREATE INDEX review_event_ua_actor ON review_event(actor_account_id,source_recorded_at DESC) WHERE actor_kind='personal';
ALTER TABLE well_event ADD COLUMN actor_kind text, ADD COLUMN actor_account_id bigint, ADD COLUMN source_recorded_at timestamptz;
ALTER TABLE well_event ADD CONSTRAINT well_event_ua_actor_shape CHECK(COALESCE((actor_kind IS NULL AND actor_account_id IS NULL AND source_recorded_at IS NULL) OR (actor_kind IN('personal','shared','system','unknown') AND source_recorded_at IS NOT NULL AND ((actor_kind='personal' AND actor_account_id>0) OR (actor_kind<>'personal' AND actor_account_id IS NULL))),false));
CREATE INDEX well_event_ua_actor ON well_event(actor_account_id,source_recorded_at DESC) WHERE actor_kind='personal';
-- Schema28: независимый additive UA feature; миграция не выдаёт доступ.
CREATE TABLE ua_activation (
 id boolean PRIMARY KEY DEFAULT true CHECK(id), generation bigint NOT NULL DEFAULT 1 CHECK(generation>0),
 tasks boolean NOT NULL DEFAULT false, self_history boolean NOT NULL DEFAULT false,
 collection boolean NOT NULL DEFAULT false, manager_usage boolean NOT NULL DEFAULT false,
 product boolean NOT NULL DEFAULT false, feedback boolean NOT NULL DEFAULT false,
 policy_approved boolean NOT NULL DEFAULT false, policy_version text NOT NULL DEFAULT '',
 catalog_version text NOT NULL DEFAULT 'ua-catalog-v1' CHECK(catalog_version='ua-catalog-v1'),
 org_timezone text NOT NULL DEFAULT 'Europe/Moscow' CHECK(org_timezone='Europe/Moscow'),
 cutoff_at timestamptz, restore_ready boolean NOT NULL DEFAULT false,
 ledger_watermark bigint NOT NULL DEFAULT 0 CHECK(ledger_watermark>=0),
 CHECK(NOT(tasks OR self_history OR collection OR manager_usage OR product OR feedback) OR (policy_approved AND policy_version<>'' AND cutoff_at IS NOT NULL))
);
INSERT INTO ua_activation(id) VALUES(true);
CREATE TABLE ua_subject_erasure (
 subject_id bigint PRIMARY KEY CHECK(subject_id>0), requested_at timestamptz NOT NULL,
 effective_at timestamptz NOT NULL, applied_watermark bigint NOT NULL CHECK(applied_watermark>=0)
);
CREATE TABLE ua_policy_notice (
 subject_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE RESTRICT,
 policy_version text NOT NULL CHECK(char_length(policy_version) BETWEEN 1 AND 200),
 acknowledged_at timestamptz NOT NULL DEFAULT now(), PRIMARY KEY(subject_id,policy_version)
);
CREATE TABLE ua_enrollment (
 subject_id bigint PRIMARY KEY REFERENCES auth_user(id) ON DELETE RESTRICT,
 cohort_id text NOT NULL CHECK(char_length(cohort_id) BETWEEN 1 AND 120),
 app_scope text NOT NULL CHECK(app_scope IN('research','cohort')), cohort_version text NOT NULL,
 enabled_from timestamptz NOT NULL, enabled_to timestamptz,
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 CHECK(enabled_to IS NULL OR enabled_to>=enabled_from), CHECK(app_scope='cohort' OR cohort_version='')
);
CREATE TABLE ua_employee_grant (
 viewer_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE RESTRICT,
 subject_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE RESTRICT,
 permission text NOT NULL CHECK(permission IN('ua.work.employee.read','ua.tasks.employee.manage','ua.usage.employee.read')),
 app_scope text NOT NULL CHECK(app_scope IN('research','cohort')), cohort_version text NOT NULL,
 org_kind text NOT NULL CHECK(org_kind IN('organization','ngdu','department')),
 ngdu_id bigint, department_id bigint,
 revision bigint NOT NULL DEFAULT 1 CHECK(revision>0), revoked_at timestamptz,
 PRIMARY KEY(viewer_id,subject_id,permission,app_scope,cohort_version),
 CHECK((org_kind='organization' AND ngdu_id IS NULL AND department_id IS NULL) OR
       (org_kind='ngdu' AND ngdu_id IS NOT NULL AND department_id IS NULL) OR
       (org_kind='department' AND ngdu_id IS NOT NULL AND department_id IS NOT NULL)),
 CHECK(app_scope='cohort' OR cohort_version='')
);
CREATE INDEX ua_employee_grant_viewer ON ua_employee_grant(viewer_id,permission,subject_id) WHERE revoked_at IS NULL;
CREATE TABLE ua_admin_event (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, request_id uuid NOT NULL UNIQUE,
 action text NOT NULL CHECK(action IN('grant','revoke','enroll','activate','erase','restore_prepare','restore_reconcile','restore_open')),
 fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32), viewer_id bigint, subject_id bigint,
 permission text, revision bigint NOT NULL CHECK(revision>0), recorded_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE ua_task (
 task_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, revision bigint NOT NULL DEFAULT 1 CHECK(revision>0),
 creator_id bigint REFERENCES auth_user(id) ON DELETE RESTRICT, assignee_id bigint REFERENCES auth_user(id) ON DELETE RESTRICT,
 visibility text NOT NULL CHECK(visibility IN('personal','managed')),
 status text NOT NULL DEFAULT 'assigned' CHECK(status IN('assigned','in_progress','completed','cancelled')),
 title text NOT NULL CHECK(char_length(title)<=160), description text NOT NULL DEFAULT '' CHECK(char_length(description)<=2000),
 due_date date NOT NULL CHECK(due_date BETWEEN '2000-01-01' AND '2100-12-31'),
 org_kind text NOT NULL CHECK(org_kind IN('organization','ngdu','department')), ngdu_id bigint,department_id bigint,
 app_scope text NOT NULL CHECK(app_scope IN('research','cohort')),cohort_version text NOT NULL, well_id bigint,
 started_at timestamptz,terminal_at timestamptz,created_at timestamptz NOT NULL DEFAULT now(),updated_at timestamptz NOT NULL DEFAULT now(),
 completion_kind text CHECK(completion_kind IN('result','self_reported')),completion_note text CHECK(char_length(completion_note)<=1000),
 CHECK((status IN('completed','cancelled'))=(terminal_at IS NOT NULL)),
 CHECK((org_kind='organization' AND ngdu_id IS NULL AND department_id IS NULL) OR (org_kind='ngdu' AND ngdu_id IS NOT NULL AND department_id IS NULL) OR (org_kind='department' AND ngdu_id IS NOT NULL AND department_id IS NOT NULL))
);
CREATE INDEX ua_task_assignee ON ua_task(assignee_id,status,due_date,task_id);
CREATE INDEX ua_task_manager ON ua_task(visibility,app_scope,cohort_version,due_date,task_id);
CREATE TABLE ua_task_event (
 event_id bigint GENERATED ALWAYS AS IDENTITY UNIQUE,task_id bigint NOT NULL REFERENCES ua_task(task_id) ON DELETE CASCADE,
 revision bigint NOT NULL CHECK(revision>0),actor_id bigint REFERENCES auth_user(id) ON DELETE RESTRICT,
 action text NOT NULL CHECK(action IN('create','start','complete','cancel','reopen','reassign','edit','link','unlink')),
 reason text CHECK(char_length(reason)<=1000),before_state jsonb,after_state jsonb NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(task_id,revision)
);
CREATE INDEX ua_task_event_history ON ua_task_event(task_id,revision DESC);
CREATE TABLE ua_task_command (
 actor_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE RESTRICT,request_id uuid NOT NULL,
 fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),task_id bigint NOT NULL REFERENCES ua_task(task_id) ON DELETE CASCADE,
 applied_revision bigint NOT NULL CHECK(applied_revision>0),action text NOT NULL,changed boolean NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(actor_id,request_id)
);
CREATE TABLE ua_task_result_link (
 link_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,task_id bigint NOT NULL REFERENCES ua_task(task_id) ON DELETE CASCADE,
 source_kind text NOT NULL CHECK(source_kind IN('manual_check','check_review','alert_review','well_event','file_check','file_check_review','passport_receipt','work_event')),
 source_key text NOT NULL CHECK(octet_length(source_key)<=2048),protected_locator bytea NOT NULL,
 actor_account_id bigint,created_revision bigint NOT NULL CHECK(created_revision>0),removed_revision bigint CHECK(removed_revision>created_revision)
);
CREATE UNIQUE INDEX ua_task_result_live ON ua_task_result_link(source_kind,source_key) WHERE removed_revision IS NULL;
CREATE TABLE ua_source_fact (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,source_kind text NOT NULL,
 source_key text NOT NULL CHECK(octet_length(source_key)<=2048),source_revision bigint,
 protected_locator bytea NOT NULL,actor_kind text NOT NULL CHECK(actor_kind IN('personal','shared','system','unknown')),
 actor_account_id bigint,source_recorded_at timestamptz NOT NULL,well_id bigint,
 app_scope text NOT NULL,cohort_version text NOT NULL,capture_version text NOT NULL,
 UNIQUE NULLS NOT DISTINCT(source_kind,source_key,source_revision)
);
CREATE INDEX ua_source_fact_actor ON ua_source_fact(actor_account_id,source_recorded_at DESC,id DESC);
CREATE TABLE ua_intent (
 subject_id bigint NOT NULL,intent_id uuid NOT NULL,event_id uuid NOT NULL,
 feature text NOT NULL CHECK(feature IN('wells','well_card','telemetry','risks','checks','reviews','equipment_passport','ua_tasks')),
 action text NOT NULL CHECK(char_length(action)<=100),catalog_version text NOT NULL CHECK(catalog_version='ua-catalog-v1'),
 stage text NOT NULL CHECK(stage IN('view','use')),accepted_at timestamptz NOT NULL,accepted_day date NOT NULL,
 cohort_id text NOT NULL,fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),
 session_digest text NOT NULL CHECK(session_digest ~ '^[0-9a-f]{64}$'),authz_epoch bigint NOT NULL CHECK(authz_epoch>0),policy_version text NOT NULL,activation_generation bigint NOT NULL CHECK(activation_generation>0),app_scope text NOT NULL CHECK(app_scope IN('research','cohort')),cohort_version text NOT NULL,
 disposition text NOT NULL DEFAULT 'pending' CHECK(disposition IN('pending','unknown','resolved')),
 PRIMARY KEY(subject_id,intent_id),UNIQUE(subject_id,event_id)
);
-- Delivery aliases are bounded independently of accepted use/event quota.
CREATE TABLE ua_intent_delivery (
 subject_id bigint NOT NULL,event_id uuid NOT NULL,intent_id uuid NOT NULL,slot smallint NOT NULL CHECK(slot IN(1,2)),
 PRIMARY KEY(subject_id,event_id),UNIQUE(subject_id,intent_id,slot),
 FOREIGN KEY(subject_id,intent_id) REFERENCES ua_intent(subject_id,intent_id) ON DELETE CASCADE
);
CREATE TABLE ua_ingest_day (
 day date NOT NULL,subject_id bigint NOT NULL CHECK(subject_id>=0),accepted_count integer NOT NULL DEFAULT 0 CHECK(accepted_count BETWEEN 0 AND 100000),exhausted boolean NOT NULL DEFAULT false,
 PRIMARY KEY(day,subject_id),CHECK(subject_id=0 OR accepted_count<=2000)
);
CREATE TABLE ua_ingest_rate (
 subject_id bigint PRIMARY KEY CHECK(subject_id>=0),minute_start timestamptz NOT NULL,post_count integer NOT NULL CHECK(post_count BETWEEN 0 AND 1000),CHECK(subject_id=0 OR post_count<=60)
);
CREATE INDEX ua_intent_cohort ON ua_intent(cohort_id,accepted_day,feature,subject_id);
CREATE INDEX ua_intent_subject ON ua_intent(subject_id,accepted_day,feature);
CREATE TABLE ua_outcome (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,source_identity text NOT NULL,action text NOT NULL,
 intent_id uuid,subject_id bigint,cohort_id text,
 feature text NOT NULL CHECK(feature IN('wells','well_card','telemetry','risks','checks','reviews','equipment_passport','ua_tasks')),
 kind text NOT NULL CHECK(kind IN('display_success','export_generated','preview_ready','committed','no_op','error','cancelled','waiting','unknown')),
 code text CHECK(code IN('validation','forbidden','conflict','unavailable','processing_failed')),
 recorded_at timestamptz NOT NULL,recorded_day date NOT NULL,UNIQUE(source_identity,action,kind)
);
CREATE INDEX ua_outcome_cohort ON ua_outcome(cohort_id,recorded_day,feature,subject_id);
CREATE INDEX ua_outcome_subject ON ua_outcome(subject_id,recorded_day,feature);
CREATE TABLE ua_eligibility_day (
 day date NOT NULL,subject_id bigint NOT NULL,feature text NOT NULL CHECK(feature IN('wells','well_card','telemetry','risks','checks','reviews','equipment_passport','ua_tasks')),
 cohort_id text NOT NULL,available boolean NOT NULL DEFAULT true CHECK(available),reason text NOT NULL,
 policy_version text NOT NULL,catalog_version text NOT NULL,epoch bigint NOT NULL CHECK(epoch>0),fingerprint bytea NOT NULL,
 PRIMARY KEY(day,subject_id,feature,cohort_id)
);
CREATE INDEX ua_eligibility_cohort ON ua_eligibility_day(cohort_id,feature,day,subject_id);
CREATE TABLE ua_coverage_day (
 day date NOT NULL,cohort_id text NOT NULL,policy_version text NOT NULL,catalog_version text NOT NULL,
 gate_complete boolean NOT NULL DEFAULT false,collector_complete boolean NOT NULL DEFAULT false,
 eligibility_complete boolean NOT NULL DEFAULT false,quota_gap boolean NOT NULL DEFAULT false,erasure_revision bigint NOT NULL DEFAULT 0 CHECK(erasure_revision>=0),
 heartbeat_at timestamptz,PRIMARY KEY(day,cohort_id)
);
CREATE TABLE ua_capture_outbox (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,source_identity text NOT NULL UNIQUE,source_kind text NOT NULL,
 protected_locator bytea NOT NULL,action text NOT NULL,recorded_at timestamptz NOT NULL,
 intent_id uuid,subject_id bigint,cohort_id text,
 status text NOT NULL DEFAULT 'pending' CHECK(status IN('pending','leased','processed','expired')),
 lease_until timestamptz,attempt_count integer NOT NULL DEFAULT 0 CHECK(attempt_count>=0),next_attempt_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ua_capture_claim ON ua_capture_outbox(status,next_attempt_at,id);
CREATE TABLE ua_feedback (
 feedback_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,actor_id bigint,request_id uuid NOT NULL,
 category text NOT NULL CHECK(category IN('missing','difficult','remove')),
 feature text NOT NULL CHECK(feature IN('wells','well_card','telemetry','risks','checks','reviews','equipment_passport','ua_tasks','new_feature')),
 description text NOT NULL CHECK(char_length(description) BETWEEN 1 AND 500),contact_text text CHECK(char_length(contact_text) BETWEEN 1 AND 200),display_name text,
 state text NOT NULL DEFAULT 'open' CHECK(state IN('open','closed')),recorded_at timestamptz NOT NULL DEFAULT now(),closed_at timestamptz,
 fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),cohort_id text NOT NULL,
 UNIQUE(actor_id,request_id),CHECK((contact_text IS NULL)=(display_name IS NULL)),CHECK(state<>'closed' OR contact_text IS NULL)
);
CREATE INDEX ua_feedback_cohort ON ua_feedback(cohort_id,recorded_at DESC,feedback_id DESC);

-- Restricted trusted origin evidence lives with the immutable source, never its DTO.
ALTER TABLE manual_check ADD COLUMN ua_origin bytea CHECK(ua_origin IS NULL OR octet_length(ua_origin)<=2048);
ALTER TABLE review_event ADD COLUMN ua_origin bytea CHECK(ua_origin IS NULL OR octet_length(ua_origin)<=2048);
ALTER TABLE well_event ADD COLUMN ua_origin bytea CHECK(ua_origin IS NULL OR octet_length(ua_origin)<=2048);
ALTER TABLE equipment_passport_receipt ADD COLUMN ua_origin bytea CHECK(ua_origin IS NULL OR octet_length(ua_origin)<=2048);
ALTER TABLE file_job ADD COLUMN ua_origin bytea CHECK(ua_origin IS NULL OR octet_length(ua_origin)<=2048);
ALTER TABLE ua_task_command ADD COLUMN ua_origin bytea CHECK(ua_origin IS NULL OR octet_length(ua_origin)<=2048);
ALTER TABLE ua_capture_outbox ADD COLUMN outcome_kind text NOT NULL CHECK(outcome_kind IN('display_success','export_generated','preview_ready','committed','no_op','error','cancelled','waiting','unknown')),
 ADD COLUMN outcome_code text CHECK(outcome_code IN('validation','forbidden','conflict','unavailable','processing_failed')),
 ADD COLUMN origin_accepted_at timestamptz;
ALTER TABLE ua_coverage_day ADD COLUMN degraded boolean NOT NULL DEFAULT false,
 ADD COLUMN read_gap boolean NOT NULL DEFAULT false,
 ADD COLUMN eligibility_gap boolean NOT NULL DEFAULT false;
CREATE TABLE ua_collector_state(app_scope text NOT NULL CHECK(app_scope IN('research','cohort')),cohort_version text NOT NULL,producer_role text NOT NULL CHECK(producer_role IN('api','file_worker')),process_id text NOT NULL,heartbeat_at timestamptz NOT NULL,PRIMARY KEY(app_scope,cohort_version,producer_role));

ALTER TABLE ua_outcome ADD COLUMN app_scope text NOT NULL DEFAULT 'research' CHECK(app_scope IN('research','cohort')),ADD COLUMN cohort_version text NOT NULL DEFAULT '';
ALTER TABLE ua_eligibility_day ADD COLUMN app_scope text NOT NULL DEFAULT 'research' CHECK(app_scope IN('research','cohort')),ADD COLUMN cohort_version text NOT NULL DEFAULT '';
ALTER TABLE ua_capture_outbox ADD COLUMN app_scope text NOT NULL DEFAULT 'research' CHECK(app_scope IN('research','cohort')),ADD COLUMN cohort_version text NOT NULL DEFAULT '';

-- Trusted source actor is retained for erasure even when original cohort is unprovable.
ALTER TABLE ua_capture_outbox ADD COLUMN source_actor_id bigint CHECK(source_actor_id IS NULL OR source_actor_id>0);
ALTER TABLE ua_outcome ADD COLUMN source_actor_id bigint CHECK(source_actor_id IS NULL OR source_actor_id>0);
CREATE INDEX ua_capture_actor ON ua_capture_outbox(source_actor_id,recorded_at);
CREATE INDEX ua_outcome_actor ON ua_outcome(source_actor_id,recorded_at);

-- Missing-outbox recovery scans only durable sources carrying original evidence.
CREATE INDEX manual_check_ua_recover ON manual_check(source_recorded_at,id) WHERE actor_kind='personal' AND ua_origin IS NOT NULL;
CREATE INDEX review_event_ua_recover ON review_event(source_recorded_at,kind,target_id,revision) WHERE actor_kind='personal' AND ua_origin IS NOT NULL;
CREATE INDEX well_event_ua_recover ON well_event(source_recorded_at,well_id,revision) WHERE actor_kind='personal' AND ua_origin IS NOT NULL;
CREATE INDEX passport_receipt_ua_recover ON equipment_passport_receipt(recorded_at,id) WHERE ua_origin IS NOT NULL;
CREATE INDEX task_command_ua_recover ON ua_task_command(recorded_at,actor_id,request_id) WHERE ua_origin IS NOT NULL;
CREATE INDEX file_job_ua_recover ON file_job(created_at,id) WHERE ua_actor_kind='personal' AND ua_origin IS NOT NULL;
CREATE INDEX file_job_ua_final_recover ON file_job(finished_at,id) WHERE ua_actor_kind='personal' AND ua_origin IS NOT NULL AND finished_at IS NOT NULL;

ALTER TABLE ua_capture_outbox ADD COLUMN policy_version text NOT NULL DEFAULT '';

ALTER TABLE ua_feedback ADD COLUMN app_scope text NOT NULL DEFAULT 'research' CHECK(app_scope IN('research','cohort')),
 ADD COLUMN cohort_version text NOT NULL DEFAULT '';
CREATE INDEX ua_feedback_actor_day ON ua_feedback(actor_id,recorded_at);
CREATE TABLE ua_feedback_close (
 actor_id bigint NOT NULL CHECK(actor_id>0),request_id uuid NOT NULL,
 feedback_id bigint NOT NULL,closed_at timestamptz NOT NULL,
 PRIMARY KEY(feedback_id),UNIQUE(actor_id,request_id)
);
CREATE INDEX ua_feedback_close_target ON ua_feedback_close(feedback_id,closed_at);

-- UA-only retention metadata: malformed evidence is discarded, never interpreted as user content.
CREATE FUNCTION ua_origin_forget(raw bytea,cutoff timestamptz,subject bigint) RETURNS boolean LANGUAGE plpgsql STABLE AS $$
DECLARE origin jsonb; accepted timestamptz; author bigint;
BEGIN
 origin:=convert_from(raw,'UTF8')::jsonb;
 accepted:=(origin->>'accepted_at')::timestamptz;
 author:=(origin->>'subject_id')::bigint;
 RETURN accepted IS NULL OR author IS NULL OR author<=0 OR accepted<cutoff OR(subject>0 AND author=subject)OR EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=author);
EXCEPTION WHEN others THEN RETURN true;
END $$;

ALTER TABLE ua_activation ADD COLUMN ledger_digest text NOT NULL DEFAULT '',
 ADD CHECK((ledger_watermark=0 AND ledger_digest='')OR(ledger_watermark>0 AND ledger_digest ~ '^[0-9a-f]{64}$'));
ALTER TABLE ua_admin_event ADD COLUMN operator_id bigint;
CREATE TABLE ua_erasure_work(subject_id bigint PRIMARY KEY,request_id uuid NOT NULL UNIQUE,
 requested_at timestamptz NOT NULL,fingerprint bytea,ledger_sequence bigint NOT NULL DEFAULT 0,ledger_digest text NOT NULL DEFAULT '',completed_at timestamptz,
 CHECK((ledger_sequence=0 AND ledger_digest='')OR(ledger_sequence>0 AND ledger_digest ~ '^[0-9a-f]{64}$')));
CREATE TABLE ua_operator_command(request_id uuid PRIMARY KEY,action text NOT NULL,fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),receipt jsonb,operator_id bigint NOT NULL,recorded_at timestamptz NOT NULL);
CREATE TABLE ua_restore_checkpoint(id boolean PRIMARY KEY CHECK(id),restore_id uuid NOT NULL,generation bigint NOT NULL,policy_version text NOT NULL,
 ledger_sequence bigint NOT NULL DEFAULT 0,ledger_digest text NOT NULL DEFAULT '',proof_digest text,prepared_at timestamptz NOT NULL,
 CHECK((ledger_sequence=0 AND ledger_digest='')OR(ledger_sequence>0 AND ledger_digest ~ '^[0-9a-f]{64}$')));

-- Actual SQL authority, never a caller-set GUC. Deployment grants EXECUTE explicitly to its maintenance role.
CREATE FUNCTION ua_maintenance_authority() RETURNS boolean LANGUAGE sql STABLE AS $$SELECT true$$;
REVOKE ALL ON FUNCTION ua_maintenance_authority() FROM PUBLIC;
CREATE FUNCTION ua_receipt_origin_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' AND TG_TABLE_NAME='equipment_passport_receipt' AND NEW.ua_origin IS NULL
 AND (to_jsonb(NEW)-'ua_origin')=(to_jsonb(OLD)-'ua_origin')
 AND has_function_privilege(session_user,'ua_maintenance_authority()','EXECUTE')
 AND current_setting('pulse.ua_maintenance',true)='on' THEN RETURN NEW;END IF;
 RAISE EXCEPTION 'equipment passport history is immutable';
END $$;
DROP TRIGGER equipment_passport_receipt_immutable ON equipment_passport_receipt;
CREATE TRIGGER equipment_passport_receipt_immutable BEFORE UPDATE OR DELETE ON equipment_passport_receipt FOR EACH ROW EXECUTE FUNCTION ua_receipt_origin_guard();

-- Tombstones are not deleted by TTL. Restored or explicitly reused numeric account IDs stay fenced.
CREATE FUNCTION ua_reject_subject_reuse() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN IF EXISTS(SELECT 1 FROM ua_subject_erasure WHERE subject_id=NEW.id)THEN RAISE EXCEPTION 'erased account identity cannot be reused';END IF;RETURN NEW;END $$;
CREATE TRIGGER ua_reject_subject_reuse BEFORE INSERT ON auth_user FOR EACH ROW EXECUTE FUNCTION ua_reject_subject_reuse();
CREATE TABLE ua_erasure_task(subject_id bigint NOT NULL,task_id bigint NOT NULL,PRIMARY KEY(subject_id,task_id));
ALTER TABLE ua_restore_checkpoint ADD COLUMN reconcile_done jsonb;
CREATE INDEX ua_intent_retention ON ua_intent(accepted_at);
CREATE INDEX ua_outcome_retention ON ua_outcome(recorded_at);
CREATE INDEX ua_eligibility_retention ON ua_eligibility_day(day);
CREATE INDEX ua_capture_retention ON ua_capture_outbox(recorded_at);
CREATE INDEX ua_capture_origin_retention ON ua_capture_outbox(origin_accepted_at)WHERE origin_accepted_at IS NOT NULL;
CREATE INDEX ua_feedback_retention ON ua_feedback(recorded_at);
CREATE INDEX ua_task_retention ON ua_task(terminal_at)WHERE terminal_at IS NOT NULL;
CREATE FUNCTION ua_task_history_guard()RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_TABLE_NAME='ua_task_event' AND has_function_privilege(session_user,'ua_maintenance_authority()','EXECUTE')AND current_setting('pulse.ua_maintenance',true)='on' THEN
 IF TG_OP='DELETE' THEN RETURN OLD;END IF;RETURN NEW;END IF;
 RAISE EXCEPTION 'UA task history is immutable';
END $$;
CREATE TRIGGER ua_task_event_immutable BEFORE UPDATE OR DELETE ON ua_task_event FOR EACH ROW EXECUTE FUNCTION ua_task_history_guard();
