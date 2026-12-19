"""飞牛同步的增量游标与待处理队列（独立 SQLite，不写生产影视库）。

稳定身份使用绝对 NFO 路径；变更签名覆盖 NFO 内容哈希、正片/封面/背景/字幕的
大小与纳秒时间戳。增量运行 stat 已知条目，并做一次轻量目录发现，找出磁盘上已有
但不在 entries/pending 的新 NFO（有界分批并记游标）；已知条目仍只按签名判断。
刮削/补图完成事件仍会立即入队，显式全库同步仍用于重建基线与修复漂移。
"""
from __future__ import annotations

import hashlib
import json
import os
import sqlite3
import time
import uuid
from contextlib import contextmanager
from pathlib import Path
from typing import Iterable

from ..scrape_status import VIDEO_EXTENSIONS, internal_media_path, movie_file_key, nfo_for_video

STATE_FILE_NAME = "fnos_sync_state.db"
IMAGE_SUFFIXES = {".jpg", ".jpeg", ".png", ".webp", ".bmp"}
IMAGE_STEMS = {"poster", "cover", "fanart", "background", "backdrop"}
IMAGE_DIRS = {"extrafanart", "extrathumbs"}
SUBTITLE_SUFFIXES = {".srt", ".ass"}


def state_path() -> Path:
    from ..storage import DATA_DIR

    return Path(DATA_DIR) / STATE_FILE_NAME


def key(path) -> str:
    return os.path.normcase(os.path.abspath(str(path)))


def _schema(conn: sqlite3.Connection) -> None:
    conn.executescript(
        """
        CREATE TABLE IF NOT EXISTS meta (
            key TEXT PRIMARY KEY,
            value TEXT NOT NULL
        );
        CREATE TABLE IF NOT EXISTS entries (
            key TEXT PRIMARY KEY,
            nfo_path TEXT NOT NULL,
            video_path TEXT NOT NULL DEFAULT '',
            item_guid TEXT NOT NULL DEFAULT '',
            signature TEXT NOT NULL,
            status TEXT NOT NULL,
            mode TEXT NOT NULL DEFAULT '',
            updated_at REAL NOT NULL,
            error TEXT NOT NULL DEFAULT '',
            artwork TEXT NOT NULL DEFAULT ''
        );
        CREATE TABLE IF NOT EXISTS pending (
            key TEXT PRIMARY KEY,
            nfo_path TEXT NOT NULL,
            reason TEXT NOT NULL,
            added_at REAL NOT NULL,
            attempts INTEGER NOT NULL DEFAULT 0,
            last_error TEXT NOT NULL DEFAULT ''
        );
        CREATE TABLE IF NOT EXISTS batches (
            id TEXT PRIMARY KEY,
            mode TEXT NOT NULL,
            scope TEXT NOT NULL,
            status TEXT NOT NULL,
            started_at REAL NOT NULL,
            finished_at REAL,
            total INTEGER NOT NULL DEFAULT 0,
            updated INTEGER NOT NULL DEFAULT 0,
            skipped INTEGER NOT NULL DEFAULT 0,
            failed INTEGER NOT NULL DEFAULT 0,
            resumed INTEGER NOT NULL DEFAULT 0,
            error TEXT NOT NULL DEFAULT ''
        );
        """
    )


_ready: set = set()


@contextmanager
def connection():
    folder = state_path().parent
    folder.mkdir(parents=True, exist_ok=True)
    key = str(state_path())
    conn = sqlite3.connect(state_path(), timeout=15)
    try:
        conn.row_factory = sqlite3.Row
        conn.execute("PRAGMA busy_timeout=15000")
        conn.execute("PRAGMA journal_mode=WAL")
        # Schema once per state file: every mark/queue call used to re-run five DDL statements.
        if key not in _ready or not conn.execute("SELECT 1 FROM sqlite_master WHERE name='pending'").fetchone():
            _schema(conn)
            columns = {row[1] for row in conn.execute("PRAGMA table_info(entries)")}
            if "artwork" not in columns:
                # Pre-164 state files only knew metadata; artwork stamps are new.
                conn.execute("ALTER TABLE entries ADD COLUMN artwork TEXT NOT NULL DEFAULT ''")
            _ready.add(key)
        yield conn
        conn.commit()
    except BaseException:
        conn.rollback()
        raise
    finally:
        conn.close()


def _read_meta(conn: sqlite3.Connection, name: str) -> str:
    row = conn.execute("SELECT value FROM meta WHERE key=?", (name,)).fetchone()
    return str(row[0]) if row else ""


