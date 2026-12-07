# Синтетический dev100

`bin/devseed` создаёт отдельный фиксированный набор `dev100-v1`, recipe
`dev-manual-v2`. Он предназначен для ручной проверки продукта, а не для оценки
качества модели. PREP `presentation-v1` и его daily goldens не меняются.

Нужны явно мигрированная canonical schema22 (20 works,21 workplaces,22 journal),
своя PostgreSQL БД и отдельная схема `dev_stand`. ORG-only20 и исторический demo17
автоматически не обновляются: migrator отказывает до DDL. Используйте свежую
dev-БД или совместимый backup.

Без `--apply` CLI выводит только несекретный план и не подключается к БД.
Для записи требуется `DEV_DATABASE_URL`; обычный `DATABASE_URL` CLI не использует.

```sh
bin/devseed
bin/devseed --apply --schema dev_stand --target-id UUID --credentials-out /absolute/private/credentials.json --phase scaffold
bin/devseed --apply --schema dev_stand --target-id UUID --credentials-out /absolute/private/credentials.json --phase domain
bin/devseed --apply --schema dev_stand --target-id UUID --credentials-out /absolute/private/credentials.json --phase verify --reader-role pulse_dev_reader
```

Файл credentials — JSON array из10 объектов `login/password`. Новый файл атомарно
публикуется с0600 без перезаписи; symlink отвергается. Пароли не выводятся.
Повтор готового seed возвращает no-op: ручные профили, пароль, паспорта,
прочтение и работы сохраняются. Неподходящие target/recipe отвергаются.

Scaffold/COPY атомарны. Только в pristine scaffold custom role
`dev.seed.bootstrap.work.v1` даёт sole `demo.admin` точный closure
`wells.read` и пяти `work_records.*` keys; роль/назначение/fingerprint
сохраняются в manifest/journal той же транзакцией до sessions. Это позволяет
обычному Access выдавать роль работ без изменения builtin admin.
Предметные изменения идут отдельными штатными Access,
passport/work/lifecycle transitions с долговечным journal. UUID операции
детерминирован; сохранённый штатный receipt читается до повторного commit.
Незавершённый preview не заменяется новым UUID при expiry или изменении поколения:
ошибка оставляет фазу pending для диагностики. Не запускайте reset ради retry.

Набор:100 скважин2001–2100, external−910000…−910099,2НГДУ и6ЦДНГ;
ровно10 аккаунтов:admin,2руководителя,6технологов,viewer. Manager, workplace и
well scope задаются отдельно. Дополнительная seed role явно даёт technologist/
leader `analytics.read`; встроенные роли не расширяются. Viewer не получает
BI authoring. События фиксируют фактическое время записи; даты установки/работ
передаются в payload. Синтетический генератор не вставляет fake ML/SHAP/audit.

Телеметрия:90UTCдней до2026-10-26,13измерительных каналов, hourly широкие JSON
строки с gap/null/frozen и валидными нулями остановки. Daily profile365дней
2025-10-26…2026-10-25; API сохраняет default30/querycap90 и `daily-flow-v1`.
`DAILY_FLOW_MODE=dev_synthetic`, `COHORT_VERSION=dev100-v1`, local/enforce;
`DEV_DATASET_TARGET_ID` обязателен. API отказывает до manifest ready. CLI domain
не требует API или Data. BI публикация выполняется отдельно после API/Data.
`AUDIT_RETENTION_DAYS=400` сохраняет HTTP audit; default остальных профилей7.

Verify публикует только `dev_dataset.registry`, `telemetry`, `identity` и может
дать существующей непривилегированной reader role USAGE/SELECT этих views.
Reader credential не должен иметь иных grants или членства; auth/session/journal
не входят в проекции. Data проверяет targetUUID и provenance`dev_seed_v2`.
Runtime и backup/reset описаны в [инструкции стенда](dev-stand.md).
