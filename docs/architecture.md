# Архитектура backend

## Настраиваемый доступ · schema16

Access хранит union прямых и групповых ролей в PostgreSQL. Personal organization
scope пересекается с техническими funds. Data/worker transitions удерживают
`auth_user FOR SHARE` перед current union/epoch до commit; graph edits используют
graph → sorted affected users. Worker/data graph lock не берётся. Rabbit содержит
opaque reference, persisted `access_v1` authority перечитывается перед чтением,
checkpoint и атомарной публикацией. Legacy manual ML сохраняет account initiator,
source collect связывает writer authority с lease generation/token. Исторические
input/output/role snapshots не превращаются в текущие полномочия.

[RBAC runbook и DTO/compatibility](rbac.md), [редактируемый C4 component view](rbac.drawio)
содержат отдельные Current schema15 и Proposed schema16 страницы. Новых containers
нет. Schema16 source/test readiness и activation runtime разделены; compat default,
enforce требует explicit drained maintenance activation и повторный вход.

## Q2-C2 · конечный collection source, статус23.10.2026

Отдельный default-off synthetic путь использует CollectionJobs → CollectionJobStore.
Acceptance сохраняет intent/hold/job/outbox; source bytes фиксируются позже одним
immutable capture. Dedicated PG session/fence защищают capture и whole-unit Apply:
measurements + checkpoint + coverage + terminal/inbox/log в одной transaction.
Rabbit переносит opaque wakeup, worker/reconciler используют persisted PG truth.
Общий measurement writer защищает `(well_id,measured_at)` и от legacy collisions;
source token/profile/generation и hold отдельно fence-ят Collect/Ingest.
Schema15 additive; C2 не продвигает legacy last_measured и не создаёт ML output.
[Протокол](q2-collection-jobs.md), [две редактируемые C4 страницы](q2-collection-jobs.drawio),
[отдельные source/module/runtime/publication gates](q2-collection-runtime-2026-10-22.md).
Core47/SamplerSuccessDeadline30 SOURCE APPROVED тем же Senior,3core+20harness findings CLOSED;
full module check17.398s/integration421.538s monotonic/build7.129s PASS.
ACT14 all11/source-bound resources/ML0/canary/teardown VERIFIED; docs/publication PASS.
Source commit `1a824a63c068f828a9d4dfa663b8036cd426e191` связывает tested77paths; post-run README — docs-only delta.
Исторические C1/Q1 ниже сохраняются.

## Q2-C1 · additive durable cohort source, 22.10.2026

Отдельный default-off synthetic модуль сохраняет все100 inputs/markers, membership,
lifecycle, UTC as_of и exact execution pin до202 одной PG transaction с run/job,
reservations и outbox. `bin/cohort-worker` использует payload-free Rabbit events,
durable checkpoints и отдельный strict `cohort_snapshot` pinned ML target.
Per-member stage не меняет published risk: только fenced all100 final transaction
записывает snapshot/alerts/run/job/inbox. Исторический output/JSON/digest не меняется.
Current restricted/empty snapshot projection очищает глобальный Execution metadata.

Claim держит physical PG session74019321; Next/renew/checkpoint/final transactions
исполняются на этой же connection. Общий capacity gate74019323 добавляет узкую
взаимоисключающую проверку Q1/legacy/Q2; Q1 same-key replay сохраняет bounded wait≤5s,
Q2 admission/new claim и legacy используют TRY. Для уже owned Next/Renew/Checkpoint/
Finish реализовано отдельное bounded WAIT уточнение на том же gate,
Q2-DB-03 CLOSED тем же Senior. Next/Renew/Checkpoint total5s включают serializer и gate wait;
Finish total10s, gate query≤min(remaining,5s). Остальные TRY paths сохранены. Terminal Q1 deliveries получают persisted disposition
до capacity check. Q1 private semantics/Redrive и существующие HTTP paths сохраняются.

