"""Native stand-bi-v1 определения; публикация витрин/metadata выполняется отдельно.

SOURCE_COLUMNS — потребляемый контракт будущих curated views, не утверждение об
их наличии. SQL проекции явно исключают поля чужого source permission. Inventory
API чистый: apply/resume возвращают новое состояние для будущего CAS-адаптера,
не подключаются к Superset и не записывают БД.
"""
from __future__ import annotations

from copy import deepcopy
from dataclasses import dataclass
from datetime import datetime
import hashlib
import json
from typing import Any, Mapping
from uuid import UUID, uuid5

OWNER = "pulse:stand-reports:v1"
NAMESPACE = UUID("f02d4b50-93b2-4a3c-8d55-9b08a0b78e2a")
COMMON = ("well_id", "well_number", "ngdu_name", "department_name", "snapshot_id", "as_of", "provenance")


def stable_uuid(kind: str, key: str) -> str:
    """Даёт устойчивую identity без зависимости от metadata primary keys."""
    return str(uuid5(NAMESPACE, f"{kind}:{key}"))


def content_hash(payload: Mapping[str, Any]) -> str:
    """Хеширует native содержимое, игнорируя форматирование JSON-полей Superset."""
    def normalize(value: Any) -> Any:
        if isinstance(value, dict):
            result = {}
            for key, item in value.items():
                if key in {"params", "position_json", "json_metadata"} and isinstance(item, str):
                    try:
                        item = json.loads(item)
                    except json.JSONDecodeError:
                        pass  # Повреждённая ручная правка остаётся отличающимся содержимым.
                result[key] = normalize(item)
            return result
        if isinstance(value, list):
            return [normalize(item) for item in value]
        return value

    canonical = json.dumps(normalize(dict(payload)), sort_keys=True, ensure_ascii=False, separators=(",", ":"), allow_nan=False)
    return hashlib.sha256(canonical.encode()).hexdigest()


@dataclass(frozen=True)
class OwnedObject:
    """Прочитанное native содержимое и независимый первоначальный receipt."""

    payload: dict[str, Any]
    owner: str | None
    content_hash: str | None


@dataclass(frozen=True)
class ReportSeedResult:
    """План действий и новое in-memory состояние; conflicts не перезаписываются."""

    actions: dict[str, str]
    inventory: dict[str, OwnedObject]


def reconcile_reports(mode: str, desired: Mapping[str, dict[str, Any]], inventory: Mapping[str, OwnedObject]) -> ReportSeedResult:
    """Создаёт отсутствующие, оставляет точные совпадения и сохраняет ручные edits.

    Будущий metadata adapter обязан атомарно сравнить актуальный inventory и
    записать create вместе с receipt; возвращённый план не разрешает blind PUT.
    """
    if mode not in {"dry-run", "apply", "resume"}:
        raise ValueError("Expected dry-run, apply or resume")
    result = deepcopy(dict(inventory))
    actions = {}
    for identity, payload in desired.items():
        current = inventory.get(identity)
        digest = content_hash(payload)
        if current is None:
            actions[identity] = "create"
            if mode != "dry-run":
                result[identity] = OwnedObject(deepcopy(payload), OWNER, digest)
        elif current.owner == OWNER and current.content_hash == digest and content_hash(current.payload) == digest:
            actions[identity] = "noop"
        else:
            actions[identity] = "conflict"
    return ReportSeedResult(actions, result)


# Grain: registry/risk/freshness one row/well/snapshot; coverage one row per
# well/channel/UTC day; flow one row/well/closed Europe/Moscow day (including
# missing pairs); operating one row/well/day/state; equipment one row/current
# installation; works one row/nonvoided work. Source validation enforces keys.
SOURCE_COLUMNS = {
    "wells_registry": COMMON + ("active", "archived_at"),
    "well_risk_latest": COMMON + ("verdict", "last_check_at", "check_id"),
    "telemetry_coverage_daily": COMMON + ("day", "channel", "unit", "valid_observed", "expected_grid", "missing_count", "invalid_marker_count"),
    "telemetry_freshness": COMMON + ("last_measured_at", "source_lag_minutes", "publication_lag_minutes"),
    "daily_flow": COMMON + ("day", "actual_m3", "expected_m3"),
    "operating_daily": COMMON + ("day", "state", "duration_hours"),
    "equipment_current": COMMON + ("installation_id", "model", "category", "installed_on", "age_days", "is_current"),
    "work_history": COMMON + ("work_id", "performed_at", "work_type", "is_replacement", "is_voided"),
}
PAIR = "actual_m3 IS NOT NULL AND expected_m3 IS NOT NULL"
ACTUAL = f"SUM(CASE WHEN {PAIR} THEN actual_m3 END)"
EXPECTED = f"SUM(CASE WHEN {PAIR} THEN expected_m3 END)"
WELLS = ("Скважины, шт.", "COUNT(DISTINCT well_id)", ",d")
BASE_PERMISSIONS = frozenset({"analytics.read", "wells.read"})

