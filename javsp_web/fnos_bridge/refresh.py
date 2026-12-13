"""按影片定向强刷飞牛海报：换一份飞牛数据库引用与图片文件名，只动这一部影片。

飞牛影视的 `item.posters` 是相对图片路径；同一部影片重写同名文件后，路径不变，
飞牛按路径缓存的缩略图（常见 400px）可能继续显示旧图。这里不改同步写入链，
而是在单部影片上：

1. 从该影片当前海报编码出一份**新的**版本化文件名（``poster-<guid>-v<n>.webp``），
   版本号持久化，同一张图重复强刷也会换 URL；
2. 事务内把引用这条旧路径的 `item` 行（影片行、目录行与共享该文件的其它行）
   一起改到新路径；提交前不删除旧文件，失败回滚并清理新文件；
3. 旧文件提交后仅在无人引用时删除；本地海报、人工封面标记和其它影片的引用
   一律不碰；
4. 已挂载飞牛缩略图缓存目录时，优先定向删除只属于该影片的缓存文件；未挂载时
   明确返回“未读取缓存”的检测边界，不假装失效过缓存；
5. 把版本写进增量同步的 artwork 记录，下一轮默认增量/刮削批次不会把路径改回去。

全部使用临时目录与合成 SQLite 可测；不依赖 NAS 或真实飞牛接口。
"""
from __future__ import annotations

import hashlib
import json
import os
import re
import tempfile
import threading
import time
from pathlib import Path

from .. import storage
from . import playback
from . import state as sync_state
from .manager import manager
from .runner import _find_local_image
from .trimdb import TrimDB

VERSIONS_FILE = "fnos_poster_versions.json"
CACHE_ENV = "JAVSP_FNOS_TRIM_CACHE_DIR"
DEFAULT_CACHE_DIRS = ("/trim/cache",)
# Same sidecar as cover_edit.MANUAL_MARKER (kept literal to avoid importing the editor).
MANUAL_MARKER = ".javsp-manual-cover.json"
_GUID = re.compile(r"(?:[0-9a-fA-F]{8}(?:-[0-9a-fA-F]{4}){3}-[0-9a-fA-F]{12})|[0-9a-fA-F]{32}")

_registry_lock = threading.Lock()
_film_locks: dict[str, threading.Lock] = {}
_film_locks_guard = threading.Lock()


class RefreshError(Exception):
    """User-readable failure; ``status`` becomes the HTTP status."""

    def __init__(self, message: str, status: int = 400):
        super().__init__(message)
        self.status = status


# ---------- 影片解析 ----------


def resolve_film(task_id: str) -> dict:
    """One film by id, using the same catalog/task resolution as the film page."""
    task_id = str(task_id or "").strip()
    if not task_id:
        raise RefreshError("缺少影片标识。", 400)
    if task_id.startswith("media-"):
        from ..media import catalog_task

        item = catalog_task(task_id)
        if not item:
            raise RefreshError("媒体库影片不存在或已取消绑定。", 404)
        raise RefreshError("媒体服务器影片没有本地海报文件，无法强刷飞牛封面缓存。", 400)
    from ..task_store import catalog_detail
    from ..tasks import get_task

    item = get_task(task_id) or catalog_detail(task_id)
    if not item:
        raise RefreshError("影片不存在。", 404)
    return item


def _folder_for(task: dict) -> Path:
    output = task.get("image_output") if isinstance(task.get("image_output"), dict) else {}
    progress = task.get("progress") if isinstance(task.get("progress"), dict) else {}
    progress_output = progress.get("output") if isinstance(progress.get("output"), dict) else {}
    save_dir = str(output.get("save_dir") or progress_output.get("save_dir") or "").strip()
    if save_dir:
        return Path(save_dir)
    target = Path(str(task.get("input_directory") or "").strip())
    return target if target.is_dir() else target.parent


def _source_poster(folder: Path) -> str:
    source = _find_local_image(str(folder), ["poster", "cover"])
    if not source or not os.path.isfile(source):
        raise RefreshError("影片目录里没有可用的 poster/cover 图片，无法强刷。", 400)
    return source


