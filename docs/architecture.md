# Архитектура backend


## ANA-01 · конструктор аналитики

Реализованный путь: Gin → `AnalyticsBoards` → policy/catalog/validator/token signer
→ PostgreSQL board/query stores; dataset `telemetry` направляется в отдельный
`AnalyticsTelemetry` executor. Конкретные зависимости собирает
[bootstrap](../internal/bootstrap/application.go). Сохранённая definition содержит
`schema_version=1`, timezone, cohort run selector, 1–20 widgets и layouts
lg/md/sm (12/8/4 колонки). Типы widgets: table, kpi, line, category_bar, histogram.
В БД сохраняются definition и receipt мутации; query rows не сохраняются.
Пользователь выбирает разрешённые поля, метрики и операции из каталога, а SQL
строит [PG compiler](../internal/repository/postgres/analytics_query.go) через
Squirrel с параметрами. Клиентский SQL, произвольные таблицы/joins/URL отсутствуют.

[Migration16](../internal/migrations/analytics_boards.sql) аддитивно создаёт
`analytics_board` и `analytics_mutation`, сохраняя старые таблицы/данные.
Dashboard revision — положительное decimal string; board/widget/request IDs — UUID.
Local admin и technologist работают с private namespace `account`; другой admin
также получает404 на чужую доску. Legacy использует отдельный общий namespace
`legacy_workspace`, без автоматического переноса private definitions. Остальные
роли могут читать capabilities с disabled reasons. Fresh local session/account,
scope и cohort проверяются до и после I/O, включая receipt replay и selectors;
подпись токена не заменяет текущую авторизацию. Источники:
[policy](../internal/service/analytics_policy.go),
[orchestration](../internal/service/analytics_boards.go),
[owner-scoped store](../internal/repository/postgres/analytics_boards.go).

Все пути ниже относительно `/api/v1`; точные DTO — в
[OpenAPI](../api/openapi.json) и [HTTP handlers](../internal/transport/httpapi/analytics_boards.go).

| Метод и путь | Назначение |
| --- | --- |
| GET `/analytics/capabilities` | Enabled/actions, namespace, scope revision, datasets/limits |
| GET `/analytics/catalog` | Catalog revision, типы/единицы/операции и доступность |
| POST `/analytics/catalog/options` | Scoped labels/search для well/НГДУ/цеха либо cohort run; batch values ≤100 |
| GET/POST `/analytics/boards` | Keyset list / create с request_id |
| GET/PUT/DELETE `/analytics/boards/{board_id}` | Definition + execution_context / CAS update / soft delete |
| POST `/analytics/queries/preview` | Один draft widget; definition_revision=null |
| POST `/analytics/boards/{board_id}/widgets/{widget_id}/query` | Серверная saved definition + context_token, definition_revision, runtime, page |

Saved query не принимает новую definition. `runtime` меняет только явно разрешённые
interactions фильтрации/сортировки, не сохраняет их в доску. Definition/default
selectors и effective runtime selectors проверяются через scoped options; чужие
значения не превращаются в доступный пустой результат. Options не открывают
глобальные списки реестра: разрешены только `well.id`, `well.ngdu_id`,
`well.department_id` и отдельный `cohort_run`. IDs передаются decimal strings,
JSON null, false и валидные нули сохраняются.

| Dataset | Grain и временная семантика |
| --- | --- |
| `wells` | Одна текущая скважина |
| `incidents` | Один зарегистрированный отказ; обязательный failure_date range ≤366 дней |
| `manual_checks` | Одна сохранённая проверка периода; created_at range ≤366 дней |
| `cohort_outcomes` | Один сохранённый outcome на run/well; только cohort profile |
| `telemetry` | Одна целая точка well/timestamp; одна scoped well, range ≤31 суток, 1–8 каналов |

Это пять отдельных логических проекций без размножения строк join-ами.
Metadata скважин текущие (`metadata_temporal_semantics=current`), не historical
as-of. `cohort_outcomes` читает сохранённый snapshot, включая null result и reason
для неоценённых outcomes; не вызывает ML. На GET доски `latest` разрешается один
раз в общий run/as_of и evaluated_at. Signed execution context действует15мин;
все widgets используют этот pin и одну anchor для relative_days. Selected run
проверяется как selected без повторного latest. Истечение, смена scope/catalog
или revision требуют перечитать доску. Это согласованность execution context,
не immutable snapshot всей операционной БД/архива. Query/list/options cursors
подписаны с разными purposes и bindings; results продолжают keyset paging в
границах исходного expiry. [Signer](../internal/service/analytics_context.go),
[projections](../internal/repository/postgres/analytics_projections.go).

