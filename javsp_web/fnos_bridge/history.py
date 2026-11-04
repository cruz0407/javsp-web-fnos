"""Small durable run history, independent of scheduler lifetime."""
import json
import threading
import uuid

from .. import storage

_lock=threading.RLock()


def load_runs():
    path=storage.DATA_DIR/'fnos_sync_history.json'
    try:
        payload=json.loads(path.read_text(encoding='utf-8'))
        return [r for r in payload if isinstance(r,dict) and r.get('id')][:20] if isinstance(payload,list) else []
    except FileNotFoundError:
        return []


def append_run(run):
    with _lock:
        rows=load_runs()
        results=run.get('results') or []
        record={**run,'id':uuid.uuid4().hex,'results':results[:200],'results_total':len(results)}
        path=storage.DATA_DIR/'fnos_sync_history.json'
        storage._write_json(path,[record,*rows][:20])
        return record
