"""Pinned native/parser seam; runs inside Superset image without runtime writes."""
from __future__ import annotations
import importlib.util
import os
import unittest
from unittest.mock import patch

HAS_NATIVE=all(importlib.util.find_spec(name) is not None for name in ('sqlglot','flask','superset'))

@unittest.skipUnless(HAS_NATIVE,'Pinned Superset + sqlglot required')
class StandFinalSQLTests(unittest.TestCase):
    def execute(self,sql: str,permissions: list[str]):
        from flask import Flask,g
        from sql_policy import validate_sql
        app=Flask(__name__)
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
