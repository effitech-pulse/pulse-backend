# Superset — тестовый набор нынешних 100 скважин PREP

ANA-03 использует отдельный контур `pulse-archive.localhost:8106`, Superset
`127.0.0.1:8107`, API `127.0.0.1:8046`. Источник — существующий
`presentation-v1` PREP, `origin=prep_telemetry_emulator`,
`aggregation=sampled_hourly`. Это часовые образцы тестовой телеметрии;
они не являются промышленными архивными измерениями или оценкой ML.
Порты/имя хоста исторически содержат archive, режим данных — `prep_test`.

Реестр содержит ровно сохранённые 100 участников с положительными Pulse PK.
Их внешние отрицательные IDs не публикуются в datasets и не связываются с CH.
Из 1100 строк исходного PREP каталога экспортируется только этот cohort.
Captured cohort revision неизменна; текущая revision паспорта может быть выше
при тех же внешних связях. Сам состав, версия и исходный hash сохраняются.
Нулевой журнал остаётся пустым. Отсутствие incident не означает нормальную работу.

## Provision и загрузка

Оператор создаёт **на отдельном PostgreSQL** собственные БД `pulse_ana03_app`,
`pulse_ana03_bi`, `superset_ana03`, владельцев и reader `pulse_bi_reader`.
У reader нет SUPERUSER/CREATEDB/CREATEROLE/ownership; установите отдельно
`default_transaction_read_only=on` и `statement_timeout='45s'`.
Администратор выполняет `test/runtime/superset_pilot/provision-reader.sql`
только в `pulse_ana03_bi`: роль-владелец BI не может отзывать PUBLIC EXECUTE
системных функций. Loader и gateway проверяют actual function/table privileges;
недоступный helper grant не принимается как успешный REVOKE по одному exit code.
Source PREP accounts, sessions, schema, рабочие ANA-02 БД и charts не копируются.

Примените штатные app migrations с `DATABASE_URL=<own app DSN>`,
`APP_SCOPE=research`, `AUTH_MODE=local`. Затем используйте exporter pulse-data
со source RO credentials и существующим cohort manifest. Семь полных UTC суток,
13 каналов и конечная часовая сетка фиксируются в ready manifest. Выгрузки и env
хранятся вне Git с правами 0700/0600. Конфигурацию не печатайте в logs.

Private env для loader/gateway содержит `PULSE_BI_APP_DSN`, `PULSE_BI_OWNER_DSN`.
Loader принимает только точные имена собственных app/BI БД. Остановите только
ANA-03 gateway перед обновлением или rollback.

```sh
export PULSE_BI_GATEWAY_STOPPED=yes
python test/runtime/superset_pilot/real_data.py /private/snapshot/manifest.json
# Откат к уже сохранённой согласованной паре при остановленном gateway:
python test/runtime/superset_pilot/real_data.py --rollback <previous-snapshot-UUID>
```

Python требует psycopg2; host gateway можно запускать через
`PULSE_BI_PYTHON=/absolute/path/to/python`. Runtime Superset остаётся на pinned
6.1.0 image/Python3.10. Периоды парсятся без зависимости от новых Python API.

Проверяются SHA256 compressed bytes, counts, captured membership hash,
channels hash (канонический JSON UTF8 без ASCII escaping), FK, UUID,
полная уникальная сетка 100×168×13, UTC/units, nullable quality и provenance.
Повреждённые/неполные payload не записываются. Valid zero сохраняется.
Markers/nonfinite/missing имеют NULL value и явное качество; setpoints исключены
producer по канонической схеме. Нет ffill, масштабирования или подмены ML-risk.

BI хранит immutable версии и каталог для rollback. Сначала готовится новая BI
версия, затем в app transaction обновляется собственная копия каталога, затем
одна BI transaction переключает все три view/current pointer. Это две БД,
распределённая транзакция не заявляется. После сбоя между commit gateway
отказывает до повторной загрузки/rollback: snapshot ID и hash app/BI обязаны
совпасть. Staged snapshot сохраняется для проверки; предыдущие views не меняются
при ошибке публикации. Не удаляйте старую версию до успешного recovery rehearsal.

