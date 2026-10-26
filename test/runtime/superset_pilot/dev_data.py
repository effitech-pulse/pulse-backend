"""Отдельная dev BI projection: приложение доступно только read-only."""
from __future__ import annotations
from datetime import date, timedelta
import gzip
import hashlib
import json
import math
import os
from pathlib import Path
from typing import Any
from uuid import UUID
from real_data import Snapshot, canonical_hash, utc, REGISTRY_FIELDS, TELEMETRY_FIELDS, INCIDENT_FIELDS


def validate_dev_snapshot(path: Path) -> Snapshot:
    """Проверяет точную dev identity, grain, units, checksums и null semantics."""
    m=json.loads(path.read_text())
    if (m['schema_version'],m['data_mode'],m['origin'],m['aggregation'])!=(2,'dev_test','dev_seed_v2','sampled_hourly'):
        raise ValueError('unsupported dev provenance')
    sid=m['snapshot_id']
    if str(UUID(sid))!=sid or str(UUID(m['target_id']))!=m['target_id']: raise ValueError('canonical UUID required')
    start,end=utc(m['start']),utc(m['end'])
    if end-start!=timedelta(days=7) or start.hour or start.minute or start.second or start.microsecond or date.fromisoformat(m['as_of_date'])!=end.date():
        raise ValueError('exact7 full UTC days required')
    c=m['cohort'];members=c['members']
    expected=[{'well_id':2001+i,'unitek_id':-910000-i,'armits_id':-910000-i} for i in range(100)]
    if c['version']!='dev100-v1' or members!=expected or c['well_ids']!=list(range(2001,2101)) or canonical_hash(members)!=c['members_sha256'] or len(c['manifest_sha256'])!=64:
        raise ValueError('exact dev immutable members required')
    channels=m['channels'];params={c['param']:c['unit'] for c in channels}
    if channels!=json.loads(Path(__file__).with_name('dev_channels.json').read_text()): raise ValueError('canonical model channel/unit required')
    if len(params)!=13 or len(channels)!=13 or any(p.startswith('set_') for p in params) or canonical_hash(channels)!=m['channels_sha256']:
        raise ValueError('invalid dev channels')
    rows={}
    for name in ('wells','telemetry','incidents'):
        entry=m['files'][name];file=path.parent/entry['path']
        if entry['path']!=name+'.ndjson.gz' or file.is_symlink() or file.stat().st_size>64*1024**2: raise ValueError('invalid dev file')
        if hashlib.sha256(file.read_bytes()).hexdigest()!=entry['sha256']: raise ValueError('checksum mismatch')
        payload=[];size=0
        with gzip.open(file,'rt',encoding='utf-8') as f:
            for line in f:
                size+=len(line)
                if len(line)>16384 or size>256*1024**2 or len(payload)>=218400: raise ValueError('payload bound')
                row=json.loads(line)
                if row['snapshot_id']!=sid or type(row['well_id']) is not int or row['well_id'] not in c['well_ids']: raise ValueError('mixed snapshot')
                payload.append(row)
        if len(payload)!=entry['rows']: raise ValueError('count mismatch')
        rows[name]=payload
    if [w['well_id'] for w in rows['wells']]!=c['well_ids']: raise ValueError('registry mismatch')
    if [{'well_id':w['well_id'],'unitek_id':w['unitek_id'],'armits_id':w['armits_id']} for w in rows['wells']]!=members: raise ValueError('external drift')
    seen=set();loaded=set();observed={p:0 for p in params}
    for row in rows['telemetry']:
        at,until=utc(row['bucket_start']),utc(row['bucket_end']);p=row['param'];q=row['quality'];v=row['value'];key=(row['well_id'],p,at)
        if key in seen or p not in params or not start<=at<end or (at-start).total_seconds()%3600 or until-at!=timedelta(hours=1) or row['unit']!=params[p] or row['origin']!='dev_seed_v2' or row['aggregation']!='sampled_hourly': raise ValueError('invalid grain/unit')
        seen.add(key)
        if q not in {'observed','null_value','nonfinite','invalid_marker','missing_sample'}: raise ValueError('quality')
        if q=='observed':
            if type(v) not in (float,int) or not math.isfinite(v) or p=='R_izol' and v==9999: raise ValueError('invalid observed marker')
            observed[p]+=1;loaded.add(row['well_id'])
        elif v is not None: raise ValueError('invalid null sample')
        if (q=='missing_sample' and row['event_at'] is not None) or (q!='missing_sample' and utc(row['event_at'])!=at): raise ValueError('invalid event timestamp')
    if len(seen)!=218400 or rows['incidents']: raise ValueError('complete grid and explicit empty journal required')
    for w in rows['wells']:
        if type(w['active']) is not bool or type(w['telemetry_loaded']) is not bool or w['telemetry_loaded']!=(w['well_id'] in loaded): raise ValueError('invalid registry')
    if m['coverage']!={'catalog_wells':100,'telemetry_wells':len(loaded),'expected_rows':218400,'observed_rows':sum(observed.values()),'by_param':{p:{'expected':16800,'observed':n} for p,n in observed.items()}}: raise ValueError('coverage mismatch')
    m['catalog_hash']=canonical_hash(members)
    return Snapshot(m,rows)


