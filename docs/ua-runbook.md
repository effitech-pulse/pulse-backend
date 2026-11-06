# UA: проверка готовности и включение

UA использует schema28 в существующем backend. Миграция добавляет структуру,
но не утверждает policy, не создаёт enrollment/grants и не включает gates.
Текущий source и разрешение на пилот — разные состояния.

Операторские команды, доверенный профиль, TTL/erasure и restore описаны в
[операторском протоколе](ua-operations.md). Пользовательский контракт —
[UA](ua.md), [collection](ua-collection.md) и [product/feedback](ua-product.md).

## Проверки перед включением

Владелец deployment фиксирует утверждённые purpose/notice/recipients/contact,
policy version, server cohort и разрешённые источники. Для личных функций нужны
local session и enforced RBAC. Подтверждение notice разрешает сбор, но не выдаёт
permissions или employee grants. У product один фиксированный cohort до100
субъектов во всём retained evidence, включая авторов standalone feedback.

Product предоставляет только ежедневные7/28/90 окна и закрытый каталог.
Маски одинаковы для всех current-authorised viewers; первый GET не публикует
новые числа и не расходует release budget. Сопоставление сохранённых ответов
разных дней не имеет математической гарантии differencing privacy.
Экспорт, произвольные фильтры и employee drill-down в product не допускаются.

Проверка источников должна учитывать конкретный action и собственный ACL.
Manual-check actor начинается только с установленного cutoff; исторический
actor не восстанавливается по текущему пользователю. Q1 accepted/waiting не
является final success; source job сохраняет собственный lifecycle и timeout.
Открытие exact result повторно проверяет current source permission и revision.

| Путь | Существующие точки collection/eligibility |
| --- | --- |
| Domain outcomes | SaveManualCheck, CommitReview, appendWellEvent, CommitPassport, uaSaveTaskReceipt, AcceptFileJob и terminalJob. |
| Prepared reads/exports | Только explicit route adapters и callback фактической подготовки JSON/attachment/export bytes; общий response writer сам сбор не включает. |
| Изменение effective access | ApplyAccessChange/activation, Create/UpdateAccountAccessView, EnrollEquipmentPassportPermissions, UA grant apply/revoke. |
| Изменение доступных объектов | Wells Create/Patch/Import/archive/restore, CaptureCohort, ApplyDevScaffold. |
| Историческое denominator | Before/after snapshots, boundary collector и role heartbeat; неизвестное/неполное состояние становится gap. Current role не используется для backfill. |

Standalone WorkRecord не имеет отдельного action в UA catalog; passport-derived
work не считается повторным use. Source payload/URL/SQL не являются analytics
полями. Optional capture failure сохраняет основную бизнес-операцию и ухудшает
coverage. Conservative retained gaps не «лечатся» новым heartbeat или частичным
reconcile. Полные original domain histories имеют собственное хранение;
UA cleanup удаляет UA projections и origin metadata.

## Проверки сборки и миграций

Из standalone backend checkout с доступной pinned contracts dependency:

```sh
make check
TEST_DATABASE_URL="$UA_SYNTHETIC_DATABASE_URL" make integration
make build
```

TEST_DATABASE_URL обязан указывать на отдельную synthetic БД. Тесты создают
временные схемы; это не команда обновления рабочего deployment.
Миграция выполняется явно по [штатной инструкции](operations.md).
Sparse registry должен проходить26→28,26→27→28,26→28→late27 и repeat apply.
Actual WO27 fixture проверяет настоящие tables/indexes/constraints/immutable
history. Production registry содержит опубликованную27 и UA28; late27 проверяется
изолированным test registry, сначала применяющим только28. Наличие max version28 не заменяет
проверку пропущенной27.

Для operator image сначала собрать статические Linux release binaries
`ua-admin`/`ua-maintenance` нужной архитектуры в отдельный release directory,
затем передать этот directory как build context:

```sh
docker build -f build/package/Dockerfile.ua-operator \
  -t pulse-ua-operator:release "$UA_LINUX_RELEASE_DIRECTORY"
```

Image содержит Debian `acl` и `/usr/bin/getfacl`. В нём нет profile, DSN, account,
ledger или grants. Provisioning защищённого UID0 profile и отдельного DB role
выполняет deployment owner. Для API/worker профиль не монтируется; только ledger
передаётся read-only. Mode0600 не ослабляют ради чтения: UID/namespace, parent
traversal, read/fsync/flock должны быть проверены на целевом runtime.

