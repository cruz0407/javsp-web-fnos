"""Single artwork-version registry shared by the sync writer and force refresh.

Every artwork target is ``<kind>-<guid>-v<n>.webp`` under the usual md5 shard
folders.  ``n`` only ever grows for a film/kind: the sync writer advances it
when the source content changes, the force-refresh route advances it even when
the bytes are identical so fnOS always receives a new URL.  The same file also
records the source digest the pin was built from, which lets the writer reuse
the pinned path instead of rebuilding the deterministic legacy name.
"""
from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path
import re
import tempfile
import threading

from .. import storage

VERSIONS_FILE = "fnos_poster_versions.json"

_lock = threading.RLock()
_cache: tuple[tuple, dict] | None = None
_film_locks: dict[str, threading.Lock] = {}
_film_locks_guard = threading.Lock()


def versions_path() -> Path:
    return Path(storage.DATA_DIR) / VERSIONS_FILE


def _read_file() -> dict:
    try:
        payload = json.loads(versions_path().read_text(encoding="utf-8") or "{}")
    except (OSError, ValueError):
        return {}
    return payload if isinstance(payload, dict) else {}


def _load() -> dict:
    """Registry snapshot, reread only when the file's stat signature changes."""
    global _cache
    path = versions_path()
    try:
        stat = path.stat()
        signature = (str(path), stat.st_mtime_ns, stat.st_size)
    except OSError:
        _cache = None
        return {}
    if _cache is not None and _cache[0] == signature:
        return _cache[1]
    data = _read_file()
    _cache = (signature, data)
    return data


def _write(values: dict) -> None:
    global _cache
    path = versions_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    handle, temporary = tempfile.mkstemp(dir=path.parent, prefix=".fnos-poster-", suffix=".tmp")
    try:
        with os.fdopen(handle, "w", encoding="utf-8") as stream:
            json.dump(values, stream, ensure_ascii=False, indent=2, sort_keys=True)
        os.chmod(temporary, 0o600)
        os.replace(temporary, path)
    except OSError:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise
    _cache = None


def entry(guid: str, kind: str) -> dict:
    """The current pin for one film/kind, or an empty dict.

    Poster fields also stay at the record's top level so the registry keeps
    the documented flat shape; fanart is an extra key beside them.
    """
    record = _load().get(str(guid))
    if not isinstance(record, dict):
        return {}
    value = record.get(kind)
    if isinstance(value, dict):
        return dict(value)
    if kind == "poster":
        return {key: item for key, item in record.items() if key != "fanart"}
    return {}


def remember(guid: str, kind: str, values: dict) -> None:
    """Persist one film/kind pin atomically, keeping the other kind intact."""
    with _lock:
        data = _read_file()
        record = data.get(str(guid)) if isinstance(data.get(str(guid)), dict) else {}
        if kind == "poster":
            record.update(values)
        record[kind] = dict(values)
        data[str(guid)] = record
        _write(data)


def film_lock(guid: str) -> threading.Lock:
    """One lock per film so refresh and the sync writer never race a version."""
    with _film_locks_guard:
        lock = _film_locks.get(guid)
        if lock is None:
            lock = _film_locks[guid] = threading.Lock()
        return lock


def relative(guid: str, kind: str, version: int) -> str:
    digest = hashlib.md5(guid.encode("utf-8")).hexdigest()
    suffix = "-v%d" % version if version else ""
    return "/%s/%s/%s-%s%s.webp" % (digest[0:2], digest[2:4], kind, guid, suffix)


def pattern(guid: str, kind: str) -> re.Pattern:
    return re.compile(r"^/[0-9A-Za-z]{2}/[0-9A-Za-z]{2}/%s-%s(?:-v(\d+))?\.webp$"
                      % (re.escape(kind), re.escape(guid)))


def version_of(guid: str, kind: str, relative_path: str) -> int | None:
    """Version encoded in a target path; ``0`` for the legacy fixed name.

    ``None`` means the path belongs to another film/kind and must not be
    treated as an existing version.
    """
    match = pattern(guid, kind).match(str(relative_path or ""))
    if not match:
        return None
    return int(match.group(1) or 0)


def next_version(guid: str, kind: str, floor: int = 0) -> int:
    """Next unused version, considering the registry and any caller hint."""
    record = entry(guid, kind)
    current = int(record.get("version") or 0)
    current = max(current, version_of(guid, kind, str(record.get("rel") or "")) or 0)
    return max(current, int(floor or 0)) + 1


def pinned(guid: str, kind: str, relative_path: str, digest: str = "") -> bool:
    """True when this exact path is the recorded pin and its source still matches."""
    record = entry(guid, kind)
    if not record or str(record.get("rel") or "") != str(relative_path or ""):
        return False
    source_digest = str(record.get("source_sha256") or "")
    return not digest or not source_digest or source_digest == digest