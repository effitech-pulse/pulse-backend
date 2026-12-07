# Эксплуатация UA: grants, удаление и восстановление

Срез source 06.11.2026. Runbook описывает текущий CLI-контракт; штатный запуск
с реальным защищённым профилем, Linux ACL packaging и финальная runtime-приёмка
ещё не подтверждены. Команды ниже — шаблоны для подготовленного deployment,
а не выполненные операции. Gates остаются default-off.
Назначение и права — [UA](ua.md), сбор — [UA collection](ua-collection.md),
пороговые отчёты и сообщения — [UA product](ua-product.md).

## Доверие оператору

`ua-admin` и `ua-maintenance` используют только command-only профиль:
`UA_OPERATOR_PROFILE_PATH`, по умолчанию `/etc/pulse/ua-operator.json`.
Fallback к `DATABASE_URL` отсутствует. DSN, mapped audit account и ожидаемая
DB-роль не задаются флагами команды. HTTP и обычный app admin не создают
operator context; production-флагов `--operator-account-id`, `--test-profile`
или выбора trusted UID нет.

Профиль — абсолютный путь к regular file с mode ровно `0600`, owner UID0,
без symlink. Все ancestors до `/` и путь к родительскому каталогу ledger
проверяются: UID0, каталоги, без symlink и group/other write. Профиль читается
с `O_NOFOLLOW`; JSON до 16 KiB, неизвестные/повторные поля запрещены.
Владение файлом текущим CLI-пользователем само по себе доверия не даёт.

ACL проверяется для каждого такого пути фиксированным инструментом:

| ОС | Проверка |
| --- | --- |
| Linux | `/usr/bin/getfacl -cp -- PATH`; допускаются только базовые `user::`, `group::`, `other::`. Named/default/mask ACL отклоняются. |
| macOS | `/bin/ls -lde PATH`; дополнительная ACL-строка отклоняется. |

Окружение inspector фиксировано (`LC_ALL=C`, `LANG=C`, `PATH=/usr/bin:/bin`),
timeout 2 s, stdout не более 16 KiB. Отсутствие инструмента, ошибка, превышение
бюджета или неподдержанная ОС закрывают operator entrypoint.

Поля профиля перечислены ниже; значения в угловых скобках заменяет владелец
deployment через свой защищённый provisioning. Это не готовые credentials.

```json
{
  "database_url": "<maintenance DSN>",
  "database": "<exact database>",
  "schema": "<exact schema>",
  "role": "<maintenance session role>",
  "app_role": "<ordinary application role>",
  "operator_account_id": "<positive mapped account ID>",
  "ledger_path": "/var/lib/pulse-ua/deletions.jsonl",
  "app_scope": "cohort",
  "cohort_version": "<configured cohort version>",
  "policy_version": "<approved policy version>"
}
```

Для `research` требуется `cohort_version: ""`; для `cohort` — непустая версия.
Значения app/cohort команд grants должны совпасть с профилем.
Операторская проверка подключения требует одновременно:

- точные `current_database()`/`current_schema()` и запись миграции schema28;
- `session_user=current_user=role`, без подмены через `SET ROLE`;
- отдельную от app роль с `EXECUTE` на private `ua_maintenance_authority()`;
  функция закрыта от PUBLIC; app role существует, не superuser, не имеет
  этого EXECUTE и не является member maintenance role;
- фиксированный account профиля: активен, не erased и имеет текущее effective
  `access.manage_global`.

DB-права maintenance и личное полномочие account обязательны вместе.
Они заново проверяются в execution transaction перед replay/mutation.
Caller-set GUC не заменяет SQL authority. Миграция не выдаёт DB grants,
UA permissions, employee grants или enrollment.

## Подготовка deployment и независимого ledger

`make build` собирает `bin/ua-admin` и `bin/ua-maintenance`. Схема применяется
явно штатной процедурой [миграций](operations.md); operator connection проверяет
schema28. Scoped migration/restore проверки выполнены; полный module/runtime gate остаётся отдельным этапом.
Профиль и maintenance credentials не монтируются в API/worker.