# Metrics: verbose_name, SQL expression, d3format. No dataset joins another
# permission source. Check-only columns are absent from the risk projection.
DATASETS: dict[str, dict[str, Any]] = {
    "registry": dict(source="wells_registry", columns=SOURCE_COLUMNS["wells_registry"], time=None, permissions=frozenset(),
                     where="active AND archived_at IS NULL", metrics={"well_count": WELLS}),
    "risk": dict(source="well_risk_latest", columns=COMMON + ("verdict",), time=None, permissions=frozenset({"risks.read"}),
                 metrics={"well_count": WELLS}),
    "checks": dict(source="well_risk_latest", columns=SOURCE_COLUMNS["well_risk_latest"], time="last_check_at", permissions=frozenset({"risks.read", "checks.read"}),
                   metrics={"all_wells": WELLS, "scored_wells": ("С рассчитанным вердиктом, шт.", "COUNT(DISTINCT CASE WHEN verdict IN ('norm','watch','alert') THEN well_id END)", ",d")}),
    "coverage": dict(source="telemetry_coverage_daily", columns=SOURCE_COLUMNS["telemetry_coverage_daily"], time="day", permissions=frozenset({"telemetry.read"}),
                     metrics={"valid": ("Валидные измерения, шт.", "SUM(valid_observed)", ",d"),
                              "expected": ("Ожидаемые измерения, шт.", "SUM(expected_grid)", ",d"),
                              "coverage": ("Покрытие валидными измерениями, %", "1.0 * SUM(valid_observed) / NULLIF(SUM(expected_grid), 0)", ".1%"),
                              "missing_fraction": ("Доля пропусков, %", "CASE WHEN COUNT(expected_grid)=COUNT(missing_count) THEN 1.0 * SUM(missing_count) / NULLIF(SUM(expected_grid), 0) END", ".1%"),
                              "marker_fraction": ("Доля маркеров сбоя, %", "CASE WHEN COUNT(expected_grid)=COUNT(invalid_marker_count) THEN 1.0 * SUM(invalid_marker_count) / NULLIF(SUM(expected_grid), 0) END", ".1%")}),
    "freshness": dict(source="telemetry_freshness", columns=SOURCE_COLUMNS["telemetry_freshness"], time=None, permissions=frozenset({"telemetry.read"}), metrics={}),
    "flow": dict(source="daily_flow", columns=SOURCE_COLUMNS["daily_flow"], time="day", permissions=frozenset({"telemetry.read"}),
                 metrics={"actual_paired": ("Фактический объём на сравнимых днях, м³", ACTUAL, ",.1f"),
                          "expected_paired": ("Ожидаемый базовый объём на сравнимых днях, м³", EXPECTED, ",.1f"),
                          "deviation": ("Отклонение на сравнимых днях, %", f"1.0 * ({ACTUAL} - {EXPECTED}) / NULLIF({EXPECTED}, 0)", ".1%"),
                          "paired_coverage": ("Покрытие сравнимыми днями, %", f"1.0 * SUM(CASE WHEN {PAIR} THEN 1 ELSE 0 END) / NULLIF(COUNT(*), 0)", ".1%")}),
    "operating": dict(source="operating_daily", columns=SOURCE_COLUMNS["operating_daily"], time="day", permissions=frozenset({"operating_reports.read"}),
                      metrics={"hours": ("Длительность записанных состояний, ч", "SUM(duration_hours)", ",.1f")}),
    "equipment": dict(source="equipment_current", columns=SOURCE_COLUMNS["equipment_current"], time=None, permissions=frozenset({"equipment_passports.read"}), where="is_current",
                      metrics={"installations": ("Текущие установки, шт.", "COUNT(DISTINCT installation_id)", ",d")}),
    "works": dict(source="work_history", columns=SOURCE_COLUMNS["work_history"], time="performed_at", permissions=frozenset({"work_records.read"}), where="NOT is_voided",
                  metrics={"works": ("Действительные работы, шт.", "COUNT(DISTINCT work_id)", ",d"),
                           "replacements": ("Зафиксированные замены, шт.", "COUNT(DISTINCT CASE WHEN is_replacement THEN work_id END)", ",d")}),
}


