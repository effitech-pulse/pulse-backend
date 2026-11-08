"""Регистрирует две synthetic или три PREP витрины и начальный PREP обзор."""
from __future__ import annotations

import json
import logging
import os
from typing import Any

from superset.app import create_app
from gateway import data_mode
from dataset_config import PREP_DATASETS, PREP_METRICS, PREP_LABELS, prep_charts

LABELS = {
    "measured_at": "Время измерения", "event_day": "Дата отказа", "well_id": "ID скважины",
    "well_number": "Скважина", "ngdu": "НГДУ", "department": "Цех", "fund_type": "Фонд",
    "frequency_hz": "Частота, Гц", "motor_temperature_c": "Температура ПЭД, °C",
    "intake_pressure_atm": "Давление на приёме, атм", "vibration_mm_s": "Вибрация, мм/с",
    "risk_pct": "Синтетический риск, %", "failure_type": "Тип отказа", "incident_count": "Количество отказов",
}
METRICS = {
    "telemetry_hourly": [
        ("well_count", "Количество скважин", "COUNT(DISTINCT well_id)", ",d"),
        ("avg_frequency", "Средняя частота, Гц", "AVG(frequency_hz)", ".1f"),
        ("avg_temperature", "Средняя температура ПЭД, °C", "AVG(motor_temperature_c)", ".1f"),
        ("avg_pressure", "Среднее давление на приёме, атм", "AVG(intake_pressure_atm)", ".1f"),
        ("avg_vibration", "Средняя вибрация, мм/с", "AVG(vibration_mm_s)", ".2f"),
        ("avg_risk", "Средний синтетический риск, %", "AVG(risk_pct)", ".1f"),
    ],
    "incidents_aggregate": [
        ("incident_total", "Количество отказов", "SUM(incident_count)", ",d"),
        ("affected_wells", "Скважины с отказами", "COUNT(DISTINCT well_id)", ",d"),
    ],
}


def create_prep_dashboard(db: Any, datasets: dict[str, Any]) -> None:
    """Создаёт начальный dashboard один раз; повторный bootstrap сохраняет edits/ID."""
    from sqlalchemy import create_engine, text
    from superset.models.dashboard import Dashboard
    from superset.models.slice import Slice
    engine = create_engine(os.environ["PULSE_BI_DATA_URI"])
    try:
        with engine.connect() as conn:
            row = conn.execute(text("SELECT snapshot_id::text FROM curated.wells_registry LIMIT 1")).one()
            snapshot_id = row[0]
            # Public reader cannot read private manifest. Bounds come from the
            # complete grid, not only observed values, and are scoped by native RLS.
            bounds = conn.execute(text("SELECT min(bucket_start),max(bucket_end) FROM curated.telemetry_hourly")).one()
    finally:
        engine.dispose()
    slug = "pulse-dev-test" if data_mode() == "dev_test" else "pulse-prep-test"
    dashboard = db.session.query(Dashboard).filter_by(slug=slug).one_or_none()
    if dashboard is not None:
        return
    start, end = (v.isoformat() for v in bounds)
    slices=[]
    for definition in prep_charts(start, end):
        if data_mode() == "dev_test":
            definition = dict(definition, title=definition["title"].replace("PREP", "DEV"))
        dataset=datasets[definition["table"]]
        params=dict(definition["params"],datasource=f"{dataset.id}__table")
        chart=Slice(slice_name=definition["title"],datasource_id=dataset.id,datasource_type="table",
                    viz_type=params["viz_type"],params=json.dumps(params,ensure_ascii=False))
        db.session.add(chart)
        slices.append(chart)
    db.session.flush()
    position={"DASHBOARD_VERSION_KEY":"v2", "ROOT_ID":{"id":"ROOT_ID","type":"ROOT","children":["GRID_ID"]},
              "GRID_ID":{"id":"GRID_ID","type":"GRID","children":[],"parents":["ROOT_ID"]}}
    for index,chart in enumerate(slices):
        row_id=f"ROW-{index}"
        chart_id=f"CHART-{chart.id}"
        position["GRID_ID"]["children"].append(row_id)
        position[row_id]={"id":row_id,"type":"ROW","children":[chart_id],"parents":["ROOT_ID","GRID_ID"],"meta":{"background":"BACKGROUND_TRANSPARENT"}}
        position[chart_id]={"id":chart_id,"type":"CHART","children":[],"parents":["ROOT_ID","GRID_ID",row_id],"meta":{"chartId":chart.id,"width":12,"height":60,"sliceName":chart.slice_name}}
    dashboard=Dashboard(dashboard_title="Тестовый набор Pulse",slug=slug,published=True,
                        slices=slices,position_json=json.dumps(position),
                        json_metadata=json.dumps({"refresh_frequency":0,"timed_refresh_immune_slices":[],"native_filter_configuration":[],
                                                  "color_scheme":"pulse_v1","pulse_initial_snapshot":snapshot_id}),
                        description=f"PREP · prep_telemetry_emulator · sampled_hourly. Период UTC: {start} — {end}. Покрытие видно по качеству образцов. Исходный журнал не подтверждает отказы. Риск ML отсутствует.")
    db.session.add(dashboard)