Ledger хранится независимо от application DB и её backup set. Нужны устойчивый
носитель с работающими `flock`/`fsync`, защищённые от замены каталоги и отдельная
процедура сохранности ledger. Файл regular, mode `0600`, no-follow; адаптер
закрепляет inode и проверенный префикс. Отдельная проверка UID владельца самого
ledger leaf в адаптере отсутствует; UID0 требуется для защищённых путей профиля
и ledger parent. Не расширяйте mode/ACL ради обхода проверки.

Для нового deployment и только отсутствующего ledger:

```sh
export UA_OPERATOR_PROFILE_PATH=/etc/pulse/ua-operator.json
./bin/ua-admin ledger-create
```

`ledger-create` использует `O_EXCL`, fsync файла и каталога, возвращает
`{"created":true}`. Существующий файл не перезаписывается. Ошибка создания
не разрешает удалить файл и начать заново: сначала разбирается сохранённое
состояние. При restore существующий независимый ledger сохраняется.

Формат — canonical JSONL с sequence, previous digest и SHA256 цепочкой;
запись содержит только subject ID, request UUID и время удаления, без контента.
Полная неотвеченная запись может быть принята после reopen/validation/fsync;
частичная запись, повреждение цепочки, замена inode или откат наблюдённого
префикса закрывают работу. Автоматических truncate/repair нет.

API/worker получают только `UA_LEDGER_PATH` через readonly deployment mount;
runtime открывает ledger read-only и сравнивает точные sequence/digest с
checkpoint БД. `TryCurrent` не ждёт mutex/flock: busy также закрывает UA.
Missing/stale/damaged ledger или неприменённый префикс дают UA unavailable/503.
При включённых gates startup validation API отклоняет такой ledger; при всех gates
off основное приложение может стартовать, но UA остаётся недоступной.
Ошибка optional capture сохраняет основную бизнес-операцию и отмечает gap.

Фактические UID/namespace, чтение mode0600, readonly mount, fsync и lock semantics
API/worker должны быть проверены в целевом deployment. Это не подтверждено
внутренним тестом с временным fixture trust.

## Общие правила выполнения и ответов

Перед mutation сохраните в защищённом журнале обслуживания полный набор
аргументов и выделенный один раз lowercase UUIDv4. IDs/revisions/generation —
canonical decimal без ведущих нулей. `generation` — текущее
`ua_activation.generation`, а не revision employee grant; `policy` точно
совпадает с профилем и persisted policy. Для следующей отдельной операции
используется новый UUID. Секретный DSN не передаётся в argv или логи.

`ua-admin` имеет общий deadline 30 s; `ua-maintenance` — 1 h.
Основные mutation/batch paths ограничены context 5 s; DB statements — 3 s,
ожидание DB locks — 1 s.
Каждая команда пишет JSON в stdout только после своего успешного результата;
ошибка — exit1 и фиксированное `UA operator command failed` либо
`UA maintenance failed` в stderr, без DSN/private payload.
Потеря ответа или ошибка после нескольких commits не доказывает rollback
всей процедуры.

После неизвестного ответа повторите **тот же UUID и неизменные аргументы**.
Не заменяйте generation, policy или payload внутри прежнего request.
Текущая authority проверяется прежде replay; отзыв полномочий может закрыть retry.
Сохранённый receipt возвращается до stale-generation проверки; изменённое
содержимое с прежним UUID конфликтует. Receipt — исторический результат команды,
а не текущий live статус всей процедуры.

## Employee grants

Role permissions назначаются отдельно существующим Access preview/apply.
Затем для каждого manager permission нужен точный employee grant.
CLI поддерживает только `ua.work.employee.read`, `ua.tasks.employee.manage`
и `ua.usage.employee.read`; grants не открывают private source ACL.
Tasks manage дополнительно требует work read; personal usage независима.

Пример для профиля `research`, org scope `organization`:

```sh
./bin/ua-admin grant-preview \
  --request-id "$UA_GRANT_REQUEST_ID" \
  --viewer-id "$UA_VIEWER_ID" --subject-id "$UA_SUBJECT_ID" \
  --permission ua.work.employee.read --app-scope research \
  --org-kind organization --expected-revision "$UA_GRANT_REVISION"

./bin/ua-admin grant-apply \
  --request-id "$UA_GRANT_REQUEST_ID" \
  --viewer-id "$UA_VIEWER_ID" --subject-id "$UA_SUBJECT_ID" \
  --permission ua.work.employee.read --app-scope research \
  --org-kind organization --expected-revision "$UA_GRANT_REVISION" \
  --digest "$UA_GRANT_DIGEST"
```

