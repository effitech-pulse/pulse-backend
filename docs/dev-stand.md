# Постоянный локальный dev-стенд

Изолированный Compose project `pulse-devstand` предназначен для ручных проверок
изменяемого приложения на синтетическом `dev100-v1`. PREP/ANA и промысловые источники
имеют другие проекты, volumes и hostname. Оценка научного качества модели здесь
не проводится. C4: [редактируемая схема](diagrams/dev-stand.drawio).

Основной адрес: **http://pulse-dev.localhost:8118/**. Если инструмент не разрешает
`*.localhost`, используйте `curl --resolve pulse-dev.localhost:8118:127.0.0.1`.
Не заменяйте browser hostname на `127.0.0.1`: host-only cookie изолирует PREP/ANA.
Диагностические loopback адреса: API8058, PostgreSQL56679, Data8098, Grafana3318.
Superset имеет только внутренний порт; доступ через `/bi/` с текущим входом Pulse.
Нативная BI cookie `pulse_dev_bi_session` имеет Path `/bi`, HttpOnly, SameSite Strict.
Nginx расширяет Path только Pulse cookie с `/api/v1` до `/`, включая logout.
API upstream разрешается Docker DNS динамически (valid10s), поэтому recreate
backend не требует restart frontend; исходный URI/query и proxy security headers
сохраняются.

## Подготовка и воспроизводимость

Нужны Docker Desktop (arm64), выделенная RAM≥16GiB, свободный диск≥8GiB, Python3.11+
и шесть checkout исходников. Перед запуском preflight измеряет текущий Docker RSS:
чужие контейнеры + полные caps core/BI/O2 + минимум2GiB свободного резерва.
Уже работающие own services заменяются их caps и не учитываются дважды;
неизвестная метрика блокирует запуск. Backend/FE/Data собираются из выделенных веток;
ML/model/contracts подключаются явными build contexts. Model и contracts являются
библиотеками, отдельных контейнеров у них нет. Команды исполняются из backend.

```sh
python3 deployments/dev/init-private.py --private-dir /absolute/private/devstand \
  --backend-dir "$PWD" --frontend-dir /absolute/pulse-frontend \
  --data-dir /absolute/pulse-data --ml-dir /absolute/pulse-ml-service \
  --model-dir /absolute/pulse-model --contracts-dir /absolute/pulse-contracts \
  --models-dir /absolute/workspace-data/models
export PULSE_DEV_ENV=/absolute/private/devstand/dev.env
./deployments/dev/dev.sh preflight
./deployments/dev/dev.sh build
./deployments/dev/dev.sh seed
./deployments/dev/dev.sh up
./deployments/dev/dev.sh bi-refresh
./deployments/dev/dev.sh observability-up
./deployments/dev/dev.sh smoke
# После завершения actual acceptance и фиксации исходников:
./deployments/dev/dev.sh freeze
```

`init-private.py` отказывает при существующем каталоге. Секреты и private keys
создаются однократно0600, каталог0700. `accounts.json` содержит10 логинов/паролей;
он создаётся seed CLI и не включается в Git. Не выводите `docker compose config`
без `--quiet`: его environment содержит секреты. `source-lock.json` сохраняет SHA,
digest diff/untracked и безопасный inventory. Финальный release фиксирует также
текущие выбранные service image refs/IDs/platform всех core/BI/O2, установленные
Python версии и SHA256 effective Compose configuration вместе с file secrets.
Resolved environment и содержимое secrets в release-lock не сохраняются.
Смена ref, повторное назначение tag или изменение конфигурации блокирует запуск. Запрещён автоматический pull
плавающих тегов. Два dependency-base тега `o1-f1` проверяются по полному immutable
local ID; текущие Data/ML/model/contracts устанавливаются заново в новые final
images. Старые package source directories удаляются перед COPY; собственные
пакеты uninstall/reinstall, зависимости OTel1.38 устанавливаются под constraints.
Go, Node, Nginx, distroless, PG, Superset и O2 имеют точные pin.

