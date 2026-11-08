DO $$ BEGIN
 IF EXISTS(SELECT 1 FROM ua_task WHERE well_id <= 0) THEN
  RAISE EXCEPTION 'nonpositive legacy UA task well ID';
 END IF;
END $$;
CREATE TABLE ua_task_well (
 task_id bigint NOT NULL REFERENCES ua_task(task_id) ON DELETE RESTRICT,
 well_id bigint NOT NULL CHECK(well_id > 0),
 position smallint NOT NULL CHECK(position BETWEEN 1 AND 100),
 PRIMARY KEY(task_id,well_id), UNIQUE(task_id,position)
);
INSERT INTO ua_task_well(task_id,well_id,position)
 SELECT task_id,well_id,1 FROM ua_task WHERE well_id IS NOT NULL;
