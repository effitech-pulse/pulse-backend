"""Самостоятельный контракт PREP bootstrap без импорта тяжёлого Superset."""
from __future__ import annotations

import unittest


class PrepBootstrapTests(unittest.TestCase):
    def test_three_curated_datasets_no_synthetic_risk(self):
        from dataset_config import PREP_DATASETS, PREP_METRICS, prep_charts
        self.assertEqual({x[0] for x in PREP_DATASETS},{"wells_registry","telemetry_hourly","incidents_journal"})
        self.assertNotIn("risk",str(PREP_METRICS))
        charts=prep_charts("2026-10-17T00:00:00Z","2026-10-24T00:00:00Z")
        self.assertEqual(len(charts),4)
        for chart in charts:
            if chart["table"]=="telemetry_hourly":
                self.assertEqual(chart["params"]["time_range"],"2026-10-17T00:00:00Z : 2026-10-24T00:00:00Z")
        journal=charts[-1]["params"]["adhoc_filters"][0]
        self.assertEqual(journal["subject"],"is_future")
        self.assertIs(journal["comparator"],False)
