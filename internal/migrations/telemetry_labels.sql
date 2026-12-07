ALTER TABLE telemetry_observation
 ADD COLUMN label text,
 ADD COLUMN confidence text,
 ADD COLUMN supersedes_id bigint REFERENCES telemetry_observation(observation_id) ON DELETE SET NULL,
 DROP CONSTRAINT telemetry_observation_comment_check,
 ADD CONSTRAINT telemetry_observation_comment_check CHECK(char_length(comment)<=2000 AND (label IS NOT NULL OR char_length(btrim(comment))>=1)),
 ADD CONSTRAINT telemetry_observation_label_check CHECK((label IS NULL AND confidence IS NULL) OR (label IS NOT NULL AND confidence IS NOT NULL
  AND label IN ('normal','unknown_anomaly','deposits_clogging','failure_1','failure_3','failure_4','failure_5','failure_6','failure_7','failure_10','failure_11','failure_12','failure_13')
  AND confidence IN ('sure','tentative')));
CREATE UNIQUE INDEX telemetry_observation_successor ON telemetry_observation(supersedes_id) WHERE supersedes_id IS NOT NULL;
CREATE TABLE telemetry_observation_withdrawal (
 observation_id bigint PRIMARY KEY REFERENCES telemetry_observation(observation_id) ON DELETE CASCADE,
 withdrawn_at timestamptz NOT NULL DEFAULT now()
);