Миграция22 и seed выполняются **только** явной `seed`: сначала отдельная схема
`dev_stand`, migrate, затем scaffold/domain/verify. До manifest ready `up` запускает
только собственный PG и сообщает initialization. После создания/recreate PG команда
`up` сначала ждёт own-container healthy и успешный `SELECT 1` (до40попыток
с интервалом3с), затем читает manifest. При недоступной БД завершает запуск
с явным сообщением PostgreSQL unavailable; автоматического seed нет.
Повтор ready seed — no-op; он не
возвращает изменённые пользователем пароли/профили/оборудование к исходному виду.
`up`, restart и `down` не выполняют migrate/seed/reset/BI publication.
После проверки ready manifest `up` обновляет статистику десяти небольших таблиц
авторизации перед запуском core. Повторить это отдельно можно командой
`./deployments/dev/dev.sh analyze-auth`: она требует ready target и не запускает
сервисы. ANALYZE ограничен схемой `dev_stand`, lock timeout2с и statement timeout15с;
ошибка останавливает `up` до запуска core. Telemetry/domain tables не сканируются.
Dev backend передаёт `jit=off` при создании каждого PostgreSQL-соединения, чтобы
избежать JIT-компиляции коротких запросов авторизации. Глобальная настройка PG,
права и свежие проверки сессии/полномочий остаются прежними. Для применения
DSN требуется recreate backend; restart существующего контейнера его не меняет.

После первой успешной `bi-refresh` команда `up` возобновляет имеющиеся BI сервисы
без bootstrap. После `observability-up` diagnostics также возобновляется, если
watchdog не зафиксировал cutoff. `down` сохраняет все volumes; `-v` не используется.

`bi-refresh` выполняется под отдельным lock: останавливает own Superset/gateway,
экспортирует новый snapshot и переключает BI projection. Существующая metadata
не переинициализируется; пользовательские charts/layout сохраняются. Receipt
заменяется атомарно после готовности обоих сервисов. Ошибка export/load/start
возвращает прежние pointer/views и ранее работающие BI services. Ошибка первой
публикации оставляет BI явно недоступным, без receipt. При невозможности rollback
receipt переносится в `bi-publication.recovery-required`; автоматический `up`
не возобновляет неопределённую публикацию. Raw lifecycle logs остаются private0600.

Superset/gateway имеют отдельные healthchecks: native `/bi/health` возвращает
ожидаемый403 `Pulse session required` (HTML либо точный JSON error-handler signature), gateway `/bi/pulse-session` —401 с точным
JSON auth-отказом. Probes не передают cookie/proof и не обходят authorization;
проверка DB и реальной сессии выполняется отдельно. Для `rbac_v1` BI требует
fresh personal session и `analytics.read`; deprecated role сохраняется в identity.


## Что проверяется вручную

| Возможность | Режим и данные |
| --- | --- |
| Личный вход, люди/права | 10 personas; реальные локальные sessions/RBAC, разные НГДУ/ЦДНГ |
| Фонд, паспорта, работы, события | Общие100 Pulse PK2001–2100, mutable PostgreSQL, штатные операции/receipts |
| Уведомления | Персональный read state; F4 включается seed отдельно |
| Суточный дебит | 365availabledays, query≤90, `dev_synthetic`, нули/null сохраняются |
| Телеметрия | 90дней×13каналов, Data RO views, fixed as_of2026-10-26T00:00Z |
| ML | Настоящий gRPC сервис и модели:ro; autorun выключен; ответ модели не подменяется |
| BI | Отдельная frozen7UTCday projection `dev_test/dev_seed_v2/sampled_hourly`; live ACL на каждый запрос |
| O2 | Собственные stores и ограниченные очереди; диагностика может теряться при outage/restart |
| Q1/C1/C2 | Отдельные конечные synthetic runs; main portal по умолчанию не включает jobs |

Нормальная остановка сохраняет F_out/токи/дебит0. Явный NULL, отсутствующая точка и
frozen интервал различаются. Sensor markers очищаются до агрегации; уставки в BI
не попадают. Новый reader не загружает `.env`, не подключает archive и не генерирует
вторые ряды. У него SELECT только dev_dataset.registry/telemetry/identity; auth,
journal и receipts не доступны. Export читает одну PG REPEATABLE READ READ ONLY
транзакцию, проверяет bindings и публикует private manifest последним.