def _manual_marker(folder: Path) -> bool:
    try:
        return (folder / MANUAL_MARKER).is_file()
    except OSError:
        return False


# ---------- 持久化版本 ----------


def versions_path() -> Path:
    return Path(storage.DATA_DIR) / VERSIONS_FILE


def _read_versions() -> dict:
    try:
        payload = json.loads(versions_path().read_text(encoding="utf-8") or "{}")
    except (OSError, ValueError):
        return {}
    return payload if isinstance(payload, dict) else {}


def _write_versions(values: dict) -> None:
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


def _film_lock(guid: str) -> threading.Lock:
    with _film_locks_guard:
        lock = _film_locks.get(guid)
        if lock is None:
            lock = _film_locks[guid] = threading.Lock()
        return lock


# ---------- 路径与引用 ----------


def _chain(guid: str) -> re.Pattern:
    stem = re.escape(guid)
    return re.compile(r"^/[0-9A-Za-z]{2}/[0-9A-Za-z]{2}/poster-%s(?:-v(\d+))?\.webp$" % stem)


def _chain_version(pattern: re.Pattern, relative: str) -> int | None:
    match = pattern.match(relative or "")
    if not match:
        return None
    # The deterministic per-guid file is version 0; -v<n> starts at 1.
    return int(match.group(1) or 0)


def _versioned_relative(guid: str, version: int) -> str:
    digest = hashlib.md5(guid.encode("utf-8")).hexdigest()
    return "/%s/%s/poster-%s-v%d.webp" % (digest[0:2], digest[2:4], guid, version)


def _target_path(img_root: str, relative: str) -> str:
    return os.path.join(img_root, relative.lstrip("/"))


def _clear_guid(guid: str) -> str:
    guid = str(guid or "")
    if not _GUID.fullmatch(guid) or len(guid) > 64:
        raise RefreshError("飞牛条目标识无效，无法安全写入封面。", 409)
    return guid


def _connection(settings) -> TrimDB:
    if not Path(settings.trim_db).is_file():
        raise RefreshError(
            "飞牛影视数据库不存在：%s。请确认容器已把 "
            "/usr/local/apps/@appdata/trim.media/database 挂载到 /trim/db。" % settings.trim_db,
            503,
        )
    if not settings.trim_img_dir:
        raise RefreshError("尚未配置飞牛影视图片目录。", 503)
    try:
        db = TrimDB(
            settings.trim_db,
            settings.trim_img_dir,
            dry_run=False,
            backup=settings.backup_db,
            proxy=settings.proxy,
            download_images=False,
            http_timeout=settings.http_timeout,
            max_img_bytes=settings.max_img_bytes,
            path_map=settings.path_map,
        ).open()
    except FileNotFoundError as exc:
        raise RefreshError(str(exc), 503) from exc
    if not db.has_column("item", "posters"):
        db.close()
        raise RefreshError("飞牛影视数据库缺少 item.posters 字段，无法强刷封面。", 503)
    return db


def _unique(rows) -> dict | None:
    rows = list(rows)
    if not rows:
        return None
    if len(rows) > 1:
        raise RefreshError("飞牛影视找到多个匹配条目，无法确定要强刷哪一部。", 409)
    return rows[0]


def _match(db: TrimDB, task: dict, folder: Path, settings) -> dict:
    """Resolve the tracked fnOS row the same way the bridge does (any item type)."""
    paths, folders = playback._playable_paths(task, settings.path_map)
    folders = set(folders)
    folders.add(db.to_host_path(str(folder)))
    select = "SELECT guid, path, title FROM item WHERE path = ? LIMIT 2"
    for path in sorted(paths):
        row = _unique(db.conn.execute(select, (path,)).fetchall())
        if row:
            return {"guid": str(row["guid"]), "path": str(row["path"]), "title": str(row["title"] or "")}
    for path in sorted(folders):
        row = _unique(db.conn.execute(select, (path,)).fetchall())
        if row:
            return {"guid": str(row["guid"]), "path": str(row["path"]), "title": str(row["title"] or "")}
    metadata = (task.get("progress") or {}).get("metadata") or {}
    try:
        row = playback._find_guid(db.conn, paths, folders, metadata)
    except playback.PlaybackUnavailable as exc:
        raise RefreshError(str(exc), 409) from exc
    if not row:
        raise RefreshError("未在飞牛影视中找到对应影片，请检查路径映射及扫描状态。", 404)
    return {"guid": str(row["guid"]), "path": str(row["path"]), "title": str(row["title"] or "")}


