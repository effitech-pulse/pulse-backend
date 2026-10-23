"""Регистрирует только две curated витрины и ограниченную author-роль."""
from __future__ import annotations

import json
import logging
import os

from superset.app import create_app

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


def main() -> None:
    """Идемпотентно подготавливает metadata отдельного пилота."""
    app = create_app()
    with app.app_context():
        from superset import db, security_manager
        from superset.connectors.sqla.models import SqlaTable, SqlMetric
        from superset.models.core import Database
        database = db.session.query(Database).filter_by(database_name="Pulse · синтетические витрины").one_or_none()
        if database is None:
            database = Database(database_name="Pulse · синтетические витрины", sqlalchemy_uri=os.environ["PULSE_BI_DATA_URI"])
            db.session.add(database)
        database.expose_in_sqllab = False
        database.allow_run_async = False
        database.allow_dml = False
        database.allow_ctas = False
        database.allow_cvas = False
        database.extra = json.dumps({"engine_params": {"connect_args": {"options": "-c default_transaction_read_only=on -c statement_timeout=45000"}}})
        db.session.commit()
        role = security_manager.add_role("PilotCurated")
        # Role contains dataset grants only. Gamma supplies native authoring rights.
        role.permissions = []
        for table_name, time_col, title in [
            ("telemetry_hourly", "measured_at", "Телеметрия по часам · синтетические данные"),
            ("incidents_aggregate", "event_day", "Отказы по скважинам · синтетические данные"),
        ]:
            dataset = db.session.query(SqlaTable).filter_by(database_id=database.id, schema="curated", table_name=table_name).one_or_none()
            if dataset is None:
                dataset = SqlaTable(database=database, schema="curated", table_name=table_name)
                db.session.add(dataset)
                db.session.commit()
            dataset.main_dttm_col = time_col
            dataset.description = title + ". Только демонстрация интерфейса; не оценка модели."
            dataset.cache_timeout = -1
            dataset.filter_select_enabled = True
            dataset.fetch_metadata()
            for column in dataset.columns:
                column.verbose_name = LABELS.get(column.column_name, column.column_name)
                column.groupby = True
                column.filterable = True
            for name, label, expression, fmt in METRICS[table_name]:
                metric = next((m for m in dataset.metrics if m.metric_name == name), None)
                if metric is None:
                    metric = SqlMetric(metric_name=name)
                    dataset.metrics.append(metric)
                metric.verbose_name = label
                metric.expression = expression
                metric.d3format = fmt
                metric.description = "Согласованная метрика synthetic-пилота Pulse; значения демонстрационные."
                metric.extra = json.dumps({"certification": {"certified_by": "Pulse · synthetic pilot", "details": "Формула проверена для демонстрационных данных"}})
            db.session.commit()
            permission = security_manager.add_permission_view_menu("datasource_access", dataset.get_perm())
            security_manager.add_permission_role(role, permission)
            logging.info("Registered curated dataset id=%s name=%s", dataset.id, table_name)
        db.session.commit()
        logging.info("Pilot bootstrap complete; no SQL Lab/database/schema/Admin grants")


if __name__ == "__main__":
    logging.basicConfig(level=logging.INFO)
    main()
