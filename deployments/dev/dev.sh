#!/usr/bin/env bash
set -euo pipefail
umask 077
HERE=$(cd "$(dirname "$0")" && pwd)
ENV_FILE=${PULSE_DEV_ENV:?Set PULSE_DEV_ENV to own private0600 env}
python3 -c 'import sys; from pathlib import Path; sys.path.insert(0,sys.argv[1]); from preflight import private_file; private_file(Path(sys.argv[2]))' "$HERE" "$ENV_FILE"
set -a
# Trusted own private file; never print resolved Compose or environment.
source "$ENV_FILE"
set +a
python3 -c 'import sys; sys.path.insert(0,sys.argv[1]); from preflight import validate_target; validate_target(sys.argv[2],sys.argv[3])' "$HERE" "$COMPOSE_PROJECT_NAME" "$PULSE_TARGET_UUID"
COMPOSE=(docker compose --env-file "$ENV_FILE" --project-name "$COMPOSE_PROJECT_NAME" -f "$HERE/compose.yaml" -f "$HERE/compose.observability.yaml")
watchdog_owned() {
  [ -f "$PULSE_PRIVATE_DIR/watchdog.pid" ] || return 1
  local pid command
  pid=$(cat "$PULSE_PRIVATE_DIR/watchdog.pid")
  [[ "$pid" =~ ^[0-9]+$ ]] || return 1
  command=$(ps -p "$pid" -o command= 2>/dev/null) || return 1
  [[ "$command" == *"$HERE/watchdog.py --state $PULSE_PRIVATE_DIR/watchdog.json"* ]]
}
stop_watchdog() { if watchdog_owned; then kill "$(cat "$PULSE_PRIVATE_DIR/watchdog.pid")"; fi; }
cutoff_latched() {
  [ -f "$PULSE_PRIVATE_DIR/watchdog.json" ] && python3 -c 'import json,sys; sys.exit(not bool(json.load(open(sys.argv[1])).get("stopped_reason")))' "$PULSE_PRIVATE_DIR/watchdog.json"
}
pg() { "${COMPOSE[@]}" exec -T postgres psql -X -v ON_ERROR_STOP=1 -U pulse_dev -d pulse_dev "$@"; }
ready() { pg -Atqc "SELECT EXISTS(SELECT FROM dev_stand.dev_seed_manifest WHERE state='ready' AND target_id='$PULSE_TARGET_UUID'::uuid)" 2>/dev/null | tail -1 | grep -qx t; }
case ${1:-status} in
  freeze) python3 "$HERE/freeze.py" ;;
  preflight)
    python3 "$HERE/preflight.py" --env-file "$ENV_FILE" --target "$PULSE_TARGET_UUID" --project "$COMPOSE_PROJECT_NAME" --output "$PULSE_PRIVATE_DIR/source-lock.json" ;;
  build)
    [ ! -f "$PULSE_PRIVATE_DIR/release-lock.json" ] || { echo "Release frozen; explicit new candidate required"; exit 1; }
    "$0" preflight
    "${COMPOSE[@]}" build --pull=false backend frontend data ml superset ;;
  up)
    "$0" preflight
    "${COMPOSE[@]}" up -d postgres
    if ! ready; then echo 'Initialization required: run explicit seed; only PostgreSQL started.'; exit 0; fi
    "${COMPOSE[@]}" up -d backend data ml frontend
    if [ -s "$PULSE_PRIVATE_DIR/bi-publication.txt" ]; then
      "${COMPOSE[@]}" --profile analytics up -d superset bi-gateway
    fi
    if [ -f "$PULSE_PRIVATE_DIR/observability.enabled" ]; then
      if cutoff_latched; then echo "Diagnostics cutoff remains latched; core/BI resumed"; else "$0" observability-up; fi
    fi
    echo 'Core started; prior BI publication resumed without bootstrap/refresh.'  ;;
  seed)
    "${COMPOSE[@]}" up -d postgres
    for _ in $(seq 1 40); do
      if pg -Atqc 'SELECT 1' >/dev/null 2>&1 && "${COMPOSE[@]}" exec -T postgres cat /proc/1/comm | grep -qx postgres; then break; fi
      sleep 1
    done
    pg -qc 'CREATE SCHEMA IF NOT EXISTS dev_stand'
    "${COMPOSE[@]}" run --rm --no-deps --entrypoint /app/migrate backend
    for phase in scaffold domain verify; do
      "${COMPOSE[@]}" run --rm --no-deps --user "$(id -u):$(id -g)" -e "DEV_DATABASE_URL=postgresql://pulse_dev:$PULSE_DB_PASSWORD@postgres:5432/pulse_dev?sslmode=disable" --entrypoint /app/devseed backend --apply --schema dev_stand --target-id "$PULSE_TARGET_UUID" --credentials-out /private/accounts.json --reader-role pulse_dev_reader --phase "$phase"
    done ;;
  down)
    stop_watchdog
    "${COMPOSE[@]}" --profile analytics --profile observability down ;; # Deliberately never removes volumes.
  status)
    "${COMPOSE[@]}" ps
    if ready; then echo 'core manifest ready'; else echo 'core manifest unavailable/not ready'; fi
    if [ -f "$PULSE_PRIVATE_DIR/watchdog.json" ]; then cat "$PULSE_PRIVATE_DIR/watchdog.json"; fi ;;
  observability-down)
    stop_watchdog
    "${COMPOSE[@]}" --profile observability stop otel-collector loki tempo prometheus grafana
    rm -f "$PULSE_PRIVATE_DIR/observability.enabled" ;;
  observability-up)
    if cutoff_latched; then echo 'Cutoff latched; explicit observability-recover required';exit 1; fi
    touch "$PULSE_PRIVATE_DIR/observability.enabled"
    "${COMPOSE[@]}" --profile observability up -d otel-collector loki tempo prometheus grafana
    if ! watchdog_owned; then
      python3 - "$HERE/watchdog.py" "$PULSE_PRIVATE_DIR/watchdog.json" "$PULSE_PRIVATE_DIR/watchdog.pid" "$PULSE_PRIVATE_DIR/watchdog.log" <<'PYLAUNCH'
