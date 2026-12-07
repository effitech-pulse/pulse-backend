"""Изолированный same-origin шлюз Pulse → Superset для synthetic/PREP пилотов."""
from __future__ import annotations

import base64
import hashlib
import hmac
import http.client
import json
import logging
import mimetypes
import os
import posixpath
import re
import time
from http.cookies import CookieError, SimpleCookie
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from typing import Any
from urllib.parse import unquote, urlsplit


class AccessDenied(ValueError):
    """Запрос не имеет действующей персональной авторизации."""

    def __init__(self, message: str, status: int = 403) -> None:
        super().__init__(message)
        self.status = status


class UpstreamUnavailable(OSError):
    """Источник текущей авторизации недоступен; доступ закрыт."""


def data_mode() -> str:
    """Выбирает явный PREP профиль; ошибочный режим не включает fallback."""
    mode = os.environ.get("PULSE_BI_MODE", "synthetic")
    if mode not in {"synthetic", "prep_test", "dev_test", "stand_test"}:
        raise ValueError("PULSE_BI_MODE must be synthetic, prep_test, dev_test or stand_test")
    return mode


def real_scope(scoped_ids: list[int], catalog_ids: set[int]) -> list[int]:
    """Пересекает свежие серверные права с точным фондом снимка."""
    if (not isinstance(scoped_ids, list) or len(scoped_ids) > 5000
            or any(type(i) is not int or i <= 0 for i in scoped_ids)):
        raise AccessDenied("Invalid well scope")
    return sorted(set(scoped_ids) & catalog_ids)


def prep_api_allowed(method: str, target: str) -> bool:
    """Ограничивает замороженный PREP realm входом и чтением справочников."""
    path = urlsplit(target).path
    if method in {"GET", "HEAD"}:
        return path in {"/api/v1/auth/me", "/api/v1/wells", "/api/v1/ngdu", "/api/v1/departments"}
    return method == "POST" and path in {"/api/v1/auth/login", "/api/v1/auth/logout"}


def guarded_snapshot() -> dict[str, Any]:
    """Скрывает ошибки БД и закрывает доступ при недоступном guard."""
    try:
        if data_mode() == 'stand_test':
            from stand_data import current_stand_snapshot
            return current_stand_snapshot()
        if data_mode() == 'dev_test':
            from dev_data import current_dev_snapshot
            return current_dev_snapshot()
        from real_data import current_snapshot
        return current_snapshot()
    except Exception as exc:
        raise UpstreamUnavailable("PREP snapshot unavailable") from exc


def validate_principal(value: dict[str, Any]) -> dict[str, Any]:
    """Допускает fresh personal session по modern capability либо legacy role."""
    p = value.get("principal") if isinstance(value, dict) else None
    if (not isinstance(value, dict) or value.get("mode") != "local" or not isinstance(p, dict)
            or p.get("authenticated") is not True or p.get("mechanism") != "session"
            or not isinstance(p.get("role"), str) or not p["role"]
            or type(p.get("account_id")) is not int or p["account_id"] <= 0):
        raise AccessDenied("Pulse session required")
    model = p.get("access_model", "legacy")
    if model == "rbac_v1":
        permissions = p.get("permission_keys")
        if (not isinstance(permissions, list) or any(not isinstance(key, str) for key in permissions)
                or "analytics.read" not in permissions):
            raise AccessDenied("Pulse analytics permission required")
    elif model != "legacy" or p["role"] not in {"technologist", "admin"}:
        raise AccessDenied("Pulse session required")
    return p


def pulse_cookie(raw: str) -> str:
    """Изолирует единственную cookie персонального сеанса."""
    try:
        cookie = SimpleCookie(raw)
        value = cookie.get("pulse_session")
    except CookieError as exc:
        raise AccessDenied("Invalid session cookie") from exc
    if value is None or not value.value:
        raise AccessDenied("Pulse session required", 401)
    return value.OutputString(attrs=[])


def rewrite_cookie(raw: str) -> str:
    """Меняет Path только у Pulse cookie в ответе API этого пилота."""
    cookie = SimpleCookie(raw)
    if "pulse_session" not in cookie:
        return raw
    cookie["pulse_session"]["path"] = "/"
    return cookie["pulse_session"].OutputString()