def _rows(db: TrimDB, guids: list[str]) -> dict[str, str]:
    if not guids:
        return {}
    rows = db.conn.execute(
        "SELECT guid, posters FROM item WHERE guid IN (%s)" % ",".join("?" for _ in guids),
        tuple(guids),
    ).fetchall()
    return {str(row["guid"]): str(row["posters"] or "") for row in rows}


def _targets(db: TrimDB, film_guid: str, host_folder: str, old_relative: str,
             chain: re.Pattern) -> tuple[list[str], dict[str, str], list[str]]:
    """Rows that follow this poster; foreign poster choices are left alone."""
    candidates: list[str] = [film_guid]
    directory = db.find_directory_item(host_folder)
    if directory:
        candidates.append(str(directory["guid"]))
    for member in db.items_for_directory(host_folder):
        candidates.append(str(member["guid"]))
    candidates = list(dict.fromkeys(candidates))
    current = _rows(db, candidates)
    targets: list[str] = []
    kept: dict[str, str] = {}
    for guid, reference in current.items():
        if guid == film_guid and reference and not chain.match(reference):
            raise RefreshError(
                "飞牛条目当前使用的是外部/手动海报（%s），已停止覆盖；请先在飞牛影视恢复本地海报再强刷。"
                % os.path.basename(reference), 409,
            )
        if not reference or chain.match(reference) or reference == old_relative:
            targets.append(guid)
        else:
            kept[guid] = reference
    if old_relative:
        for row in db.conn.execute(
                "SELECT guid FROM item WHERE posters = ?", (old_relative,)).fetchall():
            guid = str(row["guid"])
            if guid not in targets and guid not in kept:
                targets.append(guid)
    return targets, kept, candidates


# ---------- 图片写入 ----------


def _apply_references(conn, targets: list[str], relative: str, width: int, height: int) -> list[str]:
    """Point every listed row at the new file; the caller owns the transaction."""
    now = int(time.time() * 1000)
    placeholders = ",".join("?" for _ in targets)
    before = {str(row["guid"]): str(row["posters"] or "") for row in conn.execute(
        "SELECT guid, posters FROM item WHERE guid IN (%s)" % placeholders, tuple(targets))}
    updated: list[str] = []
    for target in targets:
        if target not in before:
            continue
        conn.execute(
            "UPDATE item SET posters = ?, poster_width = ?, poster_height = ?, "
            "poster_type = 0, poster_height_width_try = 0, update_time = ? WHERE guid = ?",
            (relative, int(width), int(height), now, target),
        )
        updated.append(target)
    stored_rows = conn.execute(
        "SELECT COUNT(*) FROM item WHERE guid IN (%s) AND posters = ?" % placeholders,
        (*targets, relative)).fetchone()[0]
    if stored_rows != len(updated) or not updated:
        raise RefreshError("飞牛数据库封面引用校验失败，已回滚。", 500)
    return updated


def _encode_webp(source: str, target: str) -> tuple[int, int, int, str]:
    from PIL import Image

    folder = os.path.dirname(target)
    os.makedirs(folder, exist_ok=True)
    handle, temporary = tempfile.mkstemp(dir=folder, prefix=".poster-", suffix=".tmp")
    os.close(handle)
    try:
        with Image.open(source) as image:
            image = image.convert("RGB")
            image.save(temporary, "WEBP", quality=90, method=4)
            width, height = image.size
        with open(temporary, "rb") as stream:
            data = stream.read()
        os.replace(temporary, target)
    except Exception:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise
    try:
        os.chmod(target, 0o644)
    except OSError:
        pass
    return width, height, len(data), hashlib.sha256(data).hexdigest()


