#!/bin/bash
# Explicit provisioning only; no source tables or data change.
set -euo pipefail
[[ "${PULSE_LIVE_WRITER_PASSWORD:-}" =~ ^[0-9a-f]{64}$ ]] || { echo 'Independent live writer credential required' >&2; exit 1; }
psql -X -q -v ON_ERROR_STOP=1 --username "${POSTGRES_USER:-pulse_dev}" --dbname "${POSTGRES_DB:-pulse_dev}" <<'SQL'
\getenv writer_password PULSE_LIVE_WRITER_PASSWORD
DO $check$ BEGIN
 IF EXISTS(SELECT FROM pg_roles r WHERE rolname='pulse_dev_live_writer' AND
   (rolsuper OR rolcreatedb OR rolcreaterole OR rolbypassrls OR EXISTS(SELECT FROM pg_auth_members WHERE member=r.oid)))
 THEN RAISE EXCEPTION 'dedicated unprivileged writer required'; END IF;
END $check$;
SELECT format('CREATE ROLE pulse_dev_live_writer LOGIN PASSWORD %L', :'writer_password')
WHERE NOT EXISTS(SELECT FROM pg_roles WHERE rolname='pulse_dev_live_writer') \gexec
ALTER ROLE pulse_dev_live_writer PASSWORD :'writer_password';
ALTER ROLE pulse_dev_live_writer SET statement_timeout='45s';
ALTER ROLE pulse_dev_live_writer SET lock_timeout='5s';
GRANT CONNECT ON DATABASE pulse_dev TO pulse_dev_live_writer;
SQL