def dataset_permissions(key: str) -> frozenset[str]:
    """Возвращает полный обязательный набор source permissions; unknown fail closed."""
    return BASE_PERMISSIONS | DATASETS[key]["permissions"]


def dataset_allowed(key: str, permissions: set[str]) -> bool:
    """Чистый permission gate; fresh session/scope/RLS проверит runtime adapter."""
    return dataset_permissions(key).issubset(permissions)


def dataset_payload(key: str, database_id: int) -> dict[str, Any]:
    """Строит явную virtual projection для native SqlaTable, без SELECT *."""
    spec = DATASETS[key]
    query = "SELECT " + ", ".join(spec["columns"]) + " FROM curated." + spec["source"]
    if spec.get("where"):
        query += " WHERE " + spec["where"]
    return dict(table_name="stand_v1_" + key, schema="curated", database_id=database_id,
                sql=query, uuid=stable_uuid("dataset", key), main_dttm_col=spec["time"],
                filter_select_enabled=True, cache_timeout=-1,
                columns=[dict(column_name=name, verbose_name=LABELS.get(name, name), groupby=True, filterable=True,
                              is_dttm=name in {"as_of", "day", "last_check_at", "last_measured_at", "performed_at", "installed_on", "archived_at"}) for name in spec["columns"]],
                metrics=[dict(metric_name=name, verbose_name=label, expression=sql, d3format=fmt)
                         for name, (label, sql, fmt) in spec["metrics"].items()])


LABELS = {
    "well_id": "ID Pulse", "well_number": "Скважина", "ngdu_name": "НГДУ", "department_name": "Цех",
    "snapshot_id": "Снимок", "as_of": "Дата среза UTC", "provenance": "Происхождение", "active": "Активна", "archived_at": "Архивирована",
    "verdict": "Результат последней сохранённой проверки", "last_check_at": "Сохранение результата UTC", "check_id": "ID проверки / снимка фонда",
    "day": "Сутки", "channel": "Канал", "unit": "Единица", "valid_observed": "Валидные измерения, шт.",
    "expected_grid": "Ожидаемые измерения, шт.", "missing_count": "Пропуски, шт.", "invalid_marker_count": "Маркеры сбоя, шт.",
    "last_measured_at": "Последнее измерение UTC", "source_lag_minutes": "Задержка источника на дату среза, мин",
    "publication_lag_minutes": "Задержка публикации на дату среза, мин", "actual_m3": "Фактический объём, м³/сут",
    "expected_m3": "Ожидаемый базовый объём, м³/сут", "state": "Записанное эксплуатационное состояние",
    "duration_hours": "Длительность, ч", "installation_id": "ID установки", "model": "Модель", "category": "Категория",
    "installed_on": "Дата установки", "age_days": "Возраст установки на дату среза, сут", "is_current": "Текущая установка",
    "work_id": "ID работы", "performed_at": "Дата работы UTC", "work_type": "Вид работы", "is_replacement": "Замена", "is_voided": "Аннулирована",
}


CHART_KEYS = (
    "fleet_count", "fleet_verdicts", "fleet_attention", "fleet_checks",
    "quality_ngdu", "quality_days", "quality_channels", "quality_lag",
    "flow_days", "flow_deviation", "operating_states", "flow_wells",
    "equipment_models", "equipment_age", "work_days", "work_latest",
)
DASHBOARDS = {
    "fleet": ("Состояние фонда", CHART_KEYS[:4]),
    "quality": ("Качество телеметрии", CHART_KEYS[4:8]),
    "production": ("Эксплуатация и суточный дебит", CHART_KEYS[8:12]),
    "maintenance": ("Оборудование и работы", CHART_KEYS[12:]),
}


