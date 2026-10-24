"""Проверяет исправление подсказки Save-as в backend MO и frontend JED."""
from __future__ import annotations

import gettext
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import compile_translations

try:
    from babel.messages.catalog import Catalog
    from babel.messages.pofile import write_po
except ImportError:
    Catalog = None


@unittest.skipIf(Catalog is None, "Babel доступен в pinned Superset image")
class CompileTranslationTests(unittest.TestCase):
    def test_save_as_notice_is_future_tense_in_mo_and_jed(self) -> None:
        catalog = Catalog(locale="ru")
        catalog.add("A new chart will be created.", "Не удалось создать диаграмму")
        catalog.add("Chart could not be created.", "Не удалось создать диаграмму")
        catalog.add("A new chart will be created.", "Контекстная подсказка", context="other")
        catalog.add(("chart", "charts"), ("диаграмма", "диаграммы", "диаграмм"))
        # main() проверяет, что собран полноценный каталог, а не пустой файл.
        for index in range(100):
            catalog.add(f"Message {index}", f"Сообщение {index}")

        with tempfile.TemporaryDirectory() as temporary:
            directory = Path(temporary)
            with (directory / "messages.po").open("wb") as source:
                write_po(source, catalog)
            # Заменяется только фиксированный путь образа; компиляция настоящая.
            with patch.object(compile_translations, "Path", return_value=directory):
                compile_translations.main()
            with (directory / "messages.mo").open("rb") as source:
                mo = gettext.GNUTranslations(source)
            jed = json.loads((directory / "messages.json").read_text(encoding="utf-8"))

        entries = jed["locale_data"]["superset"]
        self.assertEqual(mo.gettext("A new chart will be created."), "Будет создана новая диаграмма.")
        self.assertEqual(entries["A new chart will be created."], ["Будет создана новая диаграмма."])
        self.assertEqual(mo.gettext("Chart could not be created."), "Не удалось создать диаграмму")
        self.assertEqual(entries["Chart could not be created."], ["Не удалось создать диаграмму"])
        self.assertEqual(mo.pgettext("other", "A new chart will be created."), "Контекстная подсказка")
        self.assertEqual(entries["other\x04A new chart will be created."], ["Контекстная подсказка"])
        self.assertEqual([mo.ngettext("chart", "charts", n) for n in (1, 2, 5)],
                         ["диаграмма", "диаграммы", "диаграмм"])
        self.assertEqual(entries["chart"], ["диаграмма", "диаграммы", "диаграмм"])
        self.assertEqual(mo.gettext("Message 0"), "Сообщение 0")
        self.assertEqual(entries["Message 0"], ["Сообщение 0"])
        self.assertEqual(entries[""]["lang"], "ru")
        self.assertIn("nplurals=3", entries[""]["plural_forms"])