`UA_GRANT_REVISION=0` только для отсутствующего grant. Preview возвращает
`Preview.Digest`/`Preview.Revision`; apply принимает его digest с теми же
аргументами и возвращает `Receipt`. Для cohort добавляется `--cohort-version`;
`ngdu` требует `--ngdu-id`, `department` — также `--department-id`.
Чтобы отозвать grant, новый preview/apply выполняется с `--revoke` в обеих
командах и текущей revision. Повтор уже применённого request возвращает прежний
receipt при действующей authority. Apply сохраняет audit и обновляет epoch/
сеансы viewer. Grant не включает gates и не назначает source permissions.

## Subject erasure

```sh
./bin/ua-admin erase-subject \
  --request-id "$UA_ERASE_REQUEST_ID" --subject-id "$UA_SUBJECT_ID" \
  --policy "$UA_POLICY_VERSION" --generation "$UA_EXPECTED_GENERATION"
```

Оператор не стирает себя этой командой. Первый commit немедленно ставит
tombstone/pending exclusion, завершает enrollment, отзывает связанные grants,
обновляет epoch/generation и coverage. UUID резервируется с `receipt=NULL`:
это ещё не успешное подтверждение удаления. Затем independent ledger append
с fsync подтверждает durability; checkpoint догоняет валидный префикс.

Если append/fsync или последующий DB этап упал, успешной erasure-квитанции нет,
но уже сохранённое exclusion остаётся. Повторяется исходный request; новый
UUID не заменяет pending работу. Сбой БД после append восстанавливается replay
независимого ledger. Tombstone проверяется до source replay и переживает TTL;
повторное использование erased numeric account ID запрещено.

Успешный `UAEraseReceipt` содержит `RequestID`, `Generation`, `Watermark`
(`Sequence`, `Digest`) и `Complete`. Текущая команда подтверждает durable
pending cleanup; `Complete=false` не означает ошибку append. Повтор receipt
не превращается в live проверку завершения. Физическую работу продолжает sweep;
её окончание проверяется по saved progress/`ua_erasure_work.completed_at`,
а не по отсутствию видимых данных или одному erasure receipt.

## Retention и физическая очистка

Read-time cutoff скрывает истёкшие данные до sweep. Планирование sweep — явная
обязанность оператора; CLI не устанавливает scheduler.

| Данные | Граница |
| --- | --- |
| Usage/outcomes/eligibility и UA projections | 90 полных UTC-дней и текущий день, не более 91 суток. |
| Feedback и close receipts | 180 дней; контакт стирается немедленно при close. |
| Task/history/commands/links | 365 дней после последнего terminal; reopen снимает terminal expiry. |
| Subject erasure | Policy требует завершить физическую очистку до 30 дней; срок требует operator monitoring и runtime-подтверждения. |

```sh
./bin/ua-maintenance sweep --dry-run
./bin/ua-maintenance sweep --batch-size 1000 --max-batches 1000
```

`--batch-size`: 1–1000; `--max-batches`: 1–10000, default1000.
Каждый batch — отдельная bounded transaction с advisory singleton lock;
concurrent sweep получает `maintenance_busy`. Уже committed batches сохраняются
при последующей ошибке. Повтор sweep безопасно продолжает по текущим predicates.
Production-флага `--now` нет: используется серверное UTC-время.

Dry-run возвращает только `remaining`, без контента и удаления. Sweep возвращает
`Changed` (сумма изменённых строк), `More` (нужна следующая итерация) и
`PendingLedger` (последнее число pending работ без durable ledger acknowledgment).
`More=false` само по себе не подтверждает отсутствие таких pending работ:
при `PendingLedger>0` сначала восстанавливается исходный erasure request/ledger.
При исчерпании max-batches с `More=true` нужен следующий явный запуск.

Очистка охватывает intents/delivery fences/quotas, outcomes/outbox, historical
eligibility, source facts, feedback/close, notice/grants/enrollment и UA tasks.
Outcome/outbox удаляются также по `source_actor_id`, даже без subject attribution.
Личные task payload удаляются; связанный managed task/history очищается до
безопасного skeleton, без свободного текста и erased participant IDs.

