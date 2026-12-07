# ANA-02 · изолированный Superset pilot

Throwaway synthetic-only full authenticated UI Superset 6.1.0 внутри Pulse.
Этот runtime не меняет Go API, его миграции, production auth или ANA-01 builder.
Содержимое каталога автономно; внешняя папка задач для запуска не требуется.

## Подготовка

Нужны Docker Compose, Python 3.11+, отдельный PostgreSQL и готовый Pulse frontend
`dist`. Сначала в отдельной сети `pulse-ana02` подготовьте три отдельные БД:
`pulse_app` для отдельного Pulse API, `superset_pilot` для metadata и
`pulse_bi_pilot` для synthetic витрин. Создайте login `pulse_bi_reader` с отдельным
случайным паролем без superuser/createdb/createrole. В `pulse_bi_pilot` от имени
владельца выполните `init-data.sql`; он создаёт только synthetic 100 скважин,
витрины и SELECT grants. Reader не имеет доступа к исходным таблицам.

Отдельный Pulse API должен слушать `127.0.0.1:8036`, использовать `AUTH_MODE=local`,
`AUTH_COOKIE_SECURE=false`, `APP_SCOPE=research`, собственную БД `pulse_app` и
synthetic registry IDs 1–100: ID1–50 НГДУ/цех900, ID51–100 НГДУ/цех901,
fund_type=operational. Пользователей создавайте штатным Pulse bootstrap;
technologist scopes разделяются по900/901. Старые 8088/8018/рабочие БД не нужны.

Создайте приватный shell env файл с mode0600 вне Git. Значения секретов должны
быть случайными; минимум32 символа для gateway secret и Superset SECRET_KEY.
URI правильно percent-encode пароли; metadata login не используется для data.

```sh
PULSE_BI_NETWORK=pulse-ana02
PULSE_API_URL=http://127.0.0.1:8036
SUPERSET_URL=http://127.0.0.1:8097
PULSE_FE_DIST=/absolute/path/to/pulse-frontend/dist
PULSE_BI_GATEWAY_SECRET='<random server-only secret>'
SUPERSET_SECRET_KEY='<different random secret>'
SUPERSET_DATABASE_URI='postgresql+psycopg2://metadata_owner:password@postgres:5432/superset_pilot'
PULSE_BI_DATA_URI='postgresql+psycopg2://pulse_bi_reader:password@postgres:5432/pulse_bi_pilot'
```

`postgres` в URI — доступное по Docker network имя именно отдельного PostgreSQL.
Не коммитьте реальный env и не передавайте секреты аргументами команд.

## Запуск

Из корня checkout:

```sh
test/runtime/superset_pilot/run.sh /absolute/path/to/private-runtime.env
```

Скрипт собирает pinned официальный image с psycopg2-binary2.9.10, явно мигрирует
только metadata Superset, синхронизирует native permissions, регистрирует две
витрины и запускает BI8097/gateway8096. Откройте `http://127.0.0.1:8096/` и войдите
в Pulse технологом. В Analytics iframe открывает `/bi/dashboard/list/`;
Explore открывается без standalone, сохраняет native Run/Save/visual controls.
`run.sh` выполняется в foreground; Pulse API запускается отдельно.

Для диагностики стадии можно повторить отдельные команды из `run.sh`.
`bootstrap.py` идемпотентен и не создаёт Superset Admin или общий web login.
Gamma+PilotCurated выдаются каждому допустимому Pulse аккаунту; curated-role
содержит только datasource_access двух datasets. Superset Admin права Pulse admin
не наследует. Нельзя регистрировать произвольные datasets или использовать SQLLab.

## Авторизация и данные

Каждый `/bi/*` gateway заново вызывает Pulse auth/me → server-filtered wells
(active_only=false) → auth/me и сравнивает principal до/после. Список ID
пересекается с fixture1–100. Нет auth cache. Все входящие identity/proxy headers
заменяются доверенными; Pulse cookie передаётся только Pulse. Gateway расширяет
Path только pulse_session Set-Cookie ответа API до `/` на этой изолированной
origin, включая logout, сохраняя остальные атрибуты.

Передаваемый `X-Pulse-Proof` подписан HMAC-SHA256 серверным секретом и связывает
identity с method, полным исходным path/query и временем (срок15с). Superset hook
до native auth/CSRF проверяет proof на каждом запросе, завершает старую Flask
identity и привязывает текущий Pulse account. Прямой8097 без proof отвергается.
Native CSRF, SameSite=Strict, HttpOnly и same-origin iframe сохраняются.
При смене аккаунта либо authority hash (включая scope и IDs) hook очищает всю
native Flask session: прежний CSRF token инвалидируется. Первая mutation после
смены authority получает409 и требует reload Analytics; GET выдаёт новый token.