BI loader пишет только pulse_dev_bi; pulse_dev доступна отдельной read-only ролью.
Он не вызывает PREP replace_catalog. Mutable archive/revision не инвалидируют весь
BI; target/cohort/external drift закрывает доступ. Три curated views и statement
45s ограничивают native reader; SQL/AST/XML/proof/CSRF/RLS guards сохранены.
Источник журнала закрыт для reader: BI journal пуст и явно обозначен как недоступный,
что не означает отсутствие отказов. Refresh создаёт новую immutable версию и
атомарно переключает pointer; пользовательские chart/dashboard IDs/layout остаются.
Несохранённые Explore формы имеют SimpleCache TTL300s и могут теряться при restart.

## Наблюдаемость и ресурсы

Core+BI+O2 caps укладываются в12GiB. Эти caps являются admission budget, а не
измеренным RSS/SLO. Loki retention168h, Tempo72h, Prometheus15d/256MB; Grafana имеет
собственный persistent volume и private пароль, обновления/reporting выключены.
Collector принимает только принятый privacy allowlist; Docker socket не монтируется.
Producer log/offset volumes — bounded tmpfs, поэтому возможны потери/повторы логов.

Watchdog каждые300s измеряет только собственные stores. При hostfree<8GiB,
own O2growth≥2GiB или невозможности измерения он останавливает собственные O2 stores
и запрещает BI refresh. Приложение/PG продолжают работать. Cutoff latched; после
устранения причины восстановление только `dev.sh observability-recover`.
Global prune и автоматический reset запрещены. `status` показывает runtime и cutoff.

## Backup, восстановление и reset

```sh
./deployments/dev/dev.sh backup
./deployments/dev/dev.sh restore --backup-dir /private/backups/ID \
  --restore-project pulse-devstand-restore-UNIQUE --port 56789
```

Backup останавливает own writers/BI, создаёт проверяемые custom-format dumps трёх
DB и private artifacts, затем возобновляет ранее работающие сервисы. Active jobs
надо quiesce отдельно; backup отказывает при active own jobs label. Он сохраняет
source lock, credentials, snapshots и keys. Restore разрешён только в новый own
project/volume, сверяет checksums и не трогает source stand. После восстановления
возвращаются least-privilege grants и статистика таблиц авторизации (ANALYZE);
порт принадлежит отдельной PG копии. Для
полной проверки login используйте отдельные app endpoints/ports этой копии.

`reset` требует `--confirm-target` с точным UUID, `--backup-dir` с проверенным
backup не старше1часа и повторённый `--confirm-volume NAME` для **всех** own volumes.
Проверяются live target и Compose labels. Без полного exact подтверждения команда
отказывает. Restore в отдельную копию предпочтителен для проверки backup.

## Конечные synthetic jobs

Main portal оставляет Q1/C1/C2 выключенными. Перед отдельным jobs run остановите
O2, чтобы суммарные caps core+BI+selectedjobs оставались около11.91GiB (лимит14GiB).
Профили запускаются поочерёдно в своих project/DB/schema/vhost/worker identity:

```sh
./deployments/dev/dev.sh observability-down
./deployments/dev/dev.sh jobs-new-run q1 --lifetime 3600
# Команда печатает новый абсолютный RUN_DIR; сохраните его.
bash deployments/dev/jobs.sh up "$RUN_DIR"
bash deployments/dev/jobs.sh smoke "$RUN_DIR"
bash deployments/dev/jobs.sh status "$RUN_DIR"
bash deployments/dev/jobs.sh restart-worker "$RUN_DIR"
bash deployments/dev/jobs.sh down "$RUN_DIR"
# После down создайте отдельный fresh run для q2-cohort или q2-collection.
./deployments/dev/dev.sh observability-up
```

`new-run` создаёт новый finite guard, по умолчанию1час. Истёкший run не стартует и
не продлевается; renewal — только явный новый run с сохранением старых DB/results.
`down` не использует `-v`. True ML bundle pin проверяется фактическим descriptor;
ошибка модели остаётся реальной ошибкой. Guard является отдельным Linux Go binary,
поэтому distroless backend не получает shell. Jobs admin session-token приватный0600
и конечный; внутренний synthetic local/compat realm отделён от core local/enforce.
Actual поддержка каждого профиля фиксируется отдельно от core/BI health.


