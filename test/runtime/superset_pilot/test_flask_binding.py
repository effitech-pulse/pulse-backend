"""Регрессия смены Pulse authority с настоящим Flask-WTF CSRF в pinned image."""
from __future__ import annotations

import unittest

try:
    from flask import Flask, abort, jsonify, request, session
    from flask_wtf import CSRFProtect
    from flask_wtf.csrf import generate_csrf
    HAS_FLASK = True
except ImportError:
    HAS_FLASK = False


@unittest.skipUnless(HAS_FLASK, "Run inside the pinned Superset image (Flask-WTF required)")
class NativeSessionBindingTests(unittest.TestCase):
    def test_account_or_scope_change_invalidates_old_csrf_before_write(self) -> None:
        from session_binding import bind_authority
        app = Flask(__name__)
        app.secret_key = "test-only-secret"
        CSRFProtect(app)
        writes = []

        def bind() -> None:
            if not bind_authority(session, request.headers["Authority"], request.method):
                abort(409)
        app.before_request_funcs.setdefault(None, []).insert(0, bind)

        @app.get("/csrf")
        def csrf():
            return jsonify(token=generate_csrf())

        @app.post("/write")
        def write():
            writes.append(request.headers["Authority"])
            return jsonify(ok=True)

        client = app.test_client()
        token_a = client.get("/csrf", headers={"Authority": "account-A-scope-1"}).json["token"]
        self.assertEqual(client.post("/write", headers={"Authority": "account-A-scope-1", "X-CSRFToken": token_a}).status_code, 200)
        # A's browser cookie/token with a freshly authenticated B cannot write as B.
        self.assertEqual(client.post("/write", headers={"Authority": "account-B-scope-1", "X-CSRFToken": token_a}).status_code, 409)
        token_b = client.get("/csrf", headers={"Authority": "account-B-scope-1"}).json["token"]
        self.assertNotEqual(token_a, token_b)
        self.assertEqual(client.post("/write", headers={"Authority": "account-B-scope-1", "X-CSRFToken": token_a}).status_code, 400)
        self.assertEqual(client.post("/write", headers={"Authority": "account-B-scope-1", "X-CSRFToken": token_b}).status_code, 200)
        # GET after a same-account scope change must also rotate the old token.
        token_b2 = client.get("/csrf", headers={"Authority": "account-B-scope-2"}).json["token"]
        self.assertNotEqual(token_b, token_b2)
        self.assertEqual(client.post("/write", headers={"Authority": "account-B-scope-2", "X-CSRFToken": token_b}).status_code, 400)
        self.assertEqual(writes, ["account-A-scope-1", "account-B-scope-1"])