RLS hook выдаёт native-compatible `{id,group_key,clause}` на каждый запрос:
`well_id IN (validated IDs)` либо `1=0`. group_key содержит hash полного текущего
principal и разрешённых IDs; shared mutable RLS roles не используются. Поддерживаемый `SQL_QUERY_MUTATOR` проверяет AST каждого final SQL, включая
chart/filter/export: PostgreSQL функции исполнения вложенного SQL/XML, а также
штатный upstream denylist запрещены, включая quoted/schema-qualified calls.
`init-data.sql` дополнительно отзывает PUBLIC EXECUTE у XML SQL helpers только
в отдельной BI БД. Это предотвращает обход outer RLS через query_to_xml и аналоги.
Async queries выключены. Все HTTP private responses no-store; query/data caches
выключены. Только native ephemeral Explore/filter form state живёт до300с в
SimpleCache, query results/identity там не сохраняются.

`GET /bi/pulse-session` проверяет текущий Pulse доступ и отдаёт минимальный JSON
`{allowed:true,account_id,role}`, без запроса к Superset; frontend использует его
для удаления iframe после logout/отзыва. Нет cookie/отозванный сеанс →401,
недопустимая роль/legacy →403, недоступный Pulse authorization/catalog →503.

Два datasets: `curated.telemetry_hourly` (почасовая телеметрия,168точек/скважину)
и `curated.incidents_aggregate` (отказы с well_id). Поля имеют русские подписи;
метрики количества скважин/отказов и средних частоты/температуры/давления/вибрации/
синтетического риска сертифицированы как демонстрационные формулы.
Риск не является выводом ML и не служит научной оценкой модели.

Полные default/dark themes наследуют upstream tokens и дополняются `themes.json`.
Roboto400/500/700 latin+cyrillic поставляется локально с лицензией SIL Open Font License1.1;
Русский language pack собирается при image build из исходного PO pinned версии
в backend MO и frontend JED1.x JSON; перевод не загружается с внешней сети.
Stylesheet добавляется в HTML head, а не в HTTPS-only token fontUrls. Native
navigation остаётся доступной внутри iframe, чтобы не потерять editor controls.
Тема синхронизируется frontend adapter через native system mode без reload.
Защита несохранённых правок при выходе из редактора сохраняется.

## Проверки и остановка

```sh
python3 -m unittest discover -s test/runtime/superset_pilot -p 'test_*.py'
# В pinned image запускаются также native Flask-WTF/sqlglot регрессии:
docker exec pulse-ana02-superset /app/.venv/bin/python -m unittest discover -s /app/pilot -p 'test_*.py'
python3 -m compileall -q test/runtime/superset_pilot
bash -n test/runtime/superset_pilot/run.sh
```

Unit и local HTTP integration проверяют персональный auth, cookie Path, HMAC,
смену аккаунта при старой BI cookie, запрет viewer/legacy/expired, неподделываемые
headers, redirect boundary и пустой RLS. Browser authoring, реальные permission
responses и scope/export требуют запущенного изолированного runtime.

Остановите gateway Ctrl+C и отдельный Pulse API, затем:

```sh
docker compose --env-file /absolute/path/to/private-runtime.env -f test/runtime/superset_pilot/compose.yaml down
```

Это не удаляет PostgreSQL и его данные. Управляйте только ресурсами своего
synthetic-пилота. Production-ready deployment, OIDC, multiworker/async и
scientific acceptance находятся вне области этого throwaway runtime.

## ANA-03 · текущий тестовый набор PREP100

Отдельный `PULSE_BI_MODE=prep_test` использует `compose.real.yaml`, host
`pulse-archive.localhost:8106`, Superset8107 и own API8046. Exact membership
`presentation-v1` и положительные Pulse PK сохраняются; telemetry — sampled_hourly
PREP emulator, журнал может быть пустым. Исходники/контейнеры ANA-02 не меняются.
Provision/load/guard/rollback и границы приёмки: [runbook](../../../docs/superset-real-data.md).
Host Python выбирается через `PULSE_BI_PYTHON` и требует psycopg2.

### Один переключатель темы Pulse

В этом runtime тема выбирается переключателем Pulse. Frontend adapter до boot
задаёт native Superset mode `system`, а `color-scheme` существующего iframe
передаёт тему Pulse штатному media-query listener без reload документа.
Дублирующее native theme submenu скрыто узким CSS-hook `data-menu-id` с суффиксом
`-theme-sub-menu`, чтобы его явный mode не отключал синхронизацию. Native меню
создания и настройки остаются доступны; разрешения и содержимое не меняются.


Modern `principal.access_model=rbac_v1` допускается только с JSON array строк
`permission_keys`, содержащим точный `analytics.read`. Deprecated `role` остаётся
исходной строкой identity (включая viewer), не повышает native Superset privileges.
Отсутствующая модель либо `legacy` сохраняет прежнюю allowlist admin/technologist;
unknown/null model и malformed permissions закрывают доступ. Fresh personal
local/session и auth→scope→auth проверяются на каждом BI запросе; native RLS hook
повторно использует тот же validator. Все пользователи сохраняют Gamma+curated.

Новый фонд: [stand-bi-v1 экспорт, публикация и native отчёты](STAND.md).
Профиль `stand_test` включается явно; старый `dev_test` не меняется автоматически.
