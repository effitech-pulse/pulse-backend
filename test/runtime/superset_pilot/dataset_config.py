"""Идемпотентные определения native PREP datasets и начального dashboard."""
from __future__ import annotations

from typing import Any

PREP_DATASETS = [
    ("wells_registry", None, "Реестр скважин · PREP"),
    ("telemetry_hourly", "bucket_start", "Часовые образцы · PREP"),
    ("incidents_journal", "failure_date", "Журнал исходных записей · PREP"),
]
PREP_METRICS = {
    "wells_registry": [("well_count", "Скважины в доступной области", "COUNT(DISTINCT well_id)", ",d"),
                       ("telemetry_wells", "Скважины с образцами", "COUNT(DISTINCT CASE WHEN telemetry_loaded THEN well_id END)", ",d")],
    "telemetry_hourly": [("observed_samples", "Валидные образцы", "COUNT(value)", ",d"),
                         ("expected_samples", "Ожидаемые образцы", "COUNT(*)", ",d"),
                         ("avg_value", "Среднее часовых образцов выбранного канала", "AVG(value)", ".2f")],
    "incidents_journal": [("incident_total", "Исходные записи журнала", "COUNT(DISTINCT incident_id)", ",d")],
}
PREP_LABELS = {
    "well_id":"ID Pulse", "well_number":"Скважина", "ngdu":"ID НГДУ", "ngdu_name":"НГДУ",
    "department":"ID цеха", "department_name":"Цех", "active":"Активна", "archived_at":"Архивирована",
    "fund_type":"Фонд", "telemetry_loaded":"Есть валидные образцы", "snapshot_id":"Снимок",
    "bucket_start":"Начало часа UTC", "bucket_end":"Конец часа UTC", "event_at":"Время образца UTC",
    "param":"Канал", "unit":"Единица", "value":"Значение образца", "quality":"Качество образца",
    "aggregation":"Метод: часовой образец", "origin":"Источник: эмулятор PREP", "incident_id":"ID записи",
    "failure_date":"Дата события", "failure_type":"Исходный тип", "days_before":"Дней до события",
    "is_future":"Будущая дата", "provenance":"Происхождение записи", "as_of_date":"На дату",
}


def prep_charts(start: str, end: str) -> list[dict[str, Any]]:
    """Формирует только начальные chart definitions, не обновляет user-owned объекты."""
    registry = dict(viz_type="table", query_mode="raw", all_columns=["well_id","well_number","ngdu_name","department_name","active","archived_at","telemetry_loaded"],row_limit=1000)
    journal = dict(viz_type="table",query_mode="raw",all_columns=["incident_id","well_id","failure_date","failure_type","provenance"],row_limit=1000,
                   adhoc_filters=[dict(expressionType="SIMPLE",subject="is_future",operator="==",comparator=False,clause="WHERE",sqlExpression=None,isExtra=False,isNew=False)])
    trend = dict(viz_type="echarts_timeseries_line",x_axis="bucket_start",granularity_sqla="bucket_start",time_grain_sqla="PT1H",
                 time_range=f"{start} : {end}",metrics=["avg_value"],groupby=["well_id"],row_limit=20000,
                 adhoc_filters=[dict(expressionType="SIMPLE",subject="param",operator="==",comparator="F_out",clause="WHERE",sqlExpression=None,isExtra=False,isNew=False)],
                 x_axis_title="UTC",y_axis_title="Частота, Гц · среднее часовых образцов",connect_nulls=False,color_scheme="pulse_v1")
    coverage = dict(viz_type="table",query_mode="aggregate",groupby=["param","unit","quality"],metrics=["expected_samples","observed_samples"],time_range=f"{start} : {end}",row_limit=1000)
    return [dict(key="registry",table="wells_registry",title="Доступный реестр PREP",params=registry),
            dict(key="frequency",table="telemetry_hourly",title="F_out · часовые образцы PREP",params=trend),
            dict(key="coverage",table="telemetry_hourly",title="Качество и покрытие PREP",params=coverage),
            dict(key="journal",table="incidents_journal",title="Исходный журнал PREP · без подтверждения отказов",params=journal)]
