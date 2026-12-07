# Журнал выполненных работ

Журнал хранит факты работ отдельно от текущего состава оборудования. Ввод архивной
замены сам по себе не меняет паспорт. Намерение `apply_replacement` создаёт факт и
изменяет паспорт одной транзакцией PostgreSQL. HTTP namespace `/api/v1/work-records`
описан типизированными схемами в [OpenAPI](../api/openapi.json).

`WorkRecord` имеет неизменяемые well/source identity/origin/effect и текущие
revision/state. Kind: maintenance, repair, inspection, replacement, other; state:
recorded или voided. Actor — вошедший аккаунт, performer — исторический исполнитель.
Неизвестные даты/длительность сохраняются как null; нулевая длительность допустима.
Даты не позже текущего дня Europe/Moscow, начало не позже окончания.

Source identity — `(well_id, source_namespace, source_record_key)`, точные строковые
ключи до128 символов. Повтор CREATE с тем же материальным содержимым возвращает
существующий факт без повторной замены, даже если старая установка закрыта.
Ожидаемые ревизии и audit metadata не входят в исходный fingerprint. Изменённое
содержимое того же ключа получает409. Новый ключ означает новый факт; SHA файла
служит происхождением, а не business identity. `passport:` зарезервирован сервером:
клиентский CREATE получает422. CORRECT существующей производной записи допускается
с точным work_id и stored identity; mismatch получает409.

Описание работы хранится полностью, до512 Unicode code points. Для work-origin
apply паспортная причина совпадает с описанием до500 символов; для501–512 сервер
использует первые499 символов и «…». Canonical preview и паспортный audit содержат
один краткий текст, а факт работы и fingerprint — полное описание. Обычный
passport-origin ввод сохраняет прежний limit500 без этого преобразования.

CORRECT требует expected_revision/reason; omission сохраняет поле, null очищает,
значение заменяет. Исправление применяется только к сведениям работы. У applied
replacement нельзя изменить kind/даты/slot/IDs/исходный snapshot; паспорт меняется
через прежние явные passport операции. VOID документарный: **«Запись работы
аннулирована. Замена в паспорте сохранена»**. Preview требует подтверждения warning.
Восстановления predecessor и replay архива нет. Две известные границы установки
в один день не представляются действующей схемой; same-day apply отвергается.

Чтение/запись требует local personal session и RBAC enforce. Новые права
`work_records.read → wells.read`; update/history.read/export → read; import → update.
Миграция не выдаёт grants. Apply дополнительно требует equipment read/update.
Архивная скважина допускает документарный факт/correct/void, но не apply.
Права и текущий scope проверяются в PostgreSQL при каждом read/prepare/commit/retry.
Без equipment read server удаляет equipment IDs/snapshots и ставит
`equipment_redacted=true` в detail, history и export. Work history не даёт passport
history.read. Паспортный replace создаёт только минимальный производный факт своей
операции с server identity; это не даёт произвольного доступа к журналу.

Preview приватный, owner-only, TTL30min. Commit принимает digest и UUID в
`Idempotency-Key`. Сохраните тот же UUID/preview/digest при потере ответа или
`commit_outcome_unknown`: durable receipt ищется до generation/expiry/payload.
Другой ключ для consumed preview получает409. GET retired preview получает410.
Успешный no-op тоже потребляет preview. Cancel/expiry удаляют private payload;
receipts/events/keys сохраняются. Receipt всегда требует текущих прав/scope.
Транзакция блокирует actor, UUID, preview, sorted wells/heads и повторяет reducer.
Все work/passport projections/events/links/receipt и payload retirement атомарны.
Таймаут commit5s, SQL4s, lock1s; неизвестный результат COMMIT не объявляется rollback.

Миграция20 аддитивная и создаёт activation `off`. Maintenance CLI
`bin/work-records-activate` принимает единственный JSON stdin:
`{"request_id":"<UUID>","mode":"active"}` или `writes_paused`.
Перед включением оператор проверяет свежую схему, backup/restore, останавливает
старые API и дренирует writes, отдельно согласует grants. Первый active сохраняет
cutoff UUID/время; переходы увеличивают generation. Возврата в off после activation
нет. Off запрещает новые work mutations503, passport работает как прежде. Paused
сохраняет чтение/receipts и запрещает work writes/паспортный replace503. Остальные
паспортные действия прежние. Старые preview после изменения generation получают409.
Deferred constraint после active запрещает новый passport replace без work link.
Откат после первой записи — paused/совместимый binary с сохранением истории;
разрушительного down нет. Восстановление backup требует отдельной maintenance
процедуры, учитывающей все записи после backup.

Excel использует отдельный строгий `work-history-v1`: meta/works/replacements;
mode archive_facts или apply_replacements. Архив — create/correct без replay;
apply — create replacement с одной matching row на row_key, один apply well/slot.
Current export редактируется как archive/correct. History export read-only.
Идентификаторы/ревизии — строки, decimal без float. Blank correct сохраняет,
clear_fields очищает разрешённые nullable поля. Экспорт экранирует formula-like
текст строковыми cells. Исходный XLSX не сохраняется.

Budgets:100 wells,300 works и matching replacements,2MiB compressed,16MiB expanded,
64 ZIP entries,30000 cells. Паспортный формат и его10000-cell cap прежние.
Parse/export10s,1 на actor/2 на process; preview≤2 owner/16 total,1MiB payload и
16MiB total. Admission/storage quotas общие с паспортом; GC startup/каждые5min.
Export использует тот же scoped query/sort по всей выборке, максимум1000 записей
или событий, превышение — явная ошибка без усечения.

В XLSX `meta.correction_reason` — необязательная общая причина пакета≤512 символов.
Материальные CORRECT требуют её заполнения; каждая затронутая строка без неё
получает issue на `meta.correction_reason`, и весь пакет блокируется. Для разных
причин нужны отдельные книги. Preview commands/digest связывают причину с commit,
каждое изменённое событие сохраняет её. Templates/exports оставляют её пустой.
Причина сама по себе не изменяет WorkRecord и не создаёт событие для no-op.
Точная неизменённая CORRECT аннулированной записи допустима только как no-op с
проверкой identity/revisions/authority; материальное изменение получает409
`work_voided`, восстановление не выполняется. Ручной интерфейс не предлагает
исправление аннулированной записи. Оборудование в CORRECT имеет PATCH semantics:
omission сохраняет документные old/new model/serial, null очищает; отсутствие
структурированных полей сохраняет сохранённую неизменяемую связь.