API проверяет capture recipe SHA against actual API executable и полный trusted
catalogue. Worker загружает descriptor policy metadata; accepted inputs читает из
PG даже после удаления original fixture bytes. Actual worker SHA связывается отдельно.
Schema14 на PostgreSQL16 применяется явно; guard/bootstrap и real enable не создаются
миграцией. Source implementation, review, runtime и docs/publication статусы разделены
в [Q2 proof/runbook](q2-runtime-2026-10-22.md): source APPROVED,8findings CLOSED;
latest module gates и3actual cases PASS; physical stale/capacity/measured resources/
teardown VERIFIED в internal synthetic-only scope. Проверки публикации комплекта учитываются отдельно; scientific/real/production не приняты.
[Протокол](q2-cohort-jobs.md) и [editable C4](q2-cohort-jobs.drawio) содержат точные
границы, limits/recovery/rollback. Collection и переключение портала не входят в C1.

## Q1 · реализованный synthetic source, 21.10.2026

`FileJobs` принимает input+quota+job+outbox одной PG transaction. `cmd/worker`
совмещает dispatcher, consumer и reconciler; RabbitMQ переносит только opaque
references, без payload/actor/lease token. Worker получает доверенное persisted
намерение из PG, повторно проверяет current account/well/cohort/guard, lease и fence
перед чтением входа и при finalization; browser Principal ему не создаётся.
Result+terminal job+inbox фиксируются атомарно. Compute может повторяться при
at-least-once delivery; принимается один result/check effect, exactly-once compute
не обещается.

Saved result — отдельная private `FileSavedCheck` projection `q1_<jobID>` поверх Q0
result; `manual_check` и фондовый риск/ярус не изменяются. Review использует отдельный
kind `file_check` и dedicated routes, включая current rights внутри review tx.
Другой admin не получает private данные владельца. `FILE_CHECK_MODE=off` default;
synthetic требует server-owned manifest/guard/accounts/well/pin; real enable
отвергается startup validation. Это описание кода и изолированного proof,
не переключение PREP/production. Статусы source/runtime/browser разделены в
[датированном свидетельстве](q1-runtime-2026-10-21.md).


Q0 добавил внутренний stored-file module: bounded CSV/XLSX → immutable raw/canonical snapshot в PostgreSQL schema12 → typed execution pin → strict `UploadPinned`. [Архитектура Q0](q0-architecture-2026-10-20.md) и [synthetic runtime proof](q0-runtime-2026-10-21.md) фиксируют историческую принятую Q0 область (13PASS, docs/publication PASS). Q1 добавил отдельный default-off synthetic модуль: [протокол](q1-file-jobs.md), [C4](q1-file-jobs.drawio), [runtime proof](q1-runtime-2026-10-21.md). Q1 schema13 проверена в выделенных test schemas; actual PREP этим не мигрирован. Текущая source schema15 добавляет C2; schema14 относится к историческому Q2-C1 выше. Sync routes сохранены.
## Границы ответственности

Frontend обращается к HTTP API на Gin. Backend хранит операционные данные в PostgreSQL и вызывает Python ML по gRPC. Обучение, признаки и модель остаются в `pulse-model`; backend не устанавливает этот пакет.

```text
HTTP → service → domain
             ↓ интерфейсы
       PostgreSQL / gRPC / XLSX / файлы
```

`bootstrap` связывает конкретные адаптеры с сервисами. Остальные пакеты зависят от интерфейсов потребителя, а не от сборщика приложения.

SQL строится Squirrel и выполняется pgx. Динамические фильтры, обновления и подзапросы составляются из Sqlizer; PostgreSQL placeholders нумеруются после сборки всего запроса. Миграционный DDL остаётся SQL-снимком.

| Пакет | Ответственность | Не содержит |
|---|---|---|
| `domain` | Модели, nullable-поля, типы ошибок | HTTP, SQL, protobuf |
| `service` | Валидация, классификация, связывание ID, задания | pgx, grpc-go, HTTP-обработчики |
| `repository/postgres` | Запросы, транзакции, перенос статусов, locks | HTTP-запросы и вычисление риска |
| `adapter/grpcml` | RPC, deadline, metadata, преобразование protobuf | SQL и бизнес-решения |
| `adapter/spreadsheet` | Чтение/запись XLSX | Доступ к БД |
| `transport/httpapi` | Gin handlers, DTO, маршруты, ошибки, CORS, API-key | SQL, владение моделью |

