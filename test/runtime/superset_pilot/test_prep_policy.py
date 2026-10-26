"""Границы PREP-каталога и отдельного realm без зависимости от Superset."""
from __future__ import annotations

import unittest
from unittest.mock import patch

import gateway
from policy import scope_filter
from session_binding import bind_authority


class PrepPolicyTests(unittest.TestCase):
    def test_real_scope_accepts_ids_above_100_and_preserves_empty(self):
        self.assertEqual(gateway.real_scope([1001, 5001, 4], {1001, 5001}), [1001, 5001])
        self.assertEqual(gateway.real_scope([], {1001}), [])
        for ids in [None, [True], ["1001"], [-1]]:
            with self.assertRaises(gateway.AccessDenied):
                gateway.real_scope(ids, {1001})

    def test_mode_is_default_synthetic_and_unknown_mode_fails_closed(self):
        with patch.dict("os.environ", {}, clear=True):
            self.assertEqual(gateway.data_mode(), "synthetic")
        with patch.dict("os.environ", {"PULSE_BI_MODE": "archive"}):
            with self.assertRaises(ValueError):
                gateway.data_mode()

    def test_realm_and_snapshot_invalidate_native_session_and_csrf(self):
        base = {"account_id": 7, "authenticated": True, "mechanism": "session",
                "role": "technologist", "allowed_well_ids": [1001], "scope": {},
                "realm": "ana03-prep", "snapshot_id": "a"}
        a = scope_filter(base).group_key
        for identity in [dict(base, realm="ana02"), dict(base, snapshot_id="b")]:
            session = {"_pulse_authority": a, "csrf_token": "old"}
            self.assertFalse(bind_authority(session, scope_filter(identity).group_key, "POST"))
            self.assertNotIn("csrf_token", session)

    def test_prep_gateway_only_proxies_allowlisted_reads_and_auth(self):
        for method, path in [("GET", "/api/v1/wells?active_only=false&archive=all"),
                             ("GET", "/api/v1/ngdu"), ("GET", "/api/v1/departments"),
                             ("POST", "/api/v1/auth/login"), ("POST", "/api/v1/auth/logout"),
                             ("GET", "/api/v1/auth/me")]:
            self.assertTrue(gateway.prep_api_allowed(method, path))
        for method, path in [("PATCH", "/api/v1/wells/1001"), ("POST", "/api/v1/ml/run"),
                             ("GET", "/api/v1/ml/status"), ("GET", "/api/v1/auth/accounts"),
                             ("GET", "/api/v1/wells/1"), ("GET", "/api/v1/wells%2f1")]:
            self.assertFalse(gateway.prep_api_allowed(method, path))
