# UA collection и исторические сводки

UA collection остаётся default-off. Требуются local personal session, RBAC enforce,
утверждённая policy, явные gates, enrollment и для collection — текущий notice acknowledgment.
Миграция не выдаёт прав и не включает сбор. Usage описывает доступность и действия
интерфейса; отсутствие use не доказывает, что функция не нужна или сотрудник не работал.

## Источники исходов

Обязательные source actor/time и nullable `ua_origin` записываются в исходной
транзакции. Origin содержит только validated intent UUID, subject, action, original
accepted time/cohort/app/version/policy. Credentials, session digest и source content
в origin не попадают. Старые строки остаются unknown; backfill по текущим ролям нет.

| Source transaction | Stable identity | Исход |
| --- | --- | --- |
| `checks.go:SaveManualCheck` | manual check ID | committed |
| `reviews.go:CommitReview` | kind + target ID + revision | committed либо содержательный no_op |
| `well_lifecycle.go:appendWellEvent` через Patch/Archive/Restore | well ID + revision | committed либо нормализованный no_op; legacy event сохраняется |
| `equipment_passports.go:CommitPassport` | receipt ID | один committed/no_op на batch, независимо от числа строк |
| `ua_tasks.go:uaSaveTaskReceipt` | actor + request UUID + applied revision | committed/no_op; обязательные task event/receipt остаются атомарны |
| `file_jobs.go:AcceptFileJob` | job ID + waiting phase | waiting |
| `file_job_transitions.go:terminalJob` | job ID + terminal phase | committed/error/cancelled от исходного actor, не worker |

Доказанный конфликт ревизии в task command, PatchWell/Archive/Restore и shared
CommitReview записывает optional error/conflict только после current source/action
проверок и с валидным accepted origin. Identity задаётся subject+intent+action,
поэтому повтор с тем же или новым command UUID не создаёт второй error.
Это UA-owned terminal_error projection/outbox, не открываемый business receipt.
Предварительный case_review INSERT откатывается до записи error; исходный409
и отсутствие source/event/receipt изменений сохраняются. Generic HTTP status,
parse errors, timeout и неопределённый commit не преобразуются в такой outcome.
Обычные capture guards/TTL/erasure и fail-soft coverage gaps сохраняются.

Retry immutable receipt не создаёт второй outcome. Отдельный WorkRecord не имеет
feature/action в закрытом каталоге восьми функций; derived work события passport
не удваивают passport outcome. Source ACL и owner-only receipt ACL сохраняются.

Optional UA insert выполняется в savepoint с statement budget 100ms, lock 50ms
и временным `jit=off`; прежние настройки source transaction восстанавливаются.
Ошибка откатывает только savepoint, выставляет process degraded flag и сохраняет
доступность основной операции. Основной source rollback откатывает также его UA insert.

Reconciler восстанавливает missing outbox из durable source metadata, затем claim
до100 rows/transaction (`SKIP LOCKED`), lease30s, retry1/5/30/120/600s до retention.
Unique source identity защищает от повторной проекции. Erasure проверяется прежде
replay/source lookup. Original cohort/day не заменяются текущим enrollment.
Expired/malformed/missing origin не восстанавливает персональные counters или eligibility.
`source_actor_id` у unattributed outcome нужен только для erase, не для attribution.

## Prepared response adapters

Только явно перечисленные route adapters принимают optional UA headers. После
подготовки scoped JSON, preview либо XLSX и до записи ответа вызывается bounded
`RecordReadOutcome`. Display/preview/export означают подготовленный сервером результат,
не просмотр человеком и не скачивание. Ошибка capture не меняет основной response.

| Adapter | Closed actions |
| --- | --- |
| `routes.go` list/detail/telemetry/risk/saved-check | wells.apply_query/open_card, well_card.open_tab, telemetry.apply/compare, risks.select_run/apply_query/open_explanation, checks.open_saved |
| `equipment_passports.go` preview/history/export | equipment_passport.preview_manual/preview_xlsx/open_history/export |
| `files.go:attachment`, `table_exports.go` prepared file | wells.export, risks.export, equipment_passport.export |

