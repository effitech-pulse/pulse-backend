"""Кэшируется только неизменяемый код BI, приватные ответы остаются no-store."""
from __future__ import annotations

import unittest
from unittest.mock import patch

import gateway
import test_gateway_http as harness


class AssetCachePolicyTests(unittest.TestCase):
    def test_only_hashed_successful_get_assets_are_cacheable(self) -> None:
        path = '/bi/static/assets/vendors.6f4ecbc3d2e23e236060.entry.js'
        headers = [('Content-Type', 'application/javascript')]
        self.assertTrue(gateway.cacheable_asset('GET', path, 200, headers))
        for method, target, status, content in [
            ('POST', path, 200, headers), ('GET', path, 403, headers),
            ('GET', path, 200, [('Content-Type', 'application/json')]),
            ('GET', '/bi/api/v1/chart/data', 200, headers),
            ('GET', '/bi/static/assets/vendors.entry.js', 200, headers),
            ('GET', '/bi/static/assets/../vendors.1234567890abcdef.js', 200, headers),
            ('GET', path+'?account=1', 200, headers),
        ]:
            with self.subTest(target=target, status=status, method=method):
                self.assertFalse(gateway.cacheable_asset(method, target, status, content))


class AssetCacheHTTPTests(unittest.TestCase):
    setUp = harness.GatewayHTTPTests.setUp
    tearDown = harness.GatewayHTTPTests.tearDown
    request = harness.GatewayHTTPTests.request

    def test_code_cache_drops_session_headers_but_does_not_skip_current_auth(self) -> None:
        Upstream = harness.Upstream
        original = Upstream.do_GET
        def asset(upstream: Upstream) -> None:
            if upstream.path.startswith('/bi/static/assets/'):
                body = b'/* public application bundle */'
                upstream.send_response(200)
                upstream.send_header('Content-Type', 'application/javascript')
                upstream.send_header('Set-Cookie', 'pulse_bi_session=private; HttpOnly')
                upstream.send_header('Content-Length', str(len(body)))
                upstream.end_headers(); upstream.wfile.write(body)
            else:
                original(upstream)
        path='/bi/static/assets/vendors.6f4ecbc3d2e23e236060.entry.js'
        with patch.object(Upstream, 'do_GET', asset):
            status,headers,body=self.request('pulse_session=a',path=path)
            self.assertEqual(status,200)
            self.assertEqual(headers['Cache-Control'],'private, max-age=31536000, immutable')
            self.assertNotIn('Set-Cookie',headers)
            self.assertNotIn('Pragma',headers)
            self.assertIn(b'public application bundle',body)
            self.assertEqual(sum(p.startswith('/api/v1/auth/me') for p,_ in Upstream.requests),2)
            Upstream.status=401
            status,headers,_=self.request('pulse_session=a',path=path)
            self.assertEqual(status,401)
            self.assertEqual(headers['Cache-Control'],'no-store')


if __name__ == '__main__':
    unittest.main()
