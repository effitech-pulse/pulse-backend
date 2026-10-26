"""Привязка native browser session к свежей Pulse authority."""
from __future__ import annotations

from collections.abc import MutableMapping
from typing import Any


def bind_authority(session: MutableMapping[str, Any], fingerprint: str, method: str) -> bool:
    """Возвращает разрешение продолжать запрос после сверки authority."""
    if session.get("_pulse_authority") == fingerprint:
        return True
    # Flask logout_user alone preserves csrf_token and other account-bound state.
    # Erase the full native session before a new account/scope can run a mutation.
    session.clear()
    session["_pulse_authority"] = fingerprint
    return method in {"GET", "HEAD", "OPTIONS"}
