"""Поведение dev.sh up с PostgreSQL starting: external Docker adapter без Docker."""
from __future__ import annotations
import json
import os
from pathlib import Path
import subprocess
import sys
from tempfile import TemporaryDirectory
import unittest

HERE=Path(__file__).resolve().parent

class StartupTests(unittest.TestCase):
    def invoke(self,mode: str,action: str='up') -> tuple[subprocess.CompletedProcess[str],dict]:
        with TemporaryDirectory() as directory:
            root=Path(directory);binpath=root/'bin';binpath.mkdir()
            state=root/'state.json';state.write_text(json.dumps({'mode':mode,'health_checks':0 if action=='up' else 3,'sql_checks':0,'core_started':False,'seed_started':False,'analyzed':False}))
            docker=binpath/'docker'
            docker.write_text('#!'+sys.executable+'\n'+'''import json,os,sys
from pathlib import Path
p=Path(os.environ['FAKE_DOCKER_STATE']);s=json.loads(p.read_text());a=sys.argv[1:]
def finish(code=0):p.write_text(json.dumps(s));raise SystemExit(code)
if a[0]=='inspect':
 s['health_checks']+=1
 print('healthy' if s['health_checks']>=3 and s['mode']!='unavailable' else 'starting');finish()
if a[0]!='compose':finish(2)
if '/app/devseed' in a or '/app/migrate' in a:s['seed_started']=True;finish(9)
if 'ps' in a:print('own-pg');finish()
if 'up' in a:
 if 'backend' in a:
  if not s['analyzed']:finish(10)
  s['core_started']=True
 finish()
if 'psql' in a:
 q=a[-1]
 if 'ANALYZE' in q:
  if s['mode']=='analyze_failure':finish(1)
  expected={'auth_user','auth_session','auth_identity','auth_rbac_state','auth_role','auth_role_permission','auth_user_role','auth_group','auth_group_member','auth_group_role'}
  import re
  if set(re.findall(r'dev_stand[.]([a-z_]+)',q))!=expected or "lock_timeout='2s'" not in q or "statement_timeout='15s'" not in q:finish(11)
  s['analyzed']=True;finish()
 if 'SELECT 1' in q:
  s['sql_checks']+=1
  if s['mode']=='query_starting' and s['sql_checks']<2:finish(1)
  if s['health_checks']<3 or s['mode']=='unavailable':finish(1)
  print('1');finish()
 if 'dev_seed_manifest' in q:
  if s['health_checks']<3:finish(1)
  print('f' if s['mode']=='uninitialized' else 't');finish()
 finish(8)
finish(7)
''');docker.chmod(0o700)
            # Preflight resource measurement is a different entrypoint; real
            # private-file/target validation still runs. No implementation polling
            # is copied into the adapter: it exposes only Docker health/SQL states.
            py=binpath/'python3';py.write_text('#!/bin/sh\nif [ "${1##*/}" = preflight.py ]; then exit 0; fi\nexec '+sys.executable+' "$@"\n');py.chmod(0o700)
            sleep=binpath/'sleep';sleep.write_text('#!/bin/sh\nexit 0\n');sleep.chmod(0o700)
            envfile=root/'dev.env';envfile.write_text('COMPOSE_PROJECT_NAME=pulse-devstand\nPULSE_TARGET_UUID=7a5bc6b9-66b9-442e-b890-281ced74cc01\nPULSE_PRIVATE_DIR='+str(root)+'\n');envfile.chmod(0o600)
            environment={**os.environ,'PATH':str(binpath)+os.pathsep+os.environ['PATH'],'PULSE_DEV_ENV':str(envfile),'FAKE_DOCKER_STATE':str(state)}
            result=subprocess.run(['bash',str(HERE/'dev.sh'),action],env=environment,text=True,capture_output=True,timeout=15)
            return result,json.loads(state.read_text())

    def test_up_waits_for_starting_pg_before_ready_manifest(self):
        result,state=self.invoke('ready')
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertTrue(state['core_started'],result.stdout)
        self.assertTrue(state['analyzed'])
        self.assertNotIn('Initialization required',result.stdout)
        self.assertFalse(state['seed_started'])

    def test_unavailable_pg_has_bounded_wait_and_does_not_offer_seed(self):
        result,state=self.invoke('unavailable')
        self.assertNotEqual(result.returncode,0)
        self.assertIn('PostgreSQL unavailable',result.stdout)
        self.assertNotIn('Initialization required',result.stdout)
        self.assertFalse(state['core_started'] or state['seed_started'] or state['analyzed'])
        self.assertEqual(state['health_checks'],40)

    def test_healthy_uninitialized_target_keeps_explicit_seed_message(self):
        result,state=self.invoke('uninitialized')
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertIn('Initialization required',result.stdout)
        self.assertFalse(state['core_started'] or state['seed_started'] or state['analyzed'])

    def test_healthy_container_retries_until_sql_succeeds(self):
        result,state=self.invoke('query_starting')
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertTrue(state['core_started'],result.stdout)
        self.assertTrue(state['analyzed'])
        self.assertEqual(state['sql_checks'],2)
        self.assertFalse(state['seed_started'])

    def test_explicit_analyze_refreshes_only_auth_statistics_without_starting_core(self):
        result,state=self.invoke('ready','analyze-auth')
        self.assertEqual(result.returncode,0,result.stderr)
        self.assertTrue(state['analyzed'])
        self.assertFalse(state['core_started'] or state['seed_started'])

    def test_explicit_analyze_requires_existing_ready_target(self):
        result,state=self.invoke('uninitialized','analyze-auth')
        self.assertNotEqual(result.returncode,0)
        self.assertFalse(state['analyzed'] or state['core_started'] or state['seed_started'])

    def test_failed_analyze_does_not_start_core_or_reseed(self):
        result,state=self.invoke('analyze_failure')
        self.assertNotEqual(result.returncode,0)
        self.assertFalse(state['analyzed'] or state['core_started'] or state['seed_started'])