Внутренний Gunicorn принимает поле signed identity до65536байт: полный modern
principal текущих10personas даёт proof11059–27476байт. Permission/source/scope
поля не сокращаются. Значение выше лимита отклоняется431 до native hook; лимиты
числа полей, browser ingress/body, HMAC и fresh ACL остаются действующими.

## Live dev100: явная активация и отдельный upstream

Live — opt-in профиль `live`; обычный `up` его не включает. Q1/C1/C2 и ML autorun
остаются OFF. Producer использует тот же закреплённый `PULSE_DATA_IMAGE`, что RO
Data HTTP, с лимитами256MiB/1CPU/log10MiB×3 и `restart: no`. Унаследованный HTTP healthcheck
Data image отключён для producer без HTTP-сервера; свежий host lease, ticks и
committed watermark остаются источником его состояния. Новый приём телеметрии
идёт только `producer → dev_ingress → Data HTTP RO → Connector → operational PG`.
Producer не получает app/admin DSN и не пишет operational telemetry, auth, passports
или model results. Старый seed и ручная история сохраняются.

Перед изменением работающего target сохраните private env/release-lock и проверенный
backup; новый candidate lock/images выбираются явно. Не редактируйте frozen source
и не запускайте seed ради обновления views. В приватный0600 env добавляются:

```sh
# Новый отдельный32-byte random hex; не совпадает с app/reader/BI credentials.
PULSE_LIVE_WRITER_PASSWORD=REPLACE_64_LOWERCASE_HEX
DEV_LIVE_COHORT_SHA256=REPLACE_FROZEN_MANIFEST_COHORT_HASH
DEV_LIVE_RECIPE_SHA256=e776e23b7ee457dc970525d0515d039269d57810a608af8cbbcda92a09173072
```

`init-private.py` генерирует независимый password для новых targets, но cohort остаётся
пустым до проверки manifest. Compose передаёт producer только writer DSN роли
`pulse_dev_live_writer`, target/cohort/recipe и synthetic opt-in. HTTP по-прежнему
использует `pulse_dev_reader`/`DEV_DATA_READ_DSN`; writer password туда не передаётся.
Views и RLS публикует backend CLI после явной migration25:

```sh
./deployments/dev/dev.sh live-prepare
./deployments/dev/dev.sh live-up
./deployments/dev/dev.sh live-status
./deployments/dev/dev.sh live-down
```

`live-prepare` требует existing ready target и preflight, создаёт/ротирует только
отдельную nonprivileged writer-role, явно применяет migrations и вызывает
`devseed --phase live` с target/reader/writer/recipe. Эта фаза не запускает
scaffold/domain и не пересоздаёт accounts, telemetry или equipment. Live binding
закрывается при drift exact100 membership/externalIDs; mutable watermark не меняет
frozen identity. Новый Data reader требует опубликованные live views.

Перед первым стартом допустим явный bounded bootstrap до времени не дальше48часов
после seed cutoff: `python -m utils.telemetry_emulator.dev_live --once
--bootstrap-until <UTC ISO>` в writer-only Data окружении. Каждый вызов максимум1000
строк; повторять до нужного committed_until. Это отдельная guarded операция после
backup/preflight, а не автоматический reseed при `up`. Обычный restart догоняет
не более24часов, больший пропуск отмечает `skipped_until`. Историческая дозагрузка
ради model score не запускается без измеренного требования реального Upload.

Host `live_guard.py` читает только READ ONLY агрегаты собственного PG по Compose
labels, exact target/cohort/recipe и source
`d6fd225b2de0d403c088a2f801f1a94e`. Guard останавливает только `data-producer` при
450000 operational rows этого Connector, upstream relation≥1.5GiB, свободном
диске<8GiB или недоступной метрике. Operational prune отсутствует. Подсчёт source
консервативно включает все его старые rows; seed имеет отдельный source и не удаляется.
Upstream producer дополнительно проверяет свой450000rows/1.5GiB cap и retention14d.

