"""Native Superset metadata adapter: UUID resolution, row CAS, durable receipts."""
from __future__ import annotations
import json
from typing import Any
from uuid import UUID

from stand_dataset_config import (DATASETS, CHART_KEYS, DASHBOARDS, OWNER, ReportManifest,
    content_hash, stable_uuid, stand_charts, dashboard_payload, dataset_payload)


def stage_datasource_permissions(session: Any, manager: Any, datasets: list[Any]) -> None:
    """Готовит FAB grants общей transaction без helpers с внутренним commit.

    Advisory lock вызывающего seed сериализует StandCurated; flush разрешает
    foreign keys, а commit/rollback остаются единственной ответственностью seed.
    """
    def row(model: Any, **values: Any) -> Any:
        obj=session.query(model).filter_by(**values).with_for_update().one_or_none()
        if obj is None:
            obj=model(**values);session.add(obj);session.flush()
        return obj
    role=row(manager.role_model,name='StandCurated')
    permission=row(manager.permission_model,name='datasource_access')
    grants=[]
    for dataset in datasets:
        view=row(manager.viewmenu_model,name=dataset.get_perm())
        grant=session.query(manager.permissionview_model).filter_by(
            permission_id=permission.id,view_menu_id=view.id).with_for_update().one_or_none()
        if grant is None:
            grant=manager.permissionview_model(permission=permission,view_menu=view)
            session.add(grant);session.flush()
        if grant not in grants:grants.append(grant)
    role.permissions=grants
    session.flush()