def baseline_at() -> float:
    with connection() as conn:
        try:
            return float(_read_meta(conn, "baseline_at") or 0)
        except ValueError:
            return 0.0


def record_baseline(count: int) -> None:
    with connection() as conn:
        conn.execute("INSERT OR REPLACE INTO meta VALUES('baseline_at',?)", (str(time.time()),))
        conn.execute("INSERT OR REPLACE INTO meta VALUES('baseline_entries',?)", (str(int(count)),))


DISCOVERY_CURSOR_META = "discover_cursor"


def discovery_cursor() -> str:
    """Persisted rotation cursor for bounded new-NFO discovery (empty = covered)."""
    if not state_path().exists():
        return ""
    with connection() as conn:
        return _read_meta(conn, DISCOVERY_CURSOR_META)


def set_discovery_cursor(value: str) -> None:
    with connection() as conn:
        conn.execute("INSERT OR REPLACE INTO meta VALUES(?,?)",
                     (DISCOVERY_CURSOR_META, str(value or "")))


def _read_directory(directory: Path) -> tuple[tuple[str, bool, bool], ...] | None:
    """Read names and file kind once; no per-entry stat is needed for matching."""
    try:
        with os.scandir(directory) as iterator:
            entries = []
            for entry in iterator:
                try:
                    entries.append((entry.name, entry.is_file(), entry.is_dir()))
                except OSError:
                    continue
    except OSError:
        return None
    entries.sort(key=lambda item: item[0])
    return tuple(entries)


def _directory_snapshot(directory, cache: dict | None):
    path = Path(str(directory))
    entry_key = ("dir", key(path))
    if cache is None:
        entries = _read_directory(path)
        return None if entries is None else (None, entries)
    try:
        stat = path.stat()
    except OSError:
        cache.pop(entry_key, None)
        return None
    identity = (stat.st_dev, stat.st_ino, stat.st_mtime_ns, stat.st_size)
    hit = cache.get(entry_key)
    if hit is not None and hit[0] == identity:
        return hit
    entries = _read_directory(path)
    if entries is None:
        cache.pop(entry_key, None)
        return None
    cache[entry_key] = (identity, entries)
    return identity, entries


def directory_entries(directory, cache: dict | None = None) -> tuple[tuple[str, bool, bool], ...] | None:
    """One-run directory snapshot shared by signature, matching and reverse lookup.

    ``cache`` is owned by a single caller round (``run_once``) and never persists
    between runs. A changed directory identity or mtime invalidates it, and an
    unreadable directory is never cached, so a remount is rescanned.
    """
    snapshot = _directory_snapshot(directory, cache)
    return None if snapshot is None else snapshot[1]


def _nfos_for_directory(directory: Path) -> list[Path]:
    found: list[Path] = []
    for current, dirs, files in os.walk(directory):
        dirs[:] = [name for name in dirs if not name.startswith(".") and not internal_media_path(os.path.join(current, name))]
        if internal_media_path(current) or os.path.basename(current).startswith("."):
            continue
        for name in files:
            if name.lower().endswith(".nfo"):
                found.append(Path(current) / name)
    return found


def _nfos_for_path(path, cache: dict | None = None) -> list[Path]:
    target = Path(str(path))
    if target.suffix.lower() == ".nfo" and target.is_file():
        return [target]
    if target.is_file() and target.suffix.lower() in VIDEO_EXTENSIONS:
        entries = directory_entries(target.parent, cache)
        try:
            files = [target.parent / name for name, is_file, _ in entries if is_file] if entries is not None else None
            nfo = nfo_for_video(target, files)
        except OSError:
            return []
        return [Path(nfo)] if nfo else []
    if target.is_dir() and not internal_media_path(target):
        return _nfos_for_directory(target)
    return []


def _nfos_for_paths(paths: Iterable, cache: dict | None = None):
    """Canonical-path batch dedupe: a walked directory covers all paths inside it."""
    seen: set[str] = set()
    walked: list[str] = []
    for path in paths or ():
        target = Path(str(path))
        path_key = key(target)
        if path_key in seen:
            continue
        seen.add(path_key)
        if any(path_key == base or path_key.startswith(base + os.sep) for base in walked):
            continue
        yield from _nfos_for_path(target, cache)
        if target.is_dir() and not internal_media_path(target):
            walked.append(path_key)