# ---------- 缓存探测与定向失效 ----------


def _cache_dirs() -> list[str]:
    configured = os.environ.get(CACHE_ENV, "")
    values = [item.strip() for item in configured.split(os.pathsep) if item.strip()]
    values.extend(DEFAULT_CACHE_DIRS)
    return list(dict.fromkeys(os.path.abspath(item) for item in values))


def _cache_boundary() -> dict:
    checked = [{"path": path, "exists": os.path.isdir(path)} for path in _cache_dirs()]
    mounted = [item["path"] for item in checked if item["exists"]]
    return {
        "mounted": bool(mounted),
        "checked": checked,
        "invalidated": 0,
        "files": [],
        "supported": False,
        "note": (
            "已挂载飞牛缓存目录，将按条目标识定向清理派生缩略图。"
            if mounted else
            "未挂载飞牛缩略图缓存目录（%s），没有读取或删除任何缓存；"
            "本次通过版本化文件名更换图片 URL，不声称缓存已失效。"
            % ("或".join(item["path"] for item in checked) or "无候选路径")
        ),
    }


def _purge_cache(guids: list[str], old_relative: str) -> dict:
    boundary = _cache_boundary()
    if not boundary["mounted"]:
        return boundary
    needles = {guid.casefold() for guid in guids if guid}
    basename = os.path.splitext(os.path.basename(old_relative or ""))[0].casefold()
    if basename:
        needles.add(basename)
    deleted: list[str] = []
    errors: list[str] = []
    for root in (item["path"] for item in boundary["checked"] if item["exists"]):
        for current, dirs, files in os.walk(root, followlinks=False):
            if current[len(root):].count(os.sep) >= 2:
                dirs[:] = []
            for name in files:
                folded = name.casefold()
                if not any(needle and needle in folded for needle in needles):
                    continue
                path = os.path.join(current, name)
                if os.path.islink(path):
                    continue
                try:
                    os.remove(path)
                    deleted.append(os.path.relpath(path, root).replace(os.sep, "/"))
                except OSError as exc:
                    errors.append("%s：%s" % (os.path.basename(path), exc))
    boundary.update(invalidated=len(deleted), files=deleted[:20], supported=True,
                    note="已定向清理 %d 个属于该影片的缓存文件。" % len(deleted)
                    if deleted else "缓存目录已挂载，但没有找到属于该影片的文件；已改用版本化文件名。")
    if errors:
        boundary["errors"] = errors[:10]
    return boundary


# ---------- 同步状态：让默认增量不再改回旧路径 ----------


def _cleanup_versions(db: TrimDB, settings, chain: re.Pattern, keep: str) -> bool:
    """Delete only this film's unreferenced version files, after the commit."""
    folder = Path(_target_path(settings.trim_img_dir, keep)).parent
    removed = False
    try:
        names = os.listdir(folder)
    except OSError:
        return False
    root = Path(settings.trim_img_dir).resolve()
    for name in names:
        candidate = folder / name
        try:
            relative = "/" + candidate.resolve().relative_to(root).as_posix()
        except (OSError, ValueError):
            continue
        if relative == keep or not chain.match(relative):
            continue
        referenced = db.conn.execute(
            "SELECT COUNT(*) FROM item WHERE posters = ?", (relative,)).fetchone()[0]
        if referenced:
            continue
        try:
            candidate.unlink()
            removed = True
        except OSError:
            continue
    return removed


