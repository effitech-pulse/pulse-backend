"""Dev validator distinct from PREP and immutable-only live binding guard."""
from __future__ import annotations
import copy
from datetime import datetime,timezone
import gzip
import hashlib
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch
from test_real_data import fixture
from real_data import canonical_hash,validate_snapshot
from dev_data import validate_dev_snapshot,app_binding

class DevSnapshotTests(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.temp=tempfile.TemporaryDirectory();cls.root=Path(cls.temp.name)
        m=fixture(cls.root)
        m.update(schema_version=2,data_mode='dev_test',origin='dev_seed_v2',target_id='7a5bc6b9-66b9-442e-b890-281ced74cc01')
        m['cohort'].update(version='dev100-v1',well_ids=list(range(2001,2101)),members=[{'well_id':2001+i,'unitek_id':-910000-i,'armits_id':-910000-i} for i in range(100)])
        m['cohort']['members_sha256']=canonical_hash(m['cohort']['members'])
        m['channels']=json.loads(Path(__file__).with_name('dev_channels.json').read_text())
        m['channels_sha256']=canonical_hash(m['channels'])
        m['coverage']['by_param']={c['param']:dict(expected=16800,observed=16800) for c in m['channels']}
        for name in ('wells','telemetry'):
            path=cls.root/(name+'.ndjson.gz')
            with gzip.open(path,'rt') as f: rows=[json.loads(line) for line in f]
            for r in rows:
                r['well_id']+=1000
                if name=='telemetry':
                    channel=m['channels'][int(r['param'][1:])]
                    r['origin']='dev_seed_v2';r['param']=channel['param'];r['unit']=channel['unit']
                else: r['unitek_id']-=10000;r['armits_id']-=10000
            with gzip.open(path,'wt') as f:
                for r in rows:f.write(json.dumps(r)+'\n')
            m['files'][name]['sha256']=hashlib.sha256(path.read_bytes()).hexdigest()
        cls.manifest=m;(cls.root/'manifest.json').write_text(json.dumps(m))
    @classmethod
    def tearDownClass(cls):cls.temp.cleanup()
    def test_dev_valid_and_prep_rejects_dev(self):
        self.assertEqual(validate_dev_snapshot(self.root/'manifest.json').manifest['data_mode'],'dev_test')
        with self.assertRaises(ValueError):validate_snapshot(self.root/'manifest.json')
    def test_dev_rejects_prep_badchecksum_and_foreign_members(self):
        for m in [dict(self.manifest,schema_version=1),dict(self.manifest,origin='prep_telemetry_emulator'),dict(self.manifest,channels_sha256='0'*64)]:
            path=self.root/'bad.json';path.write_text(json.dumps(m))
            with self.assertRaises(ValueError):validate_dev_snapshot(path)
        m=copy.deepcopy(self.manifest);m['cohort']['members'][0]['unitek_id']=-900000
        path=self.root/'bad.json';path.write_text(json.dumps(m))
        with self.assertRaises(ValueError):validate_dev_snapshot(path)

    def test_changed_unit_rejected_even_with_recomputed_channel_hash(self):
        m=copy.deepcopy(self.manifest)
        m['channels'][0]['unit']='wrong-unit'
        m['channels_sha256']=canonical_hash(m['channels'])
        path=self.root/'bad-unit.json';path.write_text(json.dumps(m))
        with self.assertRaisesRegex(ValueError,'canonical model channel/unit'):
            validate_dev_snapshot(path)

    def test_marker_rejected_before_incomplete_grid_check(self):
        m=copy.deepcopy(self.manifest)
        sid=m['snapshot_id'];at=m['start']
        row=dict(well_id=2001,param='R_izol',bucket_start=at,bucket_end='2026-10-17T01:00:00Z',event_at=at,
                 value=9999,unit=next(c['unit'] for c in m['channels'] if c['param']=='R_izol'),quality='observed',aggregation='sampled_hourly',origin='dev_seed_v2',snapshot_id=sid)
        # A private sibling directory avoids altering the valid class fixture.
        with tempfile.TemporaryDirectory() as directory:
            root=Path(directory)
            for name in ('wells','incidents'):(root/(name+'.ndjson.gz')).write_bytes((self.root/(name+'.ndjson.gz')).read_bytes())
            path=root/'telemetry.ndjson.gz'
            with gzip.open(path,'wt') as f:f.write(json.dumps(row)+'\n')
            m['files']['telemetry'].update(rows=1,sha256=hashlib.sha256(path.read_bytes()).hexdigest())
            (root/'manifest.json').write_text(json.dumps(m))
            with self.assertRaisesRegex(ValueError,'invalid observed marker'):
                validate_dev_snapshot(root/'manifest.json')
