"""按账号记住路径浏览历史（每个用途 key 一条 last + 最近 5 条）。"""
from __future__ import annotations

import json
import os
import tempfile
import threading
from pathlib import Path

HISTORY_FILE_NAME = "path-history.json"
ALLOWED_KEYS: tuple[str, ...] = ("scrape", "schedule", "preset-output")
RECENT_LIMIT = 5
_LOCK = threading.RLock()


class HistoryError(ValueError):
    """非法的历史记录请求。"""


def history_path() -> Path:
    from . import storage

    return Path(storage.DATA_DIR) / HISTORY_FILE_NAME


def _read_all() -> dict:
    path = history_path()
    if not path.is_file():
        return {}
    try:
        payload = json.loads(path.read_text(encoding="utf-8") or "{}")
    except (OSError, json.JSONDecodeError):
        return {}
    return payload if isinstance(payload, dict) else {}


def _write_all(payload: dict) -> None:
    path = history_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    handle, temp_name = tempfile.mkstemp(dir=path.parent, prefix=".path-history.", suffix=".tmp")
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as stream:
            json.dump(payload, stream, ensure_ascii=False, indent=2)
        os.chmod(temp_name, 0o600)
        os.replace(temp_name, path)
    except OSError:
        try:
            os.unlink(temp_name)
        except OSError:
            pass
        raise


def _normalize(username: str, key: str, path: str) -> tuple[str, str, str]:
    username = str(username or "").strip()
    key = str(key or "").strip()
    path = str(path or "").strip()
    if not username:
        raise HistoryError("缺少用户名")
    if key not in ALLOWED_KEYS:
        raise HistoryError("不支持的路径用途：%s" % key)
    if not path:
        raise HistoryError("路径不能为空")
    if len(path) > 2048:
        raise HistoryError("路径过长")
    return username, key, path


def load_history(username: str) -> dict[str, dict]:
    """返回该账号所有用途的历史；文件缺失/损坏时返回空字典。"""
    username = str(username or "").strip()
    if not username:
        return {}
    with _LOCK:
        payload = _read_all()
    account = payload.get(username)
    return account if isinstance(account, dict) else {}


def record_path(username: str, key: str, path: str) -> dict:
    """保存一次浏览/选择；返回该用途最新的记录。"""
    username, key, path = _normalize(username, key, path)
    with _LOCK:
        payload = _read_all()
        account = payload.get(username)
        if not isinstance(account, dict):
            account = {}
            payload[username] = account
        record = account.get(key)
        if not isinstance(record, dict):
            record = {}
        recent = [item for item in (record.get("recent") or []) if isinstance(item, str) and item and item != path]
        recent.insert(0, path)
        record = {"last": path, "recent": recent[:RECENT_LIMIT], "updated_at": _now_ms()}
        account[key] = record
        _write_all(payload)
    return record


def _now_ms() -> int:
    import time

    return int(time.time() * 1000)
