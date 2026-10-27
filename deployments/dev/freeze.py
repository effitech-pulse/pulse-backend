"""Фиксирует проверенный локальный release; вывод не содержит environment."""
from __future__ import annotations
import hashlib
import json
import os
from pathlib import Path
from preflight import source_identity,run,PROJECT,runtime_selection


def main() -> None:
    private=Path(os.environ['PULSE_PRIVATE_DIR'])
    output=private/'release-lock.json'
    if output.exists(): raise ValueError('release already frozen; retain old proof before explicit replacement')
    sources={name:source_identity(Path(os.environ['PULSE_'+name.upper()+'_DIR'])) for name in ('backend','frontend','data','ml','model','contracts')}
    images={}
    refs,configuration_sha256=runtime_selection(Path(os.environ['PULSE_DEV_ENV']),PROJECT)
    for name,reference in refs.items():
        records=json.loads(run(['docker','image','inspect',reference]))
        record=records[0]
        packages={}
        if name in {'data','data-producer','ml'}:
            packages=json.loads(run(['docker','run','--rm','--network','none','--read-only','--entrypoint','python',reference,'-c','import importlib.metadata,json;print(json.dumps({d.metadata["Name"]:d.version for d in importlib.metadata.distributions()},sort_keys=True))']))
        images[name]={'packages':packages,'reference':reference,'id':record['Id'],'repo_digests':record.get('RepoDigests',[]),'platform':record['Os']+'/'+record['Architecture']}
    artifacts={}
    model_name='stage1_binary_v1'
    model=Path(os.environ['PULSE_MODELS_DIR'])/model_name
    for path in sorted(model.rglob('*')):
        if path.is_symlink():raise ValueError('model symlink refused')
        if path.is_file():
            digest=hashlib.sha256()
            with path.open('rb') as stream:
                for chunk in iter(lambda:stream.read(1024*1024),b''):digest.update(chunk)
            artifacts[str(path.relative_to(model))]={'bytes':path.stat().st_size,'sha256':digest.hexdigest()}
    if not {'model.cbm','meta.json','calibrator.pkl'}<=set(artifacts):raise ValueError('selected model bundle incomplete')
    record={'schema_version':1,'project':PROJECT,'target_uuid':os.environ['PULSE_TARGET_UUID'],'sources':sources,'images':images,'configuration_sha256':configuration_sha256,'dependency_bases':{'data':'sha256:a3b05517502bf3028aa03f3e4a163b04b8d3ecf51d6165839109588a2948ec90','ml':'sha256:471fe596245c0eceb60c70dbb8f8ec443b556f8ddacc4e8101ffd208458d75ab'},'model_selection':model_name,'model_artifacts':artifacts}
    fd=os.open(output,os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
    with os.fdopen(fd,'w') as f:json.dump(record,f,indent=2)
    print('release freeze saved privately; source/image drift now refuses startup')

if __name__=='__main__':main()