В шести источниках (`manual_check`, `review_event`, `well_event`,
`equipment_passport_receipt`, `file_job`, `ua_task_command`) очищается только
UA-origin metadata по original AcceptedAt, erased origin subject/source actor
или malformed origin. Исходные domain rows и WorkRecord history этим не удаляются.
Для immutable passport receipt разрешено только `ua_origin=NULL` при неизменных
остальных колонках. Private maintenance authority также разрешает узкую очистку
`ua_task_event`; это не разрешение переписывать общую WO27 историю.

## Restore: prepare → reconcile → verify → open

Восстанавливайте БД в изолированное подготовленное окружение. Независимый ledger
не откатывается вместе с backup БД. Даже восстановленное `restore_ready=true`
не проходит runtime guard при старом sequence/digest.
До первого шага сохраните точный актуальный **независимо валидированный** tip
ledger (`Sequence`, `Digest`). Watermark старого backup не является этим input.
В текущем `ua-admin` нет `ledger-current`/status команды: получение валидированного
tip и текущей generation входит в отдельную deployment-процедуру, которую нужно
подтвердить до штатной эксплуатации. Для пустого ledger sequence0, digest пустой;
для непустого digest — 64 lowercase hex.

1. Prepare закрывает `restore_ready` и все шесть gates, увеличивает generation.
   Его `RequestID` становится `RestoreID`. Сохраните новый `Generation` ответа.

```sh
./bin/ua-admin restore-prepare \
  --request-id "$UA_PREPARE_REQUEST_ID" \
  --policy "$UA_POLICY_VERSION" --generation "$UA_EXPECTED_GENERATION"
```

2. Reconcile использует `RestoreID` и generation ответа prepare, актуальный tip.
   Он проверяет ledger после закрытия короткой authority-транзакции, сохраняет уже
   известный БД sequence/digest как обязательный префикс и отказывает при его
   откате или несовместимости. Затем применяет deletion entries, выполняет **один**
   cleanup batch до 1000 строк и сохраняет progress `Remaining`/`Applied`
   одной транзакцией с immutable request receipt. Ошибка записи receipt откатывает
   этот cleanup batch; concurrent exact UUID получает тот же progress.

```sh
./bin/ua-admin restore-reconcile \
  --request-id "$UA_RECONCILE_REQUEST_ID" --restore-id "$UA_RESTORE_ID" \
  --policy "$UA_POLICY_VERSION" --generation "$UA_RESTORE_GENERATION" \
  --ledger-sequence "$UA_LEDGER_SEQUENCE" --ledger-digest "$UA_LEDGER_DIGEST"
```

При неизвестном ответе повторите этот же UUID и аргументы. Exact replay возвращает
сохранённый progress и **не выполняет следующий batch**. Только получив receipt
с `Remaining>0`, выделите и сохраните **новый UUID** для следующего batch;
прочие input остаются теми же при неизменном tip. Не запускайте автоматический
цикл, который после timeout без проверки создаёт новый request.
При `Remaining=0` дальнейшие незарезервированные UUID возвращают первое terminal
progress для того же tip, без добавления alias receipts. После open новые
reconcile requests не открывают новый restore автоматически.

3. После подтверждённого `Remaining=0` выполните verify с отдельным UUID.

```sh
./bin/ua-admin verify \
  --request-id "$UA_VERIFY_REQUEST_ID" --restore-id "$UA_RESTORE_ID" \
  --policy "$UA_POLICY_VERSION" --generation "$UA_RESTORE_GENERATION" \
  --ledger-sequence "$UA_LEDGER_SEQUENCE" --ledger-digest "$UA_LEDGER_DIGEST"
```

Verify требует нулевого remaining, сохраняет proof и возвращает `Digest`.
Proof связан с restore/policy/generation/ledger; caller не передаёт counts0
или собственный признак успеха. При росте ledger нужен новый подтверждённый tip,
новый reconcile request и свежий verify; старый proof не открывает UA.

4. Передайте `Digest` ответа verify с отдельным UUID в open.

