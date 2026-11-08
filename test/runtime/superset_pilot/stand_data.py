"""Bounded stand-bi-v1 loader: app RO guard, private staging, atomic views/pointer."""
from __future__ import annotations
from datetime import timedelta
import gzip
import hashlib
import json
import math
import os
from pathlib import Path
from typing import Any, Iterator
from uuid import UUID

from dev_data import connect as dev_connect
from real_data import utc, canonical_hash
from stand_dataset_config import COMMON, SOURCE_COLUMNS

FIELDS = {**SOURCE_COLUMNS,
    'wells_registry': COMMON + ('active','archived_at','ngdu','department','fund_type','telemetry_loaded'),
    'telemetry_hourly': COMMON + ('param','unit','bucket_start','bucket_end','event_at','value','quality','aggregation','origin')}
KEYS = {'wells_registry':('well_id',),'well_risk_latest':('well_id',),'telemetry_freshness':('well_id',),
        'telemetry_coverage_daily':('well_id','day','channel'),'telemetry_hourly':('well_id','bucket_start','param'),
        'daily_flow':('well_id','day'),'operating_daily':('well_id','day','state'),
        'equipment_current':('well_id','installation_id'),'work_history':('well_id','work_id')}
LEGACY = {
    'wells_registry': ('snapshot_id','well_id','well_number','ngdu','ngdu_name','department','department_name','fund_type','active','archived_at','telemetry_loaded'),
    'telemetry_hourly': ('snapshot_id','well_id','param','bucket_start','bucket_end','event_at','value','unit','quality','aggregation','origin')}
INTS = {'well_id','ngdu','department','valid_observed','expected_grid','missing_count','invalid_marker_count','installation_id','age_days','work_id'}
FLOATS = {'value','source_lag_minutes','publication_lag_minutes','actual_m3','expected_m3','duration_hours'}
BOOLS = {'active','telemetry_loaded','is_current','is_replacement','is_voided'}
TIMES = {'as_of','archived_at','last_check_at','last_measured_at','performed_at','bucket_start','bucket_end','event_at'}
DATES = {'day','installed_on'}
STAND_UNITS={item['param']:item['unit'] for item in json.loads(Path(__file__).with_name('dev_channels.json').read_text())}
STAND_UNITS.update(I_disbalance='%',U_disbalance='%',DHS_state='',Pump_discharge_pressure='ат',Pump_intake_temperature='°C',Pump_discharge_flow='м³/сут')


def connect(dsn: str,database: str,readonly: bool=False) -> Any:
    """Production names exact; explicit fixture names are isolated prefix-only DBs."""
    wanted=os.environ.get('PULSE_STAND_BI_TEST_APP_DATABASE' if database=='pulse_dev' else 'PULSE_STAND_BI_TEST_OWNER_DATABASE')
    if wanted:
        if not wanted.startswith('pulse_stand_bi_test_') or not wanted.removeprefix('pulse_stand_bi_test_').replace('_','').isalnum():
            raise ValueError('isolated stand fixture database required')
        database=wanted
    return dev_connect(dsn,database,readonly)


