"""Dev gateway requires live auth and refuses product API forwarding."""
from __future__ import annotations
import http.client
import os
from threading import Thread
from http.server import ThreadingHTTPServer
import unittest
from unittest.mock import patch
from gateway import Gateway,data_mode

class DevGatewayTests(unittest.TestCase):
    def test_dev_api_never_proxies(self):
        with patch.dict(os.environ,{'PULSE_BI_MODE':'dev_test'}):
            self.assertEqual(data_mode(),'dev_test')
            server=ThreadingHTTPServer(('127.0.0.1',0),Gateway)
            thread=Thread(target=server.serve_forever,daemon=True);thread.start()
            try:
                conn=http.client.HTTPConnection('127.0.0.1',server.server_port)
                conn.request('POST','/api/v1/wells',body=b'{}')
                response=conn.getresponse();response.read();self.assertEqual(response.status,403);conn.close()
            finally:server.shutdown();server.server_close();thread.join()