Телеметрия загружается отдельным полным bounded reader вместо старого cap10k.
`local_stored` читает накопленные Pulse и legacy local точки. `archive_overlay`
добавляет строгий readonly Archive adapter; при совпадении timestamp целая точка
замещается в порядке Pulse > legacy local > archive, без заполнения отдельных
каналов из менее приоритетной точки. Все candidates/bytes учитываются до dedup
и value filters. Маркеры R_izol=9999 и reactive-energy=9999/999.9 становятся null
до агрегации; ноль сохраняется. raw/engineering units преобразуются по закреплённой
схеме, alias ambiguity/неизвестная интерпретация закрывают запрос; уставки
is_set/set_* исключены из измерений. Null/absent/наблюдаемый marker различаются счётчиками meta. Если upstream уже
очистил marker в null, восстановить его происхождение из сохранённых значений
нельзя: такой отсчёт остаётся null_count.
[Нормализация](../internal/service/analytics_telemetry.go),
[reader](../internal/repository/postgres/analytics_telemetry.go),
[schema decoder](../internal/adapter/parameterfile/telemetry_schema.go).

Meta сообщает source_version, input_resolution, aggregation_basis, lineage,
completeness и quality counts. Local samples имеют unknown lineage; archive —
hourly_last_samples либо mixed_samples при наличии local, mixed_or_unknown lineage.
Часовое последнее значение канала не является raw событием или time-weighted avg.
`complete` означает неусечённую логическую выборку поддержанного профиля в пределах
лимитов, не полноту сенсоров/physical events/истории или свежесть mapping.
Недоступный/неполный источник отвергает весь запрос, без частичного aggregate или
local fallback. Схема и отдельный operator archive pin описаны в
[конфигурации](configuration.md#ana-01--конструктор-аналитики).

Конструктор не вызывает ML, Collect, Upload, jobs, fleet/scenario/stream и не
меняет риск/ярус, coverage или watermark. Legacy Metabase `/analytics/status` и
`/analytics/dashboards/{dashboard_id}/embed` сохраняет прежние guards/настройки.
Default-off source не означает включение портала/PREP, подтверждение реального
Archive endpoint, production SLA или научную приёмку. Эксплуатационные проверки
выполняются отдельно по [runbook](operations.md#ana-01--включение-восстановление-и-откат).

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


Q0 добавил внутренний stored-file module: bounded CSV/XLSX → immutable raw/canonical snapshot в PostgreSQL schema12 → typed execution pin → strict `UploadPinned`. [Архитектура Q0](q0-architecture-2026-10-20.md) и [synthetic runtime proof](q0-runtime-2026-10-21.md) фиксируют историческую принятую Q0 область (13PASS, docs/publication PASS). Q1 добавил отдельный default-off synthetic модуль: [протокол](q1-file-jobs.md), [C4](q1-file-jobs.drawio), [runtime proof](q1-runtime-2026-10-21.md). Q1 schema13 проверена в выделенных test schemas; actual PREP этим не мигрирован. Source schema16 добавляет ANA-01 поверх C2 schema15; schema14 относится к историческому Q2-C1 выше. Sync routes сохранены.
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
| C3 — компоненты | Внутренние компоненты `pulse-backend`, включая ANA-01 | [PNG до ANA-01](diagrams/pulse-c4-components.png); актуальный editable XML — выше |
| Deployment | Экземпляры приложений, существующие БД, сети и порты Docker | [PNG](diagrams/pulse-c4-deployment.png) |

Базовые страницы отражают код и `deployments/compose.local.yaml` на 18.10.2026. C3 XML дополнен ANA-01 source 23.10.2026; PNG C3 остаётся историческим preview до этого дополнения. C4 используется для описания уровней архитектуры; Deployment — дополнительное представление, а не уровень Code. См. [официальное описание C4](https://c4model.com/diagrams).

`pulse-model` — библиотека вычислений внутри Python-процессов; `pulse-contracts` — библиотека контрактов/SDK при сборке. Отдельных сетевых сервисов для этих репозиториев нет. Обучение и причинная оценка запускаются отдельно в `pulse-model`; модель не зависит от `pulse-data`. `pulse-landing` — самостоятельный публичный сайт, в рабочем потоке диагностики не участвует.

Периодический сбор через JSON и запуск модели — разные сценарии. Коллектор сохраняет измерения и watermark; ручная проверка передаёт выбранный период в ML и сохраняет результат с версией модели. В локальном Docker автоматический прогон выключен. Сценарии генератора не присваивают риск и ярус.

Keycloak/OIDC пока является целевым расширением. В локальном запуске действует legacy-доступ, персональный вход доступен при отдельной настройке local. Подключённого SSO и работающей почтовой рассылки схемы не заявляют.
