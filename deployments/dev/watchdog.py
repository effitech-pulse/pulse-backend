"""Ограничивает только собственные диагностические stores; business DB сохраняется."""
from __future__ import annotations
import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import time
from preflight import GIB, PROJECT, run

STORES = ('otel-collector','loki','tempo','prometheus','grafana')


def cutoff(free: int, size: int | None, baseline: int) -> str | None:
    """Причина остановки при недоступном измерении или превышении бюджета."""
    if size is None: return 'unobservable'
    if free < 8*GIB: return 'host_disk_low'
    if size-baseline >= 2*GIB: return 'own_store_growth'
    return None


def store_bytes(project: str) -> int:
    """Измеряет только тома stores через собственный PG image, без Docker socket mount."""
    volumes=run(['docker','volume','ls','--filter',f'label=com.docker.compose.project={project}','--format','{{.Name}}']).split()
    total=0
    for volume in volumes:
        if not any(volume.endswith('_o2-'+name) for name in ('loki','tempo','prometheus','grafana')): continue
        value=run(['docker','run','--rm','--network','none','--read-only','--mount',f'type=volume,src={volume},dst=/measure,readonly',os.environ['PULSE_POSTGRES_IMAGE'],'du','-sk','/measure'])
        total+=int(value.split()[0])*1024
    return total


def main() -> None:
    parser=argparse.ArgumentParser(); parser.add_argument('--state',type=Path,required=True);parser.add_argument('--once',action='store_true')
    args=parser.parse_args(); project=os.environ.get('COMPOSE_PROJECT_NAME',PROJECT)
    if project != PROJECT: raise ValueError('foreign project refused')
    previous=json.loads(args.state.read_text()) if args.state.exists() else {}
    # A cutoff is latched. Only explicit recovery removes this file.
    if previous.get('stopped_reason') and not previous.get('stop_pending_engine_recovery'): return
    latched=previous.get('stopped_reason')
    baseline=previous.get('baseline_bytes')
    while True:
        try: size=store_bytes(project)
        except Exception: size=None
        if baseline is None and size is not None: baseline=size
        reason=latched or cutoff(shutil.disk_usage(args.state.parent).free,size,baseline or 0)
        if reason: latched=reason
        state={'time':time.time(),'baseline_bytes':baseline,'store_bytes':size,'stopped_reason':reason}
        # Latch before Docker calls: an unavailable engine cannot erase the cutoff.
        fd=os.open(args.state,os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
        with os.fdopen(fd,'w') as out: json.dump(state,out)
        if reason:
            try:
                ids=[]
                for service in STORES:
                    ids+=run(['docker','ps','-q','--filter',f'label=com.docker.compose.project={project}','--filter',f'label=com.docker.compose.service={service}']).split()
                if ids: run(['docker','stop',*ids])
            except Exception:
                # Engine recovery still requires explicit operator acknowledgement.
                state['stop_pending_engine_recovery']=True
                fd=os.open(args.state,os.O_WRONLY|os.O_TRUNC,0o600)
                with os.fdopen(fd,'w') as out: json.dump(state,out)
        if args.once or (reason and not state.get('stop_pending_engine_recovery')): return
        time.sleep(300)

if __name__ == '__main__': main()
