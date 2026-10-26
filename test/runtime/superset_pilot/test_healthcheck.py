"""Probe проверяет собственный guarded endpoint без обхода авторизации."""
from __future__ import annotations
from email.message import Message
from io import BytesIO
import unittest
from unittest.mock import patch
from urllib.error import HTTPError
import healthcheck

class HealthTests(unittest.TestCase):
    def error(self,status,body,content_type='application/json'):
        headers=Message();headers['Content-Type']=content_type
        return HTTPError('http://127.0.0.1/',status,'guarded',headers,BytesIO(body))

    def test_gateway_accepts_only_its_unauthenticated_json_signature(self):
        with patch.object(healthcheck,'urlopen',side_effect=self.error(401,b'{"error":"Pulse BI authorization required"}')) as call:
            self.assertTrue(healthcheck.check('bi-gateway'))
            self.assertEqual(call.call_args.args[0],'http://127.0.0.1:8096/bi/pulse-session')
        for status,body,kind in [(200,b'{}','application/json'),(401,b'{"error":"other"}','application/json'),(401,b'unauthorized','text/html'),(403,b'{"error":"Pulse BI authorization required"}','application/json')]:
            with patch.object(healthcheck,'urlopen',side_effect=self.error(status,body,kind)):
                self.assertFalse(healthcheck.check('bi-gateway'))

    def test_native_probe_requires_expected_guard_description(self):
        body=b'<html><title>403 Forbidden</title><p>Pulse session required</p></html>'
        with patch.object(healthcheck,'urlopen',side_effect=self.error(403,body,'text/html')) as call:
            self.assertTrue(healthcheck.check('superset'))
            self.assertEqual(call.call_args.args[0],'http://127.0.0.1:8088/bi/health')
        with patch.object(healthcheck,'urlopen',side_effect=self.error(403,b'other failure','text/html')):
            self.assertFalse(healthcheck.check('superset'))
        with patch.object(healthcheck,'urlopen',side_effect=OSError('unavailable')):
            self.assertFalse(healthcheck.check('superset'))

    def test_native_json_error_handler_preserves_the_exact_guard_signature(self):
        valid=b'{"errors":[{"message":"403 Forbidden: Pulse session required","error_type":"GENERIC_BACKEND_ERROR","extra":{"issue_codes":[]}}]}'
        with patch.object(healthcheck,'urlopen',side_effect=self.error(403,valid)):
            self.assertTrue(healthcheck.check('superset'))
        for body in (b'{"errors":[{"message":"other failure","error_type":"GENERIC_BACKEND_ERROR"}]}',b'{"errors":[]}',b'null'):
            with patch.object(healthcheck,'urlopen',side_effect=self.error(403,body)):
                self.assertFalse(healthcheck.check('superset'))