def validate_row(name: str, row: dict[str,Any], manifest: dict[str,Any]) -> None:
    """Проверяет explicit columns, identity и числовую семантику до любого INSERT."""
    if set(row)!=set(FIELDS[name]) or row['snapshot_id']!=manifest['snapshot_id'] or utc(row['as_of'])!=utc(manifest['as_of']):
        raise ValueError('mixed or unknown stand columns')
    ids=manifest.get('_well_ids') or {m['well_id'] for m in manifest['members']}
    if type(row['well_id']) is not int or row['well_id'] not in ids or row['provenance'] not in ({'saved_operational','saved_manual_check','saved_cohort_snapshot'} if name=='well_risk_latest' else {'saved_operational'}):raise ValueError('invalid stand identity')
    for key,value in row.items():
        if value is None:continue
        if key in INTS and type(value) is not int:raise ValueError('integer required')
        if key in FLOATS and (type(value) not in (int,float) or not math.isfinite(value)):raise ValueError('finite number required')
        if key in BOOLS and type(value) is not bool:raise ValueError('boolean required')
        if key in TIMES:utc(value)
        if key in DATES:
            from datetime import date
            date.fromisoformat(value)
        if key not in INTS|FLOATS|BOOLS and not isinstance(value,str):raise ValueError('text required')
    asof=utc(manifest['as_of']);closed=utc(manifest.get('end',manifest['as_of'])).replace(hour=0,minute=0,second=0,microsecond=0)
    if name in {'daily_flow','operating_daily'}:
        from datetime import date
        from zoneinfo import ZoneInfo
        last=asof.astimezone(ZoneInfo('Europe/Moscow')).date()
        if not last-timedelta(days=90)<=date.fromisoformat(row['day'])<last:raise ValueError('outside closed Moscow days')
    if name=='telemetry_coverage_daily':
        from datetime import date
        if not (closed-timedelta(days=90)).date()<=date.fromisoformat(row['day'])<closed.date():raise ValueError('outside closed UTC coverage days')
        if row['channel'] not in STAND_UNITS or row['unit']!=STAND_UNITS[row['channel']]:raise ValueError('unknown coverage channel/unit')
        counts=[row[k] for k in ('valid_observed','missing_count','invalid_marker_count')]
        if row['expected_grid'] is None:
            if any(v is not None for v in counts):raise ValueError('unknown grid cannot claim counts')
            return
        if row['missing_count'] is None and row['invalid_marker_count'] is None:
            if type(row['valid_observed']) is not int or type(row['expected_grid']) is not int or not 0<=row['valid_observed']<=row['expected_grid']:raise ValueError('invalid partial counter')
            return
        if any(type(v) is not int or v<0 for v in counts) or type(row['expected_grid']) is not int or sum(counts)!=row['expected_grid']:raise ValueError('invalid coverage grid')
    if name=='telemetry_hourly':
        at=utc(row['bucket_start']);end=utc(row['bucket_end']);asof=closed
        if not asof-timedelta(days=7)<=at<asof or at!=at.replace(minute=0,second=0,microsecond=0) or end-at!=timedelta(hours=1) or row['param'].startswith('set_'):raise ValueError('invalid sampled hour')
        if row['event_at'] is not None and not at<=utc(row['event_at'])<end:raise ValueError('event outside sample bucket')
        if row['param'] not in {'F_out','Ia','Motor_winding_temperature','Pump_intake_pressure_kgs','Vibration_X','R_izol'} or row['unit']!=STAND_UNITS[row['param']]:raise ValueError('unknown sampled channel/unit')
        if (row['quality']=='missing_sample')!=(row['event_at'] is None):raise ValueError('sample provenance mismatch')
        if row['quality']=='observed':
            if row['value'] is None or row['param']=='R_izol' and row['value']==9999:raise ValueError('observed marker')
        elif row['value'] is not None:raise ValueError('nonobserved numeric value')
        if row['quality'] not in {'observed','null_value','invalid_marker','nonfinite','missing_sample'}:raise ValueError('invalid quality')
    if name=='well_risk_latest':
        if row['verdict'] not in {'norm','watch','alert','unscored','insufficient','error','inactive','archived'}:raise ValueError('unknown saved status')
        if row['provenance']=='saved_operational':
            if row['verdict']!='unscored' or row['check_id'] is not None or row['last_check_at'] is not None:raise ValueError('unbound saved result')
        elif not row['check_id'] or row['last_check_at'] is None or utc(row['last_check_at'])>asof:raise ValueError('saved result identity/time required')
    if name=='equipment_current' and (row['is_current'] is not True or row['age_days'] is not None and row['age_days']<0):raise ValueError('not current installation')
    if name=='work_history' and (row['is_voided'] is not False or row['performed_at'] is None or not closed-timedelta(days=90)<=utc(row['performed_at'])<closed):raise ValueError('voided or out of period work')
    if name=='operating_daily' and (row['duration_hours'] is None or not 0<row['duration_hours']<=24):raise ValueError('invalid duration')