После загрузки штатный `bin/adminuser` создаёт local admin через stdin;
технологов и их funds/NGDU/department scopes создают штатными admin endpoints.
Исходный cohort имеет НГДУ/цех -900; нельзя выдумывать другие реальные НГДУ ради
демонстрации RLS. Ограниченные/пустые scopes проверяются отдельными fixtures.
Auth sessions источника не импортируются. Автоматические ML/collection/file jobs
оставляют выключенными. Own API нужен только для auth и scoped каталога.

## Запуск и доступ

Private runtime env дополнительно задаёт `PULSE_BI_MODE=prep_test`,
`SUPERSET_SECRET_KEY`, `SUPERSET_DATABASE_URI` (own metadata),
`PULSE_BI_DATA_URI` (own BI reader), `PULSE_BI_GATEWAY_SECRET` (отдельный ключ),
`PULSE_API_URL`, `SUPERSET_URL`, `PULSE_FE_DIST`, `PULSE_BI_NETWORK`.
Запускайте `test/runtime/superset_pilot/run.sh /absolute/private/runtime.env`.
Он выбирает `compose.real.yaml`; default без mode остаётся synthetic ANA-02.
При повторном bootstrap существующий dashboard/ID/пользовательские edits
сохраняются. Новый обзор называется «Тестовый набор Pulse».

Разрешены только `curated.wells_registry`, `curated.telemetry_hourly`,
`curated.incidents_journal`. Native authoring доступен через Gamma+PrepCurated;
SQL Lab, database registration и dataset mutations закрыты. Reader имеет SELECT
только трёх views, не private backing tables. Final SQL AST barrier блокирует
вложенные SQL/XML helpers; PUBLIC execute таких helpers отозван только в own BI.

Каждый BI запрос проверяет auth/me → scoped wells с
`active_only=false&archive=all` → auth/me. ID = свежие серверные разрешения ∩
точный cohort, без ограничения «ID≤100». Drift собственного каталога, смена
principal, невалидный сеанс или недоступный guard закрывают доступ.
Фонд, active, archive и права независимы. Frozen API gateway пропускает лишь
чтение реестра/справочников и login/logout/me, блокируя product mutations/jobs.

RLS fingerprint включает principal, scope, IDs, realm, snapshot и catalog hash;
при смене authority native session/CSRF очищается. Cookie хост ANA-03 и native
`pulse_ana03_bi_session` отличаются от ANA-02. Результаты не кэшируются.
`GET /bi/pulse-session` сохраняет прежние allowed/account_id/role и добавляет
prep_test, snapshot_id, start/end (UTC, end exclusive), as_of_date,
origin/aggregation и **scoped** catalog_wells/telemetry_wells. Полный private
manifest и чужие IDs браузеру не передаются.

## Проверки и границы приёмки

```sh
python3 -m unittest discover -s test/runtime/superset_pilot -p 'test_*.py'
python3 -m compileall -q test/runtime/superset_pilot
bash -n test/runtime/superset_pilot/run.sh
# Explicit own-DB rehearsal, gateway stopped, private env loaded:
PULSE_BI_TEST_MANIFEST=/private/snapshot/manifest.json python -m unittest discover \
  -s test/runtime/superset_pilot -p test_pg_snapshot.py
```

Host не заменяет pinned Flask-WTF/sqlglot/Superset checks. Native chart-data,
CSV, scope revoke, authoring, idempotent bootstrap, 20 warm запросов
(p95≤3s/max≤10s) и browser styles проверяются в собранном отдельном runtime.
Фактическое выполнение фиксируется отдельно от наличия исходников.
Обязательные backend gates: make check, own-test-DB make integration, make build.

Принятый style handoff использует существующий знак «Поток», нейтральные
secondary states, Table/Modal tokens и статические modal/table CSS hooks.
Run/Save/Create hooks добавляются только после DOM проверки assembled version.
Pulse palette устанавливается default только для нового PREP realm до первой
пользовательской сессии и явно назначена начальному обзору. Synthetic default и
сохранённый авторский color_scheme не переписываются.
Не выполняйте `down -v`; старый ANA-02 и исходный PREP не требуют rollback.
[C4, две редактируемые страницы](superset-real-data.drawio).
