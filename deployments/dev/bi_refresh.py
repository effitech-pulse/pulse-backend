"""Явная atomic BI publication с восстановлением прежнего pointer и сервисов."""
from __future__ import annotations
import fcntl
import json
import os
from pathlib import Path
import signal
import subprocess
import sys
import tempfile
import time
from typing import Any, Protocol
from uuid import UUID, uuid4
from preflight import validate_target

BI_SERVICES={'superset','bi-gateway'}

class Runtime(Protocol):
    def current(self) -> str | None: ...
    def running(self) -> set[str]: ...
    def stop(self) -> None: ...
    def export(self) -> str: ...
    def load(self,path: str) -> str: ...
    def initialize(self) -> None: ...
    def start(self) -> None: ...
    def restore(self,previous: str | None) -> None: ...
    def resume(self,services: set[str]) -> None: ...


def refresh(runtime: Runtime, private: Path) -> str:
    """Не переинициализирует metadata существующей публикации; failure восстанавливает old."""
    receipt=private/'bi-publication.txt'
    if receipt.is_symlink():raise ValueError('publication receipt must not be a symlink')
    previous=runtime.current()
    recorded=receipt.read_text().strip() if receipt.exists() else None
    if recorded is not None and recorded!=previous:raise ValueError('publication receipt/pointer mismatch')
    was_running=runtime.running() & BI_SERVICES
    try:
        runtime.stop()
        manifest=runtime.export()
        current=runtime.load(manifest)
        if str(UUID(current))!=current:raise ValueError('invalid published UUID')
        if recorded is None:runtime.initialize()
        runtime.start()
        with tempfile.NamedTemporaryFile(mode='w',dir=private,prefix='.bi-publication-',delete=False) as stream:
            pending=Path(stream.name)
            stream.write(current+'\n');stream.flush();os.fsync(stream.fileno())
        pending.replace(receipt)
        return current
    except BaseException:
        try:
            runtime.stop()
            runtime.restore(previous)
            if previous is not None:runtime.resume(was_running)
        except BaseException:
            # Never let up auto-resume an uncertain pointer after failed recovery.
            if receipt.exists():receipt.replace(private/'bi-publication.recovery-required')
            raise RuntimeError('BI refresh rollback failed; own BI remains stopped; explicit recovery required') from None
        raise


CURRENT_CODE='''
import os,json
if os.environ.get('PULSE_BI_MODE')=='stand_test':
 from stand_data import current_publication_id
 print(json.dumps(current_publication_id()))
 raise SystemExit(0)
from dev_data import connect,current_dev_snapshot
bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi',True)
try:
 with bi.cursor() as cur:
  cur.execute("SELECT to_regclass('dev_private.current_snapshot')")
  exists=cur.fetchone()[0] is not None
  if exists:
   cur.execute('SELECT count(*) FROM dev_private.current_snapshot')
   exists=cur.fetchone()[0]>0
finally: bi.close()
print(json.dumps(current_dev_snapshot()['snapshot_id'] if exists else None))
'''
RESTORE_CODE='''
import os,sys
if os.environ.get('PULSE_BI_MODE')=='stand_test':
 from stand_data import restore_publication
 restore_publication(sys.argv[1] or None)
 raise SystemExit(0)
from uuid import UUID
from dev_data import connect,app_binding,publish
sid=sys.argv[1]
if sid and str(UUID(sid))!=sid: raise ValueError('canonical UUID required')
bi=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi')
app=None
try:
 with bi:
  with bi.cursor() as cur:
   cur.execute('SELECT pg_try_advisory_xact_lock(81188058)')
   if not cur.fetchone()[0]:raise ValueError('publication busy')
   cur.execute("SELECT to_regclass('dev_private.current_snapshot')")
   exists=cur.fetchone()[0] is not None
   if sid:
    cur.execute('SELECT manifest FROM dev_private.snapshot WHERE snapshot_id=%s',(sid,))
    row=cur.fetchone()
    if not row:raise ValueError('unknown previous snapshot')
    app=connect(os.environ['PULSE_BI_APP_DSN'],'pulse_dev',True)
    app_binding(app,row[0])
   elif exists:cur.execute('DELETE FROM dev_private.current_snapshot')
  if sid:publish(bi,sid)
finally:
 if app is not None:app.close()
 bi.close()
'''