def connect(dsn: str, database: str, readonly: bool=False) -> Any:
    """Разрешает только собственные dev DB; app всегда RO."""
    import psycopg2
    conn=psycopg2.connect(dsn,connect_timeout=5,options='-c statement_timeout=45000 -c lock_timeout=5000')
    try:
        conn.set_session(readonly=readonly,isolation_level='REPEATABLE READ')
        with conn.cursor() as cur:
            cur.execute('SELECT current_database()')
            if cur.fetchone()[0]!=database: raise ValueError('foreign database')
        conn.rollback();return conn
    except Exception: conn.close();raise


def app_binding(app: Any, manifest: dict[str,Any]) -> None:
    """Сравнивает immutable identity; mutable passport/archive не являются guard."""
    with app.cursor() as cur:
        cur.execute('SELECT target_id::text,dataset_version,cohort_hash,as_of,origin FROM dev_dataset.identity')
        row=cur.fetchone()
        if not row or row[:3]!=(manifest['target_id'],'dev100-v1',manifest['cohort']['manifest_sha256']) or row[4]!='dev_seed_v2' or row[3]!=utc(manifest['end']): raise ValueError('dev identity drift')
        cur.execute('SELECT well_id,unitek_id,armits_id FROM dev_dataset.registry ORDER BY well_id')
        members=[dict(zip(('well_id','unitek_id','armits_id'),r)) for r in cur.fetchall()]
        if members!=manifest['cohort']['members']: raise ValueError('immutable binding drift')


def publish(bi: Any,sid: str) -> None:
    """Переключает curated views и pointer одной transaction."""
    from psycopg2 import sql
    with bi.cursor() as cur:
        for name,fields in [('wells_registry',REGISTRY_FIELDS),('telemetry_hourly',TELEMETRY_FIELDS),('incidents_journal',INCIDENT_FIELDS)]:
            cur.execute(sql.SQL('CREATE OR REPLACE VIEW curated.{} WITH(security_barrier=true) AS SELECT {} FROM dev_private.{} WHERE snapshot_id={}::uuid').format(sql.Identifier(name),sql.SQL(',').join(map(sql.Identifier,fields)),sql.Identifier(name),sql.Literal(sid)))
        cur.execute('REVOKE ALL ON ALL TABLES IN SCHEMA dev_private FROM pulse_bi_reader')
        cur.execute('GRANT USAGE ON SCHEMA curated TO pulse_bi_reader')
        cur.execute('GRANT SELECT ON curated.wells_registry,curated.telemetry_hourly,curated.incidents_journal TO pulse_bi_reader')
        from real_data import verify_reader
        verify_reader(cur)
        cur.execute("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='dev_private' AND c.relkind IN ('r','v') AND has_table_privilege('pulse_bi_reader',c.oid,'SELECT')")
        if cur.fetchone()[0]: raise ValueError('private reader access')
        cur.execute('INSERT INTO dev_private.current_snapshot VALUES(true,%s) ON CONFLICT(singleton) DO UPDATE SET snapshot_id=excluded.snapshot_id',(sid,))


