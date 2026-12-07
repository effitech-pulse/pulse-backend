CREATE TABLE ua_deviation_case (
 app_scope text NOT NULL, cohort_version text NOT NULL,well_id bigint NOT NULL REFERENCES well(id),
 measurement_field_id text NOT NULL,setpoint_field_id text NOT NULL,
 open_task_id bigint UNIQUE REFERENCES ua_task(task_id) ON DELETE SET NULL,
 PRIMARY KEY(app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id)
);
CREATE TABLE ua_deviation_task (
 task_id bigint PRIMARY KEY REFERENCES ua_task(task_id) ON DELETE CASCADE,
 app_scope text NOT NULL,cohort_version text NOT NULL,well_id bigint NOT NULL REFERENCES well(id),
 measurement_field_id text NOT NULL,setpoint_field_id text NOT NULL,
 context_snapshot jsonb NOT NULL,
 FOREIGN KEY(app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id) REFERENCES ua_deviation_case
);
CREATE INDEX ua_deviation_task_pair ON ua_deviation_task(app_scope,cohort_version,well_id,measurement_field_id,setpoint_field_id,task_id DESC);
CREATE FUNCTION ua_deviation_state_guard() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE relation ua_deviation_task; current_open bigint;
BEGIN
 SELECT * INTO relation FROM ua_deviation_task WHERE task_id=NEW.task_id;
 IF NOT FOUND THEN RETURN NEW; END IF;
 IF NEW.well_id IS DISTINCT FROM relation.well_id OR NEW.source_kind<>'manual' OR NEW.visibility<>'managed' THEN RAISE EXCEPTION 'immutable deviation source'; END IF;
 IF NEW.status='completed' AND nullif(btrim(NEW.completion_note),'') IS NULL THEN
  -- Only existing trusted UA erasure may clear personal text on a completed task.
  -- The GUC alone grants nothing; every workflow/source field stays unchanged.
  IF NOT (has_function_privilege(session_user,'ua_maintenance_authority()','EXECUTE')
    AND coalesce(current_setting('pulse.ua_maintenance',true),'')='on'
    AND (to_jsonb(NEW)-ARRAY['creator_id','assignee_id','title','description','completion_note','completion_conclusion'])=(to_jsonb(OLD)-ARRAY['creator_id','assignee_id','title','description','completion_note','completion_conclusion'])
    AND (NEW.creator_id IS NULL OR NEW.creator_id IS NOT DISTINCT FROM OLD.creator_id)
    AND (NEW.assignee_id IS NULL OR NEW.assignee_id IS NOT DISTINCT FROM OLD.assignee_id)
    AND NEW.title='Участник удалён' AND NEW.description='' AND NEW.completion_note IS NULL AND NEW.completion_conclusion IS NULL
    AND EXISTS(SELECT 1 FROM ua_erasure_task e JOIN ua_subject_erasure s ON s.subject_id=e.subject_id WHERE e.task_id=NEW.task_id))
  THEN RAISE EXCEPTION 'deviation completion requires note';END IF;
 END IF;
 SELECT open_task_id INTO current_open FROM ua_deviation_case WHERE app_scope=relation.app_scope AND cohort_version=relation.cohort_version AND well_id=relation.well_id AND measurement_field_id=relation.measurement_field_id AND setpoint_field_id=relation.setpoint_field_id FOR UPDATE;
 IF NEW.status IN('assigned','in_progress') AND NEW.assignee_id IS NOT NULL THEN
  IF current_open IS NOT NULL AND current_open<>NEW.task_id THEN RAISE EXCEPTION 'active deviation task exists' USING ERRCODE='23505';END IF;
  UPDATE ua_deviation_case SET open_task_id=NEW.task_id WHERE app_scope=relation.app_scope AND cohort_version=relation.cohort_version AND well_id=relation.well_id AND measurement_field_id=relation.measurement_field_id AND setpoint_field_id=relation.setpoint_field_id;
 ELSE
  UPDATE ua_deviation_case SET open_task_id=NULL WHERE open_task_id=NEW.task_id;
 END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER ua_deviation_state BEFORE UPDATE ON ua_task FOR EACH ROW EXECUTE FUNCTION ua_deviation_state_guard();
CREATE TABLE telemetry_observation (
 observation_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 app_scope text NOT NULL,cohort_version text NOT NULL,well_id bigint NOT NULL REFERENCES well(id),source_id text NOT NULL,
 channels text[] NOT NULL CHECK(cardinality(channels) BETWEEN 1 AND 50),
 from_at timestamptz NOT NULL,to_at timestamptz NOT NULL CHECK(to_at>from_at AND to_at<=from_at+interval '90 days'),
 comment text NOT NULL CHECK(char_length(btrim(comment)) BETWEEN 1 AND 2000),
 author_id bigint NOT NULL REFERENCES auth_user(id),request_id uuid NOT NULL,fingerprint bytea NOT NULL CHECK(octet_length(fingerprint)=32),
 recorded_at timestamptz NOT NULL DEFAULT now(),UNIQUE(author_id,request_id)
);
CREATE INDEX telemetry_observation_well ON telemetry_observation(app_scope,cohort_version,well_id,observation_id);
CREATE TABLE ua_deviation_observation (
 task_id bigint NOT NULL REFERENCES ua_deviation_task(task_id) ON DELETE CASCADE,
 observation_id bigint NOT NULL REFERENCES telemetry_observation(observation_id),
 created_revision bigint NOT NULL,removed_revision bigint,
 PRIMARY KEY(task_id,observation_id,created_revision),CHECK(removed_revision IS NULL OR removed_revision>created_revision)
);
CREATE UNIQUE INDEX ua_deviation_observation_live ON ua_deviation_observation(task_id,observation_id) WHERE removed_revision IS NULL;