@dataclass(frozen=True)
class ReportManifest:
    """Явные native metadata IDs будущего адаптера и границы принятого среза."""

    database_id: int
    dataset_ids: dict[str, int]
    chart_ids: dict[str, int]
    as_of: str
    start: str
    end: str

    def validate(self) -> None:
        """Отвергает неполные binding и некаузальные/неявные временные границы."""
        if set(self.dataset_ids) != set(DATASETS) or set(self.chart_ids) != set(CHART_KEYS):
            raise ValueError("Incomplete native metadata binding")
        for ids in ([self.database_id], list(self.dataset_ids.values()), list(self.chart_ids.values())):
            if any(type(value) is not int or value <= 0 for value in ids) or len(set(ids)) != len(ids):
                raise ValueError("Expected unique positive metadata IDs")
        dates = [datetime.fromisoformat(value.replace("Z", "+00:00")) for value in (self.start, self.end, self.as_of)]
        if any(value.tzinfo is None for value in dates) or not dates[0] < dates[1] <= dates[2]:
            raise ValueError("Expected aware start < end <= as_of")


def stand_charts(manifest: ReportManifest) -> list[dict[str, Any]]:
    """Формирует шестнадцать обычных Slice definitions, доступных native Explore."""
    manifest.validate()
    period = f"{manifest.start} : {manifest.end}"
    common = dict(color_scheme="pulse_v1", adhoc_filters=[], row_limit=1000)
    aggregate = dict(viz_type="table", query_mode="aggregate")
    raw = dict(viz_type="table", query_mode="raw")
    bar = dict(viz_type="echarts_timeseries_bar", x_axis="ngdu_name", time_range="No filter", orientation="vertical")
    line = dict(viz_type="echarts_timeseries_line", x_axis="day", granularity_sqla="day", time_grain_sqla="P1D", time_range=period, connect_nulls=False)
    specs = [
        ("registry", "Доступные активные скважины, шт.", dict(viz_type="big_number_total", metric="well_count", subheader="Активные, без архивных", y_axis_format=",d")),
        ("risk", "Результаты последних сохранённых проверок по НГДУ, шт.", dict(bar, metrics=["well_count"], groupby=["verdict"], x_axis_title="НГДУ", y_axis_title="Скважины, шт.", stack=True)),
        ("checks", "Последние сохранённые проверки · требуется внимание", dict(raw, all_columns=["well_number", "ngdu_name", "department_name", "verdict", "last_check_at", "check_id", "provenance", "as_of"],
            adhoc_filters=[dict(expressionType="SIMPLE", subject="verdict", operator="IN", comparator=["watch", "alert", "unscored", "insufficient", "error"], clause="WHERE", sqlExpression=None, isExtra=False, isNew=False)])),
        ("checks", "Полнота и актуальность проверок по цехам", dict(aggregate, groupby=["ngdu_name", "department_name"], metrics=["all_wells", "scored_wells", "latest_check"])),
        ("coverage", "Покрытие валидными измерениями по НГДУ, %", dict(aggregate, groupby=["ngdu_name"], metrics=["valid", "expected", "coverage"])),
        ("coverage", "Суточная динамика покрытия, %", dict(line, metrics=["coverage"], groupby=["ngdu_name"], y_axis_format=".1%", y_axis_title="Валидные / ожидаемые, %")),
        ("coverage", "Канал × цех · пропуски и маркеры сбоя, %", dict(viz_type="pivot_table_v2", groupbyRows=["channel", "unit"], groupbyColumns=["ngdu_name", "department_name"], metrics=["missing_fraction", "marker_fraction"], aggregateFunction="Sum", valueFormat=".1%", rowOrder="key_a_to_z", colOrder="key_a_to_z")),
        ("freshness", "Задержка источника и публикации по скважинам, мин", dict(raw, all_columns=["well_number", "ngdu_name", "department_name", "last_measured_at", "source_lag_minutes", "publication_lag_minutes", "as_of"], order_by_cols=['["source_lag_minutes", false]'])),
        ("flow", "Суточные фактический и ожидаемый объёмы, м³/сут", dict(line, metrics=["actual_paired", "expected_paired"], groupby=[], y_axis_title="Объём на сравнимых сутках, м³/сут")),
        ("flow", "Отклонение суточного объёма по НГДУ, %", dict(aggregate, groupby=["ngdu_name"], metrics=["actual_paired", "expected_paired", "deviation", "paired_coverage"])),
        ("operating", "Длительность записанных эксплуатационных состояний, ч", dict(aggregate, groupby=["state"], metrics=["hours"])),
        ("flow", "Скважины с наибольшим снижением объёма · покрытие, %", dict(aggregate, groupby=["well_number", "ngdu_name", "department_name"], metrics=["deviation", "paired_coverage", "actual_paired", "expected_paired"], order_desc=False, order_by_cols=['["deviation", true]'])),
        ("equipment", "Текущее оборудование по категориям и моделям, шт.", dict(aggregate, groupby=["category", "model"], metrics=["installations"])),
        ("equipment", "Распределение возраста текущих установок, сут", dict(viz_type="histogram", column="age_days", groupby=[], bins=20, x_axis_title="Суток от установки до среза", y_axis_title="Текущие установки, шт.", row_limit=10000)),
        ("works", "Зафиксированные работы и замены по дням, шт.", dict(line, x_axis="performed_at", granularity_sqla="performed_at", metrics=["works", "replacements"], groupby=[], y_axis_title="Действительные записи, шт.")),
        ("works", "Последние действительные работы по скважинам", dict(raw, all_columns=["work_id", "well_number", "ngdu_name", "department_name", "performed_at", "work_type", "is_replacement"], order_by_cols=['["performed_at", false]'])),
    ]
    charts = []
    for key, (dataset, title, params) in zip(CHART_KEYS, specs, strict=True):
        native = deepcopy(common)
        native.update(deepcopy(params))
        native["datasource"] = f"{manifest.dataset_ids[dataset]}__table"
        native["slice_id"] = manifest.chart_ids[key]
        native.setdefault("time_range", period if dataset in {"coverage", "flow", "operating", "works"} else "No filter")
        charts.append(dict(key=key, dataset=dataset, title=title, params=native))
    return charts


