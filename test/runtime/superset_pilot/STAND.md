# Native отчёты нового фонда

Профиль `stand_test` расширяет существующий dev pipeline. `dev_test` остаётся
прежним профилем. Это операторский путь публикации; HTTP API продукта не меняется.
Сборка standalone checkout не требует внешних task-файлов.

Экспорт требует schema30 в `dev_stand`, зарегистрированные target/recipe и
immutable фонды `stand-fleet-v1`1100 / `dev100-v1`100, принятый source binding и
сохранённые daily capsules нового1000. Перед эксплуатационной публикацией оператор
выполняет принятые gates наполнения и настоящего ML; exporter результатов не создаёт.
Операторская personal session должна иметь полный scope и все source read права.

`make build` собирает `bin/standbiexport`. DSN задаётся только переменной
`STAND_BI_DATABASE_URL` из private environment; fallback на `DATABASE_URL` отсутствует.
Не передавайте DSN, пароли или session token аргументами/в логах. Session-файл —
обычный файл0600 с точными байтами token без перевода строки, не symlink.
Выходной каталог должен быть новым абсолютным путём внутри private0700.

```sh
bin/standbiexport --target "$PULSE_TARGET_UUID" \
  --recipe-sha256 "$PULSE_STAND_RECIPE_SHA256" \
  --as-of "$PULSE_STAND_EXPORT_WALL_CLOCK_UTC" \
  --retained-source "$PULSE_RETAINED_SOURCE_ID" \
  --session-file "$PULSE_OPERATOR_SESSION_FILE" \
  --output "$PULSE_STAND_BI_OUTPUT"
```

`--as-of` — свежее фактическое время экспорта после завершения сохранённых ML
проверок, **не recipe T0**. Exporter фиксирует `transaction_timestamp()` одного app
REPEATABLE READ READ ONLY как `as_of`; registered recipe T0 — отдельный
`input_window_end`. В manifest входят actual source IDs и SHA/binding, без truth,
комментариев сотрудников, usage, raw result payload или персональных полей.
BI показывает результат последней сохранённой проверки: latest manual и latest
cohort snapshot сравниваются по actual created_at. Вердикт, ID, время и provenance
всегда относятся к одной записи; для cohort ID — его snapshot_id. Это не
накопленный эксплуатационный ярус риска: alerts/tier backend не изменяются.
Результат stdout содержит только manifest path и snapshot UUID. Gzip NDJSON
записывается по строке, лимит6m строк/512MiB compressed; manifest публикуется после
успешного завершения и повторной fresh authorization.

Покрытие и часовые образцы используют закрытые UTC окна90/7 суток. Для нового
источника expected grid следует registered epoch/T0, включая :45 и первые
неполные сутки; timestamp образца хранится в `event_at`, UTC hour bucket не означает
усреднение. Gap не уменьшает denominator. У retained100 без подтверждённого
расписания denominator/счётчики покрытия NULL; реальная телеметрия сохраняется.
Очищенный `R_izol=NULL` не позволяет восстановить причину: раздельные marker/missing
доли недоступны, пока источник не сохраняет такую информацию. Нули валидны.
Дебит и эксплуатационные длительности — закрытые московские сутки90 дней.
Retained100 без сохранённого daily source получает NULL, а не сгенерированный дебит.

Перед первым stand refresh администратор собственной app-БД явно выполняет
`deployments/dev/provision-stand-bi-reader.sql`; BI-БД — прежний
`deployments/dev/provision-bi.sql`. Первая команда даёт trusted app guard reader
только SELECT на binding/registry, не права на проверки/сотрудников/UA.
BI reader остаётся отдельным readonly45s без private таблиц и XML SQL helpers.

Для существующего dev lifecycle задайте `PULSE_BI_MODE_OVERRIDE=stand_test` и
`PULSE_STAND_BI_MANIFEST=/private/<output-directory>/manifest.json` вместе с обычными
`PULSE_DEV_ENV`, `COMPOSE_PROJECT_NAME`, `PULSE_PRIVATE_DIR`, `PULSE_TARGET_UUID`.
Путь manifest соответствует mount private каталога, не host-only пути.

```sh
python3 deployments/dev/bi_refresh.py
```

Refresh останавливает только два собственных BI сервиса, загружает streaming
пакет batches≤1000, одной BI transaction переключает все новые views/pointer,
затем вызывает native bootstrap и запускает BI. Native adapter разрешает числовые
IDs по стабильным UUID, сохраняет связи Dashboard.slices/filters и independent
receipt. Ручные правки сохраняются с conflict; весь metadata apply откатывается,
публикация возвращается на previous pointer/profile. Для чистых owned objects
новая дата/период обновляются через row lock + receipt CAS. FAB role/permission rows готовятся той же ORM session через flush,
без helpers с внутренними commit. Старые объекты и
previous snapshot не удаляются. Bootstrap не выдаёт Admin/SQLLab/database grants.

При сбое rollback возвращает previous snapshot и профиль собственных BI сервисов;
при невозможности восстановления они остаются остановленными с recovery-required
receipt. Возврат на legacy views выполняется без CASCADE; внешние зависимости
требуют явного восстановления оператором.

Проверки для standalone source:

```sh
python3 -m unittest discover -s test/runtime/superset_pilot -p 'test_stand_*.py'
make check
make build
```

`test_stand_pg.py` запускается только с явно выделенной пустой fixture DB
`pulse_stand_bi_test_*` и env `PULSE_STAND_BI_TEST_OWNER_DATABASE` /
`PULSE_STAND_BI_TEST_OWNER_DSN`; рабочая БД тестовой не является. Native tests
требуют pinned Superset/sqlglot и выполняются внутри подготовленного image.
`python -m unittest test_stand_native -v` использует собственный временный config
и SQLite metadata без operator DSN: проверяет real superclass/parser, full native
apply с injected failure после grants, rollback всех objects/receipts/permissions,
rerun и manual conflict. PostgreSQL advisory/receipt row-lock syntax в этой
SQLite fixture адаптирован; concurrent PostgreSQL locks этим не проверяются.
Source/unit PASS не заменяет actual native metadata/Explore/copy/export/filter,
3 scope roles/permission revoke, KPI/SQL parity, latency и browser приёмку.
