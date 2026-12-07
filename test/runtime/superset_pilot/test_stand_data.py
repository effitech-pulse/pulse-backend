"""Streaming stand-bi-v1 boundary: no PG needed for validation."""
from __future__ import annotations
import unittest
from stand_data import validate_row

class StandRowTests(unittest.TestCase):
    def base(self):
        return dict(well_id=1,well_number='SKW-0001',ngdu_name='НГДУ',department_name='Цех',snapshot_id='a',as_of='2026-11-08T00:00:00Z',provenance='saved_operational')
    def test_count_grid_keeps_valid_stop_zero_and_rejects_overflow(self):
        row=dict(self.base(),day='2026-11-07',channel='F_out',unit='Гц',valid_observed=1440,expected_grid=1440,missing_count=0,invalid_marker_count=0)
        manifest=dict(snapshot_id='a',as_of='2026-11-08T00:00:00Z',members=[dict(well_id=1)])
        validate_row('telemetry_coverage_daily',row,manifest)
        with self.assertRaises(ValueError):validate_row('telemetry_coverage_daily',dict(row,valid_observed=1441),manifest)
        with self.assertRaises(ValueError):validate_row('telemetry_coverage_daily',dict(row,truth='healthy'),manifest)

    def test_saved_result_requires_bound_id_time_and_explicit_origin(self):
        row=dict(self.base(),verdict='alert',check_id='actual-check',last_check_at='2026-11-07T22:30:00Z',provenance='saved_manual_check')
        manifest=dict(snapshot_id='a',as_of='2026-11-08T00:00:00Z',members=[dict(well_id=1)])
        for source in ('saved_manual_check','saved_cohort_snapshot'):
            validate_row('well_risk_latest',dict(row,provenance=source),manifest)
        for broken in (dict(row,provenance='saved_operational'),dict(row,check_id=None),dict(row,last_check_at=None),dict(row,last_check_at='2026-11-09T00:00:00Z')):
            with self.subTest(row=broken),self.assertRaises(ValueError):validate_row('well_risk_latest',broken,manifest)
        validate_row('well_risk_latest',dict(row,verdict='unscored',check_id=None,last_check_at=None,provenance='saved_operational'),manifest)

class StandSourcePolicyTests(unittest.TestCase):
    def test_every_source_rejects_missing_source_right_including_protected_check_fields(self):
        from stand_policy import query_sources_allowed,allowed_dataset
        from stand_dataset_config import DATASETS,dataset_permissions,dataset_payload
        for key,spec in DATASETS.items():
            identity=dict(access_model='rbac_v1',permission_keys=sorted(dataset_permissions(key)))
            columns=set(spec['columns'])
            self.assertTrue(query_sources_allowed({spec['source']},columns,identity),key)
            self.assertTrue(allowed_dataset('stand_v1_'+key,dataset_payload(key,1)['sql'],identity),key)
            for permission in dataset_permissions(key):
                revoked=dict(identity,permission_keys=sorted(set(identity['permission_keys'])-{permission}))
                self.assertFalse(allowed_dataset('stand_v1_'+key,dataset_payload(key,1)['sql'],revoked),(key,permission))
            self.assertFalse(allowed_dataset('stand_v1_'+key,'SELECT * FROM private.raw',identity))
        risk=dict(access_model='rbac_v1',permission_keys=['analytics.read','wells.read','risks.read'])
        self.assertFalse(query_sources_allowed({'well_risk_latest'},{'last_check_at'},risk))
        self.assertFalse(query_sources_allowed({'well_risk_latest'},{'check_id'},risk))
        self.assertFalse(query_sources_allowed({'auth_user'},{'name'},risk))
        self.assertFalse(query_sources_allowed({'daily_flow'},{'actual_m3'},risk))
        self.assertFalse(query_sources_allowed({'well_risk_latest'},{'verdict'},dict(risk,access_model='legacy')))

    def test_permission_scope_account_and_snapshot_changes_change_native_cache_identity(self):
        from policy import scope_filter
        base=dict(account_id=1,authenticated=True,mechanism='session',role='viewer',access_model='rbac_v1',permission_keys=['analytics.read','wells.read','telemetry.read'],allowed_well_ids=[1],snapshot_id='one',realm='dev-stand-seed')
        initial=scope_filter(base).group_key
        for changed in [dict(base,permission_keys=['analytics.read','wells.read']),dict(base,account_id=2),dict(base,allowed_well_ids=[2]),dict(base,snapshot_id='two')]:
            self.assertNotEqual(initial,scope_filter(changed).group_key)
        self.assertEqual(scope_filter(dict(base,allowed_well_ids=[])).clause,'1=0')

class StandTemporalTests(unittest.TestCase):
    def test_unknown_retained_schedule_is_unavailable_not_zero_or_new_recipe_grid(self):
        base=StandRowTests().base();m=dict(snapshot_id='a',as_of=base['as_of'],members=[dict(well_id=1)])
        row=dict(base,day='2026-11-07',channel='F_out',unit='Гц',valid_observed=None,expected_grid=None,missing_count=None,invalid_marker_count=None)
        validate_row('telemetry_coverage_daily',row,m)
        with self.assertRaises(ValueError):validate_row('telemetry_coverage_daily',dict(row,valid_observed=0),m)
    def test_sample_at_45_is_a_sample_inside_hour_bucket_and_zero_is_valid(self):
        base=StandRowTests().base();m=dict(snapshot_id='a',as_of=base['as_of'],members=[dict(well_id=1)])
        row=dict(base,param='F_out',unit='Гц',bucket_start='2026-11-07T15:00:00Z',bucket_end='2026-11-07T16:00:00Z',event_at='2026-11-07T15:45:00Z',value=0,quality='observed',aggregation='sampled_hourly',origin='stand_seed_v1')
        validate_row('telemetry_hourly',row,m)
        with self.assertRaises(ValueError):validate_row('telemetry_hourly',dict(row,event_at='2026-11-07T16:00:00Z'),m)

    def test_snapshot_switch_cannot_expose_new_rows_under_old_signed_scope(self):
        import sqlite3
        from uuid import uuid4
        from stand_policy import stand_scope_filter
        old,new=str(uuid4()),str(uuid4())
        identity=dict(account_id=1,authenticated=True,mechanism='session',role='viewer',access_model='rbac_v1',permission_keys=['analytics.read','wells.read'],allowed_well_ids=[1],snapshot_id=old)
        fence=stand_scope_filter(identity)
        with sqlite3.connect(':memory:') as conn:
            conn.execute('CREATE TABLE rows(well_id INT,snapshot_id TEXT)')
            conn.executemany('INSERT INTO rows VALUES(?,?)',[(1,old),(1,new),(2,old)])
            selected=conn.execute('SELECT well_id,snapshot_id FROM rows WHERE '+fence.clause.replace('::uuid','')).fetchall()
            self.assertEqual(selected,[(1,old)])
        with self.assertRaises(ValueError):stand_scope_filter(dict(identity,snapshot_id="bad' OR 1=1"))

    def test_cleaned_marker_identity_is_unknown_instead_of_invented_zero(self):
        from test_stand_reports import MetricTests
        sql=MetricTests()
        columns='valid_observed INT,expected_grid INT,missing_count INT,invalid_marker_count INT'
        rows=[(23,24,None,None),(24,24,0,0)]
        self.assertAlmostEqual(sql.evaluate('coverage','coverage',columns,rows),47/48)
        self.assertIsNone(sql.evaluate('coverage','marker_fraction',columns,rows))
        self.assertIsNone(sql.evaluate('coverage','missing_fraction',columns,rows))
