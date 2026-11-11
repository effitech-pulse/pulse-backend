ALTER TABLE ua_task ADD COLUMN source_kind text NOT NULL DEFAULT 'manual' CHECK(source_kind IN('manual','model_alert')),
 ADD COLUMN priority text NOT NULL DEFAULT 'normal' CHECK(priority IN('normal','high')),
 ADD COLUMN assignment_required boolean NOT NULL DEFAULT false,
 ADD COLUMN completion_conclusion text CHECK(completion_conclusion IN('confirmed','not_confirmed','inconclusive')),
 ADD COLUMN source_cohort_version text,
 ADD CONSTRAINT ua_model_task_source CHECK((source_kind='manual' AND source_cohort_version IS NULL) OR(source_kind='model_alert' AND visibility='managed' AND well_id IS NOT NULL AND well_id>0 AND source_cohort_version IS NOT NULL AND source_cohort_version<>''));
CREATE UNIQUE INDEX ua_model_task_open ON ua_task(app_scope,cohort_version,source_cohort_version,well_id) WHERE source_kind='model_alert' AND status IN('assigned','in_progress') AND assignee_id IS NOT NULL;
ALTER TABLE ua_task_event ADD COLUMN actor_kind text NOT NULL DEFAULT 'personal' CHECK(actor_kind IN('personal','system','unknown'));
ALTER TABLE ua_task_event DROP CONSTRAINT ua_task_event_action_check;
ALTER TABLE ua_task_event ADD CONSTRAINT ua_task_event_action_check CHECK(action IN('create','start','complete','cancel','reopen','reassign','edit','link','unlink','source_update'));
CREATE TABLE ua_model_task_state(
 app_scope text NOT NULL CHECK(app_scope IN('research','cohort')),cohort_version text NOT NULL CHECK(app_scope='cohort' OR cohort_version=''),
 source_cohort_version text NOT NULL CHECK(source_cohort_version<>''),well_id bigint NOT NULL CHECK(well_id>0),
 last_run_id bigint NOT NULL DEFAULT 0 CHECK(last_run_id>=0),last_alert_id bigint REFERENCES ml_alert(id) ON DELETE RESTRICT,
 open_task_id bigint UNIQUE REFERENCES ua_task(task_id) ON DELETE SET NULL,pending_from_run_id bigint,
 routing_reason text CHECK(routing_reason IN('owner_missing','owner_ambiguous','owner_inactive','owner_out_of_scope','manager_missing','manager_ambiguous','permissions_missing','subject_erased')),
 updated_at timestamptz NOT NULL DEFAULT now(),PRIMARY KEY(app_scope,cohort_version,source_cohort_version,well_id)
);
CREATE TABLE ua_model_task_alert(
 alert_id bigint PRIMARY KEY REFERENCES ml_alert(id) ON DELETE RESTRICT,
 task_id bigint REFERENCES ua_task(task_id) ON DELETE SET NULL,
 run_id bigint NOT NULL REFERENCES ml_run(id) ON DELETE RESTRICT,well_id bigint NOT NULL CHECK(well_id>0),
 app_scope text NOT NULL CHECK(app_scope IN('research','cohort')),cohort_version text NOT NULL CHECK(app_scope='cohort' OR cohort_version=''),
 source_cohort_version text NOT NULL CHECK(source_cohort_version<>''),
 verdict text NOT NULL CHECK(verdict IN('watch','alert')),recorded_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ua_model_task_alert_task ON ua_model_task_alert(task_id,alert_id);
CREATE INDEX ua_model_task_pending ON ua_model_task_alert(app_scope,cohort_version,source_cohort_version,well_id,run_id) WHERE task_id IS NULL;
CREATE FUNCTION ua_model_task_alert_guard() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF TG_OP='UPDATE' THEN
  IF(to_jsonb(NEW)-'task_id')IS DISTINCT FROM(to_jsonb(OLD)-'task_id') THEN RAISE EXCEPTION 'model source identity is immutable';END IF;
  IF OLD.task_id IS NOT NULL AND NEW.task_id IS DISTINCT FROM OLD.task_id
   AND NOT(NEW.task_id IS NULL AND pg_trigger_depth()>1 AND NOT EXISTS(SELECT 1 FROM ua_task WHERE task_id=OLD.task_id))
   THEN RAISE EXCEPTION 'model episode binding is immutable';END IF;
 END IF;
 IF NEW.task_id IS NOT NULL AND NOT EXISTS(SELECT 1 FROM ua_task t WHERE t.task_id=NEW.task_id AND t.source_kind='model_alert' AND t.app_scope=NEW.app_scope AND t.cohort_version=NEW.cohort_version AND t.source_cohort_version=NEW.source_cohort_version AND t.well_id=NEW.well_id)
 THEN RAISE EXCEPTION 'model episode source mismatch';END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER ua_model_task_alert_binding BEFORE INSERT OR UPDATE ON ua_model_task_alert FOR EACH ROW EXECUTE FUNCTION ua_model_task_alert_guard();
