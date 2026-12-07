"""Проверки выбора отдельного restore project; секреты не попадают в stdout."""
from __future__ import annotations


# Fixed own-schema relations only: never scan telemetry or mutate authorization.
AUTH_STATISTICS_SQL = """SET lock_timeout='2s'; SET statement_timeout='15s';
ANALYZE dev_stand.auth_user, dev_stand.auth_session, dev_stand.auth_identity,
 dev_stand.auth_rbac_state, dev_stand.auth_role, dev_stand.auth_role_permission,
 dev_stand.auth_user_role, dev_stand.auth_group, dev_stand.auth_group_member,
 dev_stand.auth_group_role;"""


def validate_restore(source: str, target: str, volumes: list[str]) -> None:
    """Запрещает restore поверх исходного или постороннего окружения."""
    if source != 'pulse-devstand' or target == source or not target.startswith(source+'-restore'):
        raise ValueError('distinct own restore project required')
    if not volumes or any(not name.startswith(target+'_') for name in volumes):
        raise ValueError('foreign restore volume refused')


def main() -> None:
    """Quiesced PG dumps и private artifacts; restore только в новом own volume."""
    import argparse
    import hashlib
    import json
    import os
    from pathlib import Path
    import shutil
    import subprocess
    import time
    import uuid
    from preflight import run, private_file
    parser=argparse.ArgumentParser();parser.add_argument('action',choices=['backup','restore','reset','analyze-auth'])
    parser.add_argument('--backup-dir',type=Path);parser.add_argument('--restore-project');parser.add_argument('--port',type=int,default=56789)
    parser.add_argument('--confirm-target');parser.add_argument('--confirm-volume',action='append',default=[])
    args=parser.parse_args();private=Path(os.environ['PULSE_PRIVATE_DIR']);here=Path(__file__).parent
    project=os.environ['COMPOSE_PROJECT_NAME']
    if project!='pulse-devstand': raise ValueError('own source only')
    env=Path(os.environ['PULSE_DEV_ENV']);private_file(env)
    compose=['docker','compose','--env-file',str(env),'--project-name',project,'-f',str(here/'compose.yaml'),'-f',str(here/'compose.observability.yaml'),'--profile','live']
    def execute(command: list[str], output: Path | None=None, input_path: Path | None=None) -> None:
        with (output.open('wb') if output else open(os.devnull,'wb')) as out:
            with (input_path.open('rb') if input_path else open(os.devnull,'rb')) as src:
                result=subprocess.run(command,stdin=src,stdout=out,stderr=subprocess.PIPE,timeout=300)
                if result.returncode: raise RuntimeError('backup/restore command failed; private output retained')
    if args.action=='analyze-auth':
        execute(compose+['exec','-T','postgres','psql','-X','-U','pulse_dev','-d','pulse_dev','-v','ON_ERROR_STOP=1','-qc',AUTH_STATISTICS_SQL])
        print('Authorization statistics refreshed')
        return
    if args.action=='reset':
        if args.confirm_target!=os.environ['PULSE_TARGET_UUID'] or not args.backup_dir: raise ValueError('exact target and fresh backup required')
        manifest=json.loads((args.backup_dir/'manifest.json').read_text())
        if manifest['target_uuid']!=args.confirm_target or time.time()-manifest['created_at']>3600: raise ValueError('fresh own backup required')
        for name,digest in manifest['databases'].items():
            if name not in ('pulse_dev.dump','pulse_dev_bi.dump','pulse_dev_meta.dump') or hashlib.sha256((args.backup_dir/name).read_bytes()).hexdigest()!=digest:raise ValueError('invalid backup')
        volumes=run(['docker','volume','ls','--filter',f'label=com.docker.compose.project={project}','--format','{{.Name}}']).split()
        if sorted(args.confirm_volume)!=sorted(volumes) or not volumes:raise ValueError('exact full own volume list required')
        for volume in volumes:
            labels=json.loads(run(['docker','volume','inspect',volume]))[0].get('Labels',{})
            if labels.get('com.docker.compose.project')!=project:raise ValueError('foreign volume refused')
        actual=run(compose+['exec','-T','postgres','psql','-U','pulse_dev','-d','pulse_dev','-Atqc','SELECT target_id::text FROM dev_stand.dev_seed_manifest'])
        if actual.strip()!=args.confirm_target:raise ValueError('live target mismatch')
        run(compose+['--profile','analytics','--profile','observability','down'])
        run(['docker','volume','rm',*volumes])
        print('exact own target reset; backup retained')
        return
    if args.action=='backup':
        if run(['docker','ps','-q','--filter','label=pulse.devstand.jobs=true']).strip(): raise ValueError('quiesce own jobs separately before backup')
        output=args.backup_dir or private/'backups'/str(uuid.uuid4())
        output.mkdir(mode=0o700,parents=True,exist_ok=False)
        running=run(compose+['ps','--services','--status','running']).split()
        writers=[s for s in running if s in ('backend','data','data-producer','ml','frontend','superset','bi-gateway')]
        if writers:run(compose+['stop',*writers])
        try:
            files={}
            for db in ('pulse_dev','pulse_dev_bi','pulse_dev_meta'):
                path=output/(db+'.dump')
                execute(compose+['exec','-T','postgres','pg_dump','-U','pulse_dev','-Fc','--no-owner','--no-acl',db],output=path)
                path.chmod(0o600);files[path.name]=hashlib.sha256(path.read_bytes()).hexdigest()
            artifacts=output/'private';artifacts.mkdir(mode=0o700)
            for path in private.iterdir():
                if path.name in {'backups','watchdog.pid','watchdog.log','watchdog.json','live-guard.pid','live-guard.log'} or path==output:continue
                if path.is_symlink():raise ValueError('private artifacts must not be symlinks')
                if path.is_file():shutil.copy2(path,artifacts/path.name)
                elif path.is_dir() and path.name.startswith('snapshot-'):shutil.copytree(path,artifacts/path.name)
            if not (artifacts/env.name).exists():shutil.copy2(env,artifacts/env.name)
            manifest={'schema_version':1,'project':project,'target_uuid':os.environ['PULSE_TARGET_UUID'],'backup_id':output.name,'databases':files,'quiesced':writers,'created_at':time.time()}
            (output/'manifest.json').write_text(json.dumps(manifest,indent=2));(output/'manifest.json').chmod(0o600)
            print(f'backup ready: {output}')
        finally:
            if writers:run(compose+['start',*writers])
    else:
        if not args.backup_dir or not args.restore_project:parser.error('--backup-dir and --restore-project required')
        target=args.restore_project;volume=target+'_postgres';validate_restore(project,target,[volume])
        manifest=json.loads((args.backup_dir/'manifest.json').read_text())
        if manifest['project']!=project or manifest['target_uuid']!=os.environ['PULSE_TARGET_UUID']:raise ValueError('backup target mismatch')
        for name,digest in manifest['databases'].items():
            if name not in ('pulse_dev.dump','pulse_dev_bi.dump','pulse_dev_meta.dump') or hashlib.sha256((args.backup_dir/name).read_bytes()).hexdigest()!=digest:raise ValueError('invalid backup checksum')
        if run(['docker','volume','ls','--format','{{.Name}}','--filter',f'name=^{volume}$']).strip():raise ValueError('restore volume already exists')
        run(['docker','volume','create','--label',f'com.docker.compose.project={target}',volume])
        name=target+'-postgres'
        command=['docker','run','-d','--name',name,'--label',f'com.docker.compose.project={target}','--label','com.docker.compose.service=postgres','--memory','1536m','--cpus','2','-p',f'127.0.0.1:{args.port}:5432','--mount',f'type=volume,src={volume},dst=/var/lib/postgresql/data','--mount',f'type=bind,src={here.resolve()}/init-db.sh,dst=/docker-entrypoint-initdb.d/10-dev.sh,readonly','--mount',f'type=bind,src={here.resolve()}/prepare-live-role.sh,dst=/runtime/prepare-live-role.sh,readonly','-e','POSTGRES_USER=pulse_dev','-e','POSTGRES_DB=pulse_dev']
        # Secret env values inherited by docker CLI, never command argv/stdout.
        for key,value in {'POSTGRES_PASSWORD':os.environ['PULSE_DB_PASSWORD'],'PULSE_READER_PASSWORD':os.environ['PULSE_READER_PASSWORD'],'PULSE_BI_PASSWORD':os.environ['PULSE_BI_PASSWORD'],'PULSE_META_PASSWORD':os.environ['PULSE_META_PASSWORD'],'PULSE_LIVE_WRITER_PASSWORD':os.environ.get('PULSE_LIVE_WRITER_PASSWORD','')}.items():os.environ[key]=value;command+=['-e',key]
        command+=[os.environ['PULSE_POSTGRES_IMAGE']];run(command)
        for _ in range(60):
            result=subprocess.run(['docker','exec',name,'pg_isready','-U','pulse_dev','-d','pulse_dev'],capture_output=True)
            if result.returncode==0 and run(['docker','exec',name,'cat','/proc/1/comm']).strip()=='postgres':break
            time.sleep(1)
        else:raise RuntimeError('restore postgres not ready')
        # Ensure init script has created all databases before restore.
        for _ in range(60):
            check=run(['docker','exec',name,'psql','-U','pulse_dev','-d','pulse_dev','-Atqc',"SELECT count(*) FROM pg_database WHERE datname IN ('pulse_dev','pulse_dev_bi','pulse_dev_meta')"])
            if check.strip()=='3':break
            time.sleep(1)
        for db in ('pulse_dev','pulse_dev_bi','pulse_dev_meta'):
            execute(['docker','exec','-i',name,'pg_restore','-U','pulse_dev','-d',db,'--no-owner','--no-acl','--exit-on-error','--role',{'pulse_dev':'pulse_dev','pulse_dev_bi':'pulse_dev_bi','pulse_dev_meta':'pulse_dev_meta'}[db]],input_path=args.backup_dir/(db+'.dump'))
        # pg_dump --no-acl deliberately requires least-privilege grants reapplication.
        execute(['docker','exec','-i',name,'psql','-U','pulse_dev','-d','pulse_dev_bi'],input_path=here/'provision-bi.sql')
        run(['docker','exec',name,'psql','-U','pulse_dev','-d','pulse_dev','-v','ON_ERROR_STOP=1','-qc','GRANT USAGE ON SCHEMA dev_dataset TO pulse_dev_reader; GRANT SELECT ON dev_dataset.registry,dev_dataset.telemetry,dev_dataset.identity TO pulse_dev_reader'])
        run(['docker','exec',name,'psql','-U','pulse_dev','-d','pulse_dev_bi','-v','ON_ERROR_STOP=1','-qc','GRANT USAGE ON SCHEMA curated TO pulse_bi_reader; GRANT SELECT ON ALL TABLES IN SCHEMA curated TO pulse_bi_reader'])
        run(['docker','exec',name,'psql','-X','-U','pulse_dev','-d','pulse_dev','-v','ON_ERROR_STOP=1','-qc',AUTH_STATISTICS_SQL])
        print(f'restore database ready: {target} port={args.port}; source stand preserved')

if __name__=='__main__':main()
