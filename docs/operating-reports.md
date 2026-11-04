# Эксплуатационные интервалы и отчёты

Schema27 добавляет ручные подтверждения эксплуатации независимо от журнала работ,
телеметрии и административных полей active/archive. При первом запуске фонд без
подтверждений показывает «Неизвестно». Ноль частоты не создаёт ремонт или простой.

Интервал `[effective_from,effective_to)` имеет точность микросекунды. Ввод принимает
RFC3339 с явным offset и не более шестью дробными знаками; ответ UTC содержит ровно
шесть знаков. Конец null означает явно подтверждённое продолжение, без срока
годности. Интерфейс должен показывать начало и last_confirmed_at. Эти даты
отделены от recorded_at и дат работы. Каждое изменение требует причины.

Права выдаются отдельно в персональном enforce-сеансе: operating_reports.read
требует wells.read; operating_states.update и operating_reports.export требуют
operating_reports.read. Миграция не расширяет роли и не выдаёт права. Legacy и
compat не подходят. Без work_records.read поле work_ref отсутствует; пропущенное
поле при Correct сохраняет существующую связь, явное null снимает её только при
наличии права. Work ID должен принадлежать той же доступной скважине.

## HTTP

Все пути имеют префикс `/api/v1`, все ответы no-store. Точный wire-контракт
опубликован в [OpenAPI](../api/openapi.json).

| Метод и путь | Назначение |
|---|---|
| GET /operating-reports/capabilities | Текущие возможности, без данных фонда |
| POST /operating-reports/query | current/period, полные итоги и страница строк |
| POST /operating-reports/export | Полный XLSX того же expected_view_id |
| POST /wells/{well_id}/operating-states/query | Timeline, явные gaps и текущее утверждение для формы |
| POST /wells/{well_id}/operating-states/commands | create/transition/close/correct/void |
| GET /wells/{well_id}/operating-states/{interval_id}/history | Audit before/after |

Запрос current без as_of фиксирует серверное время. Period без обеих границ
фиксирует начало текущего месяца МСК→now. Интервал не превышает366 суток и не
включает будущее. Timezone только Europe/Moscow. Лимиты:10000 выбранных скважин,
200000 релевантных записей,200 строк страницы,64KiB JSON и30с на операцию. При
превышении нет частичных итогов. Неизвестные и повторяющиеся JSON keys запрещены.
Все IDs/revisions/counts/microseconds — decimal strings; page_size — число.

Права, технические фонды, APP_SCOPE/cohort и org/ID/search/archive selection
применяются до cap и агрегации. Затем вычисляется состояние, state filter, полные
итоги и группы, сортировка и пагинация. Не более двух non-ID sort keys; числовой well_id всегда последний, максимум три ключа в normalized query. Отчёт за прошлое использует нынешний фонд
и нынешнюю структуру для всего периода. Обязательная подпись: «Текущая доступная
выборка и текущая оргструктура для всего периода». Active=false не исключает
скважину, архив исключён по умолчанию; include_archived разрешает чтение, записи
в архивную скважину дают409.

Публичные ссылки на НГДУ/ЦДНГ используют положительные OperatingID. Технические
неположительные ID synthetic-оргструктуры (например,-900) не образуют публичную
справочную ссылку: соответствующее поле возвращается null и отображается «Не
указано». Скважина сохраняется в текущей разрешённой выборке, exact cohort
membership и итогах. В фильтрах и wire такие технические ID не передаются. Это
ограничение synthetic org metadata; положительные справочные ID и их названия
возвращаются без такого преобразования.


Unknown входит в знаменатель. Периодные часы считаются int64 микросекундами,
округление до двух знаков выполняется только при отображении часов/процентов.
State count за период описывает левый предел конца, current — точный as_of.
Пустой фонд даёт нули и null процентов; весь unknown —0% покрытия.

Для продолжения страницы повторяются normalized_query, expected_view_id и cursor.
Для Excel pagination запрещена. Изменение данных/прав/состава требует refresh;
409 report_changed не возвращает новый файл. XLSX содержит «Сводка» и «Скважины»,
полный набор отфильтрованных строк и готовые серверные значения. IDs и внешний
текст literal; формул и внешних ссылок нет. Перед выдачей буфера повторно
проверяются текущий сеанс, права и source/timeline guard.

Команды сериализуются READ COMMITTED по well/timeline. expected_timeline_revision
защищает всю историю; close/correct/void также требуют interval ID/revision.
request_id — lowercase UUID. После потери ответа повторяется точный envelope с
тем же UUID; другое намерение под тем же UUID даёт409. Transition закрывает open
и создаёт новый интервал атомарно, один timeline revision и два audit events.
Close оставляет unknown после конца; Void сохраняет историю. Correct повторно
подтверждает утверждение и сохраняет пропущенные микросекунды/ссылки.

## Подготовка и восстановление

Миграция выполняется явно через `make migrate`, после backup нужной БД. Отсутствие
schema27 оставляет модуль недоступным (503), без автоматической миграции или
выдачи прав. Перезапуск после явного применения подключает модуль. Существующие
таблицы работ, даты и длительности не преобразуются.

Rollback: отключить новый UI/маршруты или вернуть совместимый бинарник, сохранив
operating_timeline/interval/event/receipt и audit. Автоматического DROP/down нет.
Расширение current schema может препятствовать запуску старого мигратора: не
запускайте его поверх27. Production/live activation выполняется отдельно
оператором; source tests не включают модуль на рабочих стендах.

Проверки: domain rules/96h fixture, repository transactions/races/hidden refs,
HTTP personal grants и stale export, XLSX literal IDs, after-encode revoke.
Capacity fixture запускается отдельно:
`OPERATING_CAPACITY=1 go test ./test/integration -run TestOperatingCapacity -count=1 -v`.
Обычный integration gate пропускает этот повторный тяжёлый замер.
