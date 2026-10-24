"""Собирает pinned PO Superset в MO и frontend JED1.x без сетевой зависимости."""
from __future__ import annotations

import json
import logging
from pathlib import Path
from typing import Any


def jed_catalog(catalog: Any) -> dict[str, Any]:
    """Сериализует Babel catalog в тот же JED1.x domain, что upstream po2json."""
    entries: dict[str, Any] = {"": {"domain": "superset", "lang": str(catalog.locale),
                                   "plural_forms": f"nplurals={catalog.num_plurals}; plural={catalog.plural_expr};"}}
    for message in catalog:
        if not message.id or not message.string:
            continue
        singular = message.id[0] if isinstance(message.id, tuple) else message.id
        key = f"{message.context}\x04{singular}" if message.context else singular
        entries[key] = list(message.string) if isinstance(message.string, tuple) else [message.string]
    return {"domain": "superset", "locale_data": {"superset": entries}}


def main() -> None:
    """Использует исходный русский PO установленной версии образа."""
    from babel.messages.mofile import write_mo
    from babel.messages.pofile import read_po
    directory = Path("/app/superset/translations/ru/LC_MESSAGES")
    with (directory / "messages.po").open("rb") as source:
        catalog = read_po(source, locale="ru")
    # Superset 6.1.0 ru ошибочно переводит будущую подсказку Save-as как сбой.
    notice = catalog.get("A new chart will be created.")
    if notice is not None:
        notice.string = "Будет создана новая диаграмма."
    with (directory / "messages.mo").open("wb") as output:
        write_mo(output, catalog, use_fuzzy=True)
    payload = jed_catalog(catalog)
    (directory / "messages.json").write_text(json.dumps(payload, ensure_ascii=False), encoding="utf-8")
    count = len(payload["locale_data"]["superset"]) - 1
    if count < 100:
        raise RuntimeError("Russian pinned catalog is unexpectedly empty")
    logging.info("Compiled Russian Superset catalog: %s messages", count)


if __name__ == "__main__":
    logging.basicConfig(level=logging.INFO)
    main()
