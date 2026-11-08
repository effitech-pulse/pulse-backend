# Независимая диагностика оборудования

`UploadResult.equipment_diagnostics` — optional typed envelope
`equipment_diagnostics_v1`. Он сохраняется вместе с immutable result ручной,
файловой и когортной проверки, включая настоящий RPC verdict `insufficient`.
Результат ошибки RPC не создаётся. Прежние risk/verdict/counts/tier и правила
создания ML alerts не зависят от этого поля.

Backend проверяет локальные фиксированные policy bytes, schema, source kind,
два ordered detector/evidence, quality, конечность чисел, counts/fractions,
16 KiB bounds, input SHA, source manifest, input snapshot presence и последний
`timeline.window_end`. Diagnostic timestamps — UTC с точностью до наносекунд;
окно равно последним 48 часам. Выходной snapshot ID не является input snapshot ID.
`raw_csv` соответствует legacy Upload с provenance `uploaded_file`;
`canonical_csv` — строгому pinned Upload с provenance `uploaded_file` либо
`cohort_snapshot`. Legacy naive timeline имеет согласованную UTC семантику.

gRPC diagnostics принимается только при capability `equipment_diagnostics_v1`
и точном policy SHA от actual peer Health, после проверки отправленных bytes и
admitted pin/input. Отсутствие capability, ошибка Health, невалидный envelope или
неизвестная policy отключают только diagnostics. Нет parsing legacy findings,
перехода с pinned на legacy Upload или нового вычисления по историческим данным.
JSON чтение и запись применяют ту же проверку; old absent/null означает unavailable.

Общий enum `diagnostics` для TableQuery и server export:

- `attention`: global valid, quality VALID и хотя бы один valid WARN/ALARM;
- `ok`: оба детектора valid OK при VALID качестве;
- `unreliable`: quality INVALID;
- `unavailable`: отсутствие/UNKNOWN/недостаточная evidence или невалидная binding.

Недоступность одного детектора не скрывает валидное срабатывание другого.
Фильтр `in` принимает только центральный allowlist pulse-contracts. Он применяется
к полному текущему authorized snapshot до пагинации/экспорта и сочетается с
прежними ML filters через AND. ML defaults, counts, sort и окно insufficient
не изменяются. Текстовая колонка «Диагностика» в alerts/run-snapshot берётся из
той же центральной registry. Текущие ACL/scope, приватность file result и повторная
проверка authorization epoch перед выдачей export остаются обязательными.

Frozen JSON examples для четырёх HTTP readers находятся в
`internal/transport/httpapi/testdata/equipment/`; это тестовые identities,
не записи пользовательского стенда. `query-export.json` показывает канонический
server export request. Эти fixtures не требуют task workspace во время исполнения.
