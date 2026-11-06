# Продуктовый отчёт UA и явная обратная связь

Source API описан в [OpenAPI](../api/openapi.json); сбор и историческая доступность —
в [UA collection](ua-collection.md). Нужна явная схема28. Gates по умолчанию
выключены; миграция и эти маршруты не выдают права и не включают сбор.

`GET /api/v1/ua/product?window_days=28` возвращает восемь функций за7/28/90
полных UTC дней, default28. Все три окна рассчитываются из одной read-only
repeatable-read транзакции с одним UTC midnight. Reader получает только метрики,
coverage и статические labels: внутренних subject IDs, contributor bitsets,
raw counts, action splits и исходных объектов в ответе нет. GET не пишет
eligibility, capture, snapshots или reservations. Лимит — два одновременных
отчёта на процесс; перегрузка429, недоступное хранилище503.

Право `ua.product.read` и product gate проверяются с текущей personal enforce
сессией, epoch, tombstone, restore readiness и утверждённой версией policy.
Выборка относится одному серверному непересекающемуся cohort для
`app_scope/cohort_version`; enrollment читателя не выбирает cohort.
Отсутствующая/неоднозначная серверная привязка даёт503. Параметры employee,
org, cohort, action, произвольные даты/as_of, фильтры и export отвергаются.
Доступ к product не даёт доступ к personal tasks/results/usage.

Временное внутреннее отображение авторов включает весь сохранённый90-day
набор eligibility/intents/outcomes/feedback, текущий день и текущих enrolled
участников, включая тех, чья enrollment уже завершилась. Более100 авторов —
503; обрезание, хэширование или замена набора текущими активными запрещены.
Исходы сохраняют исходный cohort и считаются по recorded-day; waiting/unknown —
по accepted-window и состоянию на as_of. Feedback не становится use или eligibility.

Для любой exact cell нужно минимум5 её собственных авторов. При полной
coverage и eligible≥5, но0–4 авторах use, функция имеет state `low_use`:
active/use скрыты, share и outcomes равны null. При неполной coverage или
eligible<5 — `insufficient`. Feedback categories порогуются независимо.
Независимые outcomes не складываются в success total/rate. Сравнения вложенных
окон подавляются до fixed point, приоритет сохранения28→7→90; для event counts
учитываются авторы событий временной полосы, включая авторов, действовавших
и в обоих окнах. Share и aggregate totals скрываются при небезопасных relations.
Все читатели одного состояния получают одну маску независимо от порядка GET.

## Текст политики

Принятый режим — ежедневные rolling отчёты с порогами и закрытыми фильтрами.
Математическая защита любых сравнений публикаций разных дней не обещается:
читатель может сохранять ответы и сравнивать изменения состава/данных.
Этот предел должен быть явно указан в утверждённом организацией тексте notice
и доступной пользователю policy. `UA_POLICY_PATH` содержит утверждённый текст;
backend не переписывает его и не утверждает policy автоматически. Подтверждение
ознакомления не является согласием. Произвольные срезы, overlapping cohorts,
export и drill-down требуют отдельного проектирования.

## Явные сообщения

`POST /api/v1/ua/feedback` принимает только request UUID, category
`missing|difficult|remove`, feature из восьми либо `new_feature`, description1–500
символов и отдельный allow_contact. При false контакт нормализуется в null;
при true требуется явно введённый contact_text1–200, и только тогда сохраняется
текущее отображаемое имя. Login не интерпретируется как контакт. Автоподстановка
ID задач/скважин/событий/сотрудников, контекста и вложений не допускается.

Feedback требует личной enforce сессии, `ua.feedback.submit`, feedback gate
и approved policy, независимо от notice/enrollment/collection. Новый автор
принимается только если общий сохранённый90-day+current набор останется≤100,
под тем же UA serializer lock. Текущая авторизация проверяется до replay;
тот же actor/request/нормализованный payload возвращает200 с прежним receipt,
новый insert201, изменённый payload409, максимум10 новых отправок за UTC день.
Авторизованный replay выполняется до проверки capacity нового insert.

`GET /api/v1/ua/product/feedback` отдаёт явно отправленный текст отдельно от
пороговых category counts; сообщения не раскрывают employee IDs и не связываются
с usage. Cursor зашифрован и привязан к actor/epoch/activation generation,
policy/scope/cohort/limit; TTL30минут, после смены привязки требуется restart.
Read TTL180дней применяется до LIMIT даже при отставшем cleanup. Хранение текста
180дней не продлевает90-day membership product bitsets.

`POST /api/v1/ua/product/feedback/{feedback_id}/close` с request UUID атомарно
стирает contact_text/display_name и возвращает неизменное первое closed_at.
На feedback_id существует ровно один durable first-close receipt. Exact replay
проверяет текущую авторизацию/cohort/tombstone и persisted request conflicts.
Новый незарезервированный UUID для уже закрытого сообщения — no-op без alias row;
первый persisted UUID на другой доступной цели даёт409. Недоступная цель —404.

Subject/time cleanup должен охватывать `ua_feedback.app_scope/cohort_version`
и `ua_feedback_close` (actor_id, feedback_id, closed_at, request_id). Контакт
стирается сразу при close; физический TTL/erasure/restore и нагрузочная приёмка
требуют отдельного завершения maintenance и runtime gates до включения пилота.
