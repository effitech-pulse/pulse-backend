"""Writer-only entrypoint: без свежего host lease новые ticks запрещены."""
from __future__ import annotations
import json
import logging
import os
from pathlib import Path
import time
from datetime import datetime, timezone
from live_guard import authorized


def main() -> None:
    """При смерти host guard producer самостоятельно завершится максимум за60с."""
    from utils.telemetry_emulator.dev_live import DevLiveProducer
    logging.basicConfig(level=logging.INFO)
    target=os.environ['DEV_DATA_TARGET_ID'];cohort=os.environ['DEV_LIVE_COHORT_SHA256'];recipe=os.environ['DEV_LIVE_RECIPE_SHA256']
    try:
        producer=DevLiveProducer(os.environ['DEV_LIVE_WRITE_DSN'],target,cohort,recipe,mode=os.environ.get('DEV_LIVE_MODE',''),step_seconds=int(os.environ.get('DEV_LIVE_STEP_SECONDS','300')))
        while True:
            state=json.loads(Path('/live/guard.json').read_text())
            if not authorized(state,target,cohort,recipe,time.time()):
                raise ValueError('live guard lease unavailable')
            result=producer.tick(datetime.now(timezone.utc))
            logging.info('live_tick status=%s inserted=%d duplicates=%d',result.status,result.inserted,result.duplicates)
            if result.status!='running':break
            time.sleep(5 if result.inserted else 20)
    except Exception:
        logging.error('live_producer_stopped code=guard_or_tick_failed')
        raise SystemExit(1) from None


if __name__=='__main__':main()