def manifest_at(path: Path) -> dict[str,Any]:
    """Читает bounded manifest и checksums без materialize строк."""
    if path.is_symlink() or path.stat().st_size>2*1024**2:raise ValueError('invalid manifest file')
    m=json.loads(path.read_text())
    if m.get('format')!='stand-bi-v1' or m.get('schema_version')!=1 or m.get('cohort_version')!='stand-fleet-v1':raise ValueError('unknown stand format')
    for field in ('snapshot_id','target_id'):
        if str(UUID(m[field]))!=m[field]:raise ValueError('canonical UUID required')
    asof=utc(m['as_of'])
    if asof<utc(m['end']) or asof-utc(m['end'])>=timedelta(days=1) or utc(m['end'])-utc(m['start'])!=timedelta(days=90):raise ValueError('invalid stand period')
    members=m['members']
    if any(set(r)!={'well_id','unitek_id','armits_id'} or any(type(v) is not int for v in r.values()) or r['well_id']<=0 for r in members) or len(members)!=1100 or len({r['well_id'] for r in members})!=1100 or members!=sorted(members,key=lambda r:r['well_id']) or canonical_hash(members)!=m['catalog_hash']:raise ValueError('exact immutable1100 required')
    if utc(m['input_window_end'])>asof:raise ValueError('future recipe input window')
    if set(m['files'])!=set(FIELDS):raise ValueError('incomplete stand files')
    total=0;size=0
    for name,entry in m['files'].items():
        f=path.parent/(name+'.ndjson.gz')
        if entry['path']!=f.name or f.is_symlink():raise ValueError('invalid file path')
        size+=f.stat().st_size
        h=hashlib.sha256()
        with f.open('rb') as source:
            for block in iter(lambda:source.read(65536),b''):h.update(block)
        if h.hexdigest()!=entry['sha256'] or type(entry['rows']) is not int or entry['rows']<0:raise ValueError('checksum/count mismatch')
        total+=entry['rows']
    if size>512*1024**2 or total>6000000:raise ValueError('stand snapshot resource bound')
    for name in ('wells_registry','well_risk_latest','telemetry_freshness'):
        if m['files'][name]['rows']!=1100:raise ValueError('incomplete well projection')
    if m['files']['telemetry_hourly']['rows']!=1100*168*6 or m['files']['telemetry_coverage_daily']['rows']!=1100*90*19 or m['files']['daily_flow']['rows']!=1100*90:raise ValueError('incomplete expected grid')
    return m


def iter_rows(path: Path, name: str, manifest: dict[str,Any]) -> Iterator[dict[str,Any]]:
    """Декодирует одну строку, ограничивая decompressed размер и строку."""
    count=0;total=0;guard=dict(manifest,_well_ids={r['well_id'] for r in manifest['members']})
    with gzip.open(path.parent/manifest['files'][name]['path'],'rb') as source:
        while line:=source.readline(16386):
            total+=len(line);count+=1
            if len(line)>16384 or not line.endswith(b'\n') or total>2*1024**3 or count>manifest['files'][name]['rows']:raise ValueError('stand decompressed bound')
            row=json.loads(line);validate_row(name,row,guard);yield row
    if count!=manifest['files'][name]['rows']:raise ValueError('row count mismatch')


def app_binding(app: Any,m: dict[str,Any]) -> None:
    """Сверяет target/recipe/aggregate и текущие external IDs, не mutable поля."""
    with app.cursor() as cur:
        cur.execute("SELECT b.active_sha256,u.binding->>'recipe_sha256',c.expected_count,c.manifest_sha256,(u.binding->>'t0')::timestamptz FROM dev_stand.stand_seed_source_binding b JOIN dev_stand.stand_seed_upstream_binding u USING(target_id) JOIN dev_stand.app_cohort c ON c.version=b.active_version WHERE b.target_id=%s AND b.active_version='stand-fleet-v1' AND b.source_version='dev100-v1'",(m['target_id'],))
        if cur.fetchone()!=(m['cohort_sha256'],m['recipe_sha256'],1100,m['cohort_sha256'],utc(m['input_window_end'])):raise ValueError('stand binding changed')
        cur.execute("SELECT w.id,w.unitek_id,w.armits_id FROM dev_stand.app_cohort_member c JOIN dev_stand.well w ON w.id=c.well_id AND w.unitek_id=c.unitek_id AND w.armits_id=c.armits_id WHERE c.version='stand-fleet-v1' ORDER BY w.id")
        if [dict(zip(('well_id','unitek_id','armits_id'),r)) for r in cur.fetchall()]!=m['members']:raise ValueError('stand member drift')


def initialize(bi: Any) -> None:
    """Создаёт только собственные private tables; grants не выдаёт."""
    from psycopg2 import sql
    with bi.cursor() as cur:
        cur.execute('CREATE SCHEMA IF NOT EXISTS stand_private; CREATE SCHEMA IF NOT EXISTS curated; REVOKE ALL ON SCHEMA stand_private FROM PUBLIC; CREATE TABLE IF NOT EXISTS stand_private.snapshot(snapshot_id uuid PRIMARY KEY,manifest jsonb NOT NULL,published_at timestamptz NOT NULL DEFAULT clock_timestamp()); CREATE TABLE IF NOT EXISTS stand_private.current_snapshot(singleton boolean PRIMARY KEY CHECK(singleton),snapshot_id uuid NOT NULL REFERENCES stand_private.snapshot)')
        for name,fields in FIELDS.items():
            def kind(field: str) -> str:
                if field=='snapshot_id':return 'uuid NOT NULL REFERENCES stand_private.snapshot'
                if field in INTS:return 'bigint'
                if field in FLOATS:return 'double precision'
                if field in BOOLS:return 'boolean'
                if field in TIMES:return 'timestamptz'
                if field in DATES:return 'date'
                return 'text'
            columns=sql.SQL(',').join(sql.SQL('{} {}').format(sql.Identifier(field),sql.SQL(kind(field))) for field in fields)
            key=sql.SQL(',').join(map(sql.Identifier,('snapshot_id',)+KEYS[name]))
            cur.execute(sql.SQL('CREATE TABLE IF NOT EXISTS stand_private.{} ({},PRIMARY KEY({}))').format(sql.Identifier(name),columns,key))
        cur.execute('REVOKE ALL ON ALL TABLES IN SCHEMA stand_private FROM pulse_bi_reader')


