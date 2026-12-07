"""Конфигурация изолированных synthetic/PREP full-UI пилотов Superset 6.1."""
from __future__ import annotations

import copy
import os
import json
from pathlib import Path

from flask_appbuilder.security.manager import AUTH_REMOTE_USER
from superset.config import THEME_DEFAULT as UPSTREAM_THEME
from superset.config import TALISMAN_CONFIG as UPSTREAM_TALISMAN

from pulse_security import PulseSecurityManager, configure_app
from sql_policy import validate_sql
from gateway import data_mode

SECRET_KEY = os.environ["SUPERSET_SECRET_KEY"]
SQLALCHEMY_DATABASE_URI = os.environ["SUPERSET_DATABASE_URI"]
AUTH_TYPE = AUTH_REMOTE_USER
AUTH_USER_REGISTRATION = False
CUSTOM_SECURITY_MANAGER = PulseSecurityManager
FLASK_APP_MUTATOR = configure_app
SQL_QUERY_MUTATOR = validate_sql
ENABLE_PROXY_FIX = True
PROXY_FIX_CONFIG = {"x_for": 0, "x_proto": 1, "x_host": 1, "x_port": 0, "x_prefix": 0}
SESSION_COOKIE_NAME = "pulse_dev_bi_session" if data_mode() in {"dev_test","stand_test"} else "pulse_ana03_bi_session" if data_mode() == "prep_test" else "pulse_bi_session"
SESSION_COOKIE_PATH = "/bi"
SESSION_COOKIE_HTTPONLY = True
SESSION_COOKIE_SAMESITE = "Strict"
SESSION_COOKIE_SECURE = False  # loopback HTTP only
WTF_CSRF_ENABLED = True
PREVENT_UNSAFE_DB_CONNECTIONS = False  # explicitly isolated synthetic PostgreSQL
APP_NAME = "Пульс · Аналитика"
APP_ICON = "/pulse-assets/pulse-mark.svg"
APP_ICON_TARGET_PATH = "/bi/dashboard/list/"
LANGUAGES = {"ru": {"flag": "ru", "name": "Русский"}}
BABEL_DEFAULT_LOCALE = "ru"
FEATURE_FLAGS = {
    "ENABLE_TEMPLATE_PROCESSING": False,
    "ALLOW_ADHOC_SUBQUERY": False,
    "GLOBAL_ASYNC_QUERIES": False,
    "EMBEDDED_SUPERSET": False,
    "DISABLE_EMBEDDED_SUPERSET_LOGOUT": True,
    "DASHBOARD_RBAC": False,
    "ALERT_REPORTS": False,
}
CACHE_CONFIG = {"CACHE_TYPE": "NullCache"}
DATA_CACHE_CONFIG = {"CACHE_TYPE": "NullCache"}
# Native Explore/filter navigation requires ephemeral form state. This cache
# never stores query results/authorization; native keys remain user-scoped.
FILTER_STATE_CACHE_CONFIG = {"CACHE_TYPE": "SimpleCache", "CACHE_DEFAULT_TIMEOUT": 300}
EXPLORE_FORM_DATA_CACHE_CONFIG = {"CACHE_TYPE": "SimpleCache", "CACHE_DEFAULT_TIMEOUT": 300}
SUPERSET_WEBSERVER_TIMEOUT = 60
SQLLAB_TIMEOUT = 45
ROW_LIMIT = 10000
ENABLE_UI_THEME_ADMINISTRATION = False
THEME_DEFAULT = copy.deepcopy(UPSTREAM_THEME)
THEME_DEFAULT["token"].update({
    "brandAppName": APP_NAME, "brandLogoAlt": "Пульс", "brandLogoUrl": APP_ICON,
    "brandLogoHref": "/dashboard/list/", "brandLogoHeight": "24px",
    "colorPrimary": "#2f6fed", "colorLink": "#2f6fed", "borderRadius": 4,
    "fontFamily": "Roboto, sans-serif", "fontUrls": [],
})
THEME_DARK = copy.deepcopy(THEME_DEFAULT)
THEME_DARK["algorithm"] = "dark"
# Designer tokens extend the full pinned upstream theme, retaining required brand
# and typography defaults (partial theme dictionaries break native 6.1 controls).
_themes = json.loads((Path(__file__).parent / "themes.json").read_text())
for _name, _theme in [("THEME_DEFAULT", THEME_DEFAULT), ("THEME_DARK", THEME_DARK)]:
    _overrides = _themes[_name]
    _theme["algorithm"] = _overrides["algorithm"]
    _theme["token"].update(_overrides["token"])
    _theme["token"]["fontUrls"] = []
    _theme["components"] = _overrides.get("components", {})
TALISMAN_CONFIG = copy.deepcopy(UPSTREAM_TALISMAN)
TALISMAN_CONFIG["force_https"] = False
TALISMAN_CONFIG["frame_options"] = "SAMEORIGIN"
TALISMAN_CONFIG["content_security_policy"]["frame-ancestors"] = ["'self'"]

# Install before the first PREP authoring session. Synthetic default is preserved.
EXTRA_CATEGORICAL_COLOR_SCHEMES = [{'id': 'pulse_v1', 'label': 'Пульс', 'description': 'Палитра Pulse для новых диаграмм; подписи и легенда обязательны. Цвет ряда не обозначает риск.', 'isDefault': data_mode() in {'prep_test', 'dev_test','stand_test'}, 'colors': ['#2f6fed', '#986714', '#287c55', '#287f8e', '#8f5f8a', '#a15b32', '#a34d6b', '#657487']}]