# Last check is source metadata, therefore belongs only to the checks dataset.
DATASETS["checks"]["metrics"]["latest_check"] = ("Последняя сохранённая проверка UTC", "MAX(last_check_at)", "")


def native_filters(manifest: ReportManifest, key: str, charts: list[dict[str, Any]]) -> list[dict[str, Any]]:
    """Задаёт native cascade и период только для диаграмм с временной осью."""
    filters = []
    parents: list[str] = []
    for name, column in (("НГДУ", "ngdu_name"), ("Цех", "department_name"), ("Скважина", "well_number")):
        identity = "NATIVE_FILTER-" + stable_uuid("filter", key + column)
        targets = [dict(datasetId=manifest.dataset_ids[dataset], column={"name": column}) for dataset in sorted({chart["dataset"] for chart in charts})]
        filters.append(dict(id=identity, name=name, filterType="filter_select", targets=targets,
                            cascadeParentIds=list(parents), defaultDataMask={"extraFormData": {}, "filterState": {}},
                            controlValues={"enableEmptyFilter": False, "multiSelect": True, "searchAllOptions": True},
                            scope={"rootPath": ["ROOT_ID"], "excluded": []}, type="NATIVE_FILTER"))
        parents.append(identity)
    timed = {"coverage", "flow", "operating", "works"}
    if any(chart["dataset"] in timed for chart in charts):
        period = f"{manifest.start} : {manifest.end}"
        filters.append(dict(id="NATIVE_FILTER-" + stable_uuid("filter", key + "period"), name="Период", filterType="filter_time", targets=[{}], cascadeParentIds=[],
                            defaultDataMask={"extraFormData": {"time_range": period}, "filterState": {"value": period}}, controlValues={},
                            scope={"rootPath": ["ROOT_ID"], "excluded": [manifest.chart_ids[chart["key"]] for chart in charts if chart["dataset"] not in timed]}, type="NATIVE_FILTER"))
    return filters


