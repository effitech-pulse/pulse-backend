CREATE TABLE employee_work_event (
 source_id text NOT NULL CHECK(char_length(source_id) BETWEEN 1 AND 160),
 event_id text NOT NULL CHECK(char_length(event_id) BETWEEN 1 AND 160),
 occurred_at timestamptz NOT NULL,
 recorded_at timestamptz NOT NULL DEFAULT now(),
 actor_account_id bigint NOT NULL REFERENCES auth_user(id) ON DELETE RESTRICT,
 actor_kind text NOT NULL CHECK(actor_kind='personal'),
 action text NOT NULL CHECK(action IN('create','start','complete','cancel','reopen','reassign','edit','link','unlink')),
 object_id text NOT NULL CHECK(char_length(object_id) BETWEEN 1 AND 500),
 task_id bigint REFERENCES ua_task(task_id) ON DELETE SET NULL,
 app_scope text NOT NULL CHECK(app_scope IN('research','cohort')),
 cohort_version text NOT NULL,
 org_kind text NOT NULL CHECK(org_kind IN('organization','ngdu','department')),
 ngdu_id bigint,
 department_id bigint,
 payload_hash bytea NOT NULL CHECK(octet_length(payload_hash)=32),
 synthetic boolean NOT NULL,
 PRIMARY KEY(source_id,event_id),
 CHECK((app_scope='research' AND cohort_version='') OR (app_scope='cohort' AND cohort_version<>'')),
 CHECK((org_kind='organization' AND ngdu_id IS NULL AND department_id IS NULL) OR (org_kind='ngdu' AND ngdu_id IS NOT NULL AND department_id IS NULL) OR (org_kind='department' AND ngdu_id IS NOT NULL AND department_id IS NOT NULL))
);
CREATE INDEX employee_work_event_actor_time ON employee_work_event(actor_account_id,occurred_at DESC,source_id,event_id);
CREATE INDEX employee_work_event_retention ON employee_work_event(occurred_at);