В `transport/httpapi` маршруты собраны в Gin RouterGroup под `API_V1_PREFIX`. JSON binding выполняется Gin с сохранением проверки одного JSON-документа. Middleware обрабатывают ключ API, CORS, восстановление после panic и аудит окончательного статуса. Сервисы получают обычный `context.Context` из запроса. Multipart-загрузка использует Gin с лимитами 64 MiB на тело и 2 MiB памяти. Listener, HTTP timeout и graceful shutdown остаются в `cmd/api`.

Направление импортов проверяет `test/architecture`. Динамические JSON-объекты используются только для расширяемых параметров телеметрии и метаданных моделей; сущности и результаты ML типизированы.

## Жизненный цикл прогона

1. Сервис резервирует PostgreSQL advisory lock через интерфейс `RunStore`.
2. Фоновый сценарий создаёт запись `ml_run` и вызывает gRPC `Score`.
3. Репозиторий записывает тревоги и завершение прогона одной транзакцией.
4. Статусы технолога переносятся по `unitek_id`.
5. Выделенное соединение освобождает lock при любом исходе.

Ярус приходит из ML. Низкий риск последнего окна и `data_ok=false` не отменяют ранее присвоенный ярус. Optional/null, int64, false и нули сохраняются при переходе protobuf → модель → JSON.

## Контракты

`pulse-contracts` — отдельный Git-репозиторий, Go-модуль и Python-пакет. Только он хранит `.proto` и generated SDK. Текущие исходники backend/ML используют Go `v0.1.2` / Python `0.1.2`, локальный **UNRELEASED** candidate. Q2 G2 contracts source checkpoint — `1d0b2b62d2cb73d18ab69738431089edf69621f8`; capability/docs изменены без wire/generated delta. Исторический Q0 binding — `272f23027e4a3ba636305b931f6ab83e5fca8166`. PREP0.1.1 остаётся отдельным историческим source binding. Их сборки не запускают protoc и не копируют схему.

Схема проверяется Buf (lint и breaking checks), SDK создают официальные генераторы. gRPC-адаптер Go преобразует generated-типы в domain напрямую, сохраняя optional и int64 без JSON. Python использует официальный protobuf json_format на границе словарей движка.

