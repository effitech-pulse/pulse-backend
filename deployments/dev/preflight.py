"""Fail-closed проверки отдельного локального Compose проекта."""
from __future__ import annotations
import argparse
import hashlib
import json
import os
import re
from decimal import Decimal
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
             'running':r['State']['Running'],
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


def effective_configuration(env_file: Path, project: str) -> dict[str, Any]:
    """Читает private resolvedconfig только в память; не печатает и не сохраняет."""
    here=Path(__file__).resolve().parent
    raw=run(['docker','compose','--env-file',str(env_file),'--project-name',project,
             '-f',str(here/'compose.yaml'),'-f',str(here/'compose.observability.yaml'),
             '--profile','analytics','--profile','observability','--profile','live','config','--format','json'])
    return json.loads(raw)


def runtime_selection(env_file: Path, project: str) -> tuple[dict[str,str],str]:
    """Хеширует effective Compose/секреты в памяти; возвращает только refs и digest."""
    config=effective_configuration(env_file,project)
    refs={name:service['image'] for name,service in config['services'].items()}
    if not refs or any(not isinstance(value,str) or not value for value in refs.values()):raise ValueError('invalid image selection')
    # File-backed secrets are not expanded by Compose; bind their content as hashes.
    secret_hashes={}
    for name,secret in config.get('secrets',{}).items():
        if 'file' in secret:secret_hashes[name]=hashlib.sha256(Path(secret['file']).read_bytes()).hexdigest()
    digest=hashlib.sha256(json.dumps({'compose':config,'secret_file_hashes':secret_hashes},sort_keys=True,separators=(',',':')).encode()).hexdigest()
    return refs,digest


def verify_release_selection(frozen: dict[str, Any], refs: dict[str,str], digest: str) -> None:
    """Проверяет именно текущие выбранные refs/IDs, а не оставшиеся старые images."""
    expected=frozen['images']
    if refs!={name:item['reference'] for name,item in expected.items()}:raise ValueError('image selection changed since release freeze')
    for name,reference in refs.items():
        actual=run(['docker','image','inspect',reference,'--format','{{.Id}}']).strip()
        if actual!=expected[name]['id']:raise ValueError('image changed since release freeze')
    if digest!=frozen.get('configuration_sha256'):raise ValueError('configuration changed since release freeze')


def memory_bytes(raw: str) -> int:
    """Разбирает только наблюдаемые численные Docker stats bytes, не '--'/NaN."""
    found=re.fullmatch(r'([0-9]+(?:\.[0-9]+)?)\s*(B|KiB|MiB|GiB|TiB)',raw.strip())
    if not found:raise ValueError('Docker memory usage unobservable')
    return int(Decimal(found[1])*{'B':1,'KiB':1024,'MiB':1024**2,'GiB':1024**3,'TiB':1024**4}[found[2]])


def memory_usage(containers: list[dict[str,Any]]) -> dict[str,int]:
    """Сопоставляет текущие stats с exact inspected IDs; отсутствующая метрика не0."""
    lines=run(['docker','stats','--no-stream','--format','{{.ID}} {{.MemUsage}}']).splitlines()
    result={}
    for line in lines:
        short,usage=line.split(None,1)
        matches=[item['id'] for item in containers if item['id'].startswith(short)]
        if len(matches)!=1:raise ValueError('Docker memory attachment unobservable')
        result[matches[0]]=memory_bytes(usage.split('/',1)[0])
    return result


def admit_memory(total: int, containers: list[dict[str,Any]], usage: dict[str,int], requested: int, project: str) -> dict[str,int]:
    """Резервирует own configured caps вместо own RSS плюс foreign RSS и2GiB margin."""
    if total<=0 or requested<=0:raise ValueError('memory budget unobservable')
    foreign=0
    for item in containers:
        if not item.get('running'):continue
        used=usage.get(item['id'])
        if type(used) is not int or used<0:raise ValueError('Docker memory usage unobservable')
        if item['project']!=project:foreign+=used
    headroom=total-foreign-requested
    if headroom<2*GIB:raise ValueError('insufficient Docker memory headroom for requested profiles')
    return {'foreign_usage_bytes':foreign,'requested_own_caps_bytes':requested,'headroom_bytes':headroom}


def profile_capacity(env_file: Path, project: str) -> int:
    """Консервативно резервирует все core+BI+O2 profiles из текущего Compose."""
    config=effective_configuration(env_file,project)
    caps=[int(service.get('mem_limit',0)) for service in config['services'].values()]
    if not caps or any(cap<=0 for cap in caps):raise ValueError('all services require explicit memory caps')
    return sum(caps)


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
    admission=admit_memory(memory,inventory,memory_usage(inventory),profile_capacity(env_file,project),project)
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
        refs,digest=runtime_selection(env_file,project)
        verify_release_selection(frozen,refs,digest)
    return {'project':project, 'target_uuid':target, 'host_free_bytes':free, 'docker_memory_bytes':memory,
            'sources':identities, 'containers':inventory,'memory_admission':admission}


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
