CREATE TABLE ua_task_review_tracking (
 id boolean PRIMARY KEY CHECK(id), started_at timestamptz NOT NULL
);
INSERT INTO ua_task_review_tracking(id,started_at)VALUES(true,now());
CREATE TABLE ua_task_submission (
 submission_id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 task_id bigint NOT NULL REFERENCES ua_task(task_id) ON DELETE RESTRICT,
 attempt_no bigint NOT NULL CHECK(attempt_no>0),
 attempt_number bigint CHECK(attempt_number>0),
 completion_revision bigint NOT NULL CHECK(completion_revision>0),
 submitted_at timestamptz NOT NULL,
 submitted_by bigint REFERENCES auth_user(id) ON DELETE RESTRICT,
 assignee_id bigint REFERENCES auth_user(id) ON DELETE RESTRICT,
 snapshot jsonb NOT NULL,
 UNIQUE(task_id,attempt_no), UNIQUE(task_id,completion_revision)
);
CREATE INDEX ua_task_submission_pending ON ua_task_submission(submitted_at,submission_id);
CREATE INDEX ua_task_submission_assignee ON ua_task_submission(assignee_id,submitted_at,submission_id);
CREATE TABLE ua_task_submission_resolution (
 submission_id bigint PRIMARY KEY REFERENCES ua_task_submission(submission_id) ON DELETE RESTRICT,
 kind text NOT NULL CHECK(kind IN('accepted','returned','withdrawn')),
 actor_id bigint REFERENCES auth_user(id) ON DELETE RESTRICT,
 recorded_at timestamptz NOT NULL,
 reason text CHECK(char_length(reason)<=1000),
 task_revision bigint NOT NULL CHECK(task_revision>0),
 request_id uuid,
 CHECK((kind='accepted' AND reason IS NULL) OR (kind IN('returned','withdrawn') AND reason IS NOT NULL AND char_length(btrim(reason))>0) OR (actor_id IS NULL AND reason IS NULL))
);
CREATE INDEX ua_task_resolution_time ON ua_task_submission_resolution(recorded_at,submission_id);
CREATE INDEX ua_task_submission_history ON ua_task_submission(task_id,submission_id DESC);
CREATE INDEX ua_task_resolution_actor ON ua_task_submission_resolution(actor_id);
CREATE FUNCTION ua_task_review_history_guard()RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF has_function_privilege(session_user,'ua_maintenance_authority()','EXECUTE')AND current_setting('pulse.ua_maintenance',true)='on' THEN
  IF TG_OP='DELETE' THEN RETURN OLD;END IF;RETURN NEW;
 END IF;
 RAISE EXCEPTION 'UA task review history is immutable';
END $$;
CREATE TRIGGER ua_task_submission_immutable BEFORE UPDATE OR DELETE ON ua_task_submission FOR EACH ROW EXECUTE FUNCTION ua_task_review_history_guard();
CREATE TRIGGER ua_task_resolution_immutable BEFORE UPDATE OR DELETE ON ua_task_submission_resolution FOR EACH ROW EXECUTE FUNCTION ua_task_review_history_guard();