def seed_native_reports(mode: str, snapshot: dict[str,Any]) -> dict[str,str]:
    """Применяет definitions только к owned неизменённым native objects.

    Одна metadata transaction держит lock native rows и receipt rows. Любой
    conflict откатывает новые создания; пользовательские объекты не меняются.
    ID разрешаются до рендера ссылок; Dashboard.slices задаётся явно.
    """
    if mode not in {'dry-run','apply','resume'}:raise ValueError('unknown seed mode')
    from sqlalchemy import text
    from superset import db,security_manager
    from superset.models.core import Database
    from superset.connectors.sqla.models import SqlaTable,SqlMetric,TableColumn
    from superset.models.slice import Slice
    from superset.models.dashboard import Dashboard
    import os
    session=db.session;actions={}
    try:
        session.execute(text('SELECT pg_advisory_xact_lock(81188059)'))
        session.execute(text('CREATE TABLE IF NOT EXISTS pulse_stand_report_receipt(object_uuid text PRIMARY KEY,kind text NOT NULL,object_id bigint NOT NULL,owner text NOT NULL,content_sha256 text NOT NULL)'))
        database=session.query(Database).filter_by(database_name='Pulse · отчёты фонда').with_for_update().one_or_none()
        if database is None:
            import os
            database=Database(uuid=UUID(stable_uuid('database','stand-v1')),database_name='Pulse · отчёты фонда',sqlalchemy_uri=os.environ['PULSE_BI_DATA_URI'],expose_in_sqllab=False,allow_run_async=False,allow_dml=False,allow_ctas=False,allow_cvas=False)
            database.extra=json.dumps({'engine_params':{'connect_args':{'options':'-c default_transaction_read_only=on -c statement_timeout=45000'}}})
            session.add(database);session.flush()
        if database.sqlalchemy_uri_decrypted!=os.environ['PULSE_BI_DATA_URI']:raise ValueError('stand database source changed')
        if database.expose_in_sqllab or database.allow_dml or database.allow_ctas or database.allow_cvas:raise ValueError('unsafe stand database configuration')
        datasets={};slices={};objects={};receipts={}
        for kind,model,keys in [('dataset',SqlaTable,DATASETS),('chart',Slice,CHART_KEYS),('dashboard',Dashboard,DASHBOARDS)]:
            for key in keys:
                uid=stable_uuid(kind,key)
                obj=session.query(model).filter_by(uuid=UUID(uid)).with_for_update().one_or_none()
                receipt=session.execute(text('SELECT kind,object_id,owner,content_sha256 FROM pulse_stand_report_receipt WHERE object_uuid=:uid FOR UPDATE'),{'uid':uid}).first()
                if obj is None:
                    if receipt is not None:raise ValueError('orphan seed ownership receipt')
                    if kind=='dataset':obj=SqlaTable(database=database,table_name='stand_v1_'+key,schema='curated',uuid=UUID(uid))
                    elif kind=='chart':obj=Slice(slice_name=key,uuid=UUID(uid),datasource_type='table')
                    else:obj=Dashboard(dashboard_title=key,slug='pulse-stand-v1-'+key,uuid=UUID(uid))
                    session.add(obj);session.flush();actions[uid]='create'
                objects[(kind,key)]=obj;receipts[(kind,key)]=receipt
                if kind=='dataset':datasets[key]=obj
                if kind=='chart':slices[key]=obj
        manifest=ReportManifest(database.id,{k:v.id for k,v in datasets.items()},{k:v.id for k,v in slices.items()},snapshot['as_of'],snapshot['start'],snapshot['end'])
        charts=stand_charts(manifest)
        from datetime import datetime,timedelta
        from zoneinfo import ZoneInfo
        local=datetime.fromisoformat(snapshot['as_of'].replace('Z','+00:00')).astimezone(ZoneInfo('Europe/Moscow')).date()
        production_range=f"{local-timedelta(days=90)} : {local}"
        for chart in charts:
            if chart['dataset'] in {'flow','operating'}:chart['params']['time_range']=production_range
        for (kind,key),obj in objects.items():
            uid=stable_uuid(kind,key)
            if kind=='dataset':
                payload=dataset_payload(key,database.id)
                from stand_data import INTS,FLOATS,BOOLS,TIMES,DATES
                for column in payload['columns']:
                    field=column['column_name']
                    column['type']='BIGINT' if field in INTS else 'DOUBLE PRECISION' if field in FLOATS else 'BOOLEAN' if field in BOOLS else 'TIMESTAMP WITH TIME ZONE' if field in TIMES else 'DATE' if field in DATES else 'TEXT'
                    column['expression']=None
                def actual() -> dict[str,Any]:
                    return {**{k:getattr(obj,k) for k in payload if k not in {'columns','metrics','uuid','owner_ids'}},'uuid':str(obj.uuid),
                        'columns':[{'column_name':c.column_name,'verbose_name':c.verbose_name,'groupby':c.groupby,'filterable':c.filterable,'is_dttm':c.is_dttm,'type':c.type,'expression':c.expression} for c in obj.columns],
                        'metrics':[{'metric_name':m.metric_name,'verbose_name':m.verbose_name,'expression':m.expression,'d3format':m.d3format} for m in obj.metrics]}
            elif kind=='chart':
                chart=next(c for c in charts if c['key']==key)
                payload=dict(uuid=uid,slice_name=chart['title'],datasource_id=datasets[chart['dataset']].id,datasource_type='table',viz_type=chart['params']['viz_type'],params=json.dumps(chart['params'],ensure_ascii=False))
                def actual() -> dict[str,Any]:return {k:str(obj.uuid) if k=='uuid' else getattr(obj,k) for k in payload if k!='owner_ids'}
            else:
                payload=dashboard_payload(manifest,key,[c for c in charts if c['key'] in DASHBOARDS[key][1]])
                if key=='production':
                    metadata=json.loads(payload['json_metadata'])
                    for control in metadata['native_filter_configuration']:
                        if control['filterType']=='filter_time':
                            control['defaultDataMask']={'extraFormData':{'time_range':production_range},'filterState':{'value':production_range}}
                    payload['json_metadata']=json.dumps(metadata,ensure_ascii=False)
                    payload['description']=payload['description'].replace(f"Период: {manifest.start} — {manifest.end} (правая граница исключена).",f"Период закрытых суток Europe/Moscow: {production_range} (правая граница исключена).")
                if key=='quality':payload['description']+=' Для retained100 без зарегистрированного графика ожидаемых измерений покрытие недоступно; новый график к ним не применяется. Очищенные R_izol NULL не позволяют отличить маркер от обычного пропуска: раздельные доли недоступны, валидное покрытие сохраняется.'
                layout=json.loads(payload['position_json'])
                layout['MARKDOWN-description']['meta']['code']=payload['description']
                payload['position_json']=json.dumps(layout,ensure_ascii=False)
                payload['chart_ids']=sorted(slices[k].id for k in DASHBOARDS[key][1])
                def actual() -> dict[str,Any]:return {k:(str(obj.uuid) if k=='uuid' else sorted(c.id for c in obj.slices) if k=='chart_ids' else getattr(obj,k)) for k in payload if k!='owner_ids'}
            payload.setdefault('description',None)
            payload['owner_ids']=[]
            if kind=='chart':payload['query_context']=None
            original_actual=actual
            def actual() -> dict[str,Any]:
                result=original_actual()
                result['description']=getattr(obj,'description',None)
                result['owner_ids']=sorted(owner.id for owner in getattr(obj,'owners',[]))
                if kind=='chart':result['query_context']=getattr(obj,'query_context',None)
                return result
            receipt=receipts[(kind,key)]
            digest=content_hash(payload)
            if actions.get(uid)!='create':
                current=actual()
                # Relationship ordering is not native user content.
                if kind=='dataset':
                    for field,sortkey in [('columns','column_name'),('metrics','metric_name')]:
                        current[field]=sorted(current[field],key=lambda v:v[sortkey]);payload[field]=sorted(payload[field],key=lambda v:v[sortkey])
                    digest=content_hash(payload)
                if receipt is None or tuple(receipt[:3])!=(kind,obj.id,OWNER) or receipt[3]!=content_hash(current):
                    actions[uid]='conflict';continue
                if receipt[3]==digest:
                    actions[uid]='noop';continue
                actions[uid]='update'
            for field,value in payload.items():
                if field in {'uuid','chart_ids','columns','metrics','owner_ids'}:continue
                setattr(obj,field,value)
            if kind=='dataset':
                obj.columns=[TableColumn(**column) for column in payload['columns']]
                obj.metrics=[SqlMetric(**metric) for metric in payload['metrics']]
                # Stable ordering for receipt and readback.
                payload['columns']=sorted(payload['columns'],key=lambda v:v['column_name']);payload['metrics']=sorted(payload['metrics'],key=lambda v:v['metric_name'])
                digest=content_hash(payload)
            if hasattr(obj,'owners'):obj.owners=[]
            if kind=='dashboard':obj.slices=[slices[k] for k in DASHBOARDS[key][1]]
            if actions[uid]=='create':
                session.execute(text('INSERT INTO pulse_stand_report_receipt VALUES(:uid,:kind,:id,:owner,:hash)'),dict(uid=uid,kind=kind,id=obj.id,owner=OWNER,hash=digest))
            else:
                changed=session.execute(text('UPDATE pulse_stand_report_receipt SET content_sha256=:hash WHERE object_uuid=:uid AND content_sha256=:previous'),dict(uid=uid,hash=digest,previous=receipt[3]))
                if changed.rowcount!=1:raise ValueError('concurrent seed receipt change')
        if 'conflict' in actions.values() or mode=='dry-run':session.rollback();return actions
        # Only explicit datasource grants, never database/SQLLab/Admin permissions.
        allowed=list(datasets.values())+session.query(SqlaTable).filter(SqlaTable.schema=='curated',SqlaTable.table_name.in_(['wells_registry','telemetry_hourly','incidents_journal'])).all()
        stage_datasource_permissions(session,security_manager,allowed)
        session.commit();return actions
    except BaseException:
        session.rollback();raise
