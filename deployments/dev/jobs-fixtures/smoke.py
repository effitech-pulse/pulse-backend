"""Actual HTTP→PG/outbox→Rabbit→worker smoke, без фабрикации ML результатов."""
from __future__ import annotations
import hashlib
import json
from pathlib import Path
import re
import sys
import time
from urllib.request import Request,urlopen

sys.path.insert(0,str(Path(__file__).resolve().parents[1]))
from jobs_manifest import compose,env_values,load_run,save


def smoke(directory:Path)->None:
    run=load_run(directory);env=env_values(directory);profile=run['profile']
    if list(directory.glob('smoke-*.json')):raise ValueError('preserve smoke proof; use a fresh run')
    token=(directory/'session-token').read_text().strip()
    origin='http://'+run['run_id']+'.pulse-jobs.localhost:'+env['JOBS_API_PORT']
    base='http://127.0.0.1:'+env['JOBS_API_PORT']
    schema=run['schema']
    if not re.fullmatch('[a-z0-9_]+',schema):raise ValueError('invalid schema')
    def sql(query:str)->str:
        return compose(directory,'exec','-T','postgres','psql','-X','-v','ON_ERROR_STOP=1','-U','jobs','-d','jobs','-Atqc','SET search_path='+schema+';'+query)
    def request(method:str,path:str,body:bytes|None=None,ctype:str='application/json')->dict:
        headers={'Cookie':'pulse_session='+token,'Origin':origin,'Content-Type':ctype,'Idempotency-Key':'jobs-smoke-request-0001'}
        with urlopen(Request(base+path,data=body,method=method,headers=headers),timeout=20) as response:
            if response.status not in (200,202):raise ValueError('unexpected HTTP status')
            return json.load(response)
    deadline=time.monotonic()+60
    while True:
        try:request('GET','/api/v1/auth/me');break
        except Exception:
            if time.monotonic()>deadline:raise
            time.sleep(1)
    compose(directory,'stop','worker')
    if profile=='q1':
        boundary='pulseJobsSyntheticBoundary'
        client_spec=json.loads((directory/'parse-spec.json').read_text())
        client_spec.pop('schema_sha256',None)  # server-owned field must be absent on the HTTP wire
        fields={'request_id':'jobs-smoke-request-0001','parse_spec':json.dumps(client_spec)}
        chunks=[]
        for key,value in fields.items():chunks.append(f'--{boundary}\r\nContent-Disposition: form-data; name="{key}"\r\n\r\n{value}\r\n'.encode())
        chunks.append(f'--{boundary}\r\nContent-Disposition: form-data; name="file"; filename="synthetic.csv"\r\nContent-Type: text/csv\r\n\r\n'.encode()+(directory/'input.csv').read_bytes()+f'\r\n--{boundary}--\r\n'.encode())
        path='/api/v1/wells/1/file-check-jobs';body=b''.join(chunks);ctype='multipart/form-data; boundary='+boundary
        table='file_job';effects=['file_check_result']
    elif profile=='q2-cohort':
        path='/api/v1/ml/cohort-jobs';body=json.dumps({'fixture_id':'jobs-real-model'}).encode();ctype='application/json'
        table='cohort_job';effects=['cohort_job_checkpoint','ml_run_snapshot']
    else:
        path='/api/v1/collection-jobs';body=json.dumps({'replay_key':'jobs-smoke-request-0001','fixture_id':'dense-v1','source_id':'source-a','start':'2026-10-19T00:00:00Z','end':'2026-10-19T00:02:00Z'}).encode();ctype='application/json'
        table='collection_job';effects=['collection_job_capture','collection_job_checkpoint','collection_job_coverage','telemetry_measurement']
    accepted=request('POST',path,body,ctype);job=accepted['id'];status_url=accepted.get('status_url',path+'/'+job)
    if not re.fullmatch('[a-f0-9]{32}',job):raise ValueError('invalid opaque job ID')
    accepted_counts=sql(f"SELECT (SELECT count(*) FROM {table} WHERE id='{job}'),(SELECT count(*) FROM {table}_outbox WHERE job_id='{job}')")
    if accepted_counts!='1|1':raise AssertionError('acceptance must atomically create one job/outbox')
    replay=request('POST',path,body,ctype)
    if replay['id']!=job:raise AssertionError('idempotent acceptance changed job')
    compose(directory,'start','worker')
    terminal={'succeeded','failed','cancelled','expired','revoked','quarantined'}
    deadline=time.monotonic()+1800
    mid_compute_restart=None
    while True:
        status=request('GET',status_url)
        if status['state'] in terminal:break
        if profile=='q2-cohort' and mid_compute_restart is None and 0<status.get('completed_count',0)<100:
            mid_compute_restart={'completed_count_before':status['completed_count'],'at':int(time.time())}
            compose(directory,'restart','worker')
        if time.monotonic()>deadline:raise TimeoutError('actual job did not become terminal')
        time.sleep(2)
    def snapshot()->str:
        counts=[sql('SELECT count(*) FROM '+name) for name in effects]
        # Whole immutable row contents cover capture/result/checkpoint identity, not just counts.
        hashes=[sql("SELECT md5(COALESCE(string_agg(row_to_json(t)::text,'' ORDER BY row_to_json(t)::text),'')) FROM "+name+' t') for name in effects]
        return hashlib.sha256(json.dumps([counts,hashes]).encode()).hexdigest()
    exchange={'q1':'pulse.file-check.v1','q2-cohort':'pulse.cohort.v1','q2-collection':'pulse.collection.v1'}[profile]
    def queues()->dict:
        rows=json.loads(compose(directory,'exec','-T','--user','rabbitmq','rabbit','rabbitmqctl','-q','list_queues','-p',run['vhost'],'name','messages_ready','messages_unacknowledged','--formatter','json'))
        return {row['name']:row for row in rows}
    queue_before=queues()
    quarantine_before=queue_before[exchange+'.quarantine']['messages_ready']
    before=snapshot()
    compose(directory,'restart','worker')
    compose(directory,'run','--rm','--no-deps','--entrypoint','/jobs/seed','api','--directory','/jobs','--duplicate-job',job)
    deadline=time.monotonic()+20
    while True:
        state=queues()
        ready=state[exchange+'.ready']
        if ready['messages_ready']==0 and ready['messages_unacknowledged']==0:break
        if time.monotonic()>deadline:raise AssertionError('duplicate wake not drained by actual worker')
        time.sleep(.5)
    if state[exchange+'.quarantine']['messages_ready']!=quarantine_before:raise AssertionError('duplicate wake quarantined')
    after=snapshot()
    if before!=after:raise AssertionError('duplicate wake/restart changed durable effects')
    final=request('GET',status_url)
    if final['state']!=status['state']:raise AssertionError('terminal state changed')
    outbox=sql(f"SELECT count(*) FROM {table}_outbox WHERE job_id='{job}'")
    inbox=sql(f"SELECT count(*) FROM {table}_inbox WHERE job_id='{job}'")
    if int(inbox)<1:raise AssertionError('no durable worker inbox')
    proof={'profile':profile,'job_id':job,'state':final['state'],'error_code':final.get('error_code'),
           'accept_job_outbox':accepted_counts,'outbox_count':int(outbox),'inbox_count':int(inbox),
           'restart_duplicate_effects_unchanged':True,'mid_compute_worker_restart':mid_compute_restart,'duplicate_wake_confirmed_and_queue_drained':True,'quarantine_unchanged':True,'effects_sha256':after,'status':final,
           'model_output':'actual; scientific not assessed' if profile!='q2-collection' else 'no ML invoked by collection path'}
    if profile=='q2-collection':
        counters=json.loads(compose(directory,'run','--rm','--no-deps','--entrypoint','/jobs/seed','api','--directory','/jobs','--fixture-counters'))
        if counters['ml_rpc_calls']!=0 or counters['source_gets']<1:raise AssertionError('collection fixture RPC/source counters mismatch')
        if sql('SELECT count(*) FROM ml_run')!='0':raise AssertionError('collection path created ML output')
        proof['fixture_counters']=counters
    resources={}
    for role in ('api','worker')+ (('fixture',) if profile=='q2-collection' else ('ml',)):
        values=compose(directory,'exec','-T',role,'/jobs/fixture','cgroup').splitlines()
        if len(values)!=2:raise AssertionError('cgroup resource observation unavailable')
        resources[role]={'current_bytes':int(values[0]),'peak_bytes':int(values[1])}
    for role in ('postgres','rabbit'):
        current=int(compose(directory,'exec','-T',role,'cat','/sys/fs/cgroup/memory.current'))
        peak=int(compose(directory,'exec','-T',role,'cat','/sys/fs/cgroup/memory.peak'))
        resources[role]={'current_bytes':current,'peak_bytes':peak}
    proof['owned_cgroup_memory']=resources
    save(directory/('smoke-'+str(int(time.time()))+'.json'),proof)
    print(json.dumps({k:proof[k] for k in ('profile','job_id','state','error_code','restart_duplicate_effects_unchanged')}))

if __name__=='__main__':smoke(Path(sys.argv[1]).resolve())