class DockerRuntime:
    """Управляет только two BI services собственного project; raw output private0600."""
    def __init__(self,private: Path) -> None:
        here=Path(__file__).resolve().parent
        self.previous_mode=os.environ.get("PULSE_BI_MODE_OVERRIDE","dev_test")
        self.private=private
        self.here=here
        self.base=['docker','compose','--env-file',os.environ['PULSE_DEV_ENV'],'--project-name',os.environ['COMPOSE_PROJECT_NAME'],
                   '-f',str(here/'compose.yaml'),'-f',str(here/'compose.observability.yaml'),'--profile','analytics']
        self.user=str(os.getuid())+':'+str(os.getgid())
        self.log=private/('bi-refresh-'+str(uuid4())+'.log')

    def call(self,args: list[str], *, source: Path | None=None, timeout: int=300, profile: str | None=None) -> str:
        """Результат протокола возвращается вызывающему; ошибки без secret argv/output."""
        with (source.open('rb') if source else open(os.devnull,'rb')) as stream:
            done=subprocess.run(self.base+args,stdin=stream,capture_output=True,timeout=timeout,env=dict(os.environ,**({"PULSE_BI_MODE_OVERRIDE":profile} if profile else {})))
        fd=os.open(self.log,os.O_WRONLY|os.O_CREAT|os.O_APPEND,0o600)
        with os.fdopen(fd,'ab') as log:log.write(done.stdout+done.stderr)
        if done.returncode:raise RuntimeError('own BI lifecycle command failed; private log retained')
        return done.stdout.decode().strip()

    def python(self,code: str,*args: str) -> str:
        return self.call(['run','--rm','--no-deps','--user',self.user,'superset','/app/.venv/bin/python','-c',code,*args])

    def current(self) -> str | None:
        sid=json.loads(self.python(CURRENT_CODE))
        if os.environ.get("PULSE_BI_MODE_OVERRIDE")=="stand_test":
            self.previous_mode=self.python("import sys; from stand_data import publication_mode; print(publication_mode(sys.argv[1] or None))",sid or "")
        return sid

    def running(self) -> set[str]:
        return set(self.call(['ps','--services','--status','running']).split()) & BI_SERVICES

    def stop(self) -> None:
        self.call(['stop','bi-gateway','superset'])

    def export(self) -> str:
        if os.environ.get('PULSE_BI_MODE_OVERRIDE')=='stand_test':
            path=os.environ.get('PULSE_STAND_BI_MANIFEST','')
            if not path.startswith('/private/') or '..' in Path(path).parts or not path.endswith('/manifest.json'):
                raise ValueError('Explicit private stand BI manifest required')
            return path
        snapshot='snapshot-'+str(uuid4())
        self.call(['run','--rm','--no-deps','--user',self.user,'-v',str(self.private)+':/private','data','python','-m','scripts.export_dev_bi_snapshot','--output','/private/'+snapshot])
        return '/private/'+snapshot+'/manifest.json'

    def load(self,path: str) -> str:
        self.call(['exec','-T','postgres','psql','-X','-v','ON_ERROR_STOP=1','-U','pulse_dev','-d','pulse_dev_bi'],source=self.here/'provision-bi.sql')
        if os.environ.get('PULSE_BI_MODE_OVERRIDE')=='stand_test':
            return self.python("import os,sys; from pathlib import Path; from stand_data import load_stand_snapshot; print(load_stand_snapshot(Path(sys.argv[1]),os.environ['PULSE_BI_OWNER_DSN'],os.environ['PULSE_BI_APP_DSN']))",path)
        return self.python("import os,sys; from pathlib import Path; from dev_data import load_dev_snapshot; print(load_dev_snapshot(Path(sys.argv[1]),os.environ['PULSE_BI_OWNER_DSN'],os.environ['PULSE_BI_APP_DSN']))",path)

    def initialize(self) -> None:
        self.call(['run','--rm','--no-deps','superset','/app/.venv/bin/superset','db','upgrade'])
        self.call(['run','--rm','--no-deps','superset','/app/.venv/bin/superset','init'])
        self.call(['run','--rm','--no-deps','superset','/app/.venv/bin/python','/app/pilot/bootstrap.py'])

    def start(self) -> None:
        if os.environ.get('PULSE_BI_MODE_OVERRIDE')=='stand_test':
            self.call(['run','--rm','--no-deps','superset','/app/.venv/bin/python','/app/pilot/bootstrap.py'])
        self.call(['up','-d','superset','bi-gateway'])
        # Native hooks must be loaded, not only a bound TCP listener. No identity
        # is supplied:403/401 confirms the deliberate fail-closed auth surfaces.
        for service in ('superset','bi-gateway'):
            deadline=time.monotonic()+60
            while True:
                try:
                    self.call(['exec','-T',service,'/app/.venv/bin/python','/app/pilot/healthcheck.py',service],timeout=5)
                    break
                except (RuntimeError,subprocess.TimeoutExpired):
                    if time.monotonic()>=deadline:raise RuntimeError('own BI startup health deadline') from None
                    time.sleep(1)

    def restore(self,previous: str | None) -> None:
        self.python(RESTORE_CODE,previous or '')

    def resume(self,services: set[str]) -> None:
        if services:
            if self.previous_mode!=os.environ.get("PULSE_BI_MODE_OVERRIDE","dev_test"):
                self.call(["up","-d",*sorted(services)],profile=self.previous_mode)
            else:self.call(["start",*sorted(services)])


def main() -> None:
    """Один refresh одновременно; interrupted execution также восстанавливает old."""
    validate_target(os.environ['COMPOSE_PROJECT_NAME'],os.environ['PULSE_TARGET_UUID'])
    private=Path(os.environ['PULSE_PRIVATE_DIR'])
    def interrupted(signum: int,frame: Any) -> None:raise RuntimeError('BI refresh interrupted')
    signal.signal(signal.SIGTERM,interrupted)
    fd=os.open(private/'bi-refresh.lock',os.O_WRONLY|os.O_CREAT|os.O_NOFOLLOW,0o600)
    with os.fdopen(fd,'w') as lock:
        fcntl.flock(lock,fcntl.LOCK_EX|fcntl.LOCK_NB)
        refresh(DockerRuntime(private),private)
    print('BI publication ready; metadata preserved; private receipt saved')

if __name__=='__main__':
    try:main()
    except Exception:
        raise SystemExit('BI refresh failed; prior publication restored or explicitly unavailable; inspect private lifecycle log') from None