```sh
./bin/ua-admin restore-open \
  --request-id "$UA_OPEN_REQUEST_ID" --restore-id "$UA_RESTORE_ID" \
  --policy "$UA_POLICY_VERSION" --generation "$UA_RESTORE_GENERATION" \
  --ledger-sequence "$UA_LEDGER_SEQUENCE" --ledger-digest "$UA_LEDGER_DIGEST" \
  --verify-digest "$UA_VERIFY_DIGEST"
```

Verify/open удерживают тот же OS flock на точном durable tip через bounded DB
commit. Open повторно проверяет proof и remaining, ставит только
`restore_ready=true`, увеличивает generation и возвращает `Ready=true`.
**Все feature gates остаются выключены.** Runtime продолжает проверять ledger
на каждом соответствующем UA пути; open не даёт вечной гарантии freshness.

## Что требуется до включения пилота

Нужны явные утверждённые policy/notice, отдельные role permissions и employee
grants, server cohort/enrollment, защищённые DB/FS profiles и runtime mounts,
подтверждённый restore flow и операторское расписание/контроль cleanup.
CLI этого runbook не содержит команды включения gates или enrollment.

Внутренний fixture test с injected trust root/UID проверяет изолированный seam,
а не положительный штатный запуск UID0-профиля. В проверенных локальных cached
`postgres:16` и `postgres:16-alpine` отсутствует `/usr/bin/getfacl`.
Linux operator image требует явного включения ACL tool по этому пути и проверки
реального normal CLI с защищёнными ancestors; эти packaging/provisioning proofs
остаются pending. Нельзя считать наличие PostgreSQL image готовым operator image.

Полные module/load/runtime/browser gates, фактическое выполнение 30-day erasure,
учёт и expiry backup≤35 дней, положительная production CLI-проверка и промышленная
приёмка здесь не заявлены. Backup inventory/expiry — отдельное доказательство
владельца deployment; код не меняет чужие backup services и не обеспечивает срок
35 дней автоматически. Не включайте collection до завершения назначенных gates.
Точный HTTP-контракт остаётся в [OpenAPI](../api/openapi.json),
границы компонентов — в [редактируемой схеме](ua.drawio).

## Schema29: membership заданий

Явная additive миграция29 создаёт `ua_task_well`, переносит nullable legacy well_id
в0/1 связей и сохраняет task/history/command fingerprints/receipts и gates.
Nonpositive legacy ID прерывает preflight и всю migration transaction. Relation
становится источником истины; `ua_task.well_id` — синхронная singleton projection.
FK на task использует RESTRICT. TTL365/personal erasure удаляют children явно,
каждая связь расходует общий batch budget; managed erasure сохраняет текущий состав
и очищает IDs/номера исторических snapshots. Исходные well/business facts не удаляются.

После миграции оператор проверяет DML права существующих app/maintenance ролей на
новую таблицу: старый GRANT ON ALL TABLES без DEFAULT PRIVILEGES не покрывает её.
Grant выполняется отдельно, только для `ua_task_well` и точных существующих ролей;
миграция не выдаёт новые роли, product permissions, grants или activation.

Не смешивать writers28/29. Основное восстановление — совместимый schema29 binary.
Аварийный core-only fallback: остановить новые writers/UA maintenance, trusted
operator закрывает все шесть DB gates(tasks,self_history,collection,manager_usage,
product,feedback), запускает старый backend с пустыми UA_POLICY_PATH/UA_LEDGER_PATH.
Это выключает старую UA maintenance; независимый ledger сохраняется на диске.
Старый migrate на29 не запускают. До rollout проверить fallback на disposable29:
health/core authorized read доступны, UA read/write закрыты, membership/history/
receipts/ledger неизменны. Возврат UA только через29-compatible binary с прежними
ledger/config/reconcile fences и явным operator enable. Автоматических down/drop/
truncate или восстановления pre29 backup с потерей новых записей нет.

Между bounded пакетами очистки устаревшая singleton projection может временно
расходиться с оставшейся relation только у уже недоступных заданий. Schema29
проверяет её согласованность для retained задач; исключены лишь terminal_at
строго раньше DB now()-365d и personal задачи с creator/assignee erasure tombstone.
Actor ACL, gates, managed erasure и restore/work markers исключением не являются.
Структура, положительные IDs, FK/keys/checks проверяются для всех строк.