def main() -> None:
    """Идемпотентно подготавливает metadata отдельного пилота."""
    if data_mode()=="stand_test":
        from stand_data import current_stand_snapshot
        from stand_report_ownership import seed_native_reports
        app=create_app()
        with app.app_context():
            actions=seed_native_reports("apply",current_stand_snapshot())
            if "conflict" in actions.values():raise ValueError("Manual stand metadata conflict; preserved")
            logging.info("Stand native objects reconciled: %s",actions)
        return
    app = create_app()
    with app.app_context():
        from superset import db, security_manager
        from superset.connectors.sqla.models import SqlaTable, SqlMetric
        from superset.models.core import Database
        prep = data_mode() in {"prep_test", "dev_test"}
        dev = data_mode() == "dev_test"
        database_name = "Pulse · тестовый набор DEV" if dev else "Pulse · тестовый набор PREP" if prep else "Pulse · синтетические витрины"
        role_name = "DevCurated" if dev else "PrepCurated" if prep else "PilotCurated"
        database = db.session.query(Database).filter_by(database_name=database_name).one_or_none()
        if database is None:
            database = Database(database_name=database_name, sqlalchemy_uri=os.environ["PULSE_BI_DATA_URI"])
            db.session.add(database)
        database.expose_in_sqllab = False
        database.allow_run_async = False
        database.allow_dml = False
        database.allow_ctas = False
        database.allow_cvas = False
        database.extra = json.dumps({"engine_params": {"connect_args": {"options": "-c default_transaction_read_only=on -c statement_timeout=45000"}}})
        db.session.commit()
        role = security_manager.add_role(role_name)
        # Role contains dataset grants only. Gamma supplies native authoring rights.
        role.permissions = []
        datasets = {}
        for table_name, time_col, title in (PREP_DATASETS if prep else [
            ("telemetry_hourly", "measured_at", "Телеметрия по часам · синтетические данные"),
            ("incidents_aggregate", "event_day", "Отказы по скважинам · синтетические данные"),
        ]):
            dataset = db.session.query(SqlaTable).filter_by(database_id=database.id, schema="curated", table_name=table_name).one_or_none()
            if dataset is None:
                dataset = SqlaTable(database=database, schema="curated", table_name=table_name)
                db.session.add(dataset)
                db.session.commit()
            dataset.main_dttm_col = time_col
            dataset.description = title + (". Источник PREP / prep_telemetry_emulator. Часовые образцы sampled_hourly, не среднее по времени. Исходный журнал не подтверждает отказ. Не оценка модели." if prep else ". Только демонстрация интерфейса; не оценка модели.")
            dataset.cache_timeout = -1
            dataset.filter_select_enabled = True
            dataset.fetch_metadata()
            for column in dataset.columns:
                column.verbose_name = (PREP_LABELS if prep else LABELS).get(column.column_name, column.column_name)
                column.groupby = True
                column.filterable = True
            for name, label, expression, fmt in (PREP_METRICS if prep else METRICS)[table_name]:
                metric = next((m for m in dataset.metrics if m.metric_name == name), None)
                if metric is None:
                    metric = SqlMetric(metric_name=name)
                    dataset.metrics.append(metric)
                metric.verbose_name = label
                metric.expression = expression
                metric.d3format = fmt
                metric.description = "Метрика тестового набора PREP; не научная оценка." if prep else "Согласованная метрика synthetic-пилота Pulse; значения демонстрационные."
                metric.extra = json.dumps({"certification": {"certified_by": "Pulse · PREP test pilot" if prep else "Pulse · synthetic pilot", "details": "Формула тестовой витрины; не оценка модели" if prep else "Формула проверена для демонстрационных данных"}})
            db.session.commit()
            permission = security_manager.add_permission_view_menu("datasource_access", dataset.get_perm())
            security_manager.add_permission_role(role, permission)
            datasets[table_name] = dataset
            logging.info("Registered curated dataset id=%s name=%s", dataset.id, table_name)
        if prep:
            create_prep_dashboard(db, datasets)
        if dev:
            # Keep user-owned layout and chart IDs; only initial descriptions differ.
            for dataset in datasets.values():
                dataset.description = dataset.description.replace('PREP', 'DEV').replace('prep_telemetry_emulator', 'dev_seed_v2')
                for column in dataset.columns:
                    if column.verbose_name: column.verbose_name = column.verbose_name.replace('PREP', 'DEV')
            from superset.models.dashboard import Dashboard
            dashboard = db.session.query(Dashboard).filter_by(slug='pulse-dev-test').one_or_none()
            if dashboard is not None:
                dashboard.description = dashboard.description.replace('PREP', 'DEV').replace('prep_telemetry_emulator', 'dev_seed_v2')
        db.session.commit()
        logging.info("Pilot bootstrap complete; no SQL Lab/database/schema/Admin grants")


if __name__ == "__main__":
    logging.basicConfig(level=logging.INFO)
    main()