## Нагрузочная проверка

Большой seed и проверка нагрузочных бюджетов отложены по решению пользователя
(DEFERRED_BY_USER). Это не PASS и не доказательство capacity: завершённого
9.1m/18.2m/9.1m fixture и сравнения текущего writer с baseline нет.
Проверены bounded synthetic generator/caller и функциональные HTTP сценарии.
Следующий протокол сохранён для отдельного явно назначенного нагрузочного этапа.


Нагрузочный fixture synthetic и opt-in: обычный `make integration` его не seedит.
Нужны PG16 с4CPU/8GiB, app4CPU, pool≥8 и достаточное место на реальном backing
filesystem, включая WAL/indexes/временные данные. VM free space не гарантирует
такой же запас на thin host disk. Seed и измерения выполняют только в своей БД;
изображения/volumes других задач не удаляют ради места.

Полный профиль —9.1m retained intents,18.2m delivery aliases и9.1m independently
recorded outcome rows,100authors/all8features,91день. Actual rows, linked/unknown
coverage, relation/index/WAL bytes, CPU/RSS/pool и EXPLAIN BUFFERS фиксируются
вместе с binary/source/resource identity. Tiny profile подтверждает только
работоспособность caller/generator и не является capacity evidence.

Полный current-day quota исчерпан seed-данными. На таком fixture отдельно
измеряют reads и exact replay существующих delivery identities. Новые admissions
проверяют в следующем synthetic UTC-дне с естественным read-time expiry старого
дня; physical и logical retained counts указывают отдельно. Счётчики/limits
не обнуляют и не увеличивают. 25POST/s измеряется только как ограниченный
30s burst750POST в допустимом минутном бюджете; sustained25RPS не обещается.
Ingest batch содержит20events. 429 и per-item rejection не считаются accepted
throughput. Source headers также расходуют штатный rate budget.

Budgets сохраняются: task P95≤500ms@20RPS, accepted ingest P95≤500ms@25RPS,
90day product/self≤2s при2concurrent, context/statement/lock5s/3s/1s,
page≤100, exact links≤20. Source writer whole-change regression≤10% сравнивается
с pinned511d на одинаковом source workload/resources; finalbinary collection
off/on — отдельная цена gate, она не заменяет baseline сравнение.
Успешный primary write не доказывает capture: отдельно нужны changed source
revision/origin/outbox counters. Непройденный budget оставляет gates off.

## Восстановление и хранение evidence

Независимый deletion ledger не входит в откатываемый DB backup set.
После restore выполнять prepare→bounded reconcile→verify→explicit open по
[операторскому протоколу](ua-operations.md), с independently validated tip.
Более старый или несовместимый с known DB prefix журнал отвергается.
Ready не включает feature gates. Точный UUID после неизвестного ответа
сохраняется; новый batch получает новый UUID только после известного progress.

Срок physical erasure≤30дней требует scheduler/monitoring cleanup lateness.
Backup inventory/expiry≤35дней подтверждается владельцем хранения отдельно:
копии, сроки, доступ и результат restore rehearsal. Код не управляет внешним
backup service и не доказывает срок одним удалением live rows. Минимальные
операторские tombstones/receipts сохраняются для durability и idempotence;
свободный пользовательский payload в них не хранится.

Полные module/runtime/browser/load evidence, независимое review и решение
владельца rollout должны быть зафиксированы до включения пилота.
Ни этот runbook, ни наличие schema28 не являются таким разрешением.

## Фактическая локальная проверка runtime

В отдельном synthetic Linux-контейнере проверены обычные production binaries:
UID0 защищённый profile/ACL и distinct maintenance DB role, ledger-create и
restore prepare/reconcile/verify/open. После open все шесть feature gates
остались выключены; небезопасный profile0644 отклонён.

Обычный cmd/api под UID65532 получил только app-role DSN и read-only ledger.
Exact journal/DB tip и read/fsync прошли; запись через RO mount дала EROFS,
private RW path — EACCES. При несовпадении DB tip UA вернул503, базовый auth —200.
Отдельно проверен producer heartbeat для api/file_worker; полный Rabbit/Q1
worker lifecycle этим тестом не подтверждается. Target deployment UID/mount/
profile provisioning и backup≤35дней по-прежнему требуют собственных evidence.