def _adopt_stamp(settings, film_guid: str, folder: Path, relative: str, width: int, height: int,
                 source_hash: str, source: str, references: list[str]) -> int:
    try:
        marker = [int(os.stat(source).st_size), int(os.stat(source).st_mtime_ns)]
        target_marker = None
    except OSError:
        return 0
    try:
        stat = os.stat(_target_path(settings.trim_img_dir, relative))
        target_marker = [int(stat.st_size), int(stat.st_mtime_ns)]
    except OSError:
        return 0
    stamp = {"rel": relative, "w": int(width), "h": int(height), "src": marker,
             "hash": source_hash, "tgt": target_marker, "refs": list(references)}
    folder_key = os.path.normcase(os.path.abspath(str(folder)))
    updated = 0
    for entry in sync_state.entries():
        if entry.get("item_guid") != film_guid:
            nfo = str(entry.get("nfo_path") or "")
            if os.path.normcase(os.path.dirname(os.path.abspath(nfo))) != folder_key:
                continue
        try:
            artwork = json.loads(entry.get("artwork") or "{}")
        except ValueError:
            artwork = {}
        if not isinstance(artwork, dict):
            artwork = {}
        artwork["poster"] = stamp
        with sync_state.connection() as conn:
            conn.execute("UPDATE entries SET artwork = ? WHERE key = ?",
                         (json.dumps(artwork, ensure_ascii=False, sort_keys=True,
                                     separators=(",", ":")), entry["key"]))
        updated += 1
    return updated


# ---------- 查询 ----------


def inspect(task_id: str) -> dict:
    task = resolve_film(task_id)
    settings = manager.settings()
    folder = _folder_for(task)
    if not os.path.isdir(str(folder)):
        raise RefreshError("影片目录不可访问：%s" % folder, 409)
    try:
        source = _source_poster(folder)
    except RefreshError:
        source = ""
    db = _connection(settings)
    try:
        match = _match(db, task, folder, settings)
        guid = _clear_guid(match["guid"])
        host_folder = db.to_host_path(str(folder))
        chain = _chain(guid)
        references = _rows(db, [guid])
        current = references.get(guid, "")
        directory = db.find_directory_item(host_folder)
        if directory and not current:
            current = _rows(db, [str(directory["guid"])]).get(str(directory["guid"]), "")
        version = _chain_version(chain, current) or 0
        registry = _read_versions()
        stored = registry.get(guid) if isinstance(registry.get(guid), dict) else {}
        pinned = str(stored.get("rel") or "")
        pinned_version = (_chain_version(chain, pinned) or 0) if pinned else 0
        exists = bool(pinned) and os.path.isfile(_target_path(settings.trim_img_dir, pinned))
        reverted = bool(pinned and pinned != current and exists)
        return {
            "task_id": str(task_id),
            "film": str(match["title"] or ""),
            "guid": guid,
            "folder": str(folder),
            "source": os.path.basename(source) if source else "",
            "manual": _manual_marker(folder),
            "poster": {
                "rel": current,
                "version": version,
                "bytes": os.path.getsize(_target_path(settings.trim_img_dir, current))
                if current and os.path.isfile(_target_path(settings.trim_img_dir, current)) else 0,
            },
            "pin": {"rel": pinned, "version": pinned_version, "file_exists": exists},
            "reverted": reverted,
            "cache": _cache_boundary(),
            "can_refresh": True,
        }
    finally:
        db.close()


# ---------- 强刷 ----------


def refresh(task_id: str) -> dict:
    task = resolve_film(task_id)
    settings = manager.settings()
    folder = _folder_for(task)
    if not os.path.isdir(str(folder)):
        raise RefreshError("影片目录不可访问：%s" % folder, 409)
    source = _source_poster(folder)
    manual = _manual_marker(folder)
    db = _connection(settings)
    try:
        match = _match(db, task, folder, settings)
        guid = _clear_guid(match["guid"])
        lock = _film_lock(guid)
        with lock:
            return _refresh_locked(db, settings, task_id, match, folder, source, manual)
    finally:
        db.close()


