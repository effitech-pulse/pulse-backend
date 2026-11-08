"""Request-bound Pulse identity и RLS, без второго пользовательского входа."""
from __future__ import annotations

import os
from pathlib import Path
from typing import Any

from flask import Flask, abort, g, request, send_from_directory, session
from flask_login import login_user, logout_user
from sqlalchemy.exc import IntegrityError
from superset import db
from superset.security import SupersetSecurityManager

from gateway import AccessDenied, verify_identity, data_mode
from policy import ScopeFilter, scope_filter
from session_binding import bind_authority

CURATED = ({"stand_v1_"+key for key in __import__("stand_dataset_config").DATASETS} | {"wells_registry","telemetry_hourly","incidents_journal"}) if data_mode()=="stand_test" else {"wells_registry", "telemetry_hourly", "incidents_journal"} if data_mode() in {"prep_test", "dev_test"} else {"telemetry_hourly", "incidents_aggregate"}


class PulseSecurityManager(SupersetSecurityManager):
    """Применяет текущий список Pulse well IDs во всех native SQLA запросах."""

    def can_access_datasource(self, datasource: Any, user: Any = None) -> bool:
        if data_mode()=="stand_test":
            from stand_policy import allowed_dataset
            if getattr(datasource,"schema",None)!="curated" or not allowed_dataset(getattr(datasource,"table_name",""),getattr(datasource,"sql",None),getattr(g,"pulse_identity",{})):
                return False
        return super().can_access_datasource(datasource,user=user)

    def get_rls_filters(self, table: Any) -> list[ScopeFilter]:
        if (getattr(table, "schema", None) != "curated"
                or getattr(table, "table_name", None) not in CURATED):
            return [ScopeFilter(-1, "pulse-deny", "1=0")]
        identity = getattr(g, "pulse_identity", None)
        if identity is None:
            return [ScopeFilter(-1, "pulse-deny", "1=0")]
        if data_mode()=="stand_test":
            from stand_policy import allowed_dataset
            if not allowed_dataset(table.table_name,getattr(table,"sql",None),identity):
                return [ScopeFilter(-1,"pulse-source-deny","1=0")]
        if data_mode()=="stand_test":
            from stand_policy import stand_scope_filter
            return [stand_scope_filter(identity)]
        return [scope_filter(identity)]


def configure_app(app: Flask) -> None:
    """Вставляет gate раньше native auth/CSRF hooks и отдаёт локальные assets."""
    if len(os.environ.get("PULSE_BI_GATEWAY_SECRET", "")) < 32:
        raise RuntimeError("PULSE_BI_GATEWAY_SECRET must have at least 32 characters")

    def bind_current_pulse_user() -> None:
        try:
            # AppRootMiddleware moves /bi into SCRIPT_NAME. Proof binds the exact
            # original path including query, not browser-controlled forwarded data.
            path = request.script_root + request.path
            if request.query_string:
                path += "?" + request.query_string.decode("ascii")
            identity = verify_identity(request.headers.get("X-Pulse-Proof", ""),
                                       request.method, path, os.environ["PULSE_BI_GATEWAY_SECRET"])
            if data_mode() == "prep_test" and (identity.get("realm") != "ana03-prep" or not identity.get("snapshot_id") or not identity.get("catalog_hash")):
                raise AccessDenied("PREP realm required")
            if data_mode() == "dev_test" and (identity.get("realm") != "dev-stand" or not identity.get("snapshot_id") or not identity.get("catalog_hash")):
                raise AccessDenied("DEV realm required")
            if data_mode()=="stand_test" and (identity.get("realm")!="dev-stand-seed" or not identity.get("snapshot_id") or not identity.get("catalog_hash")):
                raise AccessDenied("Stand realm required")
            fingerprint = scope_filter(identity).group_key
        except (AccessDenied, UnicodeError):
            logout_user()
            session.clear()
            abort(403, description="Pulse session required")
        # Native cookies are never an authority. Rebind even when cached g.user
        # points at another Pulse account in this same browser cookie jar.
        if not bind_authority(session, fingerprint, request.method):
            logout_user()
            abort(409, description="Pulse account or scope changed; reload Analytics")
        from superset import security_manager
        manager = security_manager
        role_name = "StandCurated" if data_mode()=="stand_test" else "DevCurated" if data_mode() == "dev_test" else "PrepCurated" if data_mode() == "prep_test" else "PilotCurated"
        username = ("pulse:stand-seed:" if data_mode()=="stand_test" else "pulse:dev-stand:" if data_mode() == "dev_test" else "pulse:ana03-prep:" if data_mode() == "prep_test" else "pulse:") + str(identity["account_id"])
        roles = [manager.find_role("Gamma"), manager.find_role(role_name)]
        if any(role is None for role in roles):
            abort(503, description="Pilot bootstrap required")
        user = manager.find_user(username=username)
        if user is None:
            try:
                user = manager.add_user(username=username, first_name=str(identity.get("name") or "Технолог")[:64],
                                        last_name="Pulse", email=f"pulse-{identity['account_id']}@pilot.invalid",
                                        role=roles)
            except IntegrityError:
                db.session.rollback()
                user = manager.find_user(username=username)
        if user is None or not user.active:
            abort(403)
        # A Pulse administrator receives exactly the same curated author rights.
        if {role.name for role in user.roles} != {"Gamma", role_name}:
            user.roles = roles
            db.session.commit()
        logout_user()
        login_user(user, remember=False, fresh=True)
        g.user = user
        g.pulse_identity = identity
        # These routes are never part of the pilot authoring surface. Permission
        # checks remain native as a second boundary; SQLLab/raw registration fail
        # even when a user crafts a URL instead of following the hidden menu.
        path = request.path.lower()
        if (path.startswith(("/sqllab", "/api/v1/sqllab", "/api/v1/database", "/databaseview", "/users/", "/roles/"))
                or (path.startswith("/api/v1/dataset") and request.method not in {"GET", "HEAD"})):
            abort(403)

    app.before_request_funcs.setdefault(None, []).insert(0, bind_current_pulse_user)

    @app.after_request
    def private_response(response: Any) -> Any:
        if response.mimetype == "text/html" and not response.direct_passthrough:
            html = response.get_data(as_text=True)
            html = html.replace("</head>", '<link rel="stylesheet" href="/bi/pulse-assets/fonts.css"><link rel="stylesheet" href="/bi/pulse-assets/pulse.css"></head>', 1)
            response.set_data(html)
        response.headers["Cache-Control"] = "no-store"
        response.headers["Pragma"] = "no-cache"
        response.headers["X-Frame-Options"] = "SAMEORIGIN"
        return response

    @app.route("/pulse-assets/<path:filename>")
    def pulse_assets(filename: str) -> Any:
        assets = Path(__file__).parent / "assets"
        return send_from_directory(assets, filename)
