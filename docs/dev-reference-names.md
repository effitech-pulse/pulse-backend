# Узкая maintenance-фаза названий справочников

Публичный cohort API общих справочников сохраняет запрет изменения. Для
согласованной локальной курации существует отдельная одноразовая команда:

```sh
DEV_DATABASE_URL='<private dev owner DSN>' bin/devseed --apply \
  --phase reference-names --schema dev_stand --target-id '<exact ready UUID>' \
  --credentials-out '<existing absolute regular0600 accounts.json>'
```

Файл credentials открывается только для чтения, с запретом symlink; отсутствующий
файл не создаётся. Команда входит существующим demo.admin/account1, проверяет
текущие references.update и FULL scope. Новые полномочия не создаются.

Единственная встроенная mapping: НГДУ9101/9102 → «НГДУ <ID>»,
ЦДНГ9111/9112/9113/9121/9122/9123 → «ЦДНГ <ID>». До первой записи проверяются все8
исходных названий (ровно старое canonical «ДЕМО …» либо нужное новое значение),
ready target/fingerprint/cohort hash,100 точных Pulse/external mappings и
принадлежность НГДУ/ЦДНГ. Чужое имя или изменённая привязка останавливает фазу.

Фаза использует существующий typed UpdateReference и тот же current-authority
контроль транзакции. IDs, ссылки, credentials, grants и история не пересоздаются.
Стабильные dev_seed_operation keys `feedback27-reference-<kind>-<id>` сохраняют
receipt с фактически наблюдавшимся и итоговым именем. Audit с method=MAINT и
receipt записываются одной транзакцией; это реальная CLI-операция, не HTTP-событие.

UpdateReference и receipt имеют отдельные транзакции. При неизвестном результате
между ними следующий запуск сверяет текущее имя с закрытой mapping и подтверждает
уже достигнутый результат без повторного domain update. Готовый receipt повторно
не пишет audit; ручной drift после завершения не перезаписывается. Весь набор
сериализует maintenance lock. Команда не запускает scaffold/domain seed, не меняет
APP_SCOPE/RBAC/контейнеры и не открывает публичные маршруты.