def _refresh_locked(db: TrimDB, settings, task_id: str, match: dict, folder: Path,
                    source: str, manual: bool) -> dict:
    guid = _clear_guid(match["guid"])
    host_folder = db.to_host_path(str(folder))
    chain = _chain(guid)
    base_rows = _rows(db, [guid])
    old_relative = base_rows.get(guid, "")
    directory = db.find_directory_item(host_folder)
    directory_guid = str(directory["guid"]) if directory else ""
    if not old_relative and directory_guid:
        old_relative = _rows(db, [directory_guid]).get(directory_guid, "")
        if old_relative and not chain.match(old_relative):
            # The tracked directory row points at someone else's image; do not
            # copy or rewrite it just because the film row has no poster yet.
            raise RefreshError(
                "飞牛目录条目当前使用的是外部/手动海报（%s），已停止覆盖；请先在飞牛影视恢复本地海报再强刷。"
                % os.path.basename(old_relative), 409,
            )
    targets, kept, _ = _targets(db, guid, host_folder, old_relative, chain)
    if not targets:
        raise RefreshError("没有可更新的飞牛条目引用。", 409)
    versions = _read_versions()
    stored = versions.get(guid) if isinstance(versions.get(guid), dict) else {}
    current_versions = [value for value in (
        _chain_version(chain, _rows(db, [target]).get(target, "")) for target in targets
    ) if value]
    if stored.get("rel"):
        current_versions.append(_chain_version(chain, str(stored["rel"])) or 0)
    version = max(current_versions or [0]) + 1
    relative = _versioned_relative(guid, version)
    target_path = _target_path(settings.trim_img_dir, relative)
    if os.path.exists(target_path):
        raise RefreshError("目标版本文件已存在，请重试。", 409)

    width, height, size, digest = _encode_webp(source, target_path)
    source_hash = hashlib.sha256(Path(source).read_bytes()).hexdigest()
    old_path = _target_path(settings.trim_img_dir, old_relative) if old_relative else ""
    previous = {}
    if old_relative and os.path.isfile(old_path):
        try:
            previous = {"rel": old_relative, "bytes": os.path.getsize(old_path)}
        except OSError:
            previous = {"rel": old_relative, "bytes": 0}

    try:
        db._ensure_backup()
        db.conn.execute("BEGIN IMMEDIATE")
        try:
            updated = _apply_references(db.conn, targets, relative, width, height)
            db.conn.commit()
        except BaseException:
            db.conn.rollback()
            raise
    except BaseException:
        try:
            os.unlink(target_path)
        except OSError:
            pass
        raise

    # Committed: the new file is live. Only now may unreferenced versions go.
    removed_old = _cleanup_versions(db, settings, chain, relative)

    stamped = _adopt_stamp(settings, guid, folder, relative, width, height, source_hash, source, updated)
    versions[guid] = {
        "rel": relative,
        "version": version,
        "sha256": digest,
        "bytes": size,
        "width": int(width),
        "height": int(height),
        "source": os.path.basename(source),
        "manual": bool(manual),
        "references": list(updated),
        "previous": previous,
        "updated_at": int(time.time()),
    }
    try:
        with _registry_lock:
            _write_versions(versions)
    except OSError as exc:
        manager.log("[WARN] 飞牛封面版本记录保存失败：%s" % exc)

    cache = _purge_cache(updated, old_relative)
    mechanism = "targeted_cache+versioned_path" if cache.get("invalidated") else "versioned_path"
    manager.log("[INFO] 飞牛封面强刷：%s → %s（%d 引用，%d 字节，缓存%s）" % (
        match["title"] or task_id, relative, len(updated), size,
        "清理 %d 个" % cache["invalidated"] if cache.get("invalidated") else "未挂载"))
    return {
        "ok": True,
        "task_id": str(task_id),
        "film": str(match["title"] or ""),
        "guid": guid,
        "mechanism": mechanism,
        "poster": {
            "rel": relative,
            "version": version,
            "width": int(width),
            "height": int(height),
            "bytes": size,
            "sha256": digest,
            "url_changed": relative != old_relative,
        },
        "previous": previous,
        "references": updated,
        "skipped": kept,
        "manual": bool(manual),
        "old_file_removed": removed_old,
        "sync_state_updated": stamped,
        "cache": cache,
        "boundary": [
            "只改这部影片引用的飞牛封面路径；本地 poster/cover 与人工封面标记未改动。",
            "提交后旧图片仅在没有任何 item 行引用时删除。",
        ] + ([] if cache.get("mounted") else [
            "未挂载飞牛缩略图缓存目录：本次没有读取或删除缓存，无法证明 400px 派生图已失效。",
        ]),
    }