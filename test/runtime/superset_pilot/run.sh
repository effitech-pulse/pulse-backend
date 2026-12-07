#!/usr/bin/env bash
# Isolated pilot: the caller provisions its own Pulse API/database first.
set -euo pipefail
pilot_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
env_file="${1:?Usage: run.sh /absolute/path/to/private-runtime.env}"
if [[ "$env_file" != /* ]]; then
  echo 'The private environment file must have an absolute path.' >&2
  exit 2
fi
# This is a trusted, locally generated shell environment file. Never use an
# untrusted downloaded env file: sourcing a shell file executes its contents.
set -a
source "$env_file"
set +a
: "${PULSE_FE_DIST:?required}" "${PULSE_BI_GATEWAY_SECRET:?required}"
compose_file="$pilot_dir/compose.yaml"
case "${PULSE_BI_MODE:-synthetic}" in
  synthetic) ;;
  prep_test)
    compose_file="$pilot_dir/compose.real.yaml"
    : "${PULSE_BI_APP_DSN:?required}" "${PULSE_BI_OWNER_DSN:?required}"
    export PULSE_BI_GATEWAY_PORT=8106
    export PULSE_API_URL="${PULSE_API_URL:-http://127.0.0.1:8046}"
    export SUPERSET_URL="${SUPERSET_URL:-http://127.0.0.1:8107}"
    # Guard must pass before metadata changes or opening the gateway.
    PYTHONPATH="$pilot_dir" "${PULSE_BI_PYTHON:-python3}" -c 'from real_data import current_snapshot; current_snapshot()'
    ;;
  *) echo 'PULSE_BI_MODE must be synthetic or prep_test' >&2; exit 2 ;;
esac
compose=(docker compose --env-file "$env_file" -f "$compose_file")
"${compose[@]}" build
"${compose[@]}" run --rm superset /app/.venv/bin/superset db upgrade
"${compose[@]}" run --rm superset /app/.venv/bin/superset init
"${compose[@]}" run --rm superset /app/.venv/bin/python /app/pilot/bootstrap.py
"${compose[@]}" up -d
exec "${PULSE_BI_PYTHON:-python3}" "$pilot_dir/gateway.py"
