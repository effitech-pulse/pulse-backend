# Автоматические задачи по модельным тревогам · schema31

Опубликованный cohort watch/alert создаёт managed задачу реальному ответственному.
`MODEL_ALERT_TASKS_ENABLED=false` по умолчанию; миграция31 сама не включает функцию,
не создаёт пользователей, не меняет права и не переписывает риск или snapshot.
Реализация охватывает format1/format2 общего `persistCohortTx`; legacy research
Persist, ручные и файловые проверки не создают таких задач.

## Случай и маршрутизация

Один открытый случай — task assigned/in_progress по ключу
`(task.app_scope, task.cohort_version, source_cohort_version, well_id)`.
Внешние APP_SCOPE/COHORT_VERSION задают namespace доски; внутренний cohort ML
сохраняется отдельно. Например research/пустая версия и внутренний
pulse-vps-synthetic-300-v1 совместимы: задачи остаются в research доске.

Watch создаёт normal/+3 календарных дня, alert — high/+1 день по Europe/Moscow.
При материализации pending интервала severity/срок сворачиваются по всем его
источникам с recorded_at: ранний alert сохраняет high и более ранний срок даже
после watch.
Новые тревоги присоединяются к тому же открытому случаю. Alert повышает приоритет
и сокращает срок; watch не понижает high. Norm/error/insufficient/inactive/archived
не закрывают задачу. После completed/cancelled новый run может открыть новый случай;
повтор старого run этого не делает. First source immutable, latest source меняется.

Ответственный разрешается точным совпадением полного имени auth_user.name или
составного ФИО профиля после trim/схлопывания Unicode whitespace/понижения регистра.
Инициалы, фамилия, подстрока и транслитерация не дополняются. Неактивный дубликат
тоже делает идентичность неоднозначной. Нужны текущие active/not-erased,
organization/fund scope, `ua.tasks.self`, `wells.read`, `alerts.read`, `alerts.review`.
Никаких grants автоматически не добавляется.

Если owner не подходит, используется допустимый существующий manager_account_id,
затем единственный руководитель на наиболее узком уровне department→ngdu→organization.
Нужны `ua.tasks.self`, `ua.tasks.employee.manage`, `ua.work.employee.read`, доступ к
скважине и существующие явные manage/read employee grants в namespace.
Пустой manager graph допустим при таких grants. Два кандидата одного уровня
оставляют pending, а не выбирают первого admin. Queue назначена реальному manager,
имеет assignment_required=true и не позволяет start/complete до reassign.
Queue assignee не требует self→self grant; новый target требует прежний explicit
manage grant. До назначения task остаётся assigned.

Unresolved watch/alert сохраняется в ua_model_task_alert с task_id=NULL и routing
state. Причины: owner_missing, owner_ambiguous, owner_inactive, owner_out_of_scope,
manager_missing, manager_ambiguous, permissions_missing, subject_erased.
Это операционный backlog, доступный защищённому оператору; глобального HTTP списка нет.
Исторические NULL после TTL не попадают в новый pending интервал.

## HTTP и workflow

Существующие `/api/v1/ua/tasks` и task command routes остаются прежними.
DTO дополнен priority normal/high, source_kind manual/model_alert,
assignment_required и source. Source содержит first/latest alert/run decimal-string
IDs, source_cohort_version, verdict и alert_count. Без текущих alerts.read и well
ACL availability=unavailable, все refs/verdict=NULL, count=0.
Модельный source не является личным result link и не удовлетворяет AvailableResult.

Model complete требует completion_conclusion confirmed/not_confirmed/inconclusive
и непустой completion_note 1–1000 знаков даже при доступном личном результате.
Manual complete сохраняет прежнюю семантику, а без нового поля прежний fingerprint.
Клиент не задаёт source/priority. Edit меняет текст/срок, сохраняя original well.
History actor_kind различает personal/system/unknown; старый erased actor=NULL
не показывается как система. История не раскрывает модельные source refs.

Start фактического исполнителя атомарно переводит задачу и все reviews её episode
в in_progress; existing owner review сохраняется. Complete атомарно закрывает их
с выводом/комментарием. Чужое или конфликтующее closed заключение не перезаписывается.
Личный review assignee в том же episode также запускает/завершает task;
При выключенных UA tasks, отсутствующем notice, недоступном restore/ledger или
отозванном ua.tasks.self обычное разрешённое alerts.review сохраняется без inverse
синхронизации; SQL/целостностные ошибки не подавляются.
non-assignee review не действует за исполнителя. Старый terminal episode не меняет
новую задачу. Task receipt/review replay не создают повторных событий.

Новый alert нового episode без собственного persisted review получает operational
status=new, даже если прежний publisher перенёс legacy closed status. Старые alerts,
человеческие reviews и immutable snapshot/digest при этом сохраняются.

Новые ошибки:409 review_conflict — конфликт существующего заключения;
409 active_model_task_exists — попытка reopen при другом открытом episode;
422 immutable_model_task_source — edit меняет исходную скважину.
Missing/invalid completion использует прежний422 invalid_request.409 сохраняет
ввод и request_id; изменённый payload требует нового request_id.

## Транзакции и блокировки

Preflight собирает cohort-scoped owner/manager/open-task assignee IDs и persisted
initiator, затем берёт sorted auth_user SHARE до runAuthority/lockCohort.
После publication guards current candidate frame проверяется повторно; новый
candidate или изменившееся имя/manager/erasure приводит к routing_changed и rollback.
Графовый lock в publisher не берётся. Current authorization читается один раз
на locked account в пределах transaction; organization/fund проверка каждой well
остаётся отдельной. Порядок дополнительных locks:
state по namespace/source/well → task → reviews по alert_id → новые alert updates.
Личные task/review команды используют state до task/review.

