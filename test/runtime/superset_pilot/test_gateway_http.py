"""Интеграционные проверки настоящего HTTP шлюза с изолированными upstream."""
from __future__ import annotations

import http.client
import json
import os
import threading
import unittest
from contextlib import ExitStack, contextmanager
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from unittest.mock import patch

import gateway


@contextmanager
def serve(handler: type[BaseHTTPRequestHandler]):
    server = ThreadingHTTPServer(("127.0.0.1", 0), handler)
    thread = threading.Thread(target=server.serve_forever, daemon=True)
    thread.start()
    try:
        yield server.server_address[1]
    finally:
        server.shutdown()
        server.server_close()
        thread.join()


class Upstream(BaseHTTPRequestHandler):
    mode = "local"
    role = "technologist"
    requests: list[tuple[str, dict[str, str]]] = []
    bi_requests: list[dict] = []
    status = 200
    redirect = ""
    principal_fields: dict = {}
    principal_sequence: list[dict] = []

    def log_message(self, *args):
        pass

    def do_GET(self):
        Upstream.requests.append((self.path, dict(self.headers)))
        if self.path.startswith("/api/v1/auth/me"):
            account = 3 if "pulse_session=b" in self.headers.get("Cookie", "") else 2
            data = {"mode": Upstream.mode, "principal": {"account_id": account, "name": "Технолог", "authenticated": True, "mechanism": "session", "role": Upstream.role, "scope": {"funds": ["operational"], "ngdus": None, "departments": None}}}
            data['principal'].update(Upstream.principal_sequence.pop(0) if Upstream.principal_sequence else Upstream.principal_fields)
        elif self.path.startswith("/api/v1/wells"):
            data = [{"id": 51}] if "pulse_session=b" in self.headers.get("Cookie", "") else [{"id": 1}]
        else:
            data = gateway.verify_identity(self.headers["X-Pulse-Proof"], self.command, self.path, "s"*32)
            Upstream.bi_requests.append({"identity": data, "headers": dict(self.headers)})
        body = json.dumps(data).encode()
        self.send_response(Upstream.status)
        if Upstream.redirect:
            self.send_header("Location", Upstream.redirect)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


