"""Fail-closed проверки отдельного локального Compose проекта."""
from __future__ import annotations
import argparse
import hashlib
import json
import os
from pathlib import Path
import shutil
import socket
import stat
import subprocess
import uuid
from typing import Any

PROJECT = 'pulse-devstand'
PORTS = (8118, 8058, 56679, 8098, 3318)
GIB = 1024**3


def run(args: list[str]) -> str:
    """Возвращает stdout, не раскрывая stderr с конфигурацией/секретами."""
    result = subprocess.run(args, text=True, capture_output=True, timeout=60)
    if result.returncode:
        raise RuntimeError(f'{args[0]} command failed ({result.returncode})')
    return result.stdout


def validate_target(project: str, target: str) -> None:
    """Разрешает только собственный project и явный UUID набора."""
    if project != PROJECT and not project.startswith(PROJECT + '-restore-'):
        raise ValueError('foreign project refused')
    if str(uuid.UUID(target)) != target:
        raise ValueError('canonical target UUID required')


def private_file(path: Path) -> None:
    """Секреты должны быть обычным файлом владельца с правами0600."""
    info = path.lstat()
    if not stat.S_ISREG(info.st_mode) or stat.S_IMODE(info.st_mode) != 0o600 or info.st_uid != os.getuid():
        raise ValueError('private file must be owned regular0600')


def owns_port(port: int, containers: list[dict[str, Any]], project: str) -> bool:
    """Занятый порт допустим только при own Compose label."""
    owners = [item for item in containers if port in item['ports']]
    return bool(owners) and all(item['project'] == project for item in owners)


def container_inventory() -> list[dict[str, Any]]:
    """Читает только идентификаторы/labels/порты без env."""
    ids = run(['docker', 'ps', '-aq']).split()
    if not ids:
        return []
    records = json.loads(run(['docker', 'inspect', *ids]))
    return [{'id':r['Id'], 'name':r['Name'], 'image':r['Image'],
             'project':(r['Config'].get('Labels') or {}).get('com.docker.compose.project', ''),
             'ports':[int(p['HostPort']) for bindings in (r['NetworkSettings'].get('Ports') or {}).values() for p in (bindings or [])],
             'volumes':[m['Name'] for m in r['Mounts'] if m['Type']=='volume']} for r in records]


def source_identity(path: Path) -> dict[str, Any]:
    """Закрепляет commit и digest незакоммиченного diff, не печатает diff."""
    sha = run(['git', '-C', str(path), 'rev-parse', 'HEAD']).strip()
    patch = run(['git', '-C', str(path), 'diff', 'HEAD', '--binary'])
    untracked = run(['git', '-C', str(path), 'ls-files', '--others', '--exclude-standard']).splitlines()
    h = hashlib.sha256(patch.encode())
    for name in sorted(untracked):
        h.update(name.encode()); h.update((path/name).read_bytes())
    return {'path':str(path.resolve()), 'sha':sha, 'dirty_sha256':h.hexdigest(), 'dirty':bool(patch or untracked)}


def check(project: str, target: str, env_file: Path, sources: dict[str, Path]) -> dict[str, Any]:
    """Проверяет ресурсы перед любым созданием контейнеров."""
    validate_target(project, target); private_file(env_file)
    for key, expected in [('PULSE_ML_BASE_IMAGE','sha256:471fe596245c0eceb60c70dbb8f8ec443b556f8ddacc4e8101ffd208458d75ab'),('PULSE_DATA_BASE_IMAGE','sha256:a3b05517502bf3028aa03f3e4a163b04b8d3ecf51d6165839109588a2948ec90')]:
        actual=run(['docker','image','inspect',os.environ[key],'--format','{{.Id}}']).strip()
        if actual!=expected: raise ValueError('dependency base image identity mismatch')
    inventory = container_inventory()
    for port in PORTS:
        with socket.socket() as sock:
            busy = sock.connect_ex(('127.0.0.1', port)) == 0
        if busy and not owns_port(port, inventory, project):
            raise ValueError(f'foreign listener on {port}')
    free = shutil.disk_usage(env_file.parent).free
    memory = int(run(['docker','info','--format','{{.MemTotal}}']).strip())
    if free < 8*GIB: raise ValueError('host free disk below8GiB')
    if memory < 16*GIB: raise ValueError('Docker memory below16GiB')
    identities={name:source_identity(path) for name,path in sources.items()}
    release=env_file.parent/'release-lock.json'
    if release.exists():
        frozen=json.loads(release.read_text())
        if frozen['target_uuid']!=target or frozen['project']!=project: raise ValueError('release target mismatch')
        for name,identity in identities.items():
            expected=frozen['sources'][name]
            if any(identity[key]!=expected[key] for key in ('sha','dirty_sha256')): raise ValueError('source changed since release freeze')
        for name,expected in frozen.get('model_artifacts',{}).items():
            path=Path(os.environ['PULSE_MODELS_DIR'])/frozen['model_selection']/name
            digest=hashlib.sha256()
            with path.open('rb') as stream:
                for chunk in iter(lambda:stream.read(1024*1024),b''):digest.update(chunk)
            if path.stat().st_size!=expected['bytes'] or digest.hexdigest()!=expected['sha256']:raise ValueError('model artifact changed since release freeze')
        for name,expected in frozen['images'].items():
            actual=run(['docker','image','inspect',expected['reference'],'--format','{{.Id}}']).strip()
            if actual!=expected['id']: raise ValueError('image changed since release freeze')
    return {'project':project, 'target_uuid':target, 'host_free_bytes':free, 'docker_memory_bytes':memory,
            'sources':identities, 'containers':inventory}


def main() -> None:
    parser=argparse.ArgumentParser(); parser.add_argument('--env-file',type=Path,required=True)
    parser.add_argument('--target',required=True); parser.add_argument('--project',default=PROJECT)
    parser.add_argument('--output',type=Path,required=True)
    args=parser.parse_args()
    sources={name:Path(os.environ['PULSE_'+name.upper()+'_DIR']) for name in ('backend','frontend','data','ml','model','contracts')}
    result=check(args.project,args.target,args.env_file,sources)
    fd=os.open(args.output,os.O_WRONLY|os.O_CREAT|os.O_TRUNC,0o600)
    with os.fdopen(fd,'w') as out: json.dump(result,out,indent=2)
    print('preflight passed; private source/resource evidence saved')

if __name__ == '__main__': main()
