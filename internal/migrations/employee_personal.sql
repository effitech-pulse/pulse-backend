ALTER TABLE auth_user
 ADD COLUMN first_name text CHECK (char_length(first_name)<=120 AND first_name=btrim(first_name) AND first_name<>''),
 ADD COLUMN last_name text CHECK (char_length(last_name)<=120 AND last_name=btrim(last_name) AND last_name<>''),
 ADD COLUMN middle_name text CHECK (char_length(middle_name)<=120 AND middle_name=btrim(middle_name) AND middle_name<>''),
 ADD COLUMN birth_date date;
INSERT INTO backend_schema_migration(version) VALUES(26);
