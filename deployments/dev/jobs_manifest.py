#!/usr/bin/env python3
"""Изолированный конечный lifecycle synthetic jobs; секреты остаются в private run."""
from __future__ import annotations
import argparse
import hashlib
import json
import os
from pathlib import Path
import re
import secrets
import socket
import subprocess
import time
from typing import Any

PROFILES={'q1':('cohort','pulse-q1-synthetic','worker','FILE_CHECK'),
          'q2-cohort':('cohort','pulse-q2-synthetic','cohort-worker','COHORT_JOB'),
          'q2-collection':('research','pulse-q2c2-synthetic','collection-worker','COLLECTION_JOB')}
HERE=Path(__file__).resolve().parent
POSTGRES='sha256:ca0bd484cb98bf4b24eb1010e73fb3fcbd6714d240fbc1a10eea5b7dbecb641d'
RABBIT='sha256:3e5cc23235b0eb850f604e8ace10d9a9b6d05be3e36730e53522ee9ead707a9e'


def save(path:Path,value:Any)->None:
    """Публикует новый private файл без замены старого результата."""
    raw=value if isinstance(value,str) else json.dumps(value,indent=2)+'\n'
    fd=os.open(path,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600)
    with os.fdopen(fd,'w') as stream:stream.write(raw)


def digest(path:Path)->str:
    result=hashlib.sha256()
    with path.open('rb') as stream:
        for chunk in iter(lambda:stream.read(1024*1024),b''):result.update(chunk)
    return result.hexdigest()


def synthetic_schema(source:dict[str,Any])->dict[str,Any]:
    """Копирует exact authoritative tags использованных synthetic каналов без их изменения."""
    names={'F_out','Ia','Ib','Ic','Ped_load','CosF'}
    tags=[];found=[]
    for tag in source['tags']:
        name=re.sub(r'^[34]x[0-9a-fA-F]{4}\s+','',tag['alias'])
        if name in names:tags.append(tag);found.append(name)
    if len(found)!=6 or set(found)!=names:raise ValueError('exact six synthetic channel tags required')
    return dict(source,tags=tags)


def new_run(root:Path,profile:str,*,now:int|None=None,lifetime:int=3600)->Path:
    """Создаёт новый run; предыдущие guards, DB и receipts не продлеваются."""
    if profile not in PROFILES or not 60<=lifetime<=86400:raise ValueError('invalid profile or finite lifetime')
    now=int(time.time()) if now is None else now
    identity='j'+secrets.token_hex(8)
    scope,vhost,worker,prefix=PROFILES[profile]
    project='pulse-devjobs-'+identity
    directory=root/identity
    directory.mkdir(parents=True,mode=0o700,exist_ok=False)
    record={'version':1,'run_id':identity,'profile':profile,'project':project,'schema':'q2c2_'+identity if profile=='q2-collection' else 'jobs_'+identity,
            'scope':scope,'vhost':vhost,'worker':worker,'prefix':prefix,'created_at':now,'expires_at':now+lifetime,
            'synthetic_only':True,'allow_real':False}
    save(directory/'run.json',record)
    return directory


def load_run(directory:Path,*,now:int|None=None,allow_expired:bool=False)->dict[str,Any]:
    """Проверяет finite guard и неизменную profile identity перед любым start."""
    path=directory/'run.json'
    if path.is_symlink() or path.stat().st_mode&0o777!=0o600:raise ValueError('private regular run required')
    record=json.loads(path.read_text())
    expected_keys={'version','run_id','profile','project','schema','scope','vhost','worker','prefix','created_at','expires_at','synthetic_only','allow_real'}
    if set(record)!=expected_keys or record.get('version')!=1:raise ValueError('unknown run identity field or version')
    profile=record.get('profile')
    if profile not in PROFILES:raise ValueError('unknown profile identity')
    scope,vhost,worker,prefix=PROFILES[profile]
    identity=record.get('run_id','')
    schema='q2c2_'+identity if profile=='q2-collection' else 'jobs_'+identity
    if (not re.fullmatch('j[0-9a-f]{16}',identity) or directory.name!=identity or
        record.get('project')!='pulse-devjobs-'+identity or record.get('scope')!=scope or record.get('schema')!=schema or
        record.get('vhost')!=vhost or record.get('worker')!=worker or record.get('prefix')!=prefix or
        record.get('synthetic_only') is not True or record.get('allow_real') is not False or
        type(record.get('created_at')) is not int or type(record.get('expires_at')) is not int or
        not 60<=record['expires_at']-record['created_at']<=86400):raise ValueError('run identity mismatch')
    now=int(time.time()) if now is None else now
    if not allow_expired and now>=record['expires_at']:raise ValueError('run expired; explicitly create a new run')
    return record


