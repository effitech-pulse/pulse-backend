"""Регрессия смены Pulse authority с настоящим Flask-WTF CSRF в pinned image."""
from __future__ import annotations

import unittest
import importlib.util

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


class ModernNativeHookTests(unittest.TestCase):
    @unittest.skipUnless(importlib.util.find_spec('superset'), 'Native Superset package required')
    def test_modern_viewer_proof_uses_native_hook_curated_roles_and_authority_binding(self) -> None:
        import json
        import os
        from pathlib import Path
        from tempfile import TemporaryDirectory
        from types import SimpleNamespace
        from unittest.mock import Mock,patch
        from flask import Flask,g
        import gateway
        from policy import scope_filter
        # Initialize Superset model encryption in an isolated SQLite app. The
        # actual request hook below uses fake user persistence, never runtime DB.
        with TemporaryDirectory() as directory:
            config=Path(directory)/'native_test.py'
            config.write_text("SECRET_KEY='native-test-only-secret-32-characters'\nSQLALCHEMY_DATABASE_URI='sqlite://'\nWTF_CSRF_ENABLED=False\n")
            with patch.dict(os.environ,{'SUPERSET_CONFIG_PATH':str(config)}):
                from superset.app import create_app
                initialized=create_app()
        with initialized.app_context():
            import pulse_security
        app=Flask(__name__);app.secret_key='native-hook-test-only'
        roles={name:SimpleNamespace(name=name) for name in ('Gamma','DevCurated')}
        user=SimpleNamespace(active=True,roles=[SimpleNamespace(name='Admin')])
        manager=Mock();manager.find_role.side_effect=lambda name:roles.get(name);manager.find_user.return_value=user
        identity={'account_id':7,'authenticated':True,'mechanism':'session','role':'viewer',
                  'access_model':'rbac_v1','permission_keys':['analytics.read'],'authz_epoch':'1',
                  'allowed_well_ids':[2001,2002],'realm':'dev-stand','snapshot_id':'snapshot','catalog_hash':'catalog'}
        def proof(principal,path='/bi/read',method='GET'):
            return {'X-Pulse-Proof':gateway.sign_identity(principal,method,path,'s'*32)}
        with patch.dict(os.environ,{'PULSE_BI_MODE':'dev_test','PULSE_BI_GATEWAY_SECRET':'s'*32}),patch('superset.security_manager',manager),patch.object(pulse_security,'login_user'),patch.object(pulse_security,'logout_user'),patch.object(pulse_security.db.session,'commit'):
            pulse_security.configure_app(app)
            @app.route('/bi/read',methods=['GET','POST'])
            def read():return json.dumps({'role':g.pulse_identity['role'],'roles':sorted(role.name for role in g.user.roles),'clause':scope_filter(g.pulse_identity).clause})
            client=app.test_client()
            response=client.get('/bi/read',headers=proof(identity))
            self.assertEqual(response.status_code,200)
            self.assertEqual(json.loads(response.data),{'role':'viewer','roles':['DevCurated','Gamma'],'clause':'well_id IN (2001,2002)'})
            manager.find_user.assert_called_with(username='pulse:dev-stand:7')
            invalid=dict(identity,permission_keys=[])
            self.assertEqual(client.get('/bi/read',headers=proof(invalid)).status_code,403)
            client.get('/bi/read',headers=proof(identity))
            changed=dict(identity,account_id=8,allowed_well_ids=[2051],authz_epoch='2')
            self.assertNotEqual(scope_filter(identity).group_key,scope_filter(changed).group_key)
            self.assertEqual(client.post('/bi/read',headers=proof(changed,method='POST')).status_code,409)
            self.assertEqual(client.get('/bi/read',headers=proof(changed)).status_code,200)
