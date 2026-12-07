"""Чистая source authorization для native paths; unknown -> deny."""
from __future__ import annotations
from typing import Any
from stand_dataset_config import DATASETS,dataset_allowed,dataset_payload

LEGACY_PERMISSIONS={'wells_registry':{'analytics.read','wells.read','telemetry.read'},'telemetry_hourly':{'analytics.read','wells.read','telemetry.read'},'incidents_journal':{'analytics.read','wells.read','risks.read'}}


def allowed_dataset(table_name: str, sql: str | None, identity: dict[str,Any]) -> bool:
    """Проверяет source rights и точный SQL native virtual projection."""
    permissions=identity.get('permission_keys')
    if identity.get('access_model')!='rbac_v1' or not isinstance(permissions,list):return False
    if table_name in LEGACY_PERMISSIONS:
        return not sql and LEGACY_PERMISSIONS[table_name].issubset(permissions)
    if not table_name.startswith('stand_v1_'):return False
    key=table_name.removeprefix('stand_v1_')
    if key not in DATASETS or not dataset_allowed(key,set(permissions)):return False
    return sql==dataset_payload(key,1)['sql']


def query_sources_allowed(sources: set[str], columns: set[str], identity: dict[str,Any]) -> bool:
    """Source/column gate final SQL; refs из native AST, не SQL regex."""
    from stand_data import FIELDS
    permissions=set(identity.get('permission_keys',[]))
    if identity.get('access_model')!='rbac_v1' or not {'analytics.read','wells.read'}.issubset(permissions):return False
    matrix={'wells_registry':set(),'well_risk_latest':{'risks.read'},'telemetry_hourly':{'telemetry.read'},
        'telemetry_coverage_daily':{'telemetry.read'},'telemetry_freshness':{'telemetry.read'},'daily_flow':{'telemetry.read'},
        'operating_daily':{'operating_reports.read'},'equipment_current':{'equipment_passports.read'},'work_history':{'work_records.read'},'incidents_journal':{'risks.read'}}
    if not sources or any(source not in matrix or not matrix[source].issubset(permissions) for source in sources):return False
    if 'well_risk_latest' in sources and columns & {'check_id','last_check_at'} and 'checks.read' not in permissions:return False
    if 'wells_registry' in sources and 'telemetry_loaded' in columns and 'telemetry.read' not in permissions:return False
    safe=set().union(*(set(FIELDS.get(source,())) for source in sources))
    if 'incidents_journal' in sources:safe|={'incident_id','failure_date','failure_type','days_before','is_future','provenance','as_of_date','well_id','snapshot_id'}
    return columns.issubset(safe)


def stand_scope_filter(identity: dict[str,Any]) -> Any:
    """Exact snapshot fence: publication switch cannot serve new rows under old proof."""
    from uuid import UUID
    from policy import ScopeFilter,scope_filter
    sid=identity.get('snapshot_id')
    if not isinstance(sid,str) or str(UUID(sid))!=sid:raise ValueError('canonical stand snapshot required')
    base=scope_filter(identity)
    return ScopeFilter(base.id,base.group_key,base.clause+" AND snapshot_id='"+sid+"'::uuid")
