"""Проверки публичного lifecycle конечных synthetic runs."""
from __future__ import annotations
import json
import tempfile
import unittest
import subprocess
from pathlib import Path
import jobs_manifest as jobs


class LifecycleTests(unittest.TestCase):
    def test_new_run_preserves_expired_results(self):
        with tempfile.TemporaryDirectory() as raw:
            root=Path(raw)
            first=jobs.new_run(root,'q1',now=100,lifetime=60)
            (first/'result.json').write_text('{"state":"failed"}')
            second=jobs.new_run(root,'q1',now=200,lifetime=60)
            self.assertNotEqual(first,second)
            self.assertEqual(json.loads((first/'run.json').read_text())['expires_at'],160)
            self.assertEqual((first/'result.json').read_text(),'{"state":"failed"}')
            with self.assertRaisesRegex(ValueError,'expired'):
                jobs.load_run(first,now=201)

    def test_profiles_have_distinct_projects_scopes_and_vhosts(self):
        with tempfile.TemporaryDirectory() as raw:
            runs=[jobs.load_run(jobs.new_run(Path(raw),p,now=100,lifetime=60),now=101) for p in jobs.PROFILES]
            self.assertEqual(len({r['project'] for r in runs}),3)
            self.assertEqual(len({r['schema'] for r in runs}),3)
            self.assertEqual(len({r['vhost'] for r in runs}),3)
            self.assertEqual([r['scope'] for r in runs],['cohort','cohort','research'])

    def test_unknown_profile_and_unbounded_lifetime_rejected(self):
        with tempfile.TemporaryDirectory() as raw:
            for profile,lifetime in [('real',60),('q1',0),('q1',86401)]:
                with self.assertRaises(ValueError):jobs.new_run(Path(raw),profile,now=100,lifetime=lifetime)
            self.assertEqual(list(Path(raw).iterdir()),[])

    def test_unknown_private_flag_refuses_startup(self):
        with tempfile.TemporaryDirectory() as raw:
            run=jobs.new_run(Path(raw),'q1',now=100,lifetime=60)
            record=json.loads((run/'run.json').read_text());record['allow_private']=True
            (run/'run.json').write_text(json.dumps(record))
            with self.assertRaisesRegex(ValueError,'identity'):
                jobs.load_run(run,now=101)

    def test_private_and_tamper_guards(self):
        with tempfile.TemporaryDirectory() as raw:
            run=jobs.new_run(Path(raw),'q1',now=100,lifetime=60)
            self.assertEqual((run/'run.json').stat().st_mode&0o777,0o600)
            record=json.loads((run/'run.json').read_text());record['scope']='research'
            (run/'run.json').write_text(json.dumps(record))
            with self.assertRaisesRegex(ValueError,'identity'):
                jobs.load_run(run,now=101)

class RabbitIdentityTests(unittest.TestCase):
    def test_resolved_health_uses_rabbitmq_identity(self):
        with tempfile.TemporaryDirectory() as raw:
            directory=Path(raw)
            jobs.save(directory/'bootstrap.env','AUTH_MODE=local\n')
            values={'JOBS_PROJECT':'pulse-devjobs-identity-test','JOBS_RUN_ID':'j1234567890abcdef','JOBS_DIR':str(directory),
                    'JOBS_POSTGRES_IMAGE':'sha256:'+'1'*64,'JOBS_RABBIT_IMAGE':jobs.RABBIT,'JOBS_BACKEND_IMAGE':'sha256:'+'2'*64,
                    'JOBS_ML_IMAGE':'sha256:'+'3'*64,'JOBS_MODELS_DIR':str(directory),'JOBS_PASSWORD':'synthetic',
                    'JOBS_BROKER_PASSWORD':'synthetic','JOBS_VHOST':'pulse-q1-synthetic','JOBS_API_PORT':'18059',
                    'JOBS_WORKER':'worker','JOBS_ML_KEY':'synthetic','JOBS_EXPIRES_AT':'2000000000'}
            jobs.save(directory/'compose.env','\n'.join(k+'='+v for k,v in values.items())+'\n')
            result=subprocess.run(['docker','compose','--env-file',str(directory/'compose.env'),'-f',str(jobs.HERE/'compose.jobs.yaml'),'config','--format','json'],capture_output=True,text=True,check=True)
            config=json.loads(result.stdout)
            command=config['services']['rabbit']['healthcheck']['test']
            self.assertEqual(command[:3],['CMD','gosu','rabbitmq'])
            self.assertEqual(command[3:],['rabbitmq-diagnostics','-q','check_running'])

class FixtureSchemaTests(unittest.TestCase):
    def test_only_used_authoritative_tags_enter_synthetic_schema(self):
        names=['F_out','Ia','Ib','Ic','Ped_load','CosF']
        tags=[{'alias':'4x0101 '+name,'displayname':name,'server_parameter':{'is_set':False,'coef_k':1,'coef_b':0}} for name in names]
        source={'tags':tags+[{'alias':'unrelated_a','displayname':'ambiguous'},{'alias':'unrelated_b','displayname':'ambiguous'}],'device_id':7}
        selected=jobs.synthetic_schema(source)
        self.assertEqual(selected['tags'],tags)
        self.assertEqual(selected['device_id'],7)
        self.assertEqual(len(source['tags']),8)
        with self.assertRaisesRegex(ValueError,'exact'):
            jobs.synthetic_schema({'tags':tags[:-1]})

class ImmutableFilesTests(unittest.TestCase):
    def test_changed_fixture_refuses_resume(self):
        with tempfile.TemporaryDirectory() as raw:
            directory=Path(raw)
            jobs.save(directory/'input.csv','timestamp,F_out\n2026-10-19T00:00:00Z,0\n')
            jobs.save(directory/'prepared-files.json',{'input.csv':jobs.digest(directory/'input.csv')})
            jobs.verify_files(directory)
            (directory/'input.csv').write_text('timestamp,F_out\n2026-10-19T00:00:00Z,9999\n')
            with self.assertRaisesRegex(ValueError,'drift'):
                jobs.verify_files(directory)

class AdmissionTests(unittest.TestCase):
    def test_diagnostics_plus_ml_jobs_exceeds_cap(self):
        with self.assertRaisesRegex(ValueError,'14 GiB'):
            jobs.check_budget(existing_caps=11.44*2**30,used_bytes=6*2**30,total_bytes=21*2**30,profile='q1')

    def test_free_headroom_and_collection_budget(self):
        with self.assertRaisesRegex(ValueError,'headroom'):
            jobs.check_budget(existing_caps=8*2**30,used_bytes=17*2**30,total_bytes=21*2**30,profile='q1')
        jobs.check_budget(existing_caps=8*2**30,used_bytes=7*2**30,total_bytes=21*2**30,profile='q2-collection')

if __name__=='__main__':unittest.main()