Safe heartbeat содержит только time, target/cohort/recipe/source и агрегаты; он
публикуется в private `live/guard.json` атомарно0600. Только этот0700 подкаталог
смонтирован в producer RO, весь private directory и app secrets не монтируются.
Producer перед каждым tick проверяет heartbeat возрастом≤60с и завершается при
его отсутствии/stale/чужом binding/cutoff. Если host guard погибнет, новые ticks
прекратятся после истечения lease. При недоступном Docker stop guard сохраняет
cutoff и повторяет только own producer stop после восстановления engine.

Cutoff latched; обычный `live-up` не снимает его. После проверки причины оператор
явно выполняет `live-recover`: stop own producer/guard, preflight, снятие latch,
повторная проверка условий перед стартом. При сохраняющейся проблеме старт снова
запрещён. `live-down` безопасно останавливает только live; `down` включает live
профиль в удаляемые own containers, volumes сохраняются.

Backup quiesces также `data-producer`; полный `pulse_dev` dump включает upstream
rows/state. Restore создаёт отдельный own project/volume и optional writer identity,
но не включает producer автоматически. После restore least-privilege live grants
нужно явно перепубликовать поддержанным `devseed --phase live` для restored target.
Возврат старого release: сначала `live-down`, затем прежние согласованные
image/env/source locks; additive schema остаётся. Frozen Data compatibility требует
прежних views и reader image. Не удаляйте upstream/seed/history для rollback.

Preflight/freeze учитывают profile live в memory reservation и exact service image
refs/config digest, даже если он не активен. Дополнительные256MiB не поднимаются
путём молчаливого увеличения других caps; неизвестный headroom запрещает запуск.
Локальные проверки runtime: `python3 -m unittest discover -s deployments/dev
-p 'test_*.py'`, `bash -n deployments/dev/dev.sh deployments/dev/init-db.sh
 deployments/dev/prepare-live-role.sh`. Actual producer→HTTP→Connector, checksum,
ресурсы, restore и работа deployed model подтверждаются отдельно перед freeze.

## Stand seed: revised30 storage compatibility

Новый `stand-seed-v1` путь использует layout `stand-storage-ack-v2`: неизменяемая
`stand_seed_ingress.live_measurement` хранит прежние19 каналов, а первый ACK
создаётся в отдельной `measurement_ack` с raw32 SHA256, PK по target/well/time и
FK cascade к payload. Operational insert, exact content/ownership proof, ACK,
collection log, cursor и lease остаются одной транзакцией. Повторная страница
не обновляет ни payload, ни существующий ACK. Удержанный input не удаляется;
release hold остаётся закрыт до отдельного immutable-capture adapter.

Это уточнение ещё не применённой к dev migration30 поверх29. Fresh upgrade и
повторное применение проверяют PK/FK/hash CHECK/RLS/enabled ACK guard и отсутствие
старых inline ACK columns. Старая изолированная30 с inline ACK несовместима:
миграция останавливается, автоматического conversion/backfill нет. Архивные
fixtures и их binary/receipts сохраняются отдельно. Предыдущий stand ACK writer
несовместим с новой layout; обычные legacy/dev100 пути не переключаются ею.

Producer получает только fixed-target `stand_seed_dataset.producer_budget`
(target, recipe, logical measurement count, суммарные bytes payload+ACK). Reader
сохраняет прежние4 views, без доступа к budget и ingress ledger. Проверка binding
и registry материализуется в ограниченных внутренних CTE, чтобы fresh/no-stats
чтение не повторяло её для каждого измерения; HTTP/values/identity не меняются.

6GiB upstream cap относится к **сумме payload+ledger** со всеми indexes/TOAST/aux;
6,000,000 logical keys считаются один раз. Operational copy имеет свой прежний cap.
Остаются90d/hour +24h/minute,4,296,000 transient keys/copy,1.35 margin и13GiB резервов
плюс actual backup. Forecast отдельно проверяет projected размер каждой копии и
combined host free. Первый ACK больше не удваивает широкую payload row, но это
не обещание вместимости: перед apply нужен fresh native producer→HTTP→Connector,
first-ACK/replay и реальный disk/resource proof на согласованных source SHA.

Test/operator receipt schema2 содержит payload, ACK и их суммарный upstream,
флаги доступности counts/sizes и table-update/vacuum statistics со свойственным им
lag. Full readback использует один REPEATABLE READ READ ONLY snapshot и общий5s
context; страницы proof≤512 с PK lookups. Неуспешный proof не сериализует неизвестные
counts как нули и не заменяет прошлую failed receipt.

