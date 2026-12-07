"""Pinned native/parser seam; runs inside Superset image without runtime writes."""
from __future__ import annotations
import importlib.util
import os
import unittest
from unittest.mock import patch

HAS_NATIVE=all(importlib.util.find_spec(name) is not None for name in ('sqlglot','flask','superset'))
if HAS_NATIVE:
    # Superset config otherwise auto-imports the production pilot configuration.
    # Explicit temporary config isolates imports and metadata from operator DSNs.
    import tempfile
    from pathlib import Path
    _NATIVE_DIRECTORY=tempfile.TemporaryDirectory(prefix='stand-native-')
    _NATIVE_ROOT=Path(_NATIVE_DIRECTORY.name)
    _NATIVE_CONFIG=_NATIVE_ROOT/'fixture_config.py'
    _NATIVE_CONFIG.write_text(
        'SECRET_KEY="isolated-stand-native-fixture-secret"\n'
        f'SQLALCHEMY_DATABASE_URI="sqlite:///{_NATIVE_ROOT}/metadata.db"\n'
        f'DATA_DIR="{_NATIVE_ROOT}"\n'
        'WTF_CSRF_ENABLED=False\nTESTING=True\n')
    os.environ['SUPERSET_CONFIG_PATH']=str(_NATIVE_CONFIG)

@unittest.skipUnless(HAS_NATIVE,'Pinned Superset + sqlglot required')
class StandFinalSQLTests(unittest.TestCase):
    def execute(self,sql: str,permissions: list[str]):
        from flask import Flask,g
        # Native config imports run outside a bare Flask context; translation
        # calls inside validate_sql still use a real Babel extension.
        from superset.config import DISALLOWED_SQL_FUNCTIONS
        from flask_babel import Babel
        from sql_policy import validate_sql
        app=Flask(__name__)
        Babel(app)
        with patch.dict(os.environ,{'PULSE_BI_MODE':'stand_test'}),app.app_context():
            g.pulse_identity=dict(access_model='rbac_v1',permission_keys=['analytics.read','wells.read',*permissions])
            return validate_sql(sql)
    def test_native_risk_query_and_filter_keep_source_permission(self):
        sql="SELECT ngdu_name,verdict,COUNT(DISTINCT well_id) AS wells FROM (SELECT well_id,ngdu_name,verdict,snapshot_id FROM curated.well_risk_latest) AS virtual_table WHERE well_id IN (1,2) GROUP BY ngdu_name,verdict ORDER BY wells DESC"
        self.assertEqual(self.execute(sql,['risks.read']),sql)
        with self.assertRaises(ValueError):self.execute(sql,[])
        filt="SELECT DISTINCT ngdu_name FROM curated.well_risk_latest WHERE well_id IN (1,2)"
        self.assertEqual(self.execute(filt,['risks.read']),filt)
        with self.assertRaises(ValueError):self.execute(filt,[])
    def test_check_column_alias_composite_star_and_private_source_cannot_bypass(self):
        for sql in ["SELECT check_id AS check_id FROM curated.well_risk_latest",
                    "SELECT to_json(well_risk_latest) AS well_risk_latest FROM curated.well_risk_latest",
                    "SELECT * FROM curated.well_risk_latest",
                    "SELECT verdict FROM stand_private.well_risk_latest",
                    "DELETE FROM curated.well_risk_latest WHERE well_id=1"]:
            with self.subTest(sql=sql),self.assertRaises(ValueError):self.execute(sql,['risks.read'])
        sql='SELECT check_id,last_check_at FROM curated.well_risk_latest'
        self.assertEqual(self.execute(sql,['risks.read','checks.read']),sql)
    def test_csv_shape_and_count_star_fail_closed_after_telemetry_revoke(self):
        for sql in ["SELECT well_id,value,param FROM curated.telemetry_hourly WHERE well_id=1",
                    "SELECT COUNT(*) AS rows FROM curated.telemetry_hourly WHERE well_id=1"]:
            self.assertEqual(self.execute(sql,['telemetry.read']),sql)
            with self.assertRaises(ValueError):self.execute(sql,[])


@unittest.skipUnless(HAS_NATIVE,'Pinned Superset + sqlglot required')
class StandNativeDatasourceAccessTests(unittest.TestCase):
    def test_real_native_parent_signature_in_legacy_and_stand_profiles(self):
        from flask import Flask,g
        from flask_babel import Babel
        from superset.security import SupersetSecurityManager
        from pulse_security import PulseSecurityManager
        from stand_dataset_config import dataset_payload
        from types import SimpleNamespace
        app=Flask(__name__);Babel(app)
        manager=object.__new__(PulseSecurityManager)
        datasource=SimpleNamespace(schema='curated',table_name='stand_v1_risk',sql=dataset_payload('risk',1)['sql'])
        with app.app_context(),patch.object(SupersetSecurityManager,'raise_for_access') as access:
            for mode in ('dev_test','prep_test','synthetic','stand_test'):
                with self.subTest(mode=mode),patch.dict(os.environ,{'PULSE_BI_MODE':mode}):
                    g.pulse_identity=dict(access_model='rbac_v1',permission_keys=['analytics.read','wells.read','risks.read'])
                    self.assertTrue(manager.can_access_datasource(datasource))
                    access.assert_called_with(datasource=datasource)
            with patch.dict(os.environ,{'PULSE_BI_MODE':'stand_test'}):
                g.pulse_identity=dict(access_model='rbac_v1',permission_keys=['analytics.read','wells.read'])
                access.reset_mock()
                self.assertFalse(manager.can_access_datasource(datasource))
                access.assert_not_called()