def enqueue(paths: Iterable, reason: str = "scrape", cache: dict | None = None) -> int:
    """Queue every NFO reachable from task output paths; returns newly queued rows.

    Re-queuing an unchanged NFO keeps its original ``reason`` and ``added_at`` so
    retry order and the reason it entered the queue are not rewritten.
    """
    cache = {} if cache is None else cache
    nfos: dict[str, Path] = {}
    for nfo in _nfos_for_paths(paths, cache):
        nfos[key(nfo)] = nfo
    if not nfos:
        return 0
    now = time.time()
    with connection() as conn:
        existing = {row[0] for row in conn.execute("SELECT key FROM pending")}
        rows = [(entry_key, str(nfo.absolute()), reason, now)
                for entry_key, nfo in nfos.items() if entry_key not in existing]
        if not rows:
            return 0
        before = conn.total_changes
        # OR IGNORE still wins a race with another enqueue without touching the row.
        conn.executemany(
            "INSERT OR IGNORE INTO pending(key,nfo_path,reason,added_at) VALUES(?,?,?,?)", rows)
        return int(conn.total_changes - before)


def _directory_info(directory, extensions: set[str], cache: dict | None) -> dict | None:
    """Derived per-directory index: one pass serves every sibling NFO and the reverse lookup."""
    snapshot = _directory_snapshot(directory, cache)
    if snapshot is None:
        return None
    identity, entries = snapshot
    info_key = ("info", key(directory), tuple(sorted(extensions)))
    if cache is not None and identity is not None:
        hit = cache.get(info_key)
        if hit is not None and hit[0] == identity:
            return hit[1]
    videos: list[str] = []
    images: list[str] = []
    subtitles: list[str] = []
    by_stem: dict[str, list[str]] = {}
    video_keys: set[str] = set()
    for name, is_file, is_dir in entries:
        stem, suffix = os.path.splitext(name)
        suffix = suffix.lower()
        if is_file:
            if suffix in extensions:
                videos.append(name)
                by_stem.setdefault(stem.casefold(), []).append(name)
                video_keys.add(movie_file_key(name))
            elif suffix in IMAGE_SUFFIXES and stem.casefold() in IMAGE_STEMS:
                images.append(name)
            elif suffix in SUBTITLE_SUFFIXES:
                subtitles.append(name)
        elif is_dir and name.casefold() in IMAGE_DIRS:
            children = directory_entries(Path(str(directory)) / name, cache)
            if children:
                images.extend(name + "/" + child for child, child_file, _ in children
                              if child_file and os.path.splitext(child)[1].lower() in IMAGE_SUFFIXES)
    order = lambda item: (item.casefold(), item)
    info = {
        "videos": tuple(sorted(videos, key=order)),
        "by_stem": {stem: tuple(sorted(names, key=order)) for stem, names in by_stem.items()},
        "keys": video_keys,
        "images": tuple(images),
        "subtitles": tuple(subtitles),
    }
    if cache is not None and identity is not None:
        cache[info_key] = (identity, info)
    return info


def _video_for_nfo(nfo_path: str, media_exts: Iterable[str], cache: dict | None = None) -> str:
    """唯一代表：与 runner 同一匹配规则的排序首片；歧义/无片时留空。"""
    directory = Path(nfo_path).parent
    extensions = {str(item).lower() for item in media_exts}
    info = _directory_info(directory, extensions, cache)
    if info is None:
        return ""
    exact = info["by_stem"].get(Path(nfo_path).stem.casefold())
    if exact:
        representative = exact[0]
    elif len(info["keys"]) == 1:
        representative = info["videos"][0]
    else:
        return ""
    return str((directory / representative).absolute()) if representative else ""


def _marker(directory: Path, name: str) -> list:
    try:
        stat = os.stat(os.path.join(str(directory), name))
    except OSError:
        return [name, None]
    return [name, stat.st_size, stat.st_mtime_ns]


def _nfo_hash(nfo: Path, cache: dict | None) -> str:
    """Hash the NFO once per run while its own stat is unchanged; a gone NFO is not cached."""
    key_name = ("nfo", str(nfo))
    try:
        stat = nfo.stat()
    except OSError:
        if cache is not None:
            cache.pop(key_name, None)
        return ""
    hit = cache.get(key_name) if cache is not None else None
    if hit is not None and hit[:3] == (stat.st_size, stat.st_mtime_ns, stat.st_ino):
        return hit[3]
    try:
        digest = hashlib.sha256(nfo.read_bytes()).hexdigest()
    except OSError:
        return ""
    if cache is not None:
        cache[key_name] = (stat.st_size, stat.st_mtime_ns, stat.st_ino, digest)
    return digest