UA ledger guard, tasks/policy/restore activation применяются при enabled publisher.
Denial/SQL/timeout откатывает весь snapshot+alerts+task/source commit; функция не
помечает частичную публикацию успешной. Switch=false возвращает прежний path без
routing queries. Command timeout5s, обычный UA statement3s/lock1s; durable finish10s
сохраняется. Сетевых вызовов при маршрутизации нет.

Erasure удаляет note/conclusion/actor PII, переводит actor в unknown и освобождает
open_task cursor. TTL365 удаляет terminal task прежними bounded batches;
source task FK SET NULL, cursor сохраняется, historical source не переоткрывается.

## Оператор: inspect / backfill-latest / reconcile

`bin/model-alert-tasks` использует только защищённый UA_OPERATOR_PROFILE_PATH
(default `/etc/pulse/ua-operator.json`) через существующий OpenUAOperator.
Нет generic DATABASE_URL, выбора actor в аргументах или browser Principal.
Profile root-owned0600, protected root-owned parent chain, без расширенных ACL;
role/schema/database/operator_account_id сверяются с текущей БД при каждом вызове.
Operator account — реальный active not-erased account с access.manage_global.
AppRole — отдельная non-super роль без membership в maintenance role и без EXECUTE
ua_maintenance_authority(). Совпадающий или super AppRole запрещён.

Binary включён в appimage, но distroless не содержит `/usr/bin/getfacl`.
Для обслуживания нужен временный Linux launcher с acl/getfacl и тем же проверенным
binary, protected profile и **тем же физическим ledger file** под protected parent.
Не копировать ledger, не ослаблять ACL guard и не запускать постоянный новый сервис.

```sh
UA_OPERATOR_PROFILE_PATH=/etc/pulse/ua-operator.json bin/model-alert-tasks inspect \
  --source-cohort pulse-vps-synthetic-300-v1
UA_OPERATOR_PROFILE_PATH=/etc/pulse/ua-operator.json bin/model-alert-tasks backfill-latest \
  --source-cohort pulse-vps-synthetic-300-v1
# По умолчанию dry-run: committed writes=0. Перед apply сверить полученные значения.
UA_OPERATOR_PROFILE_PATH=/etc/pulse/ua-operator.json bin/model-alert-tasks backfill-latest \
  --source-cohort pulse-vps-synthetic-300-v1 --apply \
  --expected-run-id RUN --expected-snapshot-id SNAPSHOT --expected-sha256 SHA256
```

Reconcile принимает те же аргументы и повторно маршрутизирует текущий pending
интервал, включая сохранённые pending-тревоги после более нового norm; backfill-latest берёт только latest snapshot, а не весь архив тревог.
Apply требует точные текущие run/snapshot/digest, держит existing global runLock TRY
до commit: running publisher даёт publication_busy, изменившийся latest — snapshot_changed.
Повтор apply сохраняет прежний task. Inspect возвращает source/task refs, suggested
assignee, queue/reason и current review status; historical review/snapshot не меняет.

Существующий persisted in_progress review импортируется в task in_progress;
closed review — completed с действительным conclusion и последним comment.
Имя owner, revision, review_event и snapshot bytes сохраняются; create task/event
имеют system attribution без выдуманного личного actor. Invalid/пустой/длиннее1000
comment или invalid conclusion блокируют closed import: review_import_invalid.
Review при queue требует разрешить owner: review_requires_owner. Не подставлять
заключение за технолога и не обрезать его текст ради backfill.

## Миграция, DB grants и release

Сначала остановить ML admission/publish и сделать backup. Применить `bin/migrate`
с существующей migration/owner ролью, проверить schema31/lineage. Приложению нужны
новые таблицы, существующие task/review/alert права остаются в их прежней границе:

```sql
-- Имена ролей — значения deployment psql variables, никогда пользовательский HTTP input.
GRANT SELECT, INSERT, UPDATE ON ua_model_task_state, ua_model_task_alert TO :"app_role";
GRANT SELECT, INSERT, UPDATE ON ua_model_task_state, ua_model_task_alert TO :"maintenance_role";
-- Новые таблицы не создают sequences. Системный creator=NULL не требует новой account.
```

AppRole также использует прежние SELECT/INSERT/UPDATE ua_task/ua_task_event,
SELECT ua_task_well и INSERT/DELETE membership, SELECT case_review/review_event и
INSERT/UPDATE case_review, INSERT review_event, UPDATE ml_alert, existing sequence
USAGE. Operator использует те же bounded DML + existing UA authority/ledger SELECT;
для TTL нужны UPDATE source/state FK, штатные DELETE terminal UA tables.
DDL/ALTER/ownership остаются только migration/owner роли. Не выдавать приложению
ua_maintenance_authority EXECUTE, superuser, CREATEROLE или расширенные employee права.
Role provisioning — отдельный проверяемый maintenance шаг координатора, DDL31
его не выполняет. Проверить настоящую app identity перед созданием operator profile.

После миграции: inspect/dry-run → сверка owner/current rights/pending маршрутов и
snapshot bytes/digest → expected apply → повторная сверка byte invariants → включить
MODEL_ALERT_TASKS_ENABLED=true → controlled новый run → self/team board smoke →
восстановить admission. Actual account3 должен иметь alerts.review и полный workflow;
не выдавать это право автоматически, если preflight выявляет недостаток.

Rollback: MODEL_ALERT_TASKS_ENABLED=false; task/review/source history сохраняются.
Совместимый прежний binary/frontend возвращать после проверки additive schema.
Не удалять созданные задачи, заключения, source bindings и ledger ради rollback.
Source/test готовность не является актом runtime активации; runtime evidence
фиксируется координатором отдельно.

Архитектурный источник: [Current/Proposed C4](model-alert-tasks.drawio).
