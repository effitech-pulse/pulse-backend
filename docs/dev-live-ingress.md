# Живой synthetic upstream

Явная schema25 создаёт `dev_ingress` только в dedicated `dev_stand`.
Обычные application/test schemas получают только migration marker. Подготовка
выполняется после backup и явной миграции, один раз:

```sh
DEV_DATABASE_URL='<private owner DSN>' bin/devseed --apply --phase live \
  --schema dev_stand --target-id '<exact UUID>' --reader-role '<RO role>' \
  --live-writer-role '<writer role>' --live-recipe-hash '<64 lowercase hex>'
```

`live` не читает/создаёт passwords и не выполняет seed/domain recipe.
Существующий ready `dev100-v1` target, immutable cohort hash и100 exact
Pulse2001…2100/external−910000…−910099 проверяются до публикации.
Несовпадение target/recipe/схемы/прав ролей откатывает всю транзакцию.

Для исходно пустого Connector можно явно добавить к той же команде
`--live-source-id '<exact source ID>' --live-source-profile-version '<expected version>'`.
Сначала сохранить полный профиль13 canonical каналов и остановить источник через
поддерживаемый API. Подготовка проверяет json_pull endpoint
`http://data:8092/v1/stream`, unitek identity и точный points/well_id/timestamp
mapping; требует paused, отсутствия writer lease/job hold, принятых логов и
source-owned measurements. Только при null last_measured устанавливает его
равным seed cutoff, чтобы первый обычный Connector poll начинался с границы
seed. Конфигурация, версия, история, error и last_received сохраняются.
Инициализация, один audit и receipt фиксируются атомарно с публикацией views.
Существующий checkpoint никогда не переписывается; повторная команда безопасна.
Восстановление вручную очищенного checkpoint после receipt запрещено.
После подготовки источник запускается через API; измерения по-прежнему пишет
исключительно CommitTelemetry.

`live_state` привязывает target/cohort/recipe/seed cutoff и committed watermark.
Публикация повторяется только с той же binding. `live_binding` повторно проверяет
immutable cohort и текущие exact external mappings при каждом чтении.
`live_measurement` хранит wide JSON values/quality по PK target/well/timestamp;
FK фиксирует recipe, trigger ограничивает будущее и период записи.
`backfill_from` задаётся только владельцем при отдельно принятой операции;
writer не может включить backfill или поменять identity.

| Роль | Разрешено | Запрещено |
| --- | --- | --- |
| Data HTTP RO | SELECT registry/telemetry/identity | app tables, upstream DML, запись через views |
| Producer writer | SELECT live_binding/state/measurement; INSERT/DELETE live_measurement; UPDATE committed_until/last_tick_at/status/error_code/skipped_until | auth/app tables, изменение identity/backfill, UPDATE measurements, TRUNCATE, schema CREATE |

Роли не owner app schema, superuser, bypassrls и не состоят в других ролях.
Row policies writer привязаны к exact target и recipe; session variables не
задают authority. Reader получает default_transaction_read_only=on.
Пароли задаются private provisioning, не этим CLI и не документацией.

`dev_dataset.telemetry` объединяет frozen seed до cutoff с upstream до
committed_until. Seed выигрывает collision; operational Connector copies
не читаются обратно. Identity сохраняет прежние5 полей и добавляет
available_until/live_origin/recipe_hash/live_status. Data reader читает identity
и rows в одной RO transaction. Producer фиксирует rows и watermark одной
транзакцией под target advisory lock; rollback не публикует новое время.

Полный путь остаётся producer → upstream → RO Data HTTP → Connector →
CommitTelemetry → operational. Интервал/лимиты/retention и генерация физики
принадлежат Data; upstream role не может писать operational telemetry.
Operational retention выключен до отдельного точного ownership ledger.

Для source rollback остановить собственный producer; прежние seed values,
manifest и app telemetry не менялись. Старый binary может читать существующие
таблицы; queued попытки сначала terminalize новым guarded reconciler. Старый
migration binary schema25 не принимает, поэтому миграции назад им не запускать.
Frozen view publication выполняется отдельно при остановленном live producer;
команда `live` автоматически в frozen режим не переходит.

Frozen публикация совместима с аддитивными полями identity: available_until=as_of,
live_origin/recipe_hash=null, live_status=frozen. После остановки producer её
можно явно вызвать прежним `--phase verify`. Повторный live phase с исходной
recipe возвращает прежний watermark, не пересоздавая upstream rows.