def call(args:list[str],*,input:str|None=None,timeout:int=120)->str:
    """Не печатает raw env, SQL, Docker errors или приватные credentials."""
    done=subprocess.run(args,input=input,capture_output=True,text=True,timeout=timeout)
    if done.returncode:
        evidence=os.environ.get('PULSE_JOBS_EVIDENCE_DIR')
        if evidence:save(Path(evidence)/('command-failure-'+str(time.time_ns())+'.json'),{'tool':args[0],'operation':args[1],'exit_code':done.returncode,'stderr':done.stderr})
        raise RuntimeError('owned command failed: '+args[0]+' '+args[1])
    return done.stdout.strip()


def compose(directory:Path,*args:str)->str:
    run=load_run(directory,allow_expired=True)
    return call(['docker','compose','--project-name',run['project'],'--env-file',str(directory/'compose.env'),'-f',str(HERE/'compose.jobs.yaml'),*args],timeout=180)


def prepare(directory:Path)->None:
    """Фиксирует current images и создаёт свежие synthetic inputs/registry."""
    run=load_run(directory)
    if (directory/'compose.env').exists():raise ValueError('run already prepared; preserve it and create a new run')
    required=['PULSE_BACKEND_IMAGE','PULSE_ML_IMAGE','PULSE_MODELS_DIR','PULSE_MODEL_DIR','PULSE_BACKEND_DIR','PULSE_CONTRACTS_DIR']
    if any(not os.environ.get(key) for key in required):raise ValueError('current backend/ML image and source/model paths required')
    images={}
    for role,key in [('backend','PULSE_BACKEND_IMAGE'),('ml','PULSE_ML_IMAGE')]:
        data=json.loads(call(['docker','image','inspect',os.environ[key]]))[0]
        if data['Os']!='linux' or data['Architecture']!='arm64':raise ValueError('current Linux arm64 image required')
        images[role]=data['Id']
    call(['docker','image','inspect',POSTGRES]);call(['docker','image','inspect',RABBIT])
    contracts=Path(os.environ['PULSE_CONTRACTS_DIR']).resolve()
    save(directory/'go.work','go 1.25.0\nuse (\n '+str(HERE.parent.parent)+'\n '+str(contracts)+'\n)\nreplace github.com/effitech-pulse/pulse-contracts v0.1.2 => '+str(contracts)+'\n')
    for name in ('seed','fixture','guard'):
        binary=directory/name
        source=HERE.parent.parent/'test/runtime/collection/fixture' if name=='fixture' else HERE/'jobs-fixtures'/name
        environment=dict(os.environ,CGO_ENABLED='0',GOOS='linux',GOARCH='arm64',GOPROXY='off',GOSUMDB='off',GOWORK=str(directory/'go.work'))
        done=subprocess.run([os.environ.get('GO_BIN','go'),'build','-trimpath','-o',str(binary),str(source)],env=environment,cwd=HERE.parent.parent,capture_output=True,timeout=180)
        if done.returncode:raise RuntimeError('current isolated helper build failed')
    call(['docker','create','--label','pulse.devjobs.run='+run['run_id'],'--label','pulse.devstand.jobs=true','--name',run['project']+'-extract','--entrypoint','/app/api',images['backend']])
    try:
        call(['docker','cp',run['project']+'-extract:/app/api',str(directory/'current-api')])
        call(['docker','cp',run['project']+'-extract:/app/'+run['worker'],str(directory/'current-worker')])
    finally:call(['docker','rm',run['project']+'-extract'])
    schema=Path(os.environ['PULSE_MODEL_DIR'])/'esp/params/large.json'
    save(directory/'source-schema.json',schema.read_text())
    save(directory/'schema.json',synthetic_schema(json.loads(schema.read_text())))
    if run['profile']=='q2-collection':
        import sys
        sys.path.insert(0,str(HERE.parent.parent/'test/runtime/collection'))
        from manifest import policy
        save(directory/'collection-policy.json',policy(run['run_id'],run['schema']))
    # The current ML image computes identities in its own runtime, never on the host.
    (directory/'registry').mkdir(mode=0o700)
    pin_args=['docker','run','--rm','--pull=never','--network=none','--memory=768m','--cpus=1',
              '--entrypoint','python','-v',str(HERE/'jobs-fixtures/ml-pin.py')+':/ml-pin.py:ro',
              '-v',str(Path(os.environ['PULSE_MODELS_DIR']).resolve())+':/models:ro','-v',str(directory)+':/jobs',images['ml'],'/ml-pin.py']
    if run['profile']!='q2-collection':call(pin_args,timeout=120)
    # Distinct loopback API port; PG/Rabbit never exposed on host.
    with socket.socket() as sock:sock.bind(('127.0.0.1',0));port=sock.getsockname()[1]
    password=secrets.token_hex(24);broker_password=secrets.token_hex(24);ml_key=secrets.token_hex(32)
    database='postgresql://jobs:'+password+'@postgres:5432/jobs?sslmode=disable&search_path='+run['schema']
    worker_url='amqp://jobs:'+broker_password+'@rabbit:5672/'+run['vhost']
    fields={'DATABASE_URL':database,'HTTP_ADDR':':8000','AUTH_MODE':'local','AUTH_COOKIE_SECURE':'false','RBAC_MODE':'enforce',
            'APP_SCOPE':run['scope'],'COHORT_VERSION':'jobs-synthetic-v1','ML_AUTORUN_ENABLED':'false','DAILY_FLOW_MODE':'off',
            'FILE_CHECK_MODE':'off','COHORT_JOB_MODE':'off','COLLECTION_JOB_MODE':'off','FILE_CHECK_ALLOW_REAL':'false',
            'COHORT_JOB_ALLOW_REAL':'false','COLLECTION_JOB_ALLOW_REAL':'false','ML_SERVICE_TARGET':('unused:50051' if run['profile']=='q2-cohort' else ('fixture:50051' if run['profile']=='q2-collection' else 'ml:50051')),
            'ML_SERVICE_API_KEY':ml_key,'PARAM_DICT_PATH':'/jobs/parameters.json','INTEGRATION_ALLOWED_HOSTS':'fixture','DB_POOL_SIZE':'5',
            'CORS_ORIGINS':'http://'+run['run_id']+'.pulse-jobs.localhost:'+str(port),'INTEGRATION_SECRET_KEY':__import__('base64').b64encode(secrets.token_bytes(32)).decode(),
            'TZ':'UTC','JOBS_EXPIRES_AT':str(run['expires_at'])}
    save(directory/'bootstrap.env','\n'.join(key+'='+value for key,value in fields.items())+'\n')
    save(directory/'compose.env','\n'.join(key+'='+str(value) for key,value in {
        'JOBS_PROJECT':run['project'],'JOBS_RUN_ID':run['run_id'],'JOBS_DIR':directory,'JOBS_POSTGRES_IMAGE':POSTGRES,'JOBS_RABBIT_IMAGE':RABBIT,
        'JOBS_BACKEND_IMAGE':images['backend'],'JOBS_ML_IMAGE':images['ml'],'JOBS_MODELS_DIR':Path(os.environ['PULSE_MODELS_DIR']).resolve(),
        'JOBS_PASSWORD':password,'JOBS_BROKER_PASSWORD':broker_password,'JOBS_VHOST':run['vhost'],'JOBS_API_PORT':port,
        'JOBS_WORKER':run['worker'],'JOBS_ML_KEY':ml_key,'JOBS_EXPIRES_AT':run['expires_at']}.items())+'\n')
    save(directory/'images.json',{'images':images,'api_sha256':'sha256:'+digest(directory/'current-api'),'worker_sha256':'sha256:'+digest(directory/'current-worker'),
         'seed_sha256':digest(directory/'seed'),'fixture_sha256':digest(directory/'fixture'),'guard_sha256':digest(directory/'guard'),'schema_sha256':digest(directory/'schema.json'),'source_schema_sha256':digest(directory/'source-schema.json')})
    sources={}
    for name,key in [('backend','PULSE_BACKEND_DIR'),('contracts','PULSE_CONTRACTS_DIR'),('model','PULSE_MODEL_DIR'),('ml','PULSE_ML_DIR')]:
        if os.environ.get(key):
            path=Path(os.environ[key]).resolve()
            sources[name]={'head':call(['git','-C',str(path),'rev-parse','HEAD']),
                           'tracked_diff_sha256':hashlib.sha256(call(['git','-C',str(path),'diff','--binary','HEAD']).encode()).hexdigest()}
    helper_sources={str(path.relative_to(HERE)):digest(path) for path in (HERE/'jobs-fixtures').rglob('*') if path.is_file() and path.suffix in ('.go','.py') and '__pycache__' not in path.parts}
    save(directory/'source-identity.json',{'sources':sources,'helper_source_sha256':helper_sources,'go_version':call([os.environ.get('GO_BIN','go'),'version'])})
    immutable=['run.json','source-identity.json','source-schema.json','schema.json','seed','fixture','guard','current-api','current-worker','images.json','bootstrap.env','compose.env','go.work']
    if (directory/'pin.json').exists():immutable.append('pin.json')
    if (directory/'collection-policy.json').exists():immutable.append('collection-policy.json')
    inventory={name:digest(directory/name) for name in immutable}
    for path in (directory/'registry').rglob('*'):
        if path.is_symlink():raise ValueError('registry symlink rejected')
        if path.is_file():inventory[str(path.relative_to(directory))]=digest(path)
    save(directory/'prepared-files.json',inventory)
    print('new run prepared; images/fixture hashes private; API port '+str(port))


