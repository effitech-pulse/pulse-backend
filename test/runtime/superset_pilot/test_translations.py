"""Проверяет контракт сериализации JED1.x без зависимости от Babel на host."""
from __future__ import annotations

import unittest
from types import SimpleNamespace

from compile_translations import jed_catalog


class Catalog(list):
    locale = "ru"
    num_plurals = 3
    plural_expr = "(n%10==1 && n%100!=11 ? 0 : n%10>=2 && n%10<=4 && (n%100<10 || n%100>=20) ? 1 : 2)"


class TranslationTests(unittest.TestCase):
    def test_native_jed_singular_plural_and_context(self) -> None:
        catalog = Catalog([
            SimpleNamespace(id="Save", string="Сохранить", context=None),
            SimpleNamespace(id=("chart", "charts"), string=("график", "графика", "графиков"), context=None),
            SimpleNamespace(id="Run", string="Выполнить", context="action"),
            SimpleNamespace(id="Untranslated", string="", context=None),
        ])
        result = jed_catalog(catalog)
        self.assertEqual(result["domain"], "superset")
        entries = result["locale_data"]["superset"]
        self.assertEqual(entries["Save"], ["Сохранить"])
        self.assertEqual(entries["chart"], ["график", "графика", "графиков"])
        self.assertEqual(entries["action\x04Run"], ["Выполнить"])
        self.assertNotIn("Untranslated", entries)
        self.assertEqual(entries[""]["lang"], "ru")
        self.assertIn("nplurals=3", entries[""]["plural_forms"])
