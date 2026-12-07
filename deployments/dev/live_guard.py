"""Host guard отдельного producer: SELECT own PG, safe lease, stop только live."""
from __future__ import annotations
import argparse
import json
import os
from pathlib import Path
import re
import shutil
import time
from typing import Any
from preflight import PROJECT, GIB, run, validate_target

SOURCE = 'd6fd225b2de0d403c088a2f801f1a94e'
RECIPE = 'e776e23b7ee457dc970525d0515d039269d57810a608af8cbbcda92a09173072'
LEASE_SECONDS = 60


def validate_live(target: str, cohort: str, recipe: str, password: str, reader_password: str = '', other_credentials: tuple[str, ...] = ()) -> None:
    """Явный синтетический binding и отдельный безопасный credential обязательны."""
    validate_target(PROJECT, target)
    if not re.fullmatch('[0-9a-f]{64}',cohort) or recipe != RECIPE:
        raise ValueError('exact live cohort/recipe required')
    if not re.fullmatch('[0-9a-f]{64}',password) or password in (reader_password,*other_credentials):
        raise ValueError('independent random live writer credential required')


def authorized(state: dict[str, Any], target: str, cohort: str, recipe: str, now: float) -> bool:
    """Неполный, устаревший либо чужой lease не разрешает следующий tick."""
    at=state.get('time')
    return (type(at) in (int,float) and 0 <= now-at <= LEASE_SECONDS
            and state.get('target_id')==target and state.get('cohort_hash')==cohort
            and state.get('recipe_hash')==recipe and not state.get('stopped_reason'))


def cutoff(free: int, rows: int | None, upstream_bytes: int | None) -> str | None:
    """Отсутствующие метрики не считаются нулём."""
    if type(rows) is not int or rows<0 or type(upstream_bytes) is not int or upstream_bytes<0:
        return 'unobservable'
    if free < 8*GIB:return 'host_disk_low'
    if rows >= 450000:return 'operational_row_cap'
    if upstream_bytes >= 1536*1024**2:return 'upstream_disk_cap'
    return None


def own_container(project: str, service: str) -> str:
    """Только единственный запущенный exact Compose service данного проекта."""
    ids=run(['docker','ps','-q','--filter',f'label=com.docker.compose.project={project}',
             '--filter',f'label=com.docker.compose.service={service}']).split()
    if len(ids)!=1:raise ValueError('own service unavailable')
    return ids[0]


def measure(project: str, target: str, cohort: str, recipe: str) -> tuple[int,int]:
    """Finite READ ONLY aggregate; admin DSN не попадает в producer/env/argv."""
    pg=own_container(project,'postgres')
    query="""BEGIN READ ONLY;
SET LOCAL statement_timeout='10s'; SET LOCAL lock_timeout='2s';
SELECT json_build_object(
 'target_id',(SELECT target_id::text FROM dev_stand.dev_seed_manifest WHERE state='ready'),
 'cohort_hash',(SELECT cohort_hash FROM dev_dataset.live_binding),
 'recipe_hash',(SELECT recipe_hash FROM dev_dataset.live_binding),
 'source_exists',EXISTS(SELECT FROM dev_stand.telemetry_source WHERE id='d6fd225b2de0d403c088a2f801f1a94e'),
 'rows',(SELECT count(*) FROM dev_stand.telemetry_measurement WHERE source_id='d6fd225b2de0d403c088a2f801f1a94e'),
 'upstream_bytes',pg_total_relation_size('dev_ingress.live_measurement'));
ROLLBACK;"""
    raw=run(['docker','exec',pg,'psql','-X','-qAt','-v','ON_ERROR_STOP=1','-U','pulse_dev','-d','pulse_dev','-c',query])
    result=json.loads(raw.strip())
    if (result.get('target_id'),result.get('cohort_hash'),result.get('recipe_hash'))!=(target,cohort,recipe) or result.get('source_exists') is not True:
        raise ValueError('live guard target/source binding mismatch')
    return result['rows'],result['upstream_bytes']


def stop_producer(project: str) -> None:
    """Никакой остановки backend/PG/O2, удаления rows или volume."""
    ids=run(['docker','ps','-q','--filter',f'label=com.docker.compose.project={project}',
             '--filter','label=com.docker.compose.service=data-producer']).split()
    if ids:run(['docker','stop',*ids])


def save(path: Path, state: dict[str, Any]) -> None:
    """Lease публикуется атомарно; каталог смонтирован RO в producer."""
    temporary=path.with_suffix('.tmp')
    fd=os.open(temporary,os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
    with os.fdopen(fd,'w') as output:json.dump(state,output)
    os.replace(temporary,path)


def check(path: Path, project: str, target: str, cohort: str, recipe: str) -> dict[str, Any]:
    """Cutoff latch сохраняется прежде попытки Docker stop."""
    previous=json.loads(path.read_text()) if path.exists() else {}
    rows=size=None
    reason=previous.get('stopped_reason')
    try:
        rows,size=measure(project,target,cohort,recipe)
        reason=reason or cutoff(shutil.disk_usage(path.parent).free,rows,size)
    except Exception:reason=reason or 'unobservable'
    state={'time':time.time(),'target_id':target,'cohort_hash':cohort,'recipe_hash':recipe,
           'source_id':SOURCE,'operational_rows':rows,'upstream_bytes':size,'stopped_reason':reason}
    save(path,state)
    if reason:
        try:stop_producer(project)
        except Exception:
            state['stop_pending_engine_recovery']=True
            save(path,state)
    return state


def main() -> None:
    """Унаследованные private env остаются только у собственного host guard."""
    parser=argparse.ArgumentParser();parser.add_argument('--state',type=Path,required=True);parser.add_argument('--once',action='store_true')
    args=parser.parse_args();project=os.environ.get('COMPOSE_PROJECT_NAME',PROJECT)
    if project!=PROJECT:raise ValueError('own live project required')
    target=os.environ['PULSE_TARGET_UUID'];cohort=os.environ['DEV_LIVE_COHORT_SHA256'];recipe=os.environ['DEV_LIVE_RECIPE_SHA256']
    validate_live(target,cohort,recipe,os.environ.get('PULSE_LIVE_WRITER_PASSWORD',''),os.environ.get('PULSE_READER_PASSWORD',''),tuple(os.environ.get('PULSE_'+key,'') for key in ('DB_PASSWORD','BI_PASSWORD','META_PASSWORD','ML_KEY')))
    while True:
        result=check(args.state,project,target,cohort,recipe)
        if args.once:
            raise SystemExit(1 if result['stopped_reason'] else 0)
        time.sleep(20)


if __name__=='__main__':main()
