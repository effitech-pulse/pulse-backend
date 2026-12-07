"""Чистые правила авторизации пилота, общие для hook и unit-проверок."""
from __future__ import annotations

import hashlib
import json
from typing import Any, NamedTuple

from gateway import AccessDenied, validate_principal


class ScopeFilter(NamedTuple):
    """Поля native Superset RLS query result."""

    id: int
    group_key: str
    clause: str


def scope_filter(identity: dict[str, Any]) -> ScopeFilter:
    """Формирует RLS из положительных целых ID доверенного snapshot."""
    validate_principal({"mode": "local", "principal": identity})
    ids = identity.get("allowed_well_ids")
    if not isinstance(ids, list) or len(ids) > 5000 or any(type(i) is not int or i <= 0 for i in ids):
        raise AccessDenied("Invalid well scope")
    digest = hashlib.sha256(json.dumps(identity, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    clause = "well_id IN (" + ",".join(str(i) for i in sorted(set(ids))) + ")" if ids else "1=0"
    return ScopeFilter(-1, "pulse:" + digest, clause)
