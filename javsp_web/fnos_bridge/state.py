"""飞牛同步的增量游标与待处理队列（独立 SQLite，不写生产影视库）。

稳定身份使用绝对 NFO 路径；变更签名覆盖 NFO 内容哈希、正片/封面/背景/字幕的
大小与纳秒时间戳。增量运行只 stat 已知条目，不遍历媒体目录，因此新增条目必须
由刮削/补图完成事件入队，或由显式全库同步重建基线。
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

from .video_match import EXACT, SINGLE, match_video
from ..scrape_status import VIDEO_EXTENSIONS, internal_media_path, nfo_for_video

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
            error TEXT NOT NULL DEFAULT ''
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


def _nfos_for_path(path) -> list[Path]:
    target = Path(str(path))
    if target.suffix.lower() == ".nfo" and target.is_file():
        return [target]
    if target.is_file() and target.suffix.lower() in VIDEO_EXTENSIONS:
        nfo = nfo_for_video(target)
        return [Path(nfo)] if nfo else []
    if target.is_dir() and not internal_media_path(target):
        return _nfos_for_directory(target)
    return []


def enqueue(paths: Iterable, reason: str = "scrape") -> int:
    """Queue every NFO reachable from task output paths; returns new/changed rows."""
    nfos: dict[str, Path] = {}
    for path in paths or ():
        for nfo in _nfos_for_path(path):
            nfos[key(nfo)] = nfo
    if not nfos:
        return 0
    now = time.time()
    with connection() as conn:
        before = conn.execute("SELECT COUNT(*) FROM pending").fetchone()[0]
        for entry_key, nfo in nfos.items():
            conn.execute(
                "INSERT INTO pending(key,nfo_path,reason,added_at) VALUES(?,?,?,?) "
                "ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, reason=excluded.reason, added_at=excluded.added_at",
                (entry_key, str(nfo.absolute()), reason, now),
            )
        after = conn.execute("SELECT COUNT(*) FROM pending").fetchone()[0]
        return int(after - before)


def _video_for_nfo(nfo_path: str, media_exts: Iterable[str]) -> str:
    """唯一代表：与 runner 同一匹配规则的排序首片；歧义/无片时留空。"""
    directory = Path(nfo_path).parent
    extensions = {str(item).lower() for item in media_exts}
    try:
        candidates = [(str(entry), True) for entry in directory.iterdir()
                      if entry.suffix.lower() in extensions and entry.is_file()]
    except OSError:
        return ""
    representative = match_video(Path(nfo_path).stem, candidates).representative
    return str(Path(representative).absolute()) if representative else ""


def _marker(path: Path, relative_to: Path) -> list:
    try:
        stat = path.stat()
    except OSError:
        return [path.relative_to(relative_to).as_posix(), None]
    return [path.relative_to(relative_to).as_posix(), stat.st_size, stat.st_mtime_ns]


def signature(nfo_path: str, media_exts: Iterable[str], cache: dict | None = None) -> str:
    """Stable change signature: NFO content hash + relevant sibling filesystem state.

    ``cache`` deduplicates the value inside one run: the scan and the post-write record
    need the same evidence, and re-reading every NFO twice per film dominated a full sync.
    """
    if cache is not None and nfo_path in cache:
        return cache[nfo_path]
    nfo = Path(nfo_path)
    try:
        nfo_bytes = nfo.read_bytes()
        nfo_hash = hashlib.sha256(nfo_bytes).hexdigest()
    except OSError:
        return ""
    directory = nfo.parent
    extensions = {str(item).lower() for item in media_exts}
    videos: list[Path] = []
    images: list[Path] = []
    subtitles: list[Path] = []
    try:
        entries = list(directory.iterdir())
    except OSError:
        value = hashlib.sha256(json.dumps([nfo.name, nfo_hash], ensure_ascii=False).encode()).hexdigest()
        if cache is not None:
            cache[nfo_path] = value
        return value
    for entry in entries:
        try:
            if entry.is_file():
                suffix = entry.suffix.lower()
                if suffix in extensions:
                    videos.append(entry)
                elif suffix in IMAGE_SUFFIXES and entry.stem.casefold() in IMAGE_STEMS:
                    images.append(entry)
                elif suffix in SUBTITLE_SUFFIXES:
                    subtitles.append(entry)
            elif entry.is_dir() and entry.name.casefold() in IMAGE_DIRS:
                try:
                    images.extend(item for item in entry.iterdir()
                                  if item.is_file() and item.suffix.lower() in IMAGE_SUFFIXES)
                except OSError:
                    pass
        except OSError:
            continue
    match = match_video(nfo.stem, [(str(video), True) for video in videos])
    if match.kind in (EXACT, SINGLE):
        owned = set(match.videos)
        videos = [video for video in videos if str(video) in owned]
    stems = {video.stem.casefold() for video in videos} or {nfo.stem.casefold()}
    subtitles = [item for item in subtitles
                 if item.stem.casefold() in stems or any(item.stem.casefold().startswith(stem + ".") for stem in stems)]
    payload = {
        "nfo": [nfo.name, nfo_hash],
        "videos": sorted(_marker(item, directory) for item in videos),
        "images": sorted(_marker(item, directory) for item in images),
        "subtitles": sorted(_marker(item, directory) for item in subtitles),
    }
    value = hashlib.sha256(json.dumps(payload, ensure_ascii=False, sort_keys=True, separators=(",", ":")).encode()).hexdigest()
    if cache is not None:
        cache[nfo_path] = value
    return value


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


def for_paths(paths: Iterable, media_exts: Iterable[str], reason: str = "scrape") -> list[dict]:
    """Resolve explicit scrape-batch paths for this run only."""
    resolved: dict[str, dict] = {}
    for path in paths or ():
        for nfo in _nfos_for_path(path):
            entry_key = key(nfo)
            resolved[entry_key] = {
                "key": entry_key,
                "nfo_path": str(nfo.absolute()),
                "video_path": _video_for_nfo(str(nfo), media_exts),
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
                 signature_value: str, mode: str) -> None:
    with connection() as conn:
        conn.execute(
            "INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error) "
            "VALUES(?,?,?,?,?,'succeeded',?,?, '') "
            "ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, video_path=excluded.video_path, "
            "item_guid=excluded.item_guid, signature=excluded.signature, status='succeeded', "
            "mode=excluded.mode, updated_at=excluded.updated_at, error=''",
            (entry_key, nfo_path, video_path, item_guid, signature_value, mode, time.time()),
        )
        conn.execute("DELETE FROM pending WHERE key=?", (entry_key,))


def mark_success_many(rows, mode: str) -> int:
    """Persist several successful entries in one transaction.

    A batch sync marks every film; one commit per film was pure fsync overhead.
    A crash between flushes only leaves those films in ``pending`` (retried next run).
    """
    values = [(entry_key, nfo_path, video_path, item_guid, signature_value)
              for entry_key, nfo_path, video_path, item_guid, signature_value in rows]
    if not values:
        return 0
    now = time.time()
    with connection() as conn:
        conn.executemany(
            "INSERT INTO entries(key,nfo_path,video_path,item_guid,signature,status,mode,updated_at,error) "
            "VALUES(?,?,?,?,?,'succeeded',?,?,'') "
            "ON CONFLICT(key) DO UPDATE SET nfo_path=excluded.nfo_path, video_path=excluded.video_path, "
            "item_guid=excluded.item_guid, signature=excluded.signature, status='succeeded', "
            "mode=excluded.mode, updated_at=excluded.updated_at, error=''",
            [(*row, mode, now) for row in values],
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
