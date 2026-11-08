-- Explicit operator step ONLY against the own app DB; never grants BI reader app access.
\set ON_ERROR_STOP on
DO $$ BEGIN
 IF current_database()<>'pulse_dev' OR to_regclass('dev_stand.stand_seed_manifest') IS NULL THEN
  RAISE EXCEPTION 'Own dev_stand app schema30 required';
 END IF;
END $$;
GRANT USAGE ON SCHEMA dev_stand TO pulse_dev_reader;
-- Column grants: employee/responsible text, raw outcomes, encrypted source secrets
-- and user/UA relations are not part of the fresh immutable guard.
REVOKE SELECT ON dev_stand.stand_seed_source_binding,dev_stand.stand_seed_upstream_binding,
 dev_stand.app_cohort,dev_stand.app_cohort_member,dev_stand.well FROM pulse_dev_reader;
GRANT SELECT(target_id,active_version,source_version,active_sha256) ON dev_stand.stand_seed_source_binding TO pulse_dev_reader;
GRANT SELECT(target_id,binding) ON dev_stand.stand_seed_upstream_binding TO pulse_dev_reader;
GRANT SELECT(version,manifest_sha256,expected_count) ON dev_stand.app_cohort TO pulse_dev_reader;
GRANT SELECT(version,well_id,unitek_id,armits_id) ON dev_stand.app_cohort_member TO pulse_dev_reader;
GRANT SELECT(id,unitek_id,armits_id) ON dev_stand.well TO pulse_dev_reader;