Перед возвратом предыдущего release остановите только own stand producer,
collection и retention, верните прежние config/image/cohort/BI pointers. Revised30
можно оставить после проверки generic compatibility; старый stand ACK binary не
запускается на ней. Restore — в новый own target из проверенного backup. Не удаляйте
новые payload/ACK/объекты автоматически после частичного seed; явное разрешение
runtime apply и принятый capacity gate остаются обязательными.

### Stand seed: separate owner provisioning and ordinary application

`bootstrap.OpenStandSeedOwner(ctx, app, StandSeedOwnerOptions{ProfileFile: path})`
opens an explicit private owner pool only for an operator command. The personal
operator context comes from the existing application Login/Identify flow; the
owner profile never creates an actor. API keeps its ordinary application DSN.
Owner/maintenance credentials must never be mounted into API.

The protected regular0600 owner JSON has required fields `database_url`,
`database`, `schema` (`dev_stand`), `owner_role`, `app_role`, `maintenance_role`,
`ua_profile_file`, `policy_version`, `activation_generation`, `target_id`,
`plan_sha256`, `recipe_sha256`. The existing protected UA profile supplies the
expected database/application/maintenance identities. Both actual connections
must prove the same database using a temporary advisory nonce. No app ownership,
CREATE, role membership or maintenance execution privilege is introduced.

After explicit apply admission and a fresh runtime lock, migrate to30, open the
owner handle, and call `ProvisionStandSeedApplication(ctx,target,plan.Fingerprint)`
**before** ordinary application manifest/catalog writes. This grants only exact
target/plan RLS and the required columns. Reapply rejects unexpected grants or
policies. The immutable existing owned1000 capture is `stand-seed-v1`; aggregate
1100 is `stand-fleet-v1`. No second capture alias is created.

Then `NewStandSeedUpstream(ctx,app,owner,target,plan,options)` takes the same app
repository, the bounded owner publisher, and `StandSeedUpstreamOptions` with
`HandoffDirectory`, credential-free `DataEndpointURI`, and `RecipeSHA256`.
The handoff directory must already be private0700 and fresh empty or contain the
original complete bundle. `Publish(ctx)` prepares its owned source using ordinary
application mutations, then atomically publishes through the owner transaction.
Fresh dedicated credentials are stored in exclusive0600 `reader.dsn`/`writer.dsn`;
`pending.json` and `binding.json` preserve original identity on retries. Existing
unowned roles, missing/replaced bundle files and changed identities fail closed;
passwords are never reset. Publication reports `published_unverified`: the
operator must still verify Data-side endpoint connectivity, binding/layout and
same database identity before admitting Data. The URI accepts only explicit
PostgreSQL endpoint, `sslmode`, and optional `connect_timeout`, never credentials
or query connection overrides. Close the owner handle after each bounded command.

`Services(ctx)` returns the existing ordinary `StandSeedCollection`, retention
and handoff ports; it creates no alternate collector. Collect history while the
binding remains `backfill`, which blocks the existing API scheduler. A caught-up
collection report does **not** hand off or approve retention. Keep retention
disabled until all Task6 input captures and completed capture release guards are
durable, and the correct1100 API activation is complete. Only then explicitly
call `HandoffStandSeedCollection`, journal `BeginStandSeedOperation` for
`retention:stand-retention-v1`, and `ApproveStandSeedRetention` with
`RetentionPolicy()`. The owner-only Task6 installer is injected through
`WithCaptureGuardInstaller` and invoked by `InstallCaptureGuard`; capture and
checkpoint operations continue through app.

The optional API retention hook requires `STAND_SEED_TARGET_ID`, local/enforce
cohort `stand-fleet-v1`, and `DAILY_FLOW_MODE=stand_synthetic`. It uses the app
repository and existing system-collect principal, one batch of at most1000 per
minute, only after exact live handoff and approved retention receipts. Shutdown
cancels and waits before closing the application pool. API receives no owner
pool. The release startup must call `buildStandSeedRetention` only after successful
startup and close its callback before the pool; this wiring must be merged with
the current daily-flow provider rather than replacing startup files.