def verify_files(directory:Path)->None:
    inventory=json.loads((directory/'prepared-files.json').read_text())
    if (directory/'initialized.json').exists():
        inventory.update(json.loads((directory/'initialized-files.json').read_text()))
    for name,expected in inventory.items():
        path=directory/name
        if Path(name).is_absolute() or '..' in Path(name).parts or path.is_symlink() or digest(path)!=expected:
            raise ValueError('immutable run file drift; create a new run')


def check_budget(*,existing_caps:float,used_bytes:float,total_bytes:float,profile:str)->None:
    """Admission считает selected stack полностью, включая ML; неизвестное не равно нулю."""
    selected=(512+512+256+384+256+(64 if profile=='q2-collection' else 2048))*2**20
    if existing_caps+selected>14*2**30:raise ValueError('selected caps exceed 14 GiB; stop own optional diagnostics first')
    if total_bytes-used_bytes-selected<2*2**30:raise ValueError('Docker memory headroom below 2 GiB')


def admission(directory:Path)->None:
    run=load_run(directory)
    ids=call(['docker','ps','-q']).splitlines()
    own_caps=0
    if ids:
        records=json.loads(call(['docker','inspect',*ids]))
        for record in records:
            labels=record.get('Config',{}).get('Labels') or {}
            project=labels.get('com.docker.compose.project','')
            if project==run['project']:raise ValueError('profile already running; down first or restart worker explicitly')
            if project=='pulse-devstand' or labels.get('pulse.devstand.jobs')=='true':
                cap=record['HostConfig']['Memory']
                if cap<=0:raise ValueError('unbounded existing stand container')
                own_caps+=cap
    total=int(call(['docker','info','--format','{{.MemTotal}}']))
    stats=call(['docker','stats','--no-stream','--format','{{json .}}'])
    used=0.0
    units={'B':1,'KiB':2**10,'MiB':2**20,'GiB':2**30,'kB':1000,'MB':10**6,'GB':10**9}
    for line in stats.splitlines():
        value=json.loads(line)['MemUsage'].split('/')[0].strip()
        match=re.fullmatch(r'([0-9.]+)([a-zA-Z]+)',value)
        if not match or match[2] not in units:raise ValueError('unknown memory observation')
        used+=float(match[1])*units[match[2]]
    observation={'at':int(time.time()),'profile':run['profile'],'existing_owned_caps_bytes':own_caps,'docker_used_bytes':int(used),'docker_total_bytes':total,'selected_caps_bytes':(512+512+256+384+256+(64 if run['profile']=='q2-collection' else 2048))*2**20}
    try:check_budget(existing_caps=own_caps,used_bytes=used,total_bytes=total,profile=run['profile'])
    except ValueError as error:
        observation['status']='refused';observation['reason']=str(error)
        save(directory/('admission-'+str(time.time_ns())+'.json'),observation)
        raise
    observation['status']='accepted'
    save(directory/('admission-'+str(time.time_ns())+'.json'),observation)
    import shutil
    if shutil.disk_usage(directory).free<10*2**30:raise ValueError('disk headroom below 10 GiB')


