"""Explicit isolated PostgreSQL publication tests; never a dev/runtime DSN."""
from __future__ import annotations
import os
import unittest
from uuid import uuid4
from unittest.mock import patch
from stand_data import initialize,publish,connect

@unittest.skipUnless(os.environ.get('PULSE_STAND_BI_TEST_OWNER_DSN'),'Explicit own stand BI fixture DB required')
class StandPublicationPGTests(unittest.TestCase):
    def setUp(self):
        # Must be a dedicated newly created database. Refuse production names
        # before connecting; fixture role/table writes never target dev.
        database=os.environ.get('PULSE_STAND_BI_TEST_OWNER_DATABASE','')
        if not database.startswith('pulse_stand_bi_test_'):raise ValueError('dedicated fixture DB required')
        self.bi=connect(os.environ['PULSE_STAND_BI_TEST_OWNER_DSN'],'pulse_dev_bi')
        with self.bi:
            with self.bi.cursor() as cur:
                cur.execute("SELECT to_regnamespace('stand_private')")
                if cur.fetchone()[0] is not None:raise ValueError('fixture database must be fresh')
                cur.execute("SELECT 1 FROM pg_roles WHERE rolname='pulse_bi_reader'")
                if not cur.fetchone():raise ValueError('fixture cluster needs NOLOGIN pulse_bi_reader')
            initialize(self.bi)
    def tearDown(self):
        self.bi.rollback()
        self.bi.close()
    def test_atomic_pointer_views_previous_snapshot_and_reader_fence(self):
        from psycopg2.extras import Json
        old,new=str(uuid4()),str(uuid4())
        with self.bi:
            with self.bi.cursor() as cur:
                for sid in (old,new):cur.execute('INSERT INTO stand_private.snapshot(snapshot_id,manifest)VALUES(%s,%s)',(sid,Json({'snapshot_id':sid})))
                cur.execute("INSERT INTO stand_private.well_risk_latest(snapshot_id,well_id,verdict)VALUES(%s,1,'unscored'),(%s,1,'alert')",(old,new))
                cur.execute("INSERT INTO stand_private.equipment_current(snapshot_id,well_id,installation_id,is_current)VALUES(%s,1,10,true),(%s,1,11,true)",(old,old))
                cur.execute("INSERT INTO stand_private.work_history(snapshot_id,well_id,work_id,is_voided)VALUES(%s,1,20,false),(%s,1,21,false)",(old,old))
            publish(self.bi,old)
        with self.bi.cursor() as cur:
            cur.execute('SELECT verdict FROM curated.well_risk_latest');self.assertEqual(cur.fetchall(),[('unscored',)])
        self.bi.rollback()
        try:
            with self.bi:
                publish(self.bi,new)
                raise RuntimeError('injected later validation failure')
        except RuntimeError:pass
        with self.bi.cursor() as cur:
            cur.execute('SELECT snapshot_id::text FROM stand_private.current_snapshot');self.assertEqual(cur.fetchone()[0],old)
            cur.execute('SELECT verdict FROM curated.well_risk_latest');self.assertEqual(cur.fetchall(),[('unscored',)])
            cur.execute('SELECT (SELECT count(*) FROM curated.equipment_current),(SELECT count(*) FROM curated.work_history)');self.assertEqual(cur.fetchone(),(2,2))
            cur.execute("SELECT has_table_privilege('pulse_bi_reader','stand_private.well_risk_latest','SELECT'),has_table_privilege('pulse_bi_reader','curated.well_risk_latest','SELECT')")
            self.assertEqual(cur.fetchone(),(False,True))
        self.bi.rollback()
        with self.bi:publish(self.bi,new)
        with self.bi.cursor() as cur:
            cur.execute('SELECT count(*) FROM stand_private.snapshot');self.assertEqual(cur.fetchone()[0],2)
            cur.execute('SELECT verdict FROM curated.well_risk_latest');self.assertEqual(cur.fetchall(),[('alert',)])