def publish(bi: Any,sid: str) -> None:
    """Все view definitions + current pointer меняются одной transaction."""
    from psycopg2 import sql
    with bi.cursor() as cur:
        for name,fields in FIELDS.items():
            prefix=LEGACY.get(name,())
            ordered=prefix+tuple(field for field in fields if field not in prefix)
            cur.execute(sql.SQL('CREATE OR REPLACE VIEW curated.{} WITH(security_barrier=true) AS SELECT {} FROM stand_private.{} WHERE snapshot_id={}::uuid').format(sql.Identifier(name),sql.SQL(',').join(sql.SQL("GREATEST(0,EXTRACT(EPOCH FROM (clock_timestamp()-(SELECT published_at FROM stand_private.snapshot WHERE snapshot_id={}::uuid)))/60)::double precision AS publication_lag_minutes").format(sql.Literal(sid)) if name=='telemetry_freshness' and field=='publication_lag_minutes' else sql.Identifier(field) for field in ordered),sql.Identifier(name),sql.Literal(sid)))
            cur.execute(sql.SQL('GRANT SELECT ON curated.{} TO pulse_bi_reader').format(sql.Identifier(name)))
        from real_data import verify_reader
        verify_reader(cur)
        cur.execute('REVOKE ALL ON ALL TABLES IN SCHEMA stand_private FROM pulse_bi_reader; GRANT USAGE ON SCHEMA curated TO pulse_bi_reader')
        cur.execute('INSERT INTO stand_private.current_snapshot VALUES(true,%s) ON CONFLICT(singleton) DO UPDATE SET snapshot_id=excluded.snapshot_id',(sid,))
        cur.execute("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='stand_private' AND c.relkind IN ('r','v') AND has_table_privilege('pulse_bi_reader',c.oid,'SELECT')")
        if cur.fetchone()[0]:raise ValueError('private stand reader access')


def load_stand_snapshot(path: Path, owner_dsn: str, app_dsn: str) -> str:
    """INSERT batches≤1000 строк, один source binding, прежний snapshot остаётся для rollback."""
    from psycopg2 import sql
    from psycopg2.extras import Json,execute_values
    m=manifest_at(path);app=connect(app_dsn,'pulse_dev',True)
    try:
        app_binding(app,m);bi=connect(owner_dsn,'pulse_dev_bi')
        try:
            with bi:
                with bi.cursor() as cur:
                    cur.execute('SELECT pg_try_advisory_xact_lock(81188058)')
                    if not cur.fetchone()[0]:raise ValueError('BI publication busy')
                    initialize(bi)
                    cur.execute('SELECT manifest FROM stand_private.snapshot WHERE snapshot_id=%s',(m['snapshot_id'],));old=cur.fetchone()
                    if old and old[0]!=m:raise ValueError('immutable stand snapshot changed')
                    if not old:
                        cur.execute('INSERT INTO stand_private.snapshot(snapshot_id,manifest) VALUES(%s,%s)',(m['snapshot_id'],Json(m)))
                        for name,fields in FIELDS.items():
                            query=sql.SQL('INSERT INTO stand_private.{}({}) VALUES %s').format(sql.Identifier(name),sql.SQL(',').join(map(sql.Identifier,fields))).as_string(cur)
                            batch=[]
                            for row in iter_rows(path,name,m):
                                batch.append(tuple(row[field] for field in fields))
                                if len(batch)==1000:execute_values(cur,query,batch,page_size=1000);batch.clear()
                            if batch:execute_values(cur,query,batch,page_size=1000)
                app_binding(app,m);publish(bi,m['snapshot_id'])
            return m['snapshot_id']
        finally:bi.close()
    finally:app.close()