def sign_identity(identity: dict[str, Any], method: str, path: str, secret: str,
                  now: int | None = None) -> str:
    """Подписывает текущую авторизацию с привязкой к запросу и времени."""
    payload = json.dumps({"identity": identity, "method": method, "path": path,
                          "iat": int(time.time()) if now is None else now},
                         sort_keys=True, separators=(",", ":")).encode()
    encoded = base64.urlsafe_b64encode(payload).decode().rstrip("=")
    signature = hmac.new(secret.encode(), encoded.encode(), hashlib.sha256).hexdigest()
    return encoded + "." + signature


def verify_identity(token: str, method: str, path: str, secret: str,
                    now: int | None = None) -> dict[str, Any]:
    """Отклоняет неподписанную, просроченную или чужую привязку."""
    try:
        encoded, signature = token.split(".")
        expected = hmac.new(secret.encode(), encoded.encode(), hashlib.sha256).hexdigest()
        if not hmac.compare_digest(signature, expected):
            raise ValueError("signature")
        data = json.loads(base64.urlsafe_b64decode(encoded + "=" * (-len(encoded) % 4)))
        age = (int(time.time()) if now is None else now) - data["iat"]
        if data["method"] != method or data["path"] != path or not -2 <= age <= 15:
            raise ValueError("binding")
        return data["identity"]
    except (ValueError, KeyError, TypeError) as exc:
        raise AccessDenied("Invalid gateway proof") from exc


def safe_location(raw: str, upstream: str) -> str:
    """Разрешает redirect исключительно внутри текущего BI mount."""
    parsed, origin = urlsplit(raw), urlsplit(upstream)
    if parsed.scheme and parsed.scheme not in {"http", "https"}:
        raise AccessDenied("Unsafe redirect")
    if parsed.netloc and (parsed.scheme, parsed.netloc) != (origin.scheme, origin.netloc):
        raise AccessDenied("External redirect")
    path = unquote(parsed.path)
    if not path.startswith("/bi/") or posixpath.normpath(path) != path.rstrip("/"):
        raise AccessDenied("Redirect outside BI")
    return parsed.path + ("?" + parsed.query if parsed.query else "") + ("#" + parsed.fragment if parsed.fragment else "")


HOP_HEADERS = {"connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
               "te", "trailer", "transfer-encoding", "upgrade", "host", "content-length"}


def clean_headers(headers: Any) -> dict[str, str]:
    """Удаляет browser-controlled identity и proxy headers."""
    allowed = {"accept", "accept-language", "content-type", "cookie", "origin", "referer",
               "user-agent", "x-csrftoken", "x-csrf-token", "x-requested-with",
               "x-superset-current-url", "x-superset-app", "x-client-timeout"}
    return {key: value for key, value in headers.items() if key.lower() in allowed}


def fetch(url: str, method: str, path: str, headers: dict[str, str], body: bytes = b"",
          timeout: int = 3) -> tuple[int, list[tuple[str, str]], bytes]:
    """Выполняет один ограниченный HTTP запрос без redirect/retry."""
    endpoint = urlsplit(url)
    cls = http.client.HTTPSConnection if endpoint.scheme == "https" else http.client.HTTPConnection
    conn = cls(endpoint.hostname, endpoint.port, timeout=timeout)
    try:
        conn.request(method, path, body=body, headers=headers)
        response = conn.getresponse()
        data = response.read(32 * 1024 * 1024 + 1)
        if len(data) > 32 * 1024 * 1024:
            raise ValueError("Upstream response exceeds pilot limit")
        return response.status, response.getheaders(), data
    finally:
        conn.close()


def cacheable_asset(method: str, target: str, status: int,
                    headers: list[tuple[str, str]]) -> bool:
    """Разрешает browser cache только неизменяемому публичному коду Superset."""
    if method not in {"GET", "HEAD"} or status != 200:
        return False
    # Only flat, content-hashed distribution bundles. No query, traversal,
    # generated HTML, session metadata, API results, or account-dependent assets.
    match = re.fullmatch(r"/bi/static/assets/[A-Za-z0-9_-]+\.[0-9a-f]{12,64}(?:\.entry)?\.(js|css)", target)
    if not match:
        return False
    content_types = [v.split(";", 1)[0].strip().lower() for k, v in headers if k.lower() == "content-type"]
    allowed = {"application/javascript", "text/javascript"} if match[1] == "js" else {"text/css"}
    return len(content_types) == 1 and content_types[0] in allowed


