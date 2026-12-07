"""Проверки собственного live cutoff и lease без Docker/секретов."""
from __future__ import annotations
import unittest
from unittest.mock import patch
from pathlib import Path
from tempfile import TemporaryDirectory
import json
import live_guard

TARGET='7a5bc6b9-66b9-442e-b890-281ced74cc01'
COHORT='a'*64
RECIPE='e776e23b7ee457dc970525d0515d039269d57810a608af8cbbcda92a09173072'

class LiveTests(unittest.TestCase):
    def test_only_healthy_current_matching_lease_authorizes(self):
        state={'time':100.,'target_id':TARGET,'cohort_hash':COHORT,'recipe_hash':RECIPE,'stopped_reason':None}
        self.assertTrue(live_guard.authorized(state,TARGET,COHORT,RECIPE,120.))
        for change in ({'time':1.},{'time':121.},{'target_id':'other'},{'recipe_hash':'b'*64},{'stopped_reason':'capacity_limit'}):
            self.assertFalse(live_guard.authorized({**state,**change},TARGET,COHORT,RECIPE,120.))
        self.assertFalse(live_guard.authorized({},TARGET,COHORT,RECIPE,120.))

    def test_cutoff_is_fail_closed_at_limits(self):
        g=1024**3
        self.assertIsNone(live_guard.cutoff(9*g,449999,100))
        self.assertEqual(live_guard.cutoff(9*g,450000,100),'operational_row_cap')
        self.assertEqual(live_guard.cutoff(7*g,0,100),'host_disk_low')
        self.assertEqual(live_guard.cutoff(9*g,None,None),'unobservable')
        self.assertEqual(live_guard.cutoff(9*g,0,1536*1024**2),'upstream_disk_cap')

    def test_stop_selects_only_own_producer_ids(self):
        calls=[]
        def run(args):
            calls.append(args)
            return 'producer-one\n' if args[1]=='ps' else ''
        with patch.object(live_guard,'run',side_effect=run):
            live_guard.stop_producer('pulse-devstand')
        self.assertIn('label=com.docker.compose.service=data-producer',calls[0])
        self.assertIn('label=com.docker.compose.project=pulse-devstand',calls[0])
        self.assertEqual(calls[1],['docker','stop','producer-one'])

    def test_unobservable_latches_before_stop_and_never_authorizes(self):
        with TemporaryDirectory() as directory:
            state=Path(directory)/'guard.json'
            observed=[]
            def stop(project):
                observed.append(json.loads(state.read_text())['stopped_reason'])
            with patch.object(live_guard,'measure',side_effect=RuntimeError('synthetic unavailable')),patch.object(live_guard,'stop_producer',side_effect=stop):
                result=live_guard.check(state,'pulse-devstand',TARGET,COHORT,RECIPE)
            self.assertEqual(observed,['unobservable'])
            self.assertEqual(result['stopped_reason'],'unobservable')
            self.assertFalse(live_guard.authorized(result,TARGET,COHORT,RECIPE,result['time']))
            self.assertEqual(state.stat().st_mode&0o777,0o600)

    def test_measure_refuses_wrong_database_binding(self):
        result={'target_id':TARGET,'cohort_hash':COHORT,'recipe_hash':RECIPE,'source_exists':True,'rows':12,'upstream_bytes':1000}
        calls=[]
        def run(args):
            calls.append(args)
            return 'own-pg\n' if args[1]=='ps' else json.dumps(result)
        with patch.object(live_guard,'run',side_effect=run):
            self.assertEqual(live_guard.measure('pulse-devstand',TARGET,COHORT,RECIPE),(12,1000))
            result['target_id']='other'
            with self.assertRaises(ValueError):live_guard.measure('pulse-devstand',TARGET,COHORT,RECIPE)
        self.assertIn('BEGIN READ ONLY',calls[1][-1])
        self.assertNotIn('PASSWORD',calls[1][-1])

    def test_writer_credential_cannot_reuse_other_service_secret(self):
        password='1'*64
        with self.assertRaises(ValueError):live_guard.validate_live(TARGET,COHORT,RECIPE,password,password)
        with self.assertRaises(ValueError):live_guard.validate_live(TARGET,COHORT,RECIPE,password,'2'*64,(password,))
        with self.assertRaises(ValueError):live_guard.validate_live(TARGET,COHORT,'b'*64,password)
        live_guard.validate_live(TARGET,COHORT,RECIPE,password,'2'*64,('3'*64,))