Локальная разработка использует отдельный `go.work` и проверенный contracts checkout; Q0 process proof использует изолированные установленные Python wheels. Package version не заменяет exact source/wheel identity. Remote availability/fetch, release и cloud CI для0.1.2 остаются OPEN; выпуск описан в README приватного [pulse-contracts](https://github.com/effitech-pulse/pulse-contracts).

## Диаграммы C4

Редактируемый источник: [pulse-c4.drawio](diagrams/pulse-c4.drawio). Открывается в draw.io Desktop или diagrams.net; блоки и связи остаются отдельными объектами.

| Страница | Область | Превью |
|---|---|---|
| C1 — контекст | Пользователи, Pulse и внешние промысловые архивы | [PNG](diagrams/pulse-c4-context.png) |
| C2 — контейнеры | SPA, Nginx, Go API/сборщик, Python ML, Pulse Data и хранилища | [PNG](diagrams/pulse-c4-containers.png) |
| C3 — компоненты | Внутренние компоненты `pulse-backend`, порты и адаптеры | [PNG](diagrams/pulse-c4-components.png) |
| Deployment | Экземпляры приложений, существующие БД, сети и порты Docker | [PNG](diagrams/pulse-c4-deployment.png) |

Схемы отражают код и `deployments/compose.local.yaml` на 18.10.2026. C4 используется для описания уровней архитектуры; Deployment — дополнительное представление, а не уровень Code. См. [официальное описание C4](https://c4model.com/diagrams).

`pulse-model` — библиотека вычислений внутри Python-процессов; `pulse-contracts` — библиотека контрактов/SDK при сборке. Отдельных сетевых сервисов для этих репозиториев нет. Обучение и причинная оценка запускаются отдельно в `pulse-model`; модель не зависит от `pulse-data`. `pulse-landing` — самостоятельный публичный сайт, в рабочем потоке диагностики не участвует.

Периодический сбор через JSON и запуск модели — разные сценарии. Коллектор сохраняет измерения и watermark; ручная проверка передаёт выбранный период в ML и сохраняет результат с версией модели. В локальном Docker автоматический прогон выключен. Сценарии генератора не присваивают риск и ярус.

Keycloak/OIDC пока является целевым расширением. В локальном запуске действует legacy-доступ, персональный вход доступен при отдельной настройке local. Подключённого SSO и работающей почтовой рассылки схемы не заявляют.


## Профили сотрудников · schema17

Существующий Access seam обслуживает отдельный safe directory DTO и typed
EmployeeProfileStore. HTTP → Access service → PostgreSQL: allowlist projection
не сериализует Account. Read-only repeatable-read snapshot перечитывает active/
epoch actor и получает сотрудников с однократной проекцией manager.

Optional профиль расширяет существующий AccessChange, Preview и Apply.
Graph singleton → sorted users locks сериализуют также reporting links;
проверка manager chain с visited-set предотвращает self/циклы и concurrent
A→B/B→A. Profile-only mutation меняет только profile_revision и записывает
additive before/after profile в auth_access_event. Account/access mutation
сохраняет прежний bump/revoke и единый atomic audit. Поля workplace никогда
не участвуют в authorization. Новых containers/components/dependencies нет.

API schema readiness требует17; explicit migration добавляет nullable metadata
и отдельную profile revision, без изменений migration16 или worker payloads.
Точные DTO, ошибки, совместимость и rollback ограничения: [RBAC](rbac.md#профили-сотрудников).
## Предметная история Events

`Events` объединяет existing manual_check, check/alert review_event и well_event
за consumer-defined read store. ACL/cohort fence применяются внутри read-only RR
до UNION/keyset/limit+1. HTTP использует собственные закрытые string-int64 DTO.
[Live consistency, exact detail, бюджеты и rollback](events.md).

## Query-режим таблиц

Двенадцать существующих списков поддерживают opt-in TableQuery v1: typed transport/service
передают закрытые поля/операторы адаптерам, SQL keyset выполняется до LIMIT,
полный authorized accessGraph фильтруется до slice. Legacy paths сохранены.
[Параметры, временные типы и курсоры](table-query.md).

## Персональные уведомления F4

HTTP → Notifications → NotificationStore в существующем PostgreSQL adapter.
Закрытые transport DTO отделяют exact alert и safe source projections от raw
моделей. Все шесть store методов проверяют fresh authority/cohort; scope применяется
до keyset/count. Facts/reads/activation находятся в одной операционной БД.
Writers публикуют факт в исходной транзакции, доставки/fanout нет. Cursor AES-GCM
живёт30min и привязан к текущей boundary; service5s/statement3s. C4 containers
и межсервисные контракты сохраняются. [Подробности](notifications.md).

## Принадлежность сотрудника · schema21

Существующий профиль расширен двумя nullable FK `auth_user.workplace_ngdu_id` /
`workplace_department_id`. Это metadata, независимые от `organization_scope` и
worker/session authority. Preview/apply сохраняет прежний revision receipt;
реальное изменение ссылки повышает только profile revision. Read-only canonical
названия разрешаются JOIN существующих справочников в одном snapshot, без N+1;
они исключены из сравнения identity. Новая пара проверяется по фонду при назначении,
unchanged историческая пара не требует наличия текущей скважины. Schema20 применяется
явно; readiness новой версии не обслуживает schema19. Подробнее: [RBAC](rbac.md#место-работы-по-нгдуцднг--schema21).

## Наблюдаемая очередь ручного расчёта · schema24

Обычный manual refresh под тем же физическим PG advisory lock сохраняет
`queued` и actor authorization до HTTP200. Ответ содержит `started:true`,
`run_id`, `state:queued`; параллельный старт возвращает409. Перед вычислением
хранилище повторно проверяет действующие полномочия и отмечает actual
`execution_started_at`. Snapshot/alerts/legacy `done` публикуются атомарно.

История сохраняет legacy status и аддитивно отдаёт state
queued/running/success/failed, enqueued_at, execution_started_at. У старых строк
времена backfill из legacy started_at в timezone исходного writer (timezone
сессии миграции, по умолчанию Europe/Moscow). Сами legacy колонки продолжают
хранить локальное время сессии; HTTP run DTO преобразует обе legacy даты в
физический timestamptz с явным offset, чтобы длительность не зависела от timezone
браузера. Миграцию запускают с тем же TZ, что и прежний API writer. Null actual start означает, что вычисление
не началось; длительность по started_at такой попытке не приписывается.
Сбой до/после старта оставляет безопасный failure_reason_code, без SQL/секретов.
Cohort counts вычисляются по текущим доступным outcomes, а не глобальным totals.

Startup reconciliation запускается даже при ML autorun OFF: только после
получения общего run lock завершает orphan queued/running как
`process_interrupted`. Rows, принадлежащие durable cohort jobs, исключены.
Живой владелец lock защищён от второго API-процесса. Durable resume здесь нет;
повтор создаёт новую попытку. Q1/C1/C2 и scheduler по умолчанию остаются выключены.

## Эксплуатация · schema27

OperatingReports использует один чистый domain расчёт для HTTP и отдельного XLSX adapter. PostgreSQL читает полный разрешённый срез в REPEATABLE READ до агрегации; команды READ COMMITTED блокируют well/timeline и атомарно сохраняют intervals/audit/receipt. Повторная проверка current authority/session/source выполняется в новой транзакции после расчёта и encoding, до выдачи. Журнал работ и телеметрия не классифицируют состояние. [Контракт и эксплуатация](operating-reports.md).

## UA collection и eligibility

Optional durable source projection, producer heartbeat и исторические UTC summaries
описаны в [UA collection](ua-collection.md), включая точный source/hook inventory.
Source actor metadata атомарна source transaction, optional UA outbox — savepoint;
read/export gaps остаются явными. Collection default-off до отдельной runtime приёмки.

Продуктовый UA отчёт: [daily family, privacy и explicit feedback](ua-product.md).
Все7/28/90 считаются одной read-only RR транзакцией; snapshot authority сохраняет
проверки personal session/epoch/tombstone, но не берёт row locks. Пишущие UA
операции сохраняют lock-bearing authority. Internal bitsets ограничены всем
retained90-day+current набором≤100, не текущими активными enrollment.
Математическая защита сравнений публикаций разных дней не обещается.

UA maintenance: [TTL, erasure, независимый ledger и restore](ua-operations.md).
Operator — отдельный command-only protected DB/profile path; положительный
context marker не заменяет проверку SQL authority и актуального audit account.
Source histories сохраняются; на них стирается только UA origin, включая
malformed/expired/erased evidence. Для immutable passport receipt разрешено
только обнуление ua_origin при неизменных остальных колонках, private SQL ACL
и maintenance context; общий WO27/history guard не ослабляется.
Runtime UA authority/capture сверяют независимый exact sequence/digest через
nonblocking TryCurrent: никакого ожидания flock при уже взятых DB locks.
Restore-open держит исходный ledger flock через финальный bounded DB commit;
явное открытие выставляет только restore_ready, feature gates остаются выключены.

## Автоматические модельные задачи · schema31

Общий cohort publication seam атомарно связывает alerts с UA task episode;
внешний task namespace отделён от source cohort. [Контракт и locks](model-alert-tasks.md),
[редактируемые Current/Proposed страницы](model-alert-tasks.drawio). Новых containers нет.