def load_dev_snapshot(path: Path, bi_dsn: str, app_read_dsn: str) -> str:
    """Ни одного app write; не вызывает PREP replace_catalog."""
    from psycopg2 import sql
    from psycopg2.extras import execute_values,Json
    snapshot=validate_dev_snapshot(path);m=snapshot.manifest;sid=m['snapshot_id']
    app=connect(app_read_dsn,'pulse_dev',True)
    try:
        app_binding(app,m)
        bi=connect(bi_dsn,'pulse_dev_bi')
        try:
            with bi:
                with bi.cursor() as cur:
                    cur.execute('SELECT pg_try_advisory_xact_lock(81188058)')
                    if not cur.fetchone()[0]: raise ValueError('publication busy')
                    cur.execute(Path(__file__).with_name('init-dev.sql').read_text())
                    cur.execute('SELECT manifest FROM dev_private.snapshot WHERE snapshot_id=%s',(sid,));existing=cur.fetchone()
                    if existing and existing[0]!=m: raise ValueError('immutable snapshot changed')
                    if not existing:
                        cur.execute('INSERT INTO dev_private.snapshot VALUES(%s,%s,%s)',(sid,Json(m),Json(snapshot.rows['wells'])))
                        for file,table,fields in [('wells','wells_registry',REGISTRY_FIELDS),('telemetry','telemetry_hourly',TELEMETRY_FIELDS),('incidents','incidents_journal',INCIDENT_FIELDS)]:
                            if snapshot.rows[file]:
                                query=sql.SQL('INSERT INTO dev_private.{} ({}) VALUES %s').format(sql.Identifier(table),sql.SQL(',').join(map(sql.Identifier,fields)))
                                execute_values(cur,query.as_string(cur),[tuple(r[k] for k in fields) for r in snapshot.rows[file]],page_size=2000)
                app_binding(app,m)
                publish(bi,sid)
            return sid
        finally: bi.close()
    finally: app.close()


def current_dev_snapshot() -> dict[str,Any]:
    """Fresh snapshot и immutable bindings проверяются на каждом BI auth."""
    app=connect(os.environ['PULSE_BI_APP_DSN'],'pulse_dev',True)
    try:
        bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi',True)
        try:
            with bi.cursor() as cur:
                from real_data import verify_reader
                verify_reader(cur)
                cur.execute('SELECT s.manifest FROM dev_private.snapshot s JOIN dev_private.current_snapshot c USING(snapshot_id)');row=cur.fetchone()
                if not row: raise ValueError('dev snapshot not published')
            m=row[0];app_binding(app,m)
            return dict(m,cohort_ids=m['cohort']['well_ids'])
        finally: bi.close()
    finally: app.close()


def session_metadata(identity: dict[str,Any]) -> dict[str,Any]:
    """Показывает только scoped counts; origin остаётся явно dev_test."""
    m=current_dev_snapshot()
    if identity['snapshot_id']!=m['snapshot_id'] or identity['catalog_hash']!=m['catalog_hash']: raise ValueError('snapshot changed')
    bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi',True)
    try:
        with bi.cursor() as cur:
            cur.execute('SELECT count(*),count(*) FILTER(WHERE telemetry_loaded) FROM dev_private.wells_registry WHERE snapshot_id=%s AND well_id=ANY(%s)',(m['snapshot_id'],identity['allowed_well_ids']));count,telemetry=cur.fetchone()
        return {**{k:m[k] for k in ('data_mode','snapshot_id','start','end','as_of_date','origin','aggregation')},'catalog_wells':count,'telemetry_wells':telemetry}
    finally: bi.close()