def initialize(directory:Path)->None:
    """Первый explicit seed; повторный запуск никогда не сбрасывает DB."""
    run=load_run(directory)
    if (directory/'initialized.json').exists():return
    if (directory/'initializing.json').exists():raise ValueError('partial initialization; preserve evidence and create new run')
    save(directory/'initializing.json',{'started_at':int(time.time())})
    compose(directory,'up','-d','--pull','never','--wait','postgres','rabbit')
    compose(directory,'exec','-T','--user','rabbitmq','rabbit','rabbitmqctl','await_startup')
    # Restricted queue namespace; no foreign broker or broad vhost grants.
    pattern={'q1':r'^pulse\.file-check\.v1(\..*)?$','q2-cohort':r'^pulse\.cohort\.v1(\..*)?$','q2-collection':r'^pulse\.collection\.v1(\..*)?$'}[run['profile']]
    compose(directory,'exec','-T','--user','rabbitmq','rabbit','rabbitmqctl','set_permissions','-p',run['vhost'],'jobs',pattern,pattern,pattern)
    compose(directory,'run','--rm','--no-deps','--entrypoint','/jobs/seed','seed','--directory','/jobs')
    manifest_sha=digest(directory/'manifest.json')
    if run['profile']!='q2-collection':manifest_sha='sha256:'+manifest_sha
    fields=dict(line.split('=',1) for line in (directory/'bootstrap.env').read_text().splitlines())
    prefix=run['prefix'];fields[prefix+'_MODE']='synthetic'
    fields[prefix+'_MANIFEST']='/jobs/manifest.json';fields[prefix+'_MANIFEST_SHA256']=manifest_sha;fields[prefix+'_RUN_ID']=run['run_id']
    if run['profile']=='q1':fields['FILE_JOB_AMQP_URL']=fields['FILE_JOB_PRODUCER_AMQP_URL']='amqp://jobs:'+env_values(directory)['JOBS_BROKER_PASSWORD']+'@rabbit:5672/'+run['vhost']
    else:
        fields[prefix+'_TEST_SCHEMA']=run['schema']
        fields[prefix+'_AMQP_URL']=fields[prefix+'_PRODUCER_AMQP_URL']='amqp://jobs:'+env_values(directory)['JOBS_BROKER_PASSWORD']+'@rabbit:5672/'+run['vhost']
    if run['profile']=='q2-cohort':fields['COHORT_JOB_ML_TARGET']='ml:50051'
    save(directory/'application.env','\n'.join(k+'='+v for k,v in fields.items())+'\n')
    save(directory/'initialized-files.json',{name:digest(directory/name) for name in ('manifest.json','input.csv','parse-spec.json','parameters.json','application.env') if (directory/name).exists()})
    save(directory/'initialized.json',{'at':int(time.time()),'manifest_sha256':manifest_sha})


