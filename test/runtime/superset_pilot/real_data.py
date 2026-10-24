"""Проверка и публикация PREP100 в собственный app/BI контур.

Источники не подключаются: принимается только готовый приватный снимок T1.
Во время load/rollback gateway должен быть остановлен. При частичном commit
app/BI guard закрывает доступ до восстановления согласованной пары.
"""
from __future__ import annotations

import argparse
from dataclasses import dataclass
from datetime import date, datetime, timedelta, timezone
import gzip
import hashlib
import json
import math
import os
from pathlib import Path
from typing import Any
from uuid import UUID


APP_FIELDS = ("well_id", "unitek_id", "armits_id", "revision", "well_number", "ngdu",
              "department", "fund_type", "active", "archived_at")
MEMBER_FIELDS = ("well_id", "unitek_id", "armits_id", "revision")
REGISTRY_FIELDS = ("well_id", "well_number", "ngdu", "ngdu_name", "department",
                   "department_name", "fund_type", "active", "archived_at", "telemetry_loaded", "snapshot_id")
TELEMETRY_FIELDS = ("well_id", "param", "bucket_start", "bucket_end", "event_at", "value", "unit",
                    "quality", "aggregation", "origin", "snapshot_id")
INCIDENT_FIELDS = ("incident_id", "well_id", "failure_date", "failure_type", "days_before",
                   "is_future", "provenance", "as_of_date", "snapshot_id")


