"""Создаёт однократный private0600 env для собственного standalone стенда."""
from __future__ import annotations
import argparse
import os
from pathlib import Path
import secrets
import shlex
import uuid


def main() -> None:
    parser=argparse.ArgumentParser()
    parser.add_argument('--private-dir',type=Path,required=True)
    for name in ('backend','frontend','data','ml','model','contracts','models'):parser.add_argument('--'+name+'-dir',type=Path,required=True)
    args=parser.parse_args();private=args.private_dir.resolve();private.mkdir(mode=0o700,parents=True,exist_ok=False)
    values={'COMPOSE_PROJECT_NAME':'pulse-devstand','PULSE_TARGET_UUID':str(uuid.uuid4()),'PULSE_PRIVATE_DIR':str(private)}
    for name in ('backend','frontend','data','ml','model','contracts','models'):values['PULSE_'+name.upper()+'_DIR']=str(getattr(args,name+'_dir').resolve(strict=True))
    for name in ('DB_PASSWORD','READER_PASSWORD','LIVE_WRITER_PASSWORD','BI_PASSWORD','META_PASSWORD','ML_KEY','BI_SECRET','GATEWAY_SECRET'):values['PULSE_'+name]=secrets.token_hex(32)
    values.update(PULSE_POSTGRES_IMAGE='sha256:ca0bd484cb98bf4b24eb1010e73fb3fcbd6714d240fbc1a10eea5b7dbecb641d',
                  PULSE_GO_IMAGE='golang:1.25-alpine@sha256:1ae0735f00daffa3aaf1363a5184c0d2dc55c78e3db4ec70241cdac97bf84b59',
                  PULSE_RUNTIME_IMAGE='gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab',
                  PULSE_NODE_IMAGE='node:22-alpine@sha256:fe4f6d74e20370acb04ad889077d14d0f64a9c8ea6a42bc60cddf1e844699914',
                  PULSE_NGINX_IMAGE='nginx:stable-alpine@sha256:47928bf67eb62a1863cb08d9ecb52d3e704304ba614eaee17884204677702951',
                  PULSE_ML_BASE_IMAGE='pulse-ml-service:o1-f1',PULSE_DATA_BASE_IMAGE='pulse-data:o1-f1',
                  DEV_LIVE_COHORT_SHA256='',DEV_LIVE_RECIPE_SHA256='e776e23b7ee457dc970525d0515d039269d57810a608af8cbbcda92a09173072',
                  PULSE_OBSERVABILITY_ENABLED='true',PULSE_GRAFANA_PASSWORD_FILE=str(private/'grafana-password'))
    for name in ('backend','frontend','data','ml','superset'):values['PULSE_'+name.upper()+'_IMAGE']='pulse-devstand-'+name+':locked'
    for name,content in [('dev.env','\n'.join(k+'='+shlex.quote(v) for k,v in values.items())+'\n'),('grafana-password',secrets.token_hex(24))]:
        fd=os.open(private/name,os.O_CREAT|os.O_EXCL|os.O_WRONLY,0o600)
        with os.fdopen(fd,'w') as f:f.write(content)
    print(f'private configuration created: {private}/dev.env')

if __name__=='__main__':main()
