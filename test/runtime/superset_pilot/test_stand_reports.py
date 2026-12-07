"""Проверяет определения отчётов через чистые публичные интерфейсы."""
from __future__ import annotations

import unittest

from stand_dataset_config import OwnedObject, reconcile_reports


class OwnershipTests(unittest.TestCase):
    def test_resume_preserves_manual_edit_and_foreign_objects(self) -> None:
        desired = {"new": {"kind": "chart", "params": {"metric": "count"}}}
        foreign = OwnedObject({"title": "Моя диаграмма"}, None, None)
        inventory = {"old": foreign}
        dry = reconcile_reports("dry-run", desired, inventory)
        self.assertEqual(dry.actions, {"new": "create"})
        self.assertEqual(dry.inventory, inventory)
        first = reconcile_reports("apply", desired, inventory)
        self.assertEqual(first.inventory["old"], foreign)
        repeat = reconcile_reports("resume", desired, first.inventory)
        self.assertEqual(repeat.actions, {"new": "noop"})
        original = first.inventory["new"]
        edited = OwnedObject({"kind": "chart", "params": {"metric": "user_metric"}}, original.owner, original.content_hash)
        changed = {**first.inventory, "new": edited}
        result = reconcile_reports("resume", desired, changed)
        self.assertEqual(result.actions, {"new": "conflict"})
        self.assertEqual(result.inventory, changed)


class MetricTests(unittest.TestCase):
    def evaluate(self, dataset: str, metric: str, columns: str, rows: list[tuple]) -> float | None:
        import sqlite3
        from stand_dataset_config import DATASETS
        with sqlite3.connect(":memory:") as conn:
            conn.execute(f"CREATE TABLE facts ({columns})")
            if rows:
                conn.executemany("INSERT INTO facts VALUES (" + ",".join("?" for _ in rows[0]) + ")", rows)
            return conn.execute("SELECT " + DATASETS[dataset]["metrics"][metric][1] + " FROM facts").fetchone()[0]

    def test_coverage_is_weighted_and_stopped_valid_zeros_count(self) -> None:
        columns = "valid_observed INT, expected_grid INT, missing_count INT, invalid_marker_count INT"
        rows = [(1, 1, 0, 0), (0, 9, 8, 1)]
        self.assertAlmostEqual(self.evaluate("coverage", "coverage", columns, rows), 0.1)
        self.assertAlmostEqual(self.evaluate("coverage", "missing_fraction", columns, rows), 0.8)
        self.assertAlmostEqual(self.evaluate("coverage", "marker_fraction", columns, rows), 0.1)
        self.assertEqual(self.evaluate("coverage", "coverage", columns, [(24, 24, 0, 0)]), 1)
        self.assertIsNone(self.evaluate("coverage", "coverage", columns, [(0, 0, 0, 0)]))
        self.assertIsNone(self.evaluate("coverage", "coverage", columns, []))

    def test_daily_flow_uses_only_paired_days_preserving_null_and_zero(self) -> None:
        columns = "actual_m3 REAL, expected_m3 REAL"
        rows = [(90, 100), (0, 100), (700, None), (None, 500)]
        self.assertEqual(self.evaluate("flow", "actual_paired", columns, rows), 90)
        self.assertEqual(self.evaluate("flow", "expected_paired", columns, rows), 200)
        self.assertAlmostEqual(self.evaluate("flow", "deviation", columns, rows), -0.55)
        self.assertEqual(self.evaluate("flow", "paired_coverage", columns, rows), 0.5)
        self.assertIsNone(self.evaluate("flow", "deviation", columns, [(0, 0)]))
        self.assertIsNone(self.evaluate("flow", "actual_paired", columns, [(None, 50)]))

    def test_saved_outcomes_never_become_zero_risk_or_probability(self) -> None:
        columns = "well_id INT, verdict TEXT"
        rows = [(1, "norm"), (2, "watch"), (3, "alert"), (4, "unscored"), (5, "insufficient"), (6, "error")]
        self.assertEqual(self.evaluate("checks", "scored_wells", columns, rows), 3)
        self.assertEqual(self.evaluate("checks", "all_wells", columns, rows), 6)