def current_stand_snapshot() -> dict[str,Any]:
    """Fresh guard для каждого gateway request, не долгоживущий cache."""
    bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi',True)
    try:
        with bi.cursor() as cur:
            from real_data import verify_reader
            verify_reader(cur)
            cur.execute("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname IN ('stand_private','dev_private') AND c.relkind IN ('r','v') AND has_table_privilege('pulse_bi_reader',c.oid,'SELECT')")
            if cur.fetchone()[0]:raise ValueError('private source grant changed')
            cur.execute('SELECT s.manifest FROM stand_private.snapshot s JOIN stand_private.current_snapshot c USING(snapshot_id)');row=cur.fetchone()
            if not row:raise ValueError('stand snapshot unavailable')
        m=row[0]
    finally:bi.close()
    app=connect(os.environ['PULSE_BI_APP_DSN'],'pulse_dev',True)
    try:app_binding(app,m)
    finally:app.close()
    return dict(m,cohort_ids=[r['well_id'] for r in m['members']],data_mode='stand_test',origin='stand_seed_v1',aggregation='sampled_hourly',as_of_date=m['as_of'][:10])


def session_metadata(identity: dict[str,Any]) -> dict[str,Any]:
    """Не раскрывает forbidden telemetry counts через global session probe."""
    m=current_stand_snapshot()
    if identity['snapshot_id']!=m['snapshot_id'] or identity['catalog_hash']!=m['catalog_hash']:raise ValueError('stand snapshot switched')
    return {**{k:m[k] for k in ('data_mode','snapshot_id','start','end','as_of_date','origin','aggregation')},'catalog_wells':len(identity['allowed_well_ids'])}


def current_publication_id() -> str | None:
    """Читает существующий stand/legacy pointer для operator recovery."""
    bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi',True)
    try:
        with bi.cursor() as cur:
            for schema in ('stand_private','dev_private'):
                cur.execute('SELECT to_regclass(%s)',(schema+'.current_snapshot',))
                if cur.fetchone()[0] is not None:
                    from psycopg2 import sql
                    cur.execute(sql.SQL('SELECT snapshot_id::text FROM {}.current_snapshot').format(sql.Identifier(schema)))
                    row=cur.fetchone()
                    if row:return row[0]
        return None
    finally:bi.close()


def restore_publication(sid: str | None) -> None:
    """Возвращает только pointer/views; previous immutable snapshot не удаляется."""
    from psycopg2 import sql
    bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi')
    try:
        with bi:
            with bi.cursor() as cur:
                cur.execute('SELECT pg_try_advisory_xact_lock(81188058)')
                if not cur.fetchone()[0]:raise ValueError('BI publication busy')
                cur.execute("SELECT to_regclass('stand_private.snapshot')")
                has_stand=cur.fetchone()[0] is not None
                saved=None
                if sid and has_stand:
                    cur.execute('SELECT manifest FROM stand_private.snapshot WHERE snapshot_id=%s',(sid,));saved=cur.fetchone()
                if saved:
                    app=connect(os.environ['PULSE_BI_APP_DSN'],'pulse_dev',True)
                    try:app_binding(app,saved[0])
                    finally:app.close()
                    publish(bi,sid);return
                if has_stand:cur.execute('DELETE FROM stand_private.current_snapshot')
                if sid:
                    cur.execute('SELECT manifest FROM dev_private.snapshot WHERE snapshot_id=%s',(sid,));old=cur.fetchone()
                    if old is None:raise ValueError('unknown previous publication')
                    from dev_data import app_binding as old_binding,publish as old_publish
                    app=connect(os.environ['PULSE_BI_APP_DSN'],'pulse_dev',True)
                    try:old_binding(app,old[0])
                    finally:app.close()
                    # No CASCADE: external dependencies require explicit operator recovery.
                    for name in LEGACY:cur.execute(sql.SQL('DROP VIEW IF EXISTS curated.{}').format(sql.Identifier(name)))
                    old_publish(bi,sid)
    finally:bi.close()


def publication_mode(sid: str | None) -> str:
    """Определяет сохранённый профиль pointer для точного operator rollback."""
    if sid is None:return 'stand_test'
    bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi',True)
    try:
        with bi.cursor() as cur:
            cur.execute("SELECT to_regclass('stand_private.current_snapshot')")
            if cur.fetchone()[0] is not None:
                cur.execute('SELECT snapshot_id::text FROM stand_private.current_snapshot');row=cur.fetchone()
                if row and row[0]==sid:return 'stand_test'
        return 'dev_test'
    finally:bi.close()
