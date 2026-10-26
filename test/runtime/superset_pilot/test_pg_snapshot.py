"""Own PG rehearsal; запускается явно с private PREP manifest при закрытом gateway."""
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

from real_data import (connect, current_snapshot, load_snapshot, rollback_snapshot,
                       session_metadata, validate_snapshot)


@unittest.skipUnless(os.environ.get("PULSE_BI_TEST_MANIFEST"), "Own PostgreSQL + explicit PULSE_BI_TEST_MANIFEST required; gateway must be stopped")
class SnapshotPostgresTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.path=Path(os.environ["PULSE_BI_TEST_MANIFEST"])
        cls.snapshot=validate_snapshot(cls.path)
        cls.app_dsn=os.environ["PULSE_BI_APP_DSN"]
        cls.bi_dsn=os.environ["PULSE_BI_OWNER_DSN"]
        load_snapshot(cls.path,cls.app_dsn,cls.bi_dsn)

    def test_repeat_load_preserves_primary_keys_and_scope_metadata(self):
        sid=load_snapshot(self.path,self.app_dsn,self.bi_dsn)
        self.assertEqual(current_snapshot()["snapshot_id"],sid)
        identity={"snapshot_id":sid,"catalog_hash":self.snapshot.manifest["catalog_hash"],
                  "allowed_well_ids":self.snapshot.manifest["cohort"]["well_ids"][:3]}
        self.assertEqual(session_metadata(identity)["catalog_wells"],3)
        identity["allowed_well_ids"]=[]
        self.assertEqual(session_metadata(identity)["telemetry_wells"],0)
        conn=connect(self.app_dsn,"pulse_ana03_app")
        try:
            with conn.cursor() as cur:
                cur.execute("SELECT id FROM well ORDER BY id")
                self.assertEqual([r[0] for r in cur.fetchall()],self.snapshot.manifest["cohort"]["well_ids"])
        finally: conn.close()

    def test_catalog_hash_drift_denies_and_restore_recovers(self):
        conn=connect(self.app_dsn,"pulse_ana03_app")
        well=self.snapshot.rows["wells"][0]
        try:
            with conn:
                with conn.cursor() as cur: cur.execute("UPDATE well SET active=NOT active WHERE id=%s",(well["well_id"],))
            with self.assertRaises(ValueError): current_snapshot()
        finally:
            with conn:
                with conn.cursor() as cur: cur.execute("UPDATE well SET active=%s WHERE id=%s",(well["active"],well["well_id"]))
            conn.close()
        self.assertEqual(current_snapshot()["snapshot_id"],self.snapshot.manifest["snapshot_id"])

    def test_failed_publish_keeps_previous_views_and_rollback_restores_pair(self):
        sid=self.snapshot.manifest["snapshot_id"]
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory)
            manifest=json.loads(self.path.read_text())
            manifest["snapshot_id"]=str(uuid4())
            for name,entry in manifest["files"].items():
                target=root/entry["path"]
                with gzip.open(target,"wt",encoding="utf-8") as out:
                    for original in self.snapshot.rows[name]:
                        row=dict(original,snapshot_id=manifest["snapshot_id"])
                        out.write(json.dumps(row,ensure_ascii=False)+"\n")
                entry["sha256"]=hashlib.sha256(target.read_bytes()).hexdigest()
            path=root/"manifest.json"; path.write_text(json.dumps(manifest))
            try:
                with patch("real_data.publish_views",side_effect=RuntimeError("injected publication failure")):
                    with self.assertRaises(RuntimeError): load_snapshot(path,self.app_dsn,self.bi_dsn)
                with self.assertRaises(ValueError): current_snapshot()
                conn=connect(self.bi_dsn,"pulse_ana03_bi")
                try:
                    with conn.cursor() as cur:
                        cur.execute("SELECT DISTINCT snapshot_id::text FROM curated.wells_registry")
                        self.assertEqual(cur.fetchall(),[(sid,)])
                finally: conn.close()
            finally: rollback_snapshot(sid,self.app_dsn,self.bi_dsn)
        self.assertEqual(current_snapshot()["snapshot_id"],sid)