def canonical_hash(value: Any) -> str:
    """Вычисляет согласованный SHA256 канонического JSON."""
    return hashlib.sha256(json.dumps(value, ensure_ascii=False, allow_nan=False, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def utc(value: str) -> datetime:
    """Проверяет UTC timestamp, совместимо с Python3.10 образа Superset."""
    parsed = datetime.fromisoformat(value.replace("Z", "+00:00"))
    if parsed.tzinfo is None or parsed.utcoffset() != timedelta(0):
        raise ValueError("UTC timestamp required")
    return parsed


def catalog_hash(wells: list[dict[str, Any]]) -> str:
    """Отпечаток всех полей каталога, влияющих на права и привязки."""
    rows = []
    for well in sorted(wells, key=lambda w: w["well_id"]):
        row = {k: well[k] for k in APP_FIELDS}
        if row["archived_at"] is not None:
            row["archived_at"] = utc(str(row["archived_at"])).isoformat()
        rows.append(row)
    return canonical_hash(rows)


@dataclass
class Snapshot:
    """Проверенный payload перед первой операцией записи."""

    manifest: dict[str, Any]
    rows: dict[str, list[dict[str, Any]]]


def validate_member_bindings(members: list[dict[str, Any]], wells: list[dict[str, Any]]) -> None:
    """Captured cohort immutable; текущая revision может только продвинуться."""
    captured = {m["well_id"]: m for m in members}
    if len(captured) != len(members) or set(captured) != {w["well_id"] for w in wells}:
        raise ValueError("Captured cohort membership mismatch")
    for well in wells:
        member = captured[well["well_id"]]
        if (set(member) != set(MEMBER_FIELDS) or type(member["revision"]) is not int
                or member["revision"] <= 0 or well["revision"] < member["revision"]
                or any(well[k] != member[k] for k in ("unitek_id", "armits_id"))):
            raise ValueError("Captured cohort binding drift")


def validate_snapshot(path: Path) -> Snapshot:
    """Отклоняет неполный, чужой, изменённый или некорректный ready snapshot."""
    manifest = json.loads(path.read_text())
    if (manifest["schema_version"] != 1 or manifest["data_mode"] != "prep_test"
            or manifest["origin"] != "prep_telemetry_emulator" or manifest["aggregation"] != "sampled_hourly"):
        raise ValueError("Unsupported snapshot provenance")
    sid = str(UUID(manifest["snapshot_id"]))
    if sid != manifest["snapshot_id"]:
        raise ValueError("Noncanonical snapshot UUID")
    start, end = utc(manifest["start"]), utc(manifest["end"])
    utc(manifest["extracted_at"])
    as_of = date.fromisoformat(manifest["as_of_date"])
    if end - start != timedelta(days=7) or start.time().isoformat() != "00:00:00":
        raise ValueError("Seven full UTC days required")
    cohort = manifest["cohort"]
    ids = cohort["well_ids"]
    if (cohort["version"] != "presentation-v1" or len(ids) != 100 or ids != sorted(set(ids))
            or any(type(i) is not int or i <= 0 for i in ids)):
        raise ValueError("Exact100 positive Pulse PK required")
    if len(cohort["manifest_sha256"]) != 64:
        raise ValueError("Canonical cohort identity required")
    channels = manifest["channels"]
    params = {c["param"]: c["unit"] for c in channels}
    if (len(channels) != 13 or len(params) != 13 or canonical_hash(channels) != manifest["channels_sha256"]
            or any(p.startswith("set_") for p in params)):
        raise ValueError("Invalid channel manifest")
    rows: dict[str, list[dict[str, Any]]] = {}
    for name in ("wells", "incidents", "telemetry"):
        entry = manifest["files"][name]
        file = path.parent / entry["path"]
        if entry["path"] != name + ".ndjson.gz" or file.is_symlink() or file.stat().st_size > 64 * 1024 * 1024:
            raise ValueError("Invalid snapshot file")
        if hashlib.sha256(file.read_bytes()).hexdigest() != entry["sha256"]:
            raise ValueError("Snapshot checksum mismatch")
        payload = []
        # Bound decompressed size/line length as well as compressed bytes.
        size = 0
        with gzip.open(file, "rt", encoding="utf-8") as stream:
            for line in stream:
                size += len(line)
                if len(line) > 16384 or size > 256 * 1024 * 1024 or len(payload) >= 218400:
                    raise ValueError("Snapshot exceeds pilot bounds")
                row = json.loads(line)
                if row["snapshot_id"] != sid or type(row["well_id"]) is not int or row["well_id"] not in ids:
                    raise ValueError("Cross-snapshot or noncohort row")
                payload.append(row)
        if len(payload) != entry["rows"]:
            raise ValueError("Snapshot count mismatch")
        rows[name] = payload
    wells = rows["wells"]
    if len(wells) != 100 or sorted(w["well_id"] for w in wells) != ids:
        raise ValueError("Registry membership mismatch")
    members = cohort["members"]
    if members != sorted(members, key=lambda m: m["well_id"]):
        raise ValueError("Captured members must be ordered")
    validate_member_bindings(members, wells)
    if canonical_hash(members) != cohort["members_sha256"]:
        raise ValueError("Cohort member fingerprint mismatch")
    if ({w["unitek_id"] for w in wells} != set(range(-900099, -899999))
            or len({w["armits_id"] for w in wells}) != 100):
        raise ValueError("PREP external bindings required")
    for well in wells:
        if (type(well["active"]) is not bool or type(well["telemetry_loaded"]) is not bool
                or type(well["revision"]) is not int or well["revision"] <= 0
                or well["fund_type"] not in {"presentation", "operational"}
                or type(well["ngdu"]) is not int or type(well["department"]) is not int):
            raise ValueError("Invalid registry metadata")
    seen = set()
    observed = {p: 0 for p in params}
    loaded = set()
    for row in rows["telemetry"]:
        at, until = utc(row["bucket_start"]), utc(row["bucket_end"])
        key = (row["well_id"], row["param"], at)
        if (key in seen or row["param"] not in params or not start <= at < end
                or (at-start).total_seconds() % 3600 != 0 or until-at != timedelta(hours=1)
                or row["unit"] != params[row["param"]] or row["aggregation"] != "sampled_hourly"
                or row["origin"] != "prep_telemetry_emulator"):
            raise ValueError("Invalid telemetry grain/provenance")
        seen.add(key)
        value, quality = row["value"], row["quality"]
        if quality not in {"observed", "invalid_marker", "nonfinite", "missing_sample"}:
            raise ValueError("Invalid quality")
        if quality == "observed":
            if type(value) not in {float, int} or not math.isfinite(value):
                raise ValueError("Nonfinite observed sample")
            observed[row["param"]] += 1
            loaded.add(row["well_id"])
        elif value is not None:
            raise ValueError("Invalid sample must be null")
        if (quality == "missing_sample" and row["event_at"] is not None
                or quality != "missing_sample" and utc(row["event_at"]) != at):
            raise ValueError("Invalid sample timestamp")
    if len(seen) != 218400:
        raise ValueError("Incomplete hourly grid")
    if any(w["telemetry_loaded"] != (w["well_id"] in loaded) for w in wells):
        raise ValueError("Registry coverage mismatch")
    coverage = manifest["coverage"]
    if (coverage["catalog_wells"] != 100 or coverage["telemetry_wells"] != len(loaded)
            or coverage["expected_rows"] != 218400 or coverage["observed_rows"] != sum(observed.values())
            or coverage["by_param"] != {p: {"expected": 16800, "observed": n} for p,n in observed.items()}):
        raise ValueError("Coverage mismatch")
    incidents = set()
    for row in rows["incidents"]:
        if (type(row["incident_id"]) is not int or row["incident_id"] <= 0 or row["incident_id"] in incidents
                or date.fromisoformat(row["failure_date"]) > as_of or row["is_future"] is not False
                or row["as_of_date"] != manifest["as_of_date"] or row["provenance"] != "prep_test_unverified"):
            raise ValueError("Invalid incident journal")
        incidents.add(row["incident_id"])
    manifest["catalog_hash"] = catalog_hash(wells)
    return Snapshot(manifest, rows)


def connect(dsn: str, expected_database: str) -> Any:
    """Подключается только к отдельной БД ANA03, источники запрещены."""
    import psycopg2
    conn = psycopg2.connect(dsn, connect_timeout=5, options="-c statement_timeout=45000 -c lock_timeout=5000")
    try:
        with conn.cursor() as cur:
            cur.execute("SELECT current_database()")
            if cur.fetchone()[0] != expected_database:
                raise ValueError("Only own ANA03 database is allowed")
        conn.rollback()
        return conn
    except Exception:
        conn.close()
        raise


def connect_pair(app_dsn: str, bi_dsn: str) -> tuple[Any, Any]:
    """Закрывает первое соединение при отказе второй БД."""
    app = connect(app_dsn, "pulse_ana03_app")
    try:
        return app, connect(bi_dsn, "pulse_ana03_bi")
    except Exception:
        app.close()
        raise


def lock_publication(app: Any) -> None:
    """Исключает одновременные loader/rollback в одном own app realm."""
    with app.cursor() as cur:
        cur.execute("SELECT pg_try_advisory_lock(81068107)")
        if not cur.fetchone()[0]:
            raise ValueError("Another ANA03 publication is running")
    app.rollback()  # Session lock survives transactions until this connection closes.


def app_catalog(conn: Any) -> list[dict[str, Any]]:
    """Читает полный замороженный каталог копии, а не scoped browser response."""
    with conn.cursor() as cur:
        cur.execute("SELECT id,unitek_id,armits_id,revision,well_number,ngdu,department,fund_type,active,archived_at FROM well ORDER BY id")
        return [dict(zip(APP_FIELDS, [v.isoformat() if isinstance(v, datetime) else v for v in row])) for row in cur.fetchall()]


def replace_catalog(conn: Any, snapshot: Snapshot) -> None:
    """Переносит только100 каталогов, справочники и immutable cohort; auth не копируется."""
    from psycopg2.extras import execute_values
    wells, manifest = snapshot.rows["wells"], snapshot.manifest
    with conn.cursor() as cur:
        cur.execute("CREATE SCHEMA IF NOT EXISTS ana03_private")
        cur.execute("CREATE TABLE IF NOT EXISTS ana03_private.current_snapshot (singleton boolean PRIMARY KEY CHECK(singleton), snapshot_id uuid NOT NULL, catalog_hash text NOT NULL)")
        cur.execute("SELECT version,manifest_sha256 FROM app_cohort")
        existing = cur.fetchall()
        if existing and existing != [(manifest["cohort"]["version"], manifest["cohort"]["manifest_sha256"])]:
            raise ValueError("Own app has another immutable cohort")
        cur.execute("SELECT id FROM well")
        if set(r[0] for r in cur.fetchall()) - set(manifest["cohort"]["well_ids"]):
            raise ValueError("Own app is not an isolated PREP100 catalog")
        ngdus = {(w["ngdu"], w["ngdu_name"] or str(w["ngdu"])) for w in wells}
        departments = {(w["department"], w["department_name"] or str(w["department"])) for w in wells}
        execute_values(cur,"INSERT INTO ngdu(id,name) VALUES %s ON CONFLICT(id) DO UPDATE SET name=excluded.name",sorted(ngdus))
        execute_values(cur,"INSERT INTO department(id,name) OVERRIDING SYSTEM VALUE VALUES %s ON CONFLICT(id) DO UPDATE SET name=excluded.name",sorted(departments))
        fields = APP_FIELDS
        execute_values(cur,"INSERT INTO well(id,unitek_id,armits_id,revision,well_number,ngdu,department,fund_type,active,archived_at) OVERRIDING SYSTEM VALUE VALUES %s ON CONFLICT(id) DO UPDATE SET unitek_id=excluded.unitek_id,armits_id=excluded.armits_id,revision=excluded.revision,well_number=excluded.well_number,ngdu=excluded.ngdu,department=excluded.department,fund_type=excluded.fund_type,active=excluded.active,archived_at=excluded.archived_at",[tuple(w[k] for k in fields) for w in wells])
        cur.execute("SELECT setval(pg_get_serial_sequence('well','id'),(SELECT max(id) FROM well),true)")
        cur.execute("SELECT setval(pg_get_serial_sequence('department','id'),greatest((SELECT max(id) FROM department),1),true)")
        cur.execute("INSERT INTO app_cohort(version,manifest_sha256) VALUES(%s,%s) ON CONFLICT DO NOTHING",(manifest["cohort"]["version"],manifest["cohort"]["manifest_sha256"]))
        members = [(manifest["cohort"]["version"],*(w[k] for k in MEMBER_FIELDS)) for w in manifest["cohort"]["members"]]
        execute_values(cur,"INSERT INTO app_cohort_member(version,well_id,unitek_id,armits_id,revision) VALUES %s ON CONFLICT DO NOTHING",members)
        cur.execute("SELECT well_id,unitek_id,armits_id,revision FROM app_cohort_member WHERE version=%s ORDER BY well_id",(manifest["cohort"]["version"],))
        if canonical_hash([dict(zip(MEMBER_FIELDS,row)) for row in cur.fetchall()]) != manifest["cohort"]["members_sha256"]:
            raise ValueError("Immutable app cohort drift")
        cur.execute("INSERT INTO ana03_private.current_snapshot VALUES(true,%s,%s) ON CONFLICT(singleton) DO UPDATE SET snapshot_id=excluded.snapshot_id,catalog_hash=excluded.catalog_hash",(manifest["snapshot_id"],manifest["catalog_hash"]))
        if catalog_hash(app_catalog(conn)) != manifest["catalog_hash"]:
            raise ValueError("Copied app catalog mismatch")


def verify_reader(cur: Any) -> None:
    """Проверяет actual least-privilege reader, включая вложенные XML helpers."""
    cur.execute("SELECT rolconfig,rolsuper,rolcreaterole,rolcreatedb FROM pg_roles WHERE rolname='pulse_bi_reader'")
    policy = cur.fetchone()
    if (not policy or any(policy[1:]) or "default_transaction_read_only=on" not in (policy[0] or [])
            or "statement_timeout=45s" not in (policy[0] or [])):
        raise ValueError("Provision read-only BI reader with 45s timeout first")
    cur.execute("SELECT count(*) FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='pg_catalog' AND p.proname ~ '^(query|table|schema|database|cursor)_to_xml' AND has_function_privilege('pulse_bi_reader',p.oid,'EXECUTE')")
    if cur.fetchone()[0]:
        raise ValueError("Own BI administrator must revoke XML helpers first")
    cur.execute("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='ana03_private' AND c.relkind IN ('r','v') AND has_table_privilege('pulse_bi_reader',c.oid,'SELECT')")
    if cur.fetchone()[0]:
        raise ValueError("BI reader must not read private tables")


def publish_views(conn: Any, snapshot_id: str) -> None:
    """Одной BI transaction переключает три view и current pointer."""
    from psycopg2 import sql
    with conn.cursor() as cur:
        for name in ("wells_registry", "telemetry_hourly", "incidents_journal"):
            fields = {"wells_registry":REGISTRY_FIELDS,"telemetry_hourly":TELEMETRY_FIELDS,"incidents_journal":INCIDENT_FIELDS}[name]
            cur.execute(sql.SQL("CREATE OR REPLACE VIEW curated.{} WITH (security_barrier=true) AS SELECT {} FROM ana03_private.{} WHERE snapshot_id={}::uuid").format(sql.Identifier(name),sql.SQL(',').join(map(sql.Identifier,fields)),sql.Identifier(name),sql.Literal(snapshot_id)))
        cur.execute("REVOKE ALL ON ALL TABLES IN SCHEMA ana03_private FROM pulse_bi_reader")
        cur.execute("GRANT USAGE ON SCHEMA curated TO pulse_bi_reader")
        cur.execute("GRANT SELECT ON curated.wells_registry,curated.telemetry_hourly,curated.incidents_journal TO pulse_bi_reader")
        verify_reader(cur)
        cur.execute("INSERT INTO ana03_private.current_snapshot VALUES(true,%s) ON CONFLICT(singleton) DO UPDATE SET snapshot_id=excluded.snapshot_id",(snapshot_id,))


def load_snapshot(manifest: Path, app_dsn: str, bi_dsn: str) -> str:
    """Готовит immutable BI version, затем app и atomic BI publication; retry безопасен."""
    from psycopg2 import sql
    from psycopg2.extras import execute_values, Json
    snapshot = validate_snapshot(manifest)
    sid = snapshot.manifest["snapshot_id"]
    app, bi = connect_pair(app_dsn, bi_dsn)
    try:
        lock_publication(app)
        with bi:
            with bi.cursor() as cur:
                cur.execute(Path(__file__).with_name("init-real.sql").read_text())
                cur.execute("SELECT manifest FROM ana03_private.snapshot WHERE snapshot_id=%s",(sid,))
                existing = cur.fetchone()
                if existing and existing[0] != snapshot.manifest:
                    raise ValueError("Immutable snapshot changed")
                if not existing:
                    cur.execute("INSERT INTO ana03_private.snapshot VALUES(%s,%s,%s)",(sid,Json(snapshot.manifest),Json(snapshot.rows["wells"])))
                    for file, table, fields in [("wells","wells_registry",REGISTRY_FIELDS),("telemetry","telemetry_hourly",TELEMETRY_FIELDS),("incidents","incidents_journal",INCIDENT_FIELDS)]:
                        if snapshot.rows[file]:
                            query = sql.SQL("INSERT INTO ana03_private.{} ({}) VALUES %s").format(sql.Identifier(table),sql.SQL(',').join(map(sql.Identifier,fields)))
                            execute_values(cur,query.as_string(cur),[tuple(row[k] for k in fields) for row in snapshot.rows[file]],page_size=2000)
        # Gateway is stopped; mismatch guard denies traffic even if an operator
        # restarts it between commits or this process crashes here.
        with app:
            replace_catalog(app,snapshot)
        with bi:
            publish_views(bi,sid)
        return sid
    finally:
        app.close(); bi.close()


def rollback_snapshot(snapshot_id: str, app_dsn: str, bi_dsn: str) -> None:
    """Восстанавливает согласованную app+BI пару при остановленном gateway."""
    sid = str(UUID(snapshot_id))
    app, bi = connect_pair(app_dsn, bi_dsn)
    try:
        lock_publication(app)
        with bi.cursor() as cur:
            cur.execute("SELECT manifest,catalog FROM ana03_private.snapshot WHERE snapshot_id=%s",(sid,))
            row=cur.fetchone()
            if not row: raise ValueError("Unknown snapshot")
        with app: replace_catalog(app,Snapshot(row[0],{"wells":row[1]}))
        with bi: publish_views(bi,sid)
    finally:
        app.close(); bi.close()


def current_snapshot() -> dict[str, Any]:
    """Проверяет текущую BI/app пару и весь каталог на каждом fresh auth запросе."""
    app, bi = connect_pair(os.environ["PULSE_BI_APP_DSN"], os.environ["PULSE_BI_OWNER_DSN"])
    try:
        app.set_session(readonly=True,isolation_level="REPEATABLE READ")
        bi.set_session(readonly=True,isolation_level="REPEATABLE READ")
        with bi.cursor() as cur:
            verify_reader(cur)
            cur.execute("SELECT s.manifest FROM ana03_private.snapshot s JOIN ana03_private.current_snapshot c USING(snapshot_id)")
            row=cur.fetchone()
            if not row: raise ValueError("Snapshot not published")
            manifest=row[0]
        with app.cursor() as cur:
            cur.execute("SELECT snapshot_id::text,catalog_hash FROM ana03_private.current_snapshot")
            marker=cur.fetchone()
            cur.execute("SELECT version,manifest_sha256 FROM app_cohort")
            cohorts=cur.fetchall()
            cur.execute("SELECT well_id,unitek_id,armits_id,revision FROM app_cohort_member WHERE version=%s ORDER BY well_id",(manifest["cohort"]["version"],))
            members=[dict(zip(MEMBER_FIELDS,r)) for r in cur.fetchall()]
        if (marker != (manifest["snapshot_id"],manifest["catalog_hash"])
                or cohorts != [(manifest["cohort"]["version"],manifest["cohort"]["manifest_sha256"])]
                or canonical_hash(members) != manifest["cohort"]["members_sha256"]
                or catalog_hash(app_catalog(app)) != manifest["catalog_hash"]):
            raise ValueError("Snapshot/catalog drift")
        return dict(manifest,cohort_ids=manifest["cohort"]["well_ids"])
    finally:
        app.close(); bi.close()


def session_metadata(identity: dict[str, Any]) -> dict[str, Any]:
    """Возвращает только scoped покрытие, без полного private manifest."""
    manifest=current_snapshot()
    if identity["snapshot_id"] != manifest["snapshot_id"] or identity["catalog_hash"] != manifest["catalog_hash"]:
        raise ValueError("Snapshot changed during authorization")
    conn=connect(os.environ["PULSE_BI_OWNER_DSN"],"pulse_ana03_bi")
    try:
        with conn.cursor() as cur:
            cur.execute("SELECT count(*),count(*) FILTER(WHERE telemetry_loaded) FROM ana03_private.wells_registry WHERE snapshot_id=%s AND well_id=ANY(%s)",(manifest["snapshot_id"],identity["allowed_well_ids"]))
            catalog,telemetry=cur.fetchone()
        return {"data_mode":"prep_test","snapshot_id":manifest["snapshot_id"],"start":manifest["start"],"end":manifest["end"],"as_of_date":manifest["as_of_date"],"origin":manifest["origin"],"aggregation":manifest["aggregation"],"catalog_wells":catalog,"telemetry_wells":telemetry}
    finally: conn.close()


if __name__ == "__main__":
    parser=argparse.ArgumentParser(description="Load/rollback own PREP100 BI snapshot; stop gateway first")
    parser.add_argument("manifest",type=Path,nargs="?")
    parser.add_argument("--rollback")
    args=parser.parse_args()
    if bool(args.manifest) == bool(args.rollback): parser.error("Choose manifest or --rollback UUID")
    if os.environ.get("PULSE_BI_GATEWAY_STOPPED") != "yes": parser.error("Stop ANA03 gateway and set PULSE_BI_GATEWAY_STOPPED=yes")
    if args.rollback: rollback_snapshot(args.rollback,os.environ["PULSE_BI_APP_DSN"],os.environ["PULSE_BI_OWNER_DSN"])
    else: load_snapshot(args.manifest,os.environ["PULSE_BI_APP_DSN"],os.environ["PULSE_BI_OWNER_DSN"])