class GatewayHTTPTests(unittest.TestCase):
    def setUp(self):
        Upstream.mode, Upstream.role, Upstream.status, Upstream.redirect = "local", "technologist", 200, ""
        Upstream.requests, Upstream.bi_requests = [], []
        Upstream.principal_fields, Upstream.principal_sequence = {}, []
        self.stack = ExitStack()
        port = self.stack.enter_context(serve(Upstream))
        self.stack.enter_context(patch.dict(os.environ, {"PULSE_BI_MODE": "synthetic", "PULSE_API_URL": f"http://127.0.0.1:{port}", "SUPERSET_URL": f"http://127.0.0.1:{port}", "PULSE_BI_GATEWAY_SECRET": "s"*32}))
        self.port = self.stack.enter_context(serve(gateway.Gateway))

    def tearDown(self):
        self.stack.close()

    def request(self, cookie: str, extra: dict | None = None, path: str = "/bi/dashboard/list/"):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=3)
        conn.request("GET", path, headers={"Cookie": cookie, **(extra or {})})
        response = conn.getresponse()
        body = response.read()
        status, headers = response.status, dict(response.getheaders())
        conn.close()
        return status, headers, body

    def test_account_switch_rechecks_pulse_despite_old_bi_cookie(self):
        for session, account, ids in [("a", 2, [1]), ("b", 3, [51])]:
            status, headers, body = self.request(f"pulse_session={session}; pulse_bi_session=old")
            self.assertEqual(status, 200)
            self.assertEqual(headers["Cache-Control"], "no-store")
            self.assertEqual(json.loads(body)["account_id"], account)
            self.assertEqual(json.loads(body)["allowed_well_ids"], ids)
        self.assertEqual(sum(path.startswith("/api/v1/auth/me") for path, _ in Upstream.requests), 4)
        for request in Upstream.bi_requests:
            self.assertEqual(request["headers"]["Cookie"], "pulse_bi_session=old")

    def test_unauth_viewer_legacy_and_revoked_session_never_reach_bi(self):
        self.assertEqual(self.request("pulse_bi_session=old")[0], 401)
        Upstream.role = "viewer"
        self.assertEqual(self.request("pulse_session=a")[0], 403)
        Upstream.role, Upstream.mode = "technologist", "legacy"
        self.assertEqual(self.request("pulse_session=a")[0], 403)
        Upstream.mode, Upstream.status = "local", 401
        self.assertEqual(self.request("pulse_session=a")[0], 401)
        self.assertEqual(Upstream.bi_requests, [])

    def test_pulse_session_probe_checks_live_auth_without_bi_request(self):
        status, headers, body = self.request("pulse_session=a", path="/bi/pulse-session")
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body), {"allowed": True, "account_id": 2, "role": "technologist"})
        self.assertEqual(headers["Cache-Control"], "no-store")
        self.assertEqual(Upstream.bi_requests, [])
        Upstream.status = 500
        self.assertEqual(self.request("pulse_session=a", path="/bi/pulse-session")[0], 503)
        self.assertEqual(Upstream.bi_requests, [])

    def test_modern_viewer_probe_proof_account_switch_and_live_revoke(self):
        Upstream.role='viewer'
        Upstream.principal_fields={'access_model':'rbac_v1','permission_keys':['analytics.read'],'authz_epoch':'2'}
        status,_,body=self.request('pulse_session=a',path='/bi/pulse-session')
        self.assertEqual(status,200)
        self.assertEqual(json.loads(body),{'allowed':True,'account_id':2,'role':'viewer'})
        for session,account,ids in [('a',2,[1]),('b',3,[51])]:
            status,_,body=self.request('pulse_session='+session+'; pulse_bi_session=old')
            self.assertEqual(status,200);identity=json.loads(body)
            self.assertEqual((identity['account_id'],identity['role'],identity['allowed_well_ids']),(account,'viewer',ids))
            self.assertEqual(identity['permission_keys'],['analytics.read'])
            self.assertEqual(identity['authz_epoch'],'2')
        requests=len(Upstream.bi_requests)
        Upstream.principal_fields['permission_keys']=[]
        self.assertEqual(self.request('pulse_session=b; pulse_bi_session=old')[0],403)
        self.assertEqual(len(Upstream.bi_requests),requests)
        Upstream.principal_fields['permission_keys']=['analytics.read'];Upstream.status=500
        self.assertEqual(self.request('pulse_session=b; pulse_bi_session=old')[0],503)

    def test_modern_authority_change_between_probes_never_reaches_bi(self):
        Upstream.role='viewer'
        principal={'access_model':'rbac_v1','permission_keys':['analytics.read'],'authz_epoch':'2'}
        for changes in ({'permission_keys':['analytics.read','wells.read']},{'authz_epoch':'3'},{'scope':{'ngdus':[9]}},{'account_id':9}):
            Upstream.principal_sequence=[dict(principal),dict(principal,**changes)]
            with self.subTest(changes=changes):self.assertEqual(self.request('pulse_session=a')[0],403)
        self.assertEqual(Upstream.bi_requests,[])

    def test_prep_uses_full_archive_scope_and_snapshot_bound_identity(self):
        snapshot = {"cohort_ids": [1, 1001], "snapshot_id": "test-snapshot", "catalog_hash": "catalog"}
        with patch.dict(os.environ, {"PULSE_BI_MODE":"prep_test"}), patch.object(gateway,"guarded_snapshot",return_value=snapshot):
            status, _, body = self.request("pulse_session=a")
            self.assertEqual(status,200)
            identity=json.loads(body)
            self.assertEqual(identity["realm"],"ana03-prep")
            self.assertEqual(identity["snapshot_id"],"test-snapshot")
            self.assertEqual(identity["allowed_well_ids"],[1])
            self.assertIn("/api/v1/wells?active_only=false&archive=all",[p for p,_ in Upstream.requests])
            # Revoked or empty server scope must never widen to the cohort.
            snapshot["cohort_ids"]=[]
            self.assertEqual(json.loads(self.request("pulse_session=a")[2])["allowed_well_ids"],[])
        with patch.dict(os.environ, {"PULSE_BI_MODE":"prep_test"}), patch.object(gateway,"guarded_snapshot",side_effect=gateway.UpstreamUnavailable()):
            self.assertEqual(self.request("pulse_session=a")[0],503)

    def test_prep_catalog_mutations_and_other_api_reads_never_reach_upstream(self):
        with patch.dict(os.environ, {"PULSE_BI_MODE":"prep_test"}):
            conn=http.client.HTTPConnection("127.0.0.1",self.port,timeout=3)
            conn.request("PATCH","/api/v1/wells/1",body=b"{}",headers={"Cookie":"pulse_session=a"})
            response=conn.getresponse(); response.read()
            self.assertEqual(response.status,403); conn.close()
            self.assertEqual(self.request("pulse_session=a",path="/api/v1/ml/status")[0],403)
            self.assertEqual(Upstream.requests,[])

    def test_forged_identity_headers_cannot_replace_current_principal(self):
        status, _, body = self.request("pulse_session=a", {"X-Pulse-Proof": "forged", "Remote-User": "admin", "X-Forwarded-Host": "evil.test", "Authorization": "Bearer fake"})
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body)["account_id"], 2)
        headers = {key.lower(): value for key, value in Upstream.bi_requests[-1]["headers"].items()}
        self.assertNotIn("authorization", headers)
        self.assertNotIn("remote-user", headers)
        self.assertNotEqual(headers["x-forwarded-host"], "evil.test")
        for path, headers in Upstream.requests:
            if path.startswith("/api/"):
                self.assertEqual(headers["Cookie"], "pulse_session=a")


if __name__ == "__main__":
    unittest.main()
