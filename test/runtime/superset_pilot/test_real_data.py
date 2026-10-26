"""Валидация закрытого PREP снимка до любой записи в БД."""
from __future__ import annotations

import copy
import gzip
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
import uuid
from datetime import datetime, timedelta, timezone


def digest(value):
    return hashlib.sha256(json.dumps(value, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def fixture(root):
    sid = str(uuid.uuid4())
    start = datetime(2026, 10, 17, tzinfo=timezone.utc)
    ids = list(range(1001, 1101))
    channels = [{"param": f"p{i}", "unit": "u"} for i in range(13)]
    wells = [dict(well_id=i, unitek_id=-900000-n, armits_id=-900000-n, revision=1,
                  well_number=str(i), ngdu=n % 2, ngdu_name=f"НГДУ {n%2}", department=0,
                  department_name=None, fund_type="presentation", active=True,
                  archived_at=None, telemetry_loaded=True, snapshot_id=sid) for n,i in enumerate(ids)]
    members = [{k: w[k] for k in ("well_id", "unitek_id", "armits_id", "revision")} for w in wells]
    def iso(t): return t.isoformat().replace("+00:00", "Z")
    telemetry = [dict(well_id=i, param=c["param"], bucket_start=iso(start+timedelta(hours=h)),
                      bucket_end=iso(start+timedelta(hours=h+1)), event_at=iso(start+timedelta(hours=h)),
                      value=0., unit="u", quality="observed", aggregation="sampled_hourly",
                      origin="prep_telemetry_emulator", snapshot_id=sid)
                 for i in ids for c in channels for h in range(168)]
    manifest = dict(schema_version=1,snapshot_id=sid,data_mode="prep_test",origin="prep_telemetry_emulator",
                    aggregation="sampled_hourly",start=iso(start),end=iso(start+timedelta(days=7)),
                    extracted_at=iso(start+timedelta(days=7)),as_of_date="2026-10-24",
                    cohort=dict(version="presentation-v1",manifest_sha256="a"*64,well_ids=ids,members=members,members_sha256=digest(members)),
                    channels=channels,channels_sha256=digest(channels),files={},coverage=dict(catalog_wells=100,
                    telemetry_wells=100,expected_rows=218400,observed_rows=218400,
                    by_param={c["param"]:dict(expected=16800,observed=16800) for c in channels}),
                    sources=dict(catalog="prep_postgresql",telemetry="prep_data_api"),source_bounds={},warnings=[],excluded={"future_incidents":0})
    for name, rows in [("wells",wells),("incidents",[]),("telemetry",telemetry)]:
        path=root / (name+".ndjson.gz")
        with gzip.open(path,"wt") as stream:
            for row in rows: stream.write(json.dumps(row)+"\n")
        manifest["files"][name]=dict(path=path.name,rows=len(rows),sha256=hashlib.sha256(path.read_bytes()).hexdigest())
    (root/"manifest.json").write_text(json.dumps(manifest))
    return manifest


class SnapshotTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp=tempfile.TemporaryDirectory()
        cls.root=Path(cls.temp.name)
        cls.manifest=fixture(cls.root)

    @classmethod
    def tearDownClass(cls): cls.temp.cleanup()

    def test_canonical_json_hashes_utf8_cyrillic_units(self):
        from real_data import canonical_hash
        self.assertEqual(canonical_hash({"unit":"Гц"}),hashlib.sha256('{"unit":"Гц"}'.encode()).hexdigest())

    def test_preserves_real_primary_keys_zero_and_empty_incidents(self):
        from real_data import validate_snapshot
        snapshot=validate_snapshot(self.root/"manifest.json")
        self.assertEqual(snapshot.rows["wells"][0]["well_id"],1001)
        self.assertEqual(snapshot.rows["telemetry"][0]["value"],0)
        self.assertEqual(snapshot.rows["incidents"],[])

    def test_current_revision_may_advance_but_captured_cohort_is_immutable(self):
        from real_data import validate_member_bindings
        captured=[{"well_id":1001,"unitek_id":-900000,"armits_id":-900000,"revision":1}]
        current=[dict(captured[0],revision=3)]
        validate_member_bindings(captured,current)
        for wrong in [dict(current[0],revision=0),dict(current[0],unitek_id=-900001)]:
            with self.assertRaises(ValueError): validate_member_bindings(captured,[wrong])

    def test_checksum_and_count_failure_rejected_before_database_work(self):
        from real_data import validate_snapshot
        for key,value in [("sha256","0"*64),("rows",1),("path","../telemetry.ndjson.gz")]:
            manifest=copy.deepcopy(self.manifest)
            manifest["files"]["telemetry"][key]=value
            path=self.root/"bad.json"
            path.write_text(json.dumps(manifest))
            with self.assertRaises(ValueError): validate_snapshot(path)

    def test_changed_cohort_hash_and_wrong_provenance_rejected(self):
        from real_data import validate_snapshot
        for field, value in [("cohort",dict(self.manifest["cohort"],members_sha256="b"*64)),
                             ("origin","clickhouse_archive"),("aggregation","last_in_hour")]:
            manifest=dict(self.manifest,**{field:value})
            path=self.root/"bad.json"; path.write_text(json.dumps(manifest))
            with self.assertRaises(ValueError): validate_snapshot(path)
