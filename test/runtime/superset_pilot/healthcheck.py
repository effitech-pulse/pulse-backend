"""Проверяет guarded BI listeners без cookie/proof и без открытия health bypass."""
from __future__ import annotations
import json
import sys
from urllib.error import HTTPError
from urllib.request import urlopen


def check(service: str) -> bool:
    """Успех означает ожидаемый отказ собственного auth hook, не произвольный HTTP401."""
    port,path={'superset':(8088,'/bi/health'),'bi-gateway':(8096,'/bi/pulse-session')}[service]
    try:
        with urlopen(f'http://127.0.0.1:{port}{path}',timeout=3):
            return False
    except HTTPError as error:
        body=error.read(4096)
        if service=='superset':
            return error.code==403 and error.headers.get_content_type()=='text/html' and b'Pulse session required' in body and b'403 Forbidden' in body
        try:
            return error.code==401 and error.headers.get_content_type()=='application/json' and json.loads(body)=={'error':'Pulse BI authorization required'}
        except (ValueError,UnicodeError):
            return False
    except OSError:
        return False


if __name__=='__main__':
    raise SystemExit(0 if len(sys.argv)==2 and sys.argv[1] in {'superset','bi-gateway'} and check(sys.argv[1]) else 1)