class NativeReportsTests(unittest.TestCase):
    def manifest(self):
        from stand_dataset_config import CHART_KEYS, DATASETS, ReportManifest
        return ReportManifest(database_id=7, dataset_ids={key: i + 30 for i, key in enumerate(DATASETS)},
                              chart_ids={key: i + 80 for i, key in enumerate(CHART_KEYS)},
                              as_of="2026-11-08T00:00:00+00:00", start="2026-08-10T00:00:00+00:00", end="2026-11-08T00:00:00+00:00")

    def test_native_four_by_four_with_scoped_cascading_filters(self) -> None:
        import json
        from stand_dataset_config import stand_report_definitions
        manifest = self.manifest()
        objects = stand_report_definitions(manifest)
        charts = [obj["definition"] for obj in objects.values() if obj["kind"] == "chart"]
        dashboards = [obj["definition"] for obj in objects.values() if obj["kind"] == "dashboard"]
        self.assertEqual(len(charts), 16)
        self.assertEqual(len(dashboards), 4)
        seen = []
        for dashboard in dashboards:
            layout = json.loads(dashboard["position_json"])
            ids = [node["meta"]["chartId"] for node in layout.values() if isinstance(node, dict) and node.get("type") == "CHART"]
            self.assertEqual(len(ids), 4)
            seen.extend(ids)
            metadata = json.loads(dashboard["json_metadata"])
            filters = metadata["native_filter_configuration"]
            self.assertEqual([f["name"] for f in filters[:3]], ["НГДУ", "Цех", "Скважина"])
            self.assertEqual(filters[1]["cascadeParentIds"], [filters[0]["id"]])
            self.assertEqual(filters[2]["cascadeParentIds"], [filters[0]["id"], filters[1]["id"]])
            self.assertIn("2026-11-08", dashboard["description"])
        self.assertEqual(set(seen), set(manifest.chart_ids.values()))
        for chart in charts:
            params = json.loads(chart["params"])
            self.assertEqual(params["datasource"], f'{chart["datasource_id"]}__table')
            self.assertEqual(chart["viz_type"], params["viz_type"])
            self.assertEqual(params["color_scheme"], "pulse_v1")
            self.assertIn(chart["datasource_id"], manifest.dataset_ids.values())
            self.assertNotIn("demo", chart["slice_name"].lower())
        # Results can be exported as standard JSON; no custom renderer/client code.
        json.dumps(objects, allow_nan=False)

    def test_each_source_permission_is_required_and_check_fields_are_separate(self) -> None:
        from stand_dataset_config import DATASETS, dataset_allowed, dataset_payload, dataset_permissions
        expected = {"registry": set(), "risk": {"risks.read"}, "checks": {"risks.read", "checks.read"},
                    "coverage": {"telemetry.read"}, "freshness": {"telemetry.read"}, "flow": {"telemetry.read"},
                    "operating": {"operating_reports.read"}, "equipment": {"equipment_passports.read"}, "works": {"work_records.read"}}
        for key in DATASETS:
            required = {"analytics.read", "wells.read"} | expected[key]
            self.assertEqual(dataset_permissions(key), required)
            self.assertTrue(dataset_allowed(key, required))
            for permission in required:
                self.assertFalse(dataset_allowed(key, required - {permission}), (key, permission))
        risk_sql = dataset_payload("risk", 7)["sql"]
        self.assertNotIn("check_id", risk_sql)
        self.assertNotIn("last_check_at", risk_sql)
        self.assertIn("check_id", dataset_payload("checks", 7)["sql"])
        with self.assertRaises(KeyError):
            dataset_allowed("private.raw", {"analytics.read", "wells.read"})

    def test_source_projection_does_not_multiply_equipment_and_works(self) -> None:
        import sqlite3
        from stand_dataset_config import dataset_payload
        with sqlite3.connect(":memory:") as conn:
            conn.execute("ATTACH DATABASE ':memory:' AS curated")
            conn.executescript("CREATE TABLE curated.equipment_current (well_id, installation_id, is_current); INSERT INTO curated.equipment_current VALUES (1,10,1),(1,11,1),(1,12,0); CREATE TABLE curated.work_history (well_id,work_id,is_voided); INSERT INTO curated.work_history VALUES(1,20,0),(1,21,0),(1,22,1);")
            # Consume public native SQL with a minimal contract fixture.
            for key, expected in [("equipment", 2), ("works", 2)]:
                payload = dataset_payload(key, 7)
                table = "equipment_current" if key == "equipment" else "work_history"
                present = {row[1] for row in conn.execute(f"PRAGMA curated.table_info({table})")}
                for column in payload["columns"]:
                    if column["column_name"] not in present:
                        conn.execute(f'ALTER TABLE curated.{table} ADD COLUMN "{column["column_name"]}"')
                self.assertEqual(len(conn.execute(payload["sql"]).fetchall()), expected)

    def test_full_seed_repeat_and_foreign_legacy_objects_are_preserved(self) -> None:
        from stand_dataset_config import seed_stand_reports
        legacy = {f"legacy-{i}": OwnedObject({"name": f"old-{i}"}, None, None) for i in range(10)}
        first = seed_stand_reports("apply", self.manifest(), legacy)
        self.assertEqual(len(first.actions), 29)  # 9 datasets, 16 charts, 4 dashboards.
        self.assertEqual(set(first.actions.values()), {"create"})
        repeated = seed_stand_reports("resume", self.manifest(), first.inventory)
        self.assertEqual(set(repeated.actions.values()), {"noop"})
        self.assertEqual({key: repeated.inventory[key] for key in legacy}, legacy)

    def test_chart_sources_and_temporal_filters_match_domain_sources(self) -> None:
        from stand_dataset_config import stand_charts, native_filters
        manifest = self.manifest()
        charts = stand_charts(manifest)
        expected = ["registry", "risk", "checks", "checks", "coverage", "coverage", "coverage", "freshness", "flow", "flow", "operating", "flow", "equipment", "equipment", "works", "works"]
        self.assertEqual([chart["dataset"] for chart in charts], expected)
        for index in (0, 1, 2, 3, 7, 12, 13):
            self.assertEqual(charts[index]["params"]["time_range"], "No filter")
        maintenance = native_filters(manifest, "maintenance", charts[12:])
        self.assertEqual(maintenance[-1]["scope"]["excluded"], [manifest.chart_ids["equipment_models"], manifest.chart_ids["equipment_age"]])
        quality = native_filters(manifest, "quality", charts[4:8])
        self.assertEqual(quality[-1]["scope"]["excluded"], [manifest.chart_ids["quality_lag"]])
        fleet = native_filters(manifest, "fleet", charts[:4])
        self.assertEqual(len(fleet), 3)  # No fabricated history, no exclusion of unscored NULL dates.

    def test_invalid_manifest_fails_before_reconciliation(self) -> None:
        from dataclasses import replace
        from stand_dataset_config import seed_stand_reports
        manifest = self.manifest()
        for invalid in [replace(manifest, dataset_ids={}), replace(manifest, as_of="2026-11-07T00:00:00Z"),
                        replace(manifest, start="2026-08-10T00:00:00"), replace(manifest, database_id=True),
                        replace(manifest, chart_ids=dict.fromkeys(manifest.chart_ids, 80))]:
            with self.assertRaises(ValueError):
                seed_stand_reports("apply", invalid, {})
        with self.assertRaises(ValueError):
            seed_stand_reports("publish", manifest, {})

    def test_chart_and_dataset_columns_are_consumable_native_contract(self) -> None:
        import json
        from stand_dataset_config import DATASETS, stand_charts, dataset_payload
        manifest = self.manifest()
        for chart in stand_charts(manifest):
            spec = DATASETS[chart["dataset"]]
            params = chart["params"]
            for column in params.get("all_columns", []) + params.get("groupby", []) + params.get("groupbyRows", []) + params.get("groupbyColumns", []):
                self.assertIn(column, spec["columns"])
            for metric in params.get("metrics", []) + ([params["metric"]] if "metric" in params else []):
                self.assertIn(metric, spec["metrics"])
            native = dataset_payload(chart["dataset"], manifest.database_id)
            self.assertIn("FROM curated." + spec["source"], native["sql"])
            self.assertNotIn("JOIN", native["sql"])
            self.assertNotIn("SELECT *", native["sql"])
            json.dumps(native, allow_nan=False)


class AdditionalOwnershipTests(unittest.TestCase):
    def test_foreign_exact_payload_and_changed_receipt_are_not_adopted(self) -> None:
        from stand_dataset_config import OWNER, content_hash
        payload = {"kind": "chart", "title": "Скважины"}
        for existing in [OwnedObject(payload, None, None), OwnedObject(payload, "another-seed", content_hash(payload)),
                         OwnedObject(payload, OWNER, "bad-hash")]:
            result = reconcile_reports("apply", {"chart": payload}, {"chart": existing})
            self.assertEqual(result.actions, {"chart": "conflict"})
            self.assertEqual(result.inventory["chart"], existing)

    def test_native_json_serialization_order_does_not_create_manual_conflict(self) -> None:
        desired = {"chart": {"params": '{"metrics":["count"],"viz_type":"table"}'}}
        seeded = reconcile_reports("apply", desired, {}).inventory["chart"]
        serialized = OwnedObject({"params": '{ "viz_type": "table", "metrics": ["count"] }'}, seeded.owner, seeded.content_hash)
        result = reconcile_reports("resume", desired, {"chart": serialized})
        self.assertEqual(result.actions, {"chart": "noop"})
