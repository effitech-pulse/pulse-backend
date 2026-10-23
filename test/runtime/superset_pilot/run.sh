#!/usr/bin/env bash
# Synthetic pilot only: the caller provisions its own Pulse API/database first.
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
compose=(docker compose --env-file "$env_file" -f "$pilot_dir/compose.yaml")
"${compose[@]}" build
"${compose[@]}" run --rm superset /app/.venv/bin/superset db upgrade
"${compose[@]}" run --rm superset /app/.venv/bin/superset init
"${compose[@]}" run --rm superset /app/.venv/bin/python /app/pilot/bootstrap.py
"${compose[@]}" up -d
exec python3 "$pilot_dir/gateway.py"