def dashboard_payload(manifest: ReportManifest, key: str, charts: list[dict[str, Any]]) -> dict[str, Any]:
    """Собирает native v2 layout, описание показателей и обычные native filters."""
    title, _ = DASHBOARDS[key]
    semantics = {
        "fleet": "Результат последней сохранённой проверки (ручная или проверка фонда, по времени сохранения), не накопленный эксплуатационный ярус риска: norm — норма, watch — наблюдение, alert — тревога; unscored — не проверено, insufficient — недостаточно данных, error — ошибка. ID, время и происхождение относятся к одному показанному результату; ручная проверка не меняет эксплуатационный ярус или тревоги. История и вероятность отказа не выводятся.",
        "quality": "Покрытие = сумма валидных / сумма ожидаемых. Нулевой знаменатель недоступен; валидные нули остановок сохранены. Задержки измерены на дату среза; публикация и источник различаются.",
        "production": "Сутки Europe/Moscow; м³/сут. Объёмы и отклонения только на попарно доступных сутках. Ожидание — базовый режим рецепта, не ML-прогноз. Нулевой знаменатель недоступен; состояния взяты из журнала.",
        "maintenance": "Только текущие установки и действительные работы. Возраст — от даты установки до среза, сут. Оборудование и работы считаются раздельно, без умножающего JOIN.",
    }[key]
    description = f"Дата среза UTC: {manifest.as_of}. Период: {manifest.start} — {manifest.end} (правая граница исключена). {semantics}"
    position: dict[str, Any] = {"DASHBOARD_VERSION_KEY": "v2",
        "ROOT_ID": {"id": "ROOT_ID", "type": "ROOT", "children": ["GRID_ID"]},
        "GRID_ID": {"id": "GRID_ID", "type": "GRID", "children": ["ROW-description"], "parents": ["ROOT_ID"]},
        "ROW-description": {"id": "ROW-description", "type": "ROW", "children": ["MARKDOWN-description"], "parents": ["ROOT_ID", "GRID_ID"]},
        "MARKDOWN-description": {"id": "MARKDOWN-description", "type": "MARKDOWN", "children": [], "parents": ["ROOT_ID", "GRID_ID", "ROW-description"], "meta": {"code": description, "width": 12, "height": 25}}}
    for index, chart in enumerate(charts):
        row_id = f"ROW-{index}"
        chart_id = f"CHART-{manifest.chart_ids[chart['key']]}"
        position["GRID_ID"]["children"].append(row_id)
        position[row_id] = dict(id=row_id, type="ROW", children=[chart_id], parents=["ROOT_ID", "GRID_ID"])
        position[chart_id] = dict(id=chart_id, type="CHART", children=[], parents=["ROOT_ID", "GRID_ID", row_id],
                                  meta=dict(chartId=manifest.chart_ids[chart["key"]], sliceName=chart["title"], width=12, height=60))
    metadata = dict(color_scheme="pulse_v1", refresh_frequency=0, timed_refresh_immune_slices=[],
                    native_filter_configuration=native_filters(manifest, key, charts))
    return dict(uuid=stable_uuid("dashboard", key), dashboard_title=title, slug="pulse-stand-v1-" + key,
                published=True, description=description, position_json=json.dumps(position, ensure_ascii=False),
                json_metadata=json.dumps(metadata, ensure_ascii=False))


def stand_report_definitions(manifest: ReportManifest) -> dict[str, dict[str, Any]]:
    """Возвращает source-independent native definitions; не выполняет публикацию."""
    manifest.validate()
    result = {}
    for key in DATASETS:
        result[stable_uuid("dataset", key)] = dict(kind="dataset", definition=dataset_payload(key, manifest.database_id))
    charts = stand_charts(manifest)
    for chart in charts:
        payload = dict(uuid=stable_uuid("chart", chart["key"]), slice_name=chart["title"],
                       datasource_id=manifest.dataset_ids[chart["dataset"]], datasource_type="table",
                       viz_type=chart["params"]["viz_type"], params=json.dumps(chart["params"], ensure_ascii=False))
        result[payload["uuid"]] = dict(kind="chart", definition=payload)
    for key, (_, chart_keys) in DASHBOARDS.items():
        payload = dashboard_payload(manifest, key, [chart for chart in charts if chart["key"] in chart_keys])
        result[payload["uuid"]] = dict(kind="dashboard", definition=payload)
    return result


def seed_stand_reports(mode: str, manifest: ReportManifest, inventory: Mapping[str, OwnedObject]) -> ReportSeedResult:
    """Планирует/replays in-memory ownership; runtime apply требует отдельного адаптера."""
    return reconcile_reports(mode, stand_report_definitions(manifest), inventory)