import os,subprocess,sys
with open(sys.argv[4],'ab') as log:
    child=subprocess.Popen([sys.executable,sys.argv[1],'--state',sys.argv[2]],stdin=subprocess.DEVNULL,stdout=log,stderr=subprocess.STDOUT,start_new_session=True,close_fds=True)
fd=os.open(sys.argv[3],os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
with os.fdopen(fd,'w') as out:out.write(str(child.pid)+'\n')
PYLAUNCH
    fi ;;
  observability-recover)
    "$0" preflight
    stop_watchdog
    rm -f "$PULSE_PRIVATE_DIR/watchdog.json"
    "$0" observability-up ;;
  bi-refresh)
    ready || { echo 'Core must be ready';exit 1; }
    if cutoff_latched; then echo 'BI refresh disabled by watchdog';exit 1; fi
    "${COMPOSE[@]}" --profile analytics stop bi-gateway
    snapshot="snapshot-$(date -u +%Y%m%dT%H%M%SZ)"
    "${COMPOSE[@]}" run --rm --no-deps --user "$(id -u):$(id -g)" -v "$PULSE_PRIVATE_DIR:/private" data python -m scripts.export_dev_bi_snapshot --output "/private/$snapshot"
    "${COMPOSE[@]}" exec -T postgres psql -X -U pulse_dev -d pulse_dev_bi <"$HERE/provision-bi.sql"
    "${COMPOSE[@]}" run --rm --no-deps --user "$(id -u):$(id -g)" superset /app/.venv/bin/python -c 'import os,sys; from pathlib import Path; from dev_data import load_dev_snapshot; print(load_dev_snapshot(Path(sys.argv[1]),os.environ["PULSE_BI_OWNER_DSN"],os.environ["PULSE_BI_APP_DSN"]))' "/private/$snapshot/manifest.json" >"$PULSE_PRIVATE_DIR/.bi-publication.pending"
    "${COMPOSE[@]}" run --rm --no-deps superset /app/.venv/bin/superset db upgrade
    "${COMPOSE[@]}" run --rm --no-deps superset /app/.venv/bin/superset init
    "${COMPOSE[@]}" run --rm --no-deps superset /app/.venv/bin/python /app/pilot/bootstrap.py
    "${COMPOSE[@]}" --profile analytics up -d superset bi-gateway
    mv "$PULSE_PRIVATE_DIR/.bi-publication.pending" "$PULSE_PRIVATE_DIR/bi-publication.txt" ;;
  smoke)
    curl --fail --silent --show-error --resolve pulse-dev.localhost:8118:127.0.0.1 http://pulse-dev.localhost:8118/health
    curl --fail --silent --show-error http://127.0.0.1:8098/health
    curl --fail --silent --show-error http://127.0.0.1:8058/health ;;
  backup|restore|reset) if [ "$1" = reset ]; then stop_watchdog; fi; python3 "$HERE/backup.py" "$@" ;;
  jobs-new-run) shift; "$HERE/jobs.sh" new-run "$@" --root "$PULSE_PRIVATE_DIR/jobs" ;;
  *) echo 'preflight|build|seed|up|down|status|smoke|bi-refresh|observability-up|observability-recover|backup|restore|jobs-new-run|reset';exit 2 ;;
esac