@unittest.skipUnless(HAS_NATIVE,'Pinned Superset + sqlglot required')
class StandNativeMetadataTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        from superset import create_app,db
        cls.app=create_app()
        cls.context=cls.app.app_context();cls.context.push()
        from superset.models.core import Database
        from superset.connectors.sqla.models import SqlaTable
        from superset.models.slice import Slice
        from superset.models.dashboard import Dashboard
        from sqlalchemy import event
        event.listen(db.engine,'connect',lambda connection,record: connection.create_function('pg_advisory_xact_lock',1,lambda _:None))
        event.listen(db.engine,'before_cursor_execute',lambda connection,cursor,statement,parameters,context,many:(statement.removesuffix(' FOR UPDATE'),parameters),retval=True)
        db.create_all()
        Database.metadata.create_all(db.engine)

    @classmethod
    def tearDownClass(cls):
        from superset import db
        db.session.remove();cls.context.pop()

    def test_actual_adapter_atomic_failure_rerun_and_manual_conflict(self):
        from superset import db,security_manager
        from sqlalchemy import text
        from superset.models.core import Database
        from superset.connectors.sqla.models import SqlaTable
        from superset.models.slice import Slice
        from superset.models.dashboard import Dashboard
        import stand_report_ownership as adapter
        from stand_dataset_config import stable_uuid
        from uuid import UUID
        session=db.session
        # PostgreSQL advisory/explicit receipt row lock syntax is shimmed for
        # SQLite; native ORM, FAB rows, receipts and rollback are real. Lock
        # concurrency remains a separate PostgreSQL acceptance gate.
        session.connection().connection.create_function('pg_advisory_xact_lock',1,lambda _:None)
        session.execute(text('CREATE TABLE pulse_stand_report_receipt(object_uuid text PRIMARY KEY,kind text NOT NULL,object_id bigint NOT NULL,owner text NOT NULL,content_sha256 text NOT NULL)'))
        session.commit()
        baseline=[session.query(model).count() for model in (Database,SqlaTable,Slice,Dashboard)]
        snapshot=dict(as_of='2026-11-08T18:00:00Z',start='2026-08-10T00:00:00Z',end='2026-11-08T00:00:00Z')
        original=adapter.stage_datasource_permissions
        def failure(*args):
            original(*args)
            self.assertIsNotNone(session.query(security_manager.role_model).filter_by(name='StandCurated').one_or_none())
            raise RuntimeError('injected after permission flush')
        with patch.dict(os.environ,{'PULSE_BI_DATA_URI':'postgresql://fixture:fixture@127.0.0.1/fixture'}):
            with patch.object(adapter,'stage_datasource_permissions',side_effect=failure),self.assertRaisesRegex(RuntimeError,'injected after permission flush'):
                adapter.seed_native_reports('apply',snapshot)
            self.assertEqual([session.query(model).count() for model in (Database,SqlaTable,Slice,Dashboard)],baseline)
            self.assertEqual(session.execute(text('SELECT count(*) FROM pulse_stand_report_receipt')).scalar(),0)
            self.assertIsNone(session.query(security_manager.role_model).filter_by(name='StandCurated').one_or_none())
            self.assertEqual(session.query(security_manager.permissionview_model).join(security_manager.permission_model).filter(security_manager.permission_model.name=='datasource_access').count(),0)
            first=adapter.seed_native_reports('apply',snapshot)
            self.assertEqual(list(first.values()).count('create'),29)
            self.assertEqual(set(adapter.seed_native_reports('resume',snapshot).values()),{'noop'})
            dashboard=session.query(Dashboard).filter_by(uuid=UUID(stable_uuid('dashboard','fleet'))).one()
            self.assertEqual(len(dashboard.slices),4)
            chart=session.query(Slice).filter_by(uuid=UUID(stable_uuid('chart','fleet_count'))).one()
            chart.slice_name='Ручная правка';session.commit()
            actions=adapter.seed_native_reports('apply',dict(snapshot,as_of='2026-11-09T18:00:00Z',end='2026-11-09T00:00:00Z'))
            self.assertIn('conflict',actions.values())
            self.assertEqual(session.query(Slice).filter_by(id=chart.id).one().slice_name,'Ручная правка')
