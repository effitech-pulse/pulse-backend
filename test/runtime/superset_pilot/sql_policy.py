"""Дополнительный final SQL barrier для native chart/filter/export запросов."""
from __future__ import annotations

from typing import Any

import sqlglot
from sqlglot import exp
EXTRA_DENIED = {
    "schema_to_xml", "schema_to_xmlschema", "schema_to_xml_and_xmlschema",
    "database_to_xml_and_xmlschema", "cursor_to_xml", "cursor_to_xmlschema",
}


def validate_sql(sql: str, **kwargs: Any) -> str:
    """Отклоняет AST calls, исполняющие SQL вне outer RLS, до обращения к БД."""
    # Lazy import: Superset imports its override config while this module is loaded.
    from superset.config import DISALLOWED_SQL_FUNCTIONS
    denied = set(DISALLOWED_SQL_FUNCTIONS["postgresql"]) | EXTRA_DENIED
    try:
        statements = sqlglot.parse(sql, read="postgres")
    except sqlglot.errors.ParseError as exc:
        raise ValueError("Pilot query could not be validated") from exc
    if len(statements) != 1 or statements[0] is None:
        raise ValueError("Pilot accepts one validated query")
    for function in statements[0].find_all(exp.Func):
        name = function.name if isinstance(function, exp.Anonymous) else function.sql_name()
        if name.lower() in denied:
            raise ValueError("SQL function is not allowed in the curated pilot")
    return sql
