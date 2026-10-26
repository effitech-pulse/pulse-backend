ALTER TABLE auth_user
 ADD COLUMN workplace_ngdu_id bigint REFERENCES ngdu(id) ON DELETE RESTRICT,
 ADD COLUMN workplace_department_id bigint REFERENCES department(id) ON DELETE RESTRICT,
 ADD CONSTRAINT auth_user_workplace_shape CHECK (workplace_department_id IS NULL OR workplace_ngdu_id IS NOT NULL);
CREATE INDEX auth_user_workplace_ngdu_idx ON auth_user(workplace_ngdu_id) WHERE workplace_ngdu_id IS NOT NULL;
CREATE INDEX auth_user_workplace_department_idx ON auth_user(workplace_department_id) WHERE workplace_department_id IS NOT NULL;
INSERT INTO backend_schema_migration(version) VALUES(20);
