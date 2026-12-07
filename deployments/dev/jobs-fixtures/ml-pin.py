"""Фиксирует настоящий local bundle и pin в exact текущем Linux ML runtime."""
from __future__ import annotations
import json
import os
from pathlib import Path
from pulse_ml.bundle_registry import import_bundle
from pulse_ml.pinned_upload import describe_execution_pin

root=Path('/jobs')
digest=import_bundle(Path('/models/stage1_binary_v1'),root/'registry')
pin=describe_execution_pin('stage1_binary_v1',digest,registry_root=root/'registry')
fd=os.open(root/'pin.json',os.O_WRONLY|os.O_CREAT|os.O_EXCL,0o600)
with os.fdopen(fd,'w') as stream:json.dump(pin,stream)