class Gateway(BaseHTTPRequestHandler):
    """Обслуживает изолированный frontend и авторизованные proxy paths."""

    server_version = "PulsePilot"

    def log_message(self, fmt: str, *args: Any) -> None:
        # URL, cookies и identity не попадают в access log.
        logging.info("pilot response")

    def reply(self, status: int, headers: list[tuple[str, str]], body: bytes) -> None:
        cached = cacheable_asset(self.command, self.path, status, headers)
        self.send_response(status)
        for key, value in headers:
            if key.lower() not in HOP_HEADERS | {"cache-control", "expires", "pragma"} and not (cached and key.lower() == "set-cookie"):
                self.send_header(key, value)
        self.send_header("Cache-Control", "private, max-age=31536000, immutable" if cached else "no-store")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def identity(self) -> dict[str, Any]:
        cookie = pulse_cookie(self.headers.get("Cookie", ""))
        headers = {"Cookie": cookie, "Accept": "application/json"}
        api = os.environ.get("PULSE_API_URL", "http://127.0.0.1:8036")
        status, _, raw = fetch(api, "GET", "/api/v1/auth/me", headers)
        if status != 200:
            if status in {401, 403}:
                raise AccessDenied("Pulse session invalid", status)
            raise UpstreamUnavailable("Pulse authorization unavailable")
        before = validate_principal(json.loads(raw))
        if data_mode()=="stand_test" and (before.get("access_model")!="rbac_v1" or "wells.read" not in before.get("permission_keys",[])):
            raise AccessDenied("Stand source prerequisites required")
        status, _, raw = fetch(api, "GET", "/api/v1/wells?active_only=false&archive=all" if data_mode() in {"prep_test", "dev_test", "stand_test"} else "/api/v1/wells?active_only=false", headers)
        if status != 200:
            if status in {401, 403}:
                raise AccessDenied("Unable to resolve well scope", status)
            raise UpstreamUnavailable("Pulse catalog unavailable")
        wells = json.loads(raw)
        if not isinstance(wells, list) or len(wells) > 5000:
            raise AccessDenied("Invalid pilot well scope")
        ids = sorted({w["id"] for w in wells if isinstance(w, dict) and type(w.get("id")) is int and w["id"] > 0})
        if len(ids) != len(wells):
            raise AccessDenied("Incomplete well scope")
        status, _, raw = fetch(api, "GET", "/api/v1/auth/me", headers)
        after = validate_principal(json.loads(raw)) if status == 200 else None
        if before != after:
            raise AccessDenied("Authorization changed during request")
        if data_mode() in {"prep_test", "dev_test", "stand_test"}:
            snapshot = guarded_snapshot()
            return dict(before, allowed_well_ids=real_scope(ids, set(snapshot["cohort_ids"])),
                        realm="dev-stand-seed" if data_mode() == "stand_test" else "dev-stand" if data_mode() == "dev_test" else "ana03-prep", snapshot_id=snapshot["snapshot_id"],
                        catalog_hash=snapshot["catalog_hash"])
        return dict(before, allowed_well_ids=[i for i in ids if 1 <= i <= 100])

    def handle_request(self) -> None:
        try:
            if self.headers.get("Transfer-Encoding"):
                self.reply(400, [], b"Unsupported transfer encoding")
                return
            length = int(self.headers.get("Content-Length", "0"))
            if not 0 <= length <= 8 * 1024 * 1024:
                self.reply(413, [], b"Request exceeds pilot limit")
                return
            body = self.rfile.read(length)
            path = urlsplit(self.path).path
            if not self.path.startswith("/") or self.path.startswith("//") or "\\" in unquote(self.path):
                raise AccessDenied("Invalid request target")
            headers = clean_headers(self.headers)
            if path == "/bi" or path.startswith("/bi/"):
                try:
                    identity = self.identity()
                except (OSError, ValueError, KeyError, TypeError, http.client.HTTPException) as exc:
                    if isinstance(exc, AccessDenied):
                        raise
                    raise UpstreamUnavailable("Pulse authorization unavailable") from exc
                if path == "/bi/pulse-session":
                    if self.command != "GET":
                        self.reply(405, [], b"Method not allowed")
                        return
                    metadata = {"allowed": True, "account_id": identity["account_id"], "role": identity["role"]}
                    if data_mode() in {"prep_test", "dev_test", "stand_test"}:
                        if data_mode() == "stand_test":
                            from stand_data import session_metadata
                        elif data_mode() == "dev_test":
                            from dev_data import session_metadata
                        else:
                            from real_data import session_metadata
                        try:
                            metadata.update(session_metadata(identity))
                        except Exception as exc:
                            raise UpstreamUnavailable("PREP metadata unavailable") from exc
                    data = json.dumps(metadata).encode()
                    self.reply(200, [("Content-Type", "application/json")], data)
                    return
                upstream = os.environ.get("SUPERSET_URL", "http://127.0.0.1:8097")
                headers["X-Pulse-Proof"] = sign_identity(identity, self.command, self.path, os.environ["PULSE_BI_GATEWAY_SECRET"])
                cookies = SimpleCookie(self.headers.get("Cookie", ""))
                headers["Cookie"] = "; ".join(v.OutputString(attrs=[]) for k, v in cookies.items() if k == ("pulse_dev_bi_session" if data_mode() in {"dev_test", "stand_test"} else "pulse_ana03_bi_session" if data_mode() == "prep_test" else "pulse_bi_session"))
                headers["X-Forwarded-Host"] = self.headers.get("Host", "127.0.0.1:8096")
                headers["X-Forwarded-Proto"] = "http"
                status, result_headers, data = fetch(upstream, self.command, self.path, headers, body, timeout=65)
                result_headers = [(k, safe_location(v, upstream) if k.lower() == "location" else v) for k, v in result_headers]
                self.reply(status, result_headers, data)
            elif path.startswith("/api/"):
                if data_mode() in {"dev_test", "stand_test"}:
                    raise AccessDenied("Product API uses dedicated ingress")
                if data_mode() == "prep_test" and not prep_api_allowed(self.command, self.path):
                    raise AccessDenied("Frozen PREP catalog")
                if data_mode() == "prep_test" and path in {"/api/v1/wells", "/api/v1/ngdu", "/api/v1/departments"}:
                    guarded_snapshot()
                headers["Cookie"] = pulse_cookie(self.headers.get("Cookie", "")) if "pulse_session=" in self.headers.get("Cookie", "") else ""
                # Pulse compares browser Origin with Host for native CSRF.
                headers["Host"] = self.headers.get("Host", "127.0.0.1:8096")
                status, result_headers, data = fetch(os.environ.get("PULSE_API_URL", "http://127.0.0.1:8036"), self.command, self.path, headers, body)
                self.reply(status, [(k, rewrite_cookie(v) if k.lower() == "set-cookie" else v) for k, v in result_headers], data)
            elif self.command in {"GET", "HEAD"}:
                root = Path(os.environ["PULSE_FE_DIST"]).resolve()
                target = (root / unquote(path).lstrip("/")).resolve()
                if not target.is_relative_to(root):
                    raise AccessDenied("Invalid path")
                if not target.is_file():
                    target = root / "index.html"
                self.reply(200, [("Content-Type", mimetypes.guess_type(str(target))[0] or "application/octet-stream")], target.read_bytes())
            else:
                self.reply(405, [], b"Method not allowed")
        except AccessDenied as exc:
            self.reply(exc.status, [("Content-Type", "application/json")], b'{"error":"Pulse BI authorization required"}')
        except UpstreamUnavailable:
            self.reply(503, [("Content-Type", "application/json")], b'{"error":"Pulse authorization unavailable"}')
        except (OSError, ValueError, KeyError, http.client.HTTPException):
            self.reply(502, [("Content-Type", "application/json")], b'{"error":"Pilot upstream unavailable"}')

    do_GET = handle_request
    do_HEAD = handle_request
    do_POST = handle_request
    do_PUT = handle_request
    do_PATCH = handle_request
    do_DELETE = handle_request
    do_OPTIONS = handle_request


if __name__ == "__main__":
    if len(os.environ.get("PULSE_BI_GATEWAY_SECRET", "")) < 32:
        raise SystemExit("PULSE_BI_GATEWAY_SECRET must contain at least 32 characters")
    logging.basicConfig(level=logging.INFO)
    data_mode()
    ThreadingHTTPServer((os.environ.get("PULSE_BI_GATEWAY_HOST", "127.0.0.1"), int(os.environ.get("PULSE_BI_GATEWAY_PORT", "8096"))), Gateway).serve_forever()