def signature(nfo_path: str, media_exts: Iterable[str], cache: dict | None = None) -> str:
    """Stable change signature: NFO content hash + relevant sibling filesystem state.

    ``cache`` is owned by one caller round. The directory snapshot is reused across
    sibling NFOs, but it is validated against the directory stat on every call, the
    NFO hash against the NFO stat, and sibling markers are stat'ed afresh, so a
    modification, deletion or remount inside the same cache is never hidden.
    """
    nfo = Path(nfo_path)
    nfo_hash = _nfo_hash(nfo, cache)
    if not nfo_hash:
        return ""
    directory = nfo.parent
    extensions = {str(item).lower() for item in media_exts}
    info = _directory_info(directory, extensions, cache)
    if info is None:
        return hashlib.sha256(json.dumps([nfo.name, nfo_hash], ensure_ascii=False).encode()).hexdigest()
    videos = info["by_stem"].get(nfo.stem.casefold()) or info["videos"]
    stems = {os.path.splitext(name)[0].casefold() for name in videos} or {nfo.stem.casefold()}
    subtitles = [name for name in info["subtitles"]
                 if os.path.splitext(name)[0].casefold() in stems
                 or any(os.path.splitext(name)[0].casefold().startswith(stem + ".")
                        for stem in stems)]
    images = info["images"]
    payload = {
        "nfo": [nfo.name, nfo_hash],
        "videos": sorted(_marker(directory, name) for name in videos),
        "images": sorted(_marker(directory, name) for name in images),
        "subtitles": sorted(_marker(directory, name) for name in subtitles),
    }
    return hashlib.sha256(json.dumps(payload, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode()).hexdigest()


def pending_entries() -> list[dict]:
    with connection() as conn:
        rows = conn.execute("SELECT * FROM pending ORDER BY added_at, key").fetchall()
        return [dict(row) for row in rows]


def pending_count() -> int:
    with connection() as conn:
        return int(conn.execute("SELECT COUNT(*) FROM pending").fetchone()[0])


def entries() -> list[dict]:
    with connection() as conn:
        return [dict(row) for row in conn.execute("SELECT * FROM entries").fetchall()]


def scan_entries(media_exts: Iterable[str], cache: dict | None = None) -> list[dict]:
    """Stat every known entry once; never walks media directories."""
    rows = entries()
    for row in rows:
        row["current_signature"] = signature(row["nfo_path"], media_exts, cache)
    return rows


def for_paths(paths: Iterable, media_exts: Iterable[str], reason: str = "scrape",
              cache: dict | None = None) -> list[dict]:
    """Resolve explicit scrape-batch paths for this run only."""
    cache = {} if cache is None else cache
    resolved: dict[str, dict] = {}
    for nfo in _nfos_for_paths(paths, cache):
        entry_key = key(nfo)
        resolved[entry_key] = {
            "key": entry_key,
            "nfo_path": str(nfo.absolute()),
            "video_path": _video_for_nfo(str(nfo), media_exts, cache),
            "reason": reason,
            "attempts": 0,
            "last_error": "",
        }
    return list(resolved.values())


def clear_pending(entry_key: str) -> None:
    with connection() as conn:
        conn.execute("DELETE FROM pending WHERE key=?", (entry_key,))


def forget(entry_key: str) -> None:
    with connection() as conn:
        conn.execute("DELETE FROM pending WHERE key=?", (entry_key,))
        conn.execute("DELETE FROM entries WHERE key=?", (entry_key,))


def mark_success(entry_key: str, nfo_path: str, video_path: str, item_guid: str,
                 signature_value: str, mode: str, artwork: str = "") -> None:
    with connection() as conn:
        conn.execute(
            "INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error,artwork) "
            "VALUES(?,?,?,?,?,'succeeded',?,?,'',?) "
            "ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, video_path=excluded.video_path, "
            "item_guid=excluded.item_guid, signature=excluded.signature, status='succeeded', "
            "mode=excluded.mode, updated_at=excluded.updated_at, error='', artwork=excluded.artwork",
            (entry_key, nfo_path, video_path, item_guid, signature_value, mode, time.time(), artwork),
        )
        conn.execute("DELETE FROM pending WHERE key=?", (entry_key,))


def mark_success_many(rows, mode: str) -> int:
    """Persist several successful entries in one transaction.

    A batch sync marks every film; one commit per film was pure fsync overhead.
    A crash between flushes only leaves those films in ``pending`` (retried next run).
    Rows carry the artwork stamp from this run's actual writes so the next run can
    prove the target files are still the ones it wrote.
    """
    values = [(row[0], row[1], row[2], row[3], row[4], row[5] if len(row) > 5 else "")
              for row in rows]
    if not values:
        return 0
    now = time.time()
    with connection() as conn:
        conn.executemany(
            "INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error,artwork) "
            "VALUES(?,?,?,?,?,'succeeded',?,?,'',?) "
            "ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, video_path=excluded.video_path, "
            "item_guid=excluded.item_guid, signature=excluded.signature, status='succeeded', "
            "mode=excluded.mode, updated_at=excluded.updated_at, error='', artwork=excluded.artwork",
            [(*row[:5], mode, now, row[5]) for row in values],
        )
        conn.executemany("DELETE FROM pending WHERE key=?", [(row[0],) for row in values])
    return len(values)


def mark_skipped(entry_key: str, nfo_path: str, video_path: str,
                 signature_value: str, mode: str, detail: str = "") -> None:
    with connection() as conn:
        conn.execute(
            "INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error) "
            "VALUES(?,?,?,'',?,'skipped',?,?,?) "
            "ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, video_path=excluded.video_path, "
            "signature=excluded.signature, status='skipped', mode=excluded.mode, "
            "updated_at=excluded.updated_at, error=excluded.error",
            (entry_key, nfo_path, video_path, signature_value, mode, time.time(), detail),
        )
        conn.execute("DELETE FROM pending WHERE key=?", (entry_key,))


def mark_failure(entry_key: str, nfo_path: str, error: str, reason: str = "retry") -> None:
    now = time.time()
    with connection() as conn:
        conn.execute(
            "INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error) "
            "VALUES(?,?,'','','','failed','',?,?) "
            "ON CONFLICT(key) DO UPDATE SET status='failed', updated_at=excluded.updated_at, error=excluded.error",
            (entry_key, nfo_path, now, error),
        )
        conn.execute(
            "INSERT INTO pending(key,nfo_path,reason,added_at,attempts,last_error) VALUES(?,?,?,?,1,?) "
            "ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, reason=excluded.reason, "
            "attempts=attempts+1, last_error=excluded.last_error",
            (entry_key, nfo_path, reason, now, error),
        )


def begin_batch(mode: str, scope: str, total: int, resumed: bool = False) -> str:
    batch_id = uuid.uuid4().hex
    with connection() as conn:
        conn.execute(
            "INSERT INTO batches(id,mode,scope,status,started_at,total,resumed) VALUES(?,?,?,'running',?,?,?)",
            (batch_id, mode, scope, time.time(), int(total), 1 if resumed else 0),
        )
    return batch_id


def finish_batch(batch_id: str, summary: dict) -> None:
    with connection() as conn:
        conn.execute(
            "UPDATE batches SET status=?, finished_at=?, total=?, updated=?, skipped=?, failed=?, error=? WHERE id=?",
            ("failed" if summary.get("error") else "completed", time.time(), int(summary.get("found") or 0),
             int(summary.get("updated") or 0), int(summary.get("skipped") or 0),
             int(summary.get("failed") or 0), str(summary.get("error") or ""), batch_id),
        )


def recover_interrupted() -> dict | None:
    """Mark a batch abandoned by a previous process so a resume can be scheduled."""
    with connection() as conn:
        row = conn.execute("SELECT * FROM batches WHERE status='running' ORDER BY started_at DESC LIMIT 1").fetchone()
        if not row:
            return None
        conn.execute("UPDATE batches SET status='interrupted' WHERE status='running'")
        return dict(row)


def stats() -> dict:
    with connection() as conn:
        counts = conn.execute(
            "SELECT (SELECT COUNT(*) FROM entries) AS known, "
            "(SELECT COUNT(*) FROM pending) AS pending, "
            "(SELECT COUNT(*) FROM pending WHERE attempts > 0) AS retry"
        ).fetchone()
        counts = {name: int(counts[name]) for name in ("known", "pending", "retry")}
        batch = conn.execute("SELECT * FROM batches ORDER BY started_at DESC LIMIT 1").fetchone()
        try:
            baseline = float(_read_meta(conn, "baseline_at") or 0)
        except ValueError:
            baseline = 0.0
        return {
            **counts,
            "baseline_at": baseline,
            "baseline_entries": int(_read_meta(conn, "baseline_entries") or 0),
            "last_batch": dict(batch) if batch else None,
        }