Shared response writer вызывает callback лишь если его установил такой adapter.
Generic HTTP audit/autocapture нет. Read/export/preview не имеют durable source для
recovery; их gap остаётся incomplete после reconcile.

## Eligibility и coverage

Evaluator использует effective permission prerequisites, source gates и видимый well,
а не название роли. Read-only passport доступен при read prerequisites. Для tasks
допустим собственный доступ либо manage permission с текущим employee grant. Q1-off
не выключает независимый period-check path. Notice не входит в availability denominator,
но отсутствие acknowledgment помечает collection coverage как gate gap.

Daily history — add-only union availability в пределах UTC day, до100 enrolled accounts
на app/version и восьми features. Before/after hooks стоят в:

- RBAC graph/roles/groups/scope/active — `rbac_write.go`, `rbac_activation.go`;
- legacy effective account access — `access.go` Create/UpdateAccountAccessView;
- explicit passport permission enrollment — `equipment_passport_enrollment.go`;
- well create/import/patch/archive/restore — `wells.go`, `well_lifecycle.go`;
- cohort membership/scaffold — `cohort.go`, `dev_seed.go`;
- UA notice и employee grant apply/revoke — `ua_access.go`.

Profile-only metadata не меняет eligibility. Snapshot проверяет неизменность input
revision frame; concurrent изменение откатывает только optional snapshot и ставит gap.
Scheduler принимает только текущий server UTC day: прошлые дни текущими ролями не достраиваются.
Новый UA operator enrollment/gate/erase/restore подключается к этому инварианту при его реализации.

API maintenance использует PG advisory leadership по app/version. Каждый процесс
сохраняет monotone per-day degraded flag heartbeat раз в60s; API и Q1 worker имеют
два стабильных producer role rows на app/version. Restart, duplicate same-role producer
или разрыв heartbeat >120s консервативно делают затронутые UTC days incomplete.
При Q1-off stale worker не портит period-check coverage. Поздний gap привязан также
к original cohort/recorded day. Flags не лечатся heartbeat или частичной reconciliation;
в особенности read/export gap не восстанавливается. Quota gap сохраняется.

## Summary API

`GET /api/v1/ua/usage/self` и `/usage/employees/{employee_id}` принимают только
`window_days=7|28|90` (default28), полные UTC days до midnight today. Self требует
collection + self usage permission; manager — manager_usage, exact employee grant,
current permissions, active target и current organization intersection. Revoke/epoch
изменение применяется к следующему чтению. Ответ private/no-store.

Repeatable-read aggregate возвращает восемь features, boolean historical eligible,
decimal-string uses и independent outcome counts. Uses относятся к accepted window;
final outcomes — recorded window; waiting/unknown — accepted window as_of midnight.
Distinct eligibility проверяется по retained historical rows, а не сумме daily uniques.
Current day и поздний outcome после as_of не переписывают предыдущую сводку.
Session timeline, source IDs, raw events, success rate и персональный export отсутствуют.
Report semaphore2, context5s, SQL3s и lock1s; overload429. Неполное coverage явно отражено.

## Retention boundary

Физический sweep/erase/restore выполняется отдельной UA maintenance реализацией.
До включения collection требуется её приёмка. Cleanup обязан охватить:
`ua_intent`/delivery/day/rate fences, `ua_source_fact`, `ua_outcome`,
`ua_capture_outbox`, `ua_eligibility_day`, `ua_coverage_day`, scoped producer state.
Outcome/outbox удаляются также по source_actor_id, даже при subject_id=NULL.
Nullable origin в шести source tables (`manual_check`, `review_event`, `well_event`,
`equipment_passport_receipt`, `file_job`, `ua_task_command`) очищается по original
AcceptedAt (≤91 days) и subject erase без удаления source domain row. Immutable
history требует отдельного узкого maintenance erasure seam. Retired app/version
producer rows тоже ограничиваются retention. Runtime TTL/load/restore acceptance
не заменяется source/unit тестами.
