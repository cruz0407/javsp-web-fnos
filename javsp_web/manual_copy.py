"""Field-level manual copy protection that survives rescrapes and restarts.

Only fields the user explicitly changed are stored. Japanese originals are
never stored here: the scrape pipeline keeps writing them from DMM/FANZA.
"""
from __future__ import annotations

import threading

from . import storage
from .timeutils import now_iso

FIELDS = ("title", "plot")
_lock = threading.RLock()


def identify(dvdid=None, cid=None) -> str:
    value = str(dvdid or "").strip() or str(cid or "").strip()
    return value.upper() if value else ""


def _path():
    return storage.DATA_DIR / "manual-copy.json"


def _read() -> dict:
    value = storage._read_json(_path(), {})
    return value if isinstance(value, dict) else {}


def get(dvdid=None, cid=None) -> dict:
    identity = identify(dvdid, cid)
    if not identity:
        return {}
    record = _read().get(identity)
    return dict(record) if isinstance(record, dict) else {}


def all_records() -> dict:
    """One read for scans that protect many films; callers must not mutate it."""
    return _read()


def update(dvdid=None, cid=None, values: dict | None = None) -> dict:
    identity = identify(dvdid, cid)
    cleaned = {
        name: str((values or {}).get(name) or "").strip()
        for name in FIELDS
        if str((values or {}).get(name) or "").strip()
    }
    if not identity or not cleaned:
        return {}
    with _lock:
        data = _read()
        record = data.get(identity)
        record = dict(record) if isinstance(record, dict) else {}
        record.update(cleaned)
        record["updated_at"] = now_iso()
        data[identity] = record
        storage._write_json(_path(), data)
        return dict(record)


def remove(dvdid=None, cid=None, fields=()) -> dict:
    identity = identify(dvdid, cid)
    if not identity:
        return {}
    with _lock:
        data = _read()
        record = data.get(identity)
        if not isinstance(record, dict):
            return {}
        record = dict(record)
        for name in fields:
            if name in FIELDS:
                record.pop(name, None)
        if not any(name in record for name in FIELDS):
            data.pop(identity, None)
        else:
            record["updated_at"] = now_iso()
            data[identity] = record
        storage._write_json(_path(), data)
        return dict(record)
