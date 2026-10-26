"""Проверяет final SQL barrier на pinned sqlglot (chart/filter/export seam)."""
from __future__ import annotations

import importlib.util
import unittest

HAS_SQLGLOT = importlib.util.find_spec("sqlglot") is not None


@unittest.skipUnless(HAS_SQLGLOT, "Run inside pinned Superset image (sqlglot required)")
class FinalSQLTests(unittest.TestCase):
    def test_visual_metrics_and_curated_where_remain_valid(self) -> None:
        from sql_policy import validate_sql
        sql = "SELECT department,COUNT(DISTINCT well_id) FROM curated.telemetry_hourly WHERE well_id IN (1,2) GROUP BY department LIMIT 100"
        self.assertEqual(validate_sql(sql), sql)

    def test_sql_executing_helpers_rejected_including_quoted_qualified_calls(self) -> None:
        from sql_policy import validate_sql
        for function in ["query_to_xml", 'pg_catalog."query_to_xml"', '"pg_catalog"."table_to_xml"', "schema_to_xml", "database_to_xml", "query_to_xml_and_xmlschema"]:
            with self.subTest(function=function), self.assertRaises(ValueError):
                validate_sql(f"SELECT MAX(CAST({function}('curated.telemetry_hourly',false,true,'') AS TEXT)) FROM curated.telemetry_hourly WHERE well_id IN (1,2)")

    def test_malformed_or_multistatement_sql_fails_closed(self) -> None:
        from sql_policy import validate_sql
        for sql in ["SELECT (", "SELECT 1; SELECT query_to_xml('x',false,true,'')"]:
            with self.assertRaises(ValueError):
                validate_sql(sql)
