from __future__ import annotations

import unittest
from http.cookies import SimpleCookie

import gateway


class BoundaryTests(unittest.TestCase):
    def test_rejects_legacy_viewer_missing_account_and_false_auth(self) -> None:
        valid = {"mode": "local", "principal": {"account_id": 7, "authenticated": True,
                 "mechanism": "session", "role": "technologist", "scope": {}}}
        self.assertEqual(gateway.validate_principal(valid)["account_id"], 7)
        for key, value in [("role", "viewer"), ("account_id", None), ("authenticated", False), ("mechanism", "legacy")]:
            candidate = {"mode": "local", "principal": dict(valid["principal"], **{key: value})}
            with self.assertRaises(gateway.AccessDenied):
                gateway.validate_principal(candidate)
        with self.assertRaises(gateway.AccessDenied):
            gateway.validate_principal(dict(valid, mode="legacy"))

    def test_modern_permission_authority_preserves_original_projection_and_fields(self) -> None:
        for source in ('custom-only','group-source'):
            principal={'account_id':7,'authenticated':True,'mechanism':'session','role':'viewer',
                       'access_model':'rbac_v1','permission_keys':['analytics.read'],'authz_epoch':'epoch-2',
                       'roles':[source],'organization_scope':{'kind':'department'}}
            self.assertIs(gateway.validate_principal({'mode':'local','principal':principal}),principal)

    def test_modern_malformed_missing_permissions_and_unknown_models_fail_closed(self) -> None:
        principal={'account_id':7,'authenticated':True,'mechanism':'session','role':'viewer',
                   'access_model':'rbac_v1','permission_keys':['analytics.read']}
        for role in ('viewer','admin','technologist'):
            for permissions in ([],None,'analytics.read',{'analytics.read':True},['analytics.read',1],['analytics.read',False],['analytics.reader']):
                with self.subTest(role=role,permissions=permissions),self.assertRaises(gateway.AccessDenied):
                    gateway.validate_principal({'mode':'local','principal':dict(principal,role=role,permission_keys=permissions)})
        missing=dict(principal);del missing['permission_keys']
        with self.assertRaises(gateway.AccessDenied):gateway.validate_principal({'mode':'local','principal':missing})
        for model in (None,'','future',[],{},1):
            with self.subTest(model=model),self.assertRaises(gateway.AccessDenied):
                gateway.validate_principal({'mode':'local','principal':dict(principal,access_model=model,role='admin')})
        for changes in ({'account_id':True},{'role':''},{'role':None},{'mechanism':'legacy'},{'authenticated':False}):
            with self.subTest(changes=changes),self.assertRaises(gateway.AccessDenied):
                gateway.validate_principal({'mode':'local','principal':dict(principal,**changes)})

    def test_legacy_explicit_and_absent_model_keep_original_role_gate(self) -> None:
        for model in ({},{'access_model':'legacy'}):
            for role in ('admin','technologist','viewer'):
                principal={'account_id':7,'authenticated':True,'mechanism':'session','role':role,'permission_keys':['analytics.read'],**model}
                if role=='viewer':
                    with self.assertRaises(gateway.AccessDenied):gateway.validate_principal({'mode':'local','principal':principal})
                else:self.assertIs(gateway.validate_principal({'mode':'local','principal':principal}),principal)

    def test_session_cookie_is_only_cookie_passed_to_pulse(self) -> None:
        self.assertEqual(gateway.pulse_cookie("superset=old; pulse_session=abc; junk=1"), "pulse_session=abc")
        with self.assertRaises(gateway.AccessDenied):
            gateway.pulse_cookie("superset=old")

    def test_only_pulse_cookie_path_is_rewritten_including_logout(self) -> None:
        for original in ["pulse_session=abc; Path=/api/v1; HttpOnly; SameSite=Strict", "pulse_session=; Max-Age=0; Path=/api/v1; HttpOnly"]:
            cookie = SimpleCookie(gateway.rewrite_cookie(original))
            self.assertEqual(cookie["pulse_session"]["path"], "/")
            self.assertTrue(cookie["pulse_session"]["httponly"])
        self.assertEqual(gateway.rewrite_cookie("other=abc; Path=/api/v1"), "other=abc; Path=/api/v1")

    def test_identity_proof_binds_method_path_and_snapshot(self) -> None:
        identity = {"account_id": 7, "role": "technologist", "allowed_well_ids": [1, 3]}
        token = gateway.sign_identity(identity, "POST", "/bi/api/v1/chart/", "s" * 32, now=100)
        self.assertEqual(gateway.verify_identity(token, "POST", "/bi/api/v1/chart/", "s" * 32, now=101), identity)
        for method, path, secret, now in [("GET", "/bi/api/v1/chart/", "s" * 32, 101), ("POST", "/bi/x", "s" * 32, 101), ("POST", "/bi/api/v1/chart/", "x" * 32, 101), ("POST", "/bi/api/v1/chart/", "s" * 32, 121)]:
            with self.assertRaises(gateway.AccessDenied):
                gateway.verify_identity(token, method, path, secret, now=now)

    def test_redirects_cannot_escape_bi_mount(self) -> None:
        self.assertEqual(gateway.safe_location("/bi/explore/", "http://localhost:8097"), "/bi/explore/")
        self.assertEqual(gateway.safe_location("http://localhost:8097/bi/explore/", "http://localhost:8097"), "/bi/explore/")
        for location in ["https://evil.test/bi/", "//evil.test/bi/", "/api/v1/wells", "/bi/../api/x", "javascript:alert(1)"]:
            with self.assertRaises(gateway.AccessDenied):
                gateway.safe_location(location, "http://localhost:8097")


if __name__ == "__main__":
    unittest.main()


class ScopeTests(unittest.TestCase):
    def identity(self, ids: list[int]) -> dict:
        return {"account_id": 7, "authenticated": True, "mechanism": "session", "role": "technologist", "scope": {"ngdus": None}, "allowed_well_ids": ids}

    def test_scope_denies_empty_and_never_interpolates_unvalidated_sql(self) -> None:
        from policy import scope_filter
        self.assertEqual(scope_filter(self.identity([])).clause, "1=0")
        self.assertEqual(scope_filter(self.identity([9, 2])).clause, "well_id IN (2,9)")
        for bad in [[True], ["1) OR 1=1"], [-1], [0], None]:
            with self.assertRaises(gateway.AccessDenied):
                scope_filter(self.identity(bad))

    def test_cache_key_changes_on_account_or_scope_change(self) -> None:
        from policy import scope_filter
        a = self.identity([1, 2])
        b = dict(a, account_id=8)
        c = self.identity([3])
        d = dict(a, scope={"ngdus": []})
        self.assertEqual(len({scope_filter(i).group_key for i in [a, b, c, d]}), 4)
