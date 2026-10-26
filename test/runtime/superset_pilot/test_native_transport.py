"""Явный actual dev Gunicorn transport test; не пишет grants/каталог приложения."""
from __future__ import annotations
import json
import os
from pathlib import Path
import unittest
from gateway import fetch,pulse_cookie,sign_identity,verify_identity


@unittest.skipUnless(os.environ.get('PULSE_DEV_BI_NATIVE_TRANSPORT_TEST')=='1','Explicit own dev native transport required')
class NativeTransportTests(unittest.TestCase):
    def test_full_modern_proof_crosses_real_gunicorn_and_oversize_is_rejected(self) -> None:
        if os.environ.get('PULSE_BI_MODE')!='dev_test':raise ValueError('dev-only test')
        credentials=next(row for row in json.loads(Path('/private/accounts.json').read_text()) if row['login']=='demo.admin')
        api=os.environ['PULSE_API_URL'];origin=os.environ['PULSE_ORIGIN']
        status,headers,_=fetch(api,'POST','/api/v1/auth/login',{'Content-Type':'application/json','Origin':origin},json.dumps(credentials).encode())
        self.assertEqual(status,200)
        cookie=pulse_cookie('; '.join(value for key,value in headers if key.lower()=='set-cookie'))
        try:
            status,_,body=fetch(api,'GET','/api/v1/auth/me',{'Cookie':cookie});self.assertEqual(status,200)
            principal=json.loads(body)['principal'];self.assertEqual(principal['access_model'],'rbac_v1')
            status,_,body=fetch(api,'GET','/api/v1/wells?active_only=false&archive=all',{'Cookie':cookie});self.assertEqual(status,200)
            from dev_data import current_dev_snapshot
            snapshot=current_dev_snapshot()
            identity=dict(principal,allowed_well_ids=sorted({row['id'] for row in json.loads(body)} & set(snapshot['cohort_ids'])),realm='dev-stand',snapshot_id=snapshot['snapshot_id'],catalog_hash=snapshot['catalog_hash'])
            path='/bi/api/v1/security/csrf_token/';secret=os.environ['PULSE_BI_GATEWAY_SECRET']
            proof=sign_identity(identity,'GET',path,secret)
            self.assertGreater(len(proof),8190);self.assertLess(len(proof),65536)
            self.assertEqual(verify_identity(proof,'GET',path,secret),identity)
            status,headers,body=fetch('http://127.0.0.1:8088','GET',path,{'X-Pulse-Proof':proof},timeout=60)
            self.assertEqual(status,200,'full signed modern identity must reach native hook')
            self.assertIn('gunicorn',dict((key.lower(),value) for key,value in headers)['server'].lower())
            self.assertIsInstance(json.loads(body)['result'],str)
            oversized=dict(identity,transport_probe='x'*70000)
            proof=sign_identity(oversized,'GET',path,secret)
            self.assertGreater(len(proof),65536)
            self.assertEqual(verify_identity(proof,'GET',path,secret),oversized)
            status,_,_=fetch('http://127.0.0.1:8088','GET',path,{'X-Pulse-Proof':proof},timeout=60)
            self.assertEqual(status,431,'oversized signed proof must fail closed, never truncate')
        finally:
            fetch(api,'POST','/api/v1/auth/logout',{'Cookie':cookie,'Origin':origin})
