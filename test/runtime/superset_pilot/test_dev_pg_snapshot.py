"""Явная проверка собственного dev PG; не подключается к PREP и не пишет app DB."""
from __future__ import annotations
import gzip
import hashlib
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from uuid import uuid4
from dev_data import connect, current_dev_snapshot, load_dev_snapshot, validate_dev_snapshot


@unittest.skipUnless(os.environ.get('PULSE_DEV_BI_TEST_MANIFEST'), 'Explicit own dev PostgreSQL manifest required')
class DevPostgresTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.path=Path(os.environ['PULSE_DEV_BI_TEST_MANIFEST'])
        cls.snapshot=validate_dev_snapshot(cls.path)
        cls.sid=cls.snapshot.manifest['snapshot_id']
        if current_dev_snapshot()['snapshot_id']!=cls.sid:raise ValueError('test manifest must be current dev publication')

    def state(self):
        conn=connect(os.environ['PULSE_BI_OWNER_DSN'],'pulse_dev_bi',True)
        try:
            with conn.cursor() as cur:
                cur.execute('SELECT snapshot_id::text FROM dev_private.current_snapshot');pointer=cur.fetchone()[0]
                cur.execute('SELECT count(*) FROM dev_private.snapshot');snapshots=cur.fetchone()[0]
                counts=[]
                for name in ('wells_registry','telemetry_hourly','incidents_journal'):
                    from psycopg2 import sql
                    cur.execute(sql.SQL('SELECT count(*) FROM curated.{}').format(sql.Identifier(name)))
                    counts.append(cur.fetchone()[0])
                return pointer,snapshots,counts
        finally:conn.close()

    def test_repeat_load_preserves_ids_and_projection(self):
        before=self.state()
        result=load_dev_snapshot(self.path,os.environ['PULSE_BI_OWNER_DSN'],os.environ['PULSE_BI_APP_DSN'])
        self.assertEqual(result,self.sid)
        self.assertEqual(self.state(),before)
        self.assertEqual(before[2],[100,218400,0])

    def test_app_reader_has_only_three_view_grants(self):
        conn=connect(os.environ['PULSE_BI_APP_DSN'],'pulse_dev',True)
        try:
            with conn.cursor() as cur:
                cur.execute("SELECT n.nspname,c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE c.relkind IN ('r','p','v') AND n.nspname NOT IN ('pg_catalog','information_schema') AND has_table_privilege(current_user,c.oid,'SELECT') ORDER BY 1,2")
                self.assertEqual(cur.fetchall(),[('dev_dataset','identity'),('dev_dataset','registry'),('dev_dataset','telemetry')])
                cur.execute("SELECT count(*) FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname NOT IN ('pg_catalog','information_schema') AND has_table_privilege(current_user,c.oid,'INSERT,UPDATE,DELETE,TRUNCATE')")
                self.assertEqual(cur.fetchone()[0],0)
        finally:conn.close()

    def test_injected_publish_failure_rolls_back_new_rows_and_pointer(self):
        before=self.state();sid=str(uuid4())
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory);manifest=json.loads(self.path.read_text());manifest['snapshot_id']=sid
            for name,entry in manifest['files'].items():
                target=root/entry['path']
                with gzip.open(self.path.parent/entry['path'],'rt') as source,gzip.open(target,'wt') as output:
                    for line in source:
                        row=json.loads(line);row['snapshot_id']=sid;output.write(json.dumps(row)+'\n')
                entry['sha256']=hashlib.sha256(target.read_bytes()).hexdigest()
            path=root/'manifest.json';path.write_text(json.dumps(manifest))
            with patch('dev_data.publish',side_effect=RuntimeError('injected transactional publish failure')):
                with self.assertRaisesRegex(RuntimeError,'injected transactional'):
                    load_dev_snapshot(path,os.environ['PULSE_BI_OWNER_DSN'],os.environ['PULSE_BI_APP_DSN'])
        self.assertEqual(self.state(),before)
        self.assertEqual(current_dev_snapshot()['snapshot_id'],self.sid)
