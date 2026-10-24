# Локальное включение RBAC · 24.10.2026

Портал `http://127.0.0.1:8088/`, API8018 и выделенная PREP БД55439 переведены
со schema11 на16. Persisted activation выполнена, backend работает с
`AUTH_MODE=local`, `RBAC_MODE=enforce`, `APP_SCOPE=cohort`. Старые сеансы
завершены; существующие пароли и учётные записи сохранены. Вход требуется заново.
Управление ролями: `/system/access?tab=roles`.

| Сервис | Образ | Проверенный source |
| --- | --- | --- |
| Backend | `pulse-backend:rbac-0ace525-20261024` | `0ace525961f57dedd189054b92d5634b3dc9c2ec` |
| Frontend | `pulse-frontend:rbac-abec601-20261024` | `abec601bd4d11f7e77d8a27bb44e261cd62011d9`, код639fca0 |

Image IDs соответственно
`sha256:90a33a2b246440fd3d82d5fe6103c4f309a8227ea846e9f0bed541775c016381`
и `sha256:c7d0b347457c0bea90b4b72bd964c716b59d444caafe000c9f69529b83c0217d`.
Позднейшие документационные commits не меняют упакованный продуктовый код.

## Запуск текущей версии

Применяется [compose.rbac.yaml](../deployments/compose.rbac.yaml) после прежних
PREP/O1/portal overlays. Необходимы private `PREP_POSTGRES_PASSWORD`,
`PREP_ML_API_KEY` и абсолютные `PULSE_RBAC_BACKEND_CONTEXT` /
`PULSE_RBAC_FRONTEND_CONTEXT`, указывающие на принятые RBAC checkouts.
Значения сохранены в private `compose.env` рядом с pre-cutover backup;
в Git и публичные логи они не включаются. Исходные `.env.prep` и account
credentials в основном checkout не переписывались.

Запускать с существующими основными PREP files первым аргументом, чтобы
сохранить базовые bind paths и проект `pulse-prep`. Переменные ниже — пути
к каталогам, не значения секретов:

```sh
PULSE_PREP_ROOT=/absolute/path/to/repository-split/pulse-backend
PULSE_RBAC_ROOT=/absolute/path/to/repository-split/.worktrees/pulse-backend-rbac
PULSE_RBAC_ENV=/absolute/private/compose.env
docker compose --project-name pulse-prep --env-file "$PULSE_RBAC_ENV" \
  -f "$PULSE_PREP_ROOT/deployments/compose.prep.yaml" \
  -f "$PULSE_PREP_ROOT/deployments/compose.o1-f1.yaml" \
  -f "$PULSE_PREP_ROOT/deployments/compose.portal.yaml" \
  -f "$PULSE_RBAC_ROOT/deployments/compose.rbac.yaml" \
  up -d --no-deps --no-build backend frontend
```

Default overlay mode — enforce. Compat использовался только до activation;
его повторный запуск после activation отвергается новым backend. Сохранены
worktrees, старые образы и PostgreSQL volume. ML/Data/PostgreSQL не
пересоздавались и не перезапускались. File/cohort/collection synthetic job
режимы остаются off; `ML_AUTORUN_ENABLED=false`. Штатный сбор существующих
источников продолжает работать по прежним настройкам.

## Проверки перехода

Полный private `pg_dump` после остановки frontend/API:75 148 121байт,
SHA256 `cff53e1b6f6e5f73c043d902f5abf09c5a4b914f450da20b5fba9c69145e8ab3`.
Backup находится в workspace-data/backups/rbac-enable-20261024T003733Z/,
права каталога0700, dump0600. Он содержит credentials/identity и не является
публичным артефактом. Восстановление проверено в отдельной disposable test БД:
все28исходных таблиц совпали по counts и digest всех строк. Migration11→16,
повтор Apply, activation и её повтор прошли сначала на этой копии. До
изменения PREP подтверждены отсутствие running ML и активных source leases.

После PREP migration исходные колонки27таблиц совпали полностью
(auth_session исключён из дальнейшей сверки из-за преднамеренной ревокации;
для auth_user после входов исключён только last_login). После возобновления
сервиса проверены:

- 23таблицы без изменений исходных полей, включая пользователей, scope,
  password hashes, скважины, результаты, снимки и идентификационные связи.
- Все1 104 003исходные строки telemetry_measurement сверены по точному
  текстовому ключу и digest:missing0/changed0. К снимку сравнения добавилось
  1600новых строк штатного сборщика; их значения не являются ML-приёмкой.
- Все10 285исходных collection log строк сохранены; IDs/config/encrypted
  secrets трёх источников неизменны. Их рабочие watermarks/poll/lease поля
  закономерно продвигаются при сборе.
- 320исходных audit строк в действующем сроке хранения не изменились.
  Две старые записи16.10 удалены прежней семидневной политикой
  `RecordAudit` при новом входе; обе есть в pre-cutover backup. Политика audit
  не менялась и строки не восстанавливались поверх штатной очистки.

Persisted activation сохранила8аккаунтов (4активных),3начальные роли и
8прямых назначений. Старые сеансы удалены атомарно; новые probe sessions
завершены, включая один точно идентифицированный сеанс прерванной проверки.
Роли/назначения/состав групп в working smoke не изменялись.

Actual portal Chrome:4входа PASS, page errors0. Администратор69разрешений,
технолог21, наблюдатель13 — видят прежние100скважин фонда; ограниченный
наблюдатель13 —0, чужая скважина404. Неуполномоченным `/auth/roles` возвращает403.
Форма роли показывает ресурсные Select и MultiSelect без checkbox matrix;
server Preview200 для wells.read/wells.export/users.read. Apply не выполнялся,
список содержит только3начальные роли. Health/DBok, ML health200;
file-check capability `enabled=false, mode=off`.

Docker frontend build заново выполнил127tests PASS и TypeScript/Vite build.
Полные прежние проверки RBAC source и6реальных функциональных сценариев
переиспользованы: продуктовый код при включении не менялся. Runtime evidence
и операционные reproducer scripts находятся во внешнем локальном task-архиве
`tasks/workspace/rbac-enable-2026-10-24/`; standalone build/test от него не зависят.

## Восстановление

После activation допустим restart/rollback только на RBAC-capable backend
с той же schema policy и режимомenforce, frontend — capability-aware. Старые
`:o1-f1` backend binaries и прежние PREP-only команды для этого состояния не
используются. `docker restart` текущих контейнеров сохраняет новый mode/image.
Перед rebuild проверьте, что context указывает на принятый RBAC source.

Переход обратно к schema11/15 требует остановленного приложения и восстановления
целого согласованного pre-cutover backup; он потеряет последующие writes и
требует отдельного решения оператора. Автоматического down/drop/flatten или
compat downgrade нет. PostgreSQL volumes не удаляются. Подробная процедура —
[RBAC activation/recovery](rbac.md#включение-и-восстановление).