def env_values(directory:Path)->dict[str,str]:
    return dict(line.split('=',1) for line in (directory/'compose.env').read_text().splitlines())


def main()->None:
    parser=argparse.ArgumentParser(description=__doc__)
    parser.add_argument('operation',choices=['new-run','status','up','down','restart-worker','smoke'])
    parser.add_argument('target',help='profile for new-run; absolute run directory otherwise')
    parser.add_argument('--root',type=Path)
    parser.add_argument('--lifetime',type=int,default=3600)
    args=parser.parse_args()
    if args.operation=='new-run':
        if args.root is None:raise ValueError('explicit private --root required')
        directory=new_run(args.root.resolve(),args.target,lifetime=args.lifetime)
        os.environ['PULSE_JOBS_EVIDENCE_DIR']=str(directory)
        prepare(directory);print(directory);return
    directory=Path(args.target).resolve();run=load_run(directory,allow_expired=args.operation in ('status','down'))
    if args.operation=='status':
        print(json.dumps({k:run[k] for k in ('run_id','profile','project','scope','expires_at')}|{'expired':int(time.time())>=run['expires_at'],'initialized':(directory/'initialized.json').exists()}));return
    os.environ['PULSE_JOBS_EVIDENCE_DIR']=str(directory)
    if args.operation=='down':compose(directory,'down','--remove-orphans');return
    verify_files(directory)
    if args.operation=='smoke':
        import sys
        sys.path.insert(0,str(HERE/'jobs-fixtures'))
        from smoke import smoke
        smoke(directory);return
    if args.operation=='restart-worker':compose(directory,'restart','worker');return
    admission(directory)
    initialize(directory)
    services=['api','worker','fixture'] if run['profile']=='q2-collection' else ['api','worker','ml']
    compose(directory,'up','-d','--pull','never',*services)
    print('finite synthetic run started; expires_at='+str(run['expires_at']))

if __name__=='__main__':
    try:main()
    except (ValueError,RuntimeError,subprocess.TimeoutExpired,OSError,KeyError,AssertionError) as error:
        evidence=os.environ.get('PULSE_JOBS_EVIDENCE_DIR')
        if evidence:
            import traceback
            detail={'type':type(error).__name__,'message':str(error),'traceback':traceback.format_exc()}
            if hasattr(error,'read'):
                try:detail['response']=error.read(8192).decode('utf-8','replace')
                except Exception:pass
            save(Path(evidence)/('operation-failure-'+str(time.time_ns())+'.private'),detail)
        raise SystemExit('jobs operation failed closed; inspect private run evidence; previous results preserved') from None
