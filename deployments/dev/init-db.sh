#!/bin/bash
set -euo pipefail
psql -v ON_ERROR_STOP=1 --username "$POSTGRES_USER" --dbname "$POSTGRES_DB" \
  -v reader_password="$PULSE_READER_PASSWORD" -v bi_password="$PULSE_BI_PASSWORD" -v meta_password="$PULSE_META_PASSWORD" <<'SQL'
CREATE ROLE pulse_dev_reader LOGIN PASSWORD :'reader_password';
CREATE ROLE pulse_dev_bi LOGIN PASSWORD :'bi_password';
CREATE ROLE pulse_bi_reader LOGIN PASSWORD :'reader_password';
CREATE ROLE pulse_dev_meta LOGIN PASSWORD :'meta_password';
ALTER ROLE pulse_dev_reader SET default_transaction_read_only = on;
ALTER ROLE pulse_bi_reader SET default_transaction_read_only = on;
ALTER ROLE pulse_dev_reader SET statement_timeout = '45s';
ALTER ROLE pulse_bi_reader SET statement_timeout = '45s';
CREATE DATABASE pulse_dev_bi OWNER pulse_dev_bi;
CREATE DATABASE pulse_dev_meta OWNER pulse_dev_meta;
REVOKE ALL ON DATABASE pulse_dev FROM PUBLIC;
GRANT CONNECT ON DATABASE pulse_dev TO pulse_dev_reader;
REVOKE ALL ON DATABASE pulse_dev_bi FROM PUBLIC;
GRANT CONNECT ON DATABASE pulse_dev_bi TO pulse_bi_reader;
SQL

# New targets may opt into the separate writer identity. Live DML grants are
# deliberately published only by explicit devseed --phase live after migrations.
if [ -n "${PULSE_LIVE_WRITER_PASSWORD:-}" ]; then
  bash /runtime/prepare-live-role.sh
fi
