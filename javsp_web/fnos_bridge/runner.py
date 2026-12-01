"""同步执行：扫描 NFO → 写入飞牛影视数据库。"""
from __future__ import annotations

import hashlib
import json
import os
import time
from functools import cache
from typing import Callable

from . import nfo as nfo_parser
from .config import BridgeSettings
from .trimdb import TrimDB
from ..scrape_status import movie_file_key, internal_media_path
from ..storage import VENDOR_DIR

LogFn = Callable[[str], None]
IMAGE_EXTS = (".jpg", ".jpeg", ".png", ".webp", ".bmp")


@cache
def _actor_aliases():
    path = VENDOR_DIR / "data" / "actress_alias.json"
    try:
        groups = json.loads(path.read_text(encoding="utf-8"))
    except FileNotFoundError:
        return {}
    owners = {}
    for canonical, aliases in groups.items():
        for name in (canonical, *aliases):
            if name:
                owners.setdefault(name, set()).add(canonical)
    result = {}
    for canonical, aliases in groups.items():
        if owners[canonical] != {canonical}:
            continue
        names = tuple(name for name in dict.fromkeys(aliases)
                      if name != canonical and owners.get(name) == {canonical})
        for name in (canonical, *names):
            result[name] = (canonical, names)
    return result


def _find_local_image(directory: str, stems: list[str]) -> str:
    for stem in stems:
        for ext in IMAGE_EXTS:
            candidate = os.path.join(directory, stem + ext)
            if os.path.isfile(candidate):
                return candidate
    return ""


def _find_local_fanart(directory: str) -> str:
    direct = _find_local_image(directory, ["fanart", "background", "backdrop"])
    if direct:
        return direct
    for sub in ("extrafanart", "extrathumbs"):
        subdir = os.path.join(directory, sub)
        if os.path.isdir(subdir):
            for name in sorted(os.listdir(subdir)):
                if name.lower().endswith(IMAGE_EXTS):
                    return os.path.join(subdir, name)
    return ""


def _artwork_relative(guid: str, kind: str) -> str:
    digest = hashlib.md5(guid.encode("utf-8")).hexdigest()
    return "/%s/%s/%s-%s.webp" % (digest[0:2], digest[2:4], kind, guid)


def _write_webp(source: str, img_root: str, relative: str, quality: int = 90) -> tuple[int, int] | None:
    try:
        from PIL import Image
    except ImportError:
        return None
    target = os.path.join(img_root, relative.lstrip("/"))
    try:
        os.makedirs(os.path.dirname(target), exist_ok=True)
        with Image.open(source) as image:
            image = image.convert("RGB")
            image.save(target, "WEBP", quality=quality, method=4)
            return image.size
    except Exception:  # noqa: BLE001 - 单张图片失败不能影响整体同步
        return None


def sync_artwork(db: TrimDB, item_guid: str, directory: str, settings: BridgeSettings, log: LogFn) -> int:
    """把目录里的 poster/fanart 写进飞牛影视图片目录并更新数据库（返回写入数量）。"""
    if not settings.sync_artwork:
        return 0
    poster = _find_local_image(directory, ["poster", "cover"])
    fanart = _find_local_fanart(directory)
    if not poster and not fanart:
        return 0
    if db.dry_run:
        _log_lines(log, "[dry-run] %s 将写入封面/背景" % os.path.basename(directory))
        return 1 if (poster or fanart) else 0
    written = 0
    poster_info = fanart_info = None
    if poster:
        relative = _artwork_relative(item_guid, "poster")
        size = _write_webp(poster, settings.trim_img_dir, relative, quality=90)
        if size:
            poster_info = (relative, size[0], size[1])
            written += 1
    if fanart:
        relative = _artwork_relative(item_guid, "fanart")
        size = _write_webp(fanart, settings.trim_img_dir, relative, quality=88)
        if size:
            fanart_info = (relative, size[0], size[1])
            written += 1
    if not poster_info and not fanart_info:
        return 0
    db.update_artwork(item_guid, poster=poster_info, fanart=fanart_info)
    host_directory = db.to_host_path(directory)
    directory_item = db.find_directory_item(host_directory)
    if directory_item and directory_item["guid"] != item_guid:
        db.update_artwork(directory_item["guid"], poster=poster_info, fanart=fanart_info)
    return written


def _log_lines(log: LogFn, message: str, level: str = "INFO") -> None:
    log(f"[{level}] {message}")


def find_videos(directory: str, base_name: str, media_exts: list[str]) -> list[str]:
    """在目录里找 NFO 对应的正片文件。"""
    try:
        entries = os.listdir(directory)
    except OSError:
        return []

    for entry in entries:
        if entry == base_name:
            continue
        stem, ext = os.path.splitext(entry)
        if stem == base_name and ext.lower() in media_exts:
            return [os.path.join(directory, entry)]

    candidates = []
    for entry in entries:
        stem, ext = os.path.splitext(entry)
        full = os.path.join(directory, entry)
        if ext.lower() in media_exts and os.path.isfile(full):
            candidates.append(full)
    return candidates if len({movie_file_key(path) for path in candidates}) == 1 else []


def collect_nfo_files(media_dirs: list[str], media_exts: list[str]) -> list[str]:
    """Collect matched sidecars, including multiple movies in a flat folder."""
    from ..scrape_status import nfo_for_video

    selected: set[str] = set()
    for root_dir in media_dirs:
        if not os.path.isdir(root_dir):
            continue
        for current, dirs, files in os.walk(root_dir):
            dirs[:]=[name for name in dirs if not internal_media_path(os.path.join(current,name))]
            if internal_media_path(current):continue
            dirs[:] = [name for name in dirs if not name.startswith('.')]
            if os.path.basename(current).startswith('.'):
                continue
            nfos = [name for name in files if name.lower().endswith('.nfo')]
            if not nfos:
                continue
            matches = set()
            for name in files:
                if os.path.splitext(name)[1].lower() not in media_exts:
                    continue
                nfo = nfo_for_video(os.path.join(current, name))
                if nfo:
                    matches.add(str(nfo))
            # Keep ambiguous/unmatched NFOs visible as skipped results.
            selected.update(matches or {os.path.join(current, name) for name in nfos})
    return sorted(selected)


def handle_nfo(db: TrimDB, nfo_path: str, media_exts: list[str], settings: BridgeSettings | None = None, log: LogFn | None = None) -> tuple[str, str]:
    meta = nfo_parser.parse(nfo_path)
    if not meta:
        return "解析失败", "NFO 解析失败"

    directory = os.path.dirname(nfo_path)
    base_name = os.path.splitext(os.path.basename(nfo_path))[0]
    videos = find_videos(directory, base_name, media_exts)
    candidates = [name for name in os.listdir(directory) if os.path.splitext(name)[1].lower() in media_exts]
    mixed = len({movie_file_key(name) for name in candidates}) > 1
    if not videos and mixed:
        return "跳过", "目录内有多部影片，无法确定此 NFO 的对应视频；请使用同名 NFO 或每部影片独立目录"
    item = None
    for video in videos:
        item = db.find_item_for_video(video, allow_directory=not mixed)
        if item:
            break
    if not item and not mixed:
        item = db.find_item_any_by_dir(directory)
    if not item:
        return "跳过", "飞牛影视里还没有这个条目"

    meta["nfo_path"] = nfo_path
    changed = db.update_item(item["guid"], meta)

    cast = {}
    for actor in meta["actors"]:
        name = actor["name"]
        identity = _actor_aliases().get(name, (name, ()))
        if identity not in cast or not cast[identity]:
            cast[identity] = actor["thumb"]

    linked = set()
    for (name, aliases), thumb in cast.items():
        person_guid = db.ensure_person(name, thumb, aliases=aliases, item_guid=item["guid"])
        if person_guid and person_guid not in linked:
            db.link_person(item["guid"], person_guid, len(linked))
            if aliases:
                db.prune_actor_alias_links(item["guid"], person_guid, (name, *aliases))
            linked.add(person_guid)

    tags = db.set_tags(item["guid"], meta["genres"])
    artwork = 0
    if settings is not None and log is not None and not mixed:
        try:
            artwork = sync_artwork(db, item["guid"], directory, settings, log)
        except Exception as exc:  # noqa: BLE001
            _log_lines(log, "封面同步失败（%s）：%s" % (os.path.basename(directory), exc), "WARN")
    detail = "字段 %d，演员 %d，标签 %d，图片 %d" % (changed, len(linked), tags, artwork)
    if mixed:
        detail += "（多影片目录，跳过无法对应的通用封面/背景图）"
    return "完成", detail


def run_once(settings: BridgeSettings, log: LogFn, dry_run: bool = False) -> dict:
    """执行一次同步；返回结构化结果（供 API/UI 展示）。"""
    started = time.time()
    summary = {
        "dry_run": bool(dry_run),
        "started_at": time.time(),
        "finished_at": None,
        "duration": 0.0,
        "found": 0,
        "updated": 0,
        "skipped": 0,
        "failed": 0,
        "results": [],
        "error": "",
    }
    media_dirs = [item for item in settings.media_dirs if item]
    _log_lines(log, "开始同步：媒体目录 %s" % (", ".join(media_dirs) or "(未配置)"))
    if settings.path_map:
        for container, host in settings.path_map.items():
            _log_lines(log, "路径映射：%s → %s" % (container, host))

    nfo_files = collect_nfo_files(media_dirs, [item.lower() for item in settings.media_exts])
    summary["found"] = len(nfo_files)
    if not nfo_files:
        _log_lines(log, "没有找到 NFO 文件")
        summary["finished_at"] = time.time()
        summary["duration"] = round(time.time() - started, 2)
        return summary

    _log_lines(log, "发现 %d 个 NFO 文件" % len(nfo_files))
    if dry_run:
        _log_lines(log, "试运行：只检查匹配关系，不写数据库", "WARN")

    try:
        db = TrimDB(
            settings.trim_db,
            settings.trim_img_dir,
            dry_run=dry_run,
            backup=settings.backup_db,
            proxy=settings.proxy,
            overwrite=settings.overwrite,
            download_images=settings.download_actor_images,
            http_timeout=settings.http_timeout,
            max_img_bytes=settings.max_img_bytes,
            path_map=settings.path_map,
        ).open()
        _log_lines(log, "已连接飞牛影视数据库：%s" % settings.trim_db)
    except Exception as exc:  # noqa: BLE001
        _log_lines(log, "打开数据库失败：%s" % exc, "ERROR")
        summary["error"] = "打开数据库失败：%s" % exc
        summary["failed"] = len(nfo_files)
        summary["finished_at"] = time.time()
        summary["duration"] = round(time.time() - started, 2)
        return summary

    try:
        for nfo_path in nfo_files:
            name = os.path.basename(os.path.dirname(nfo_path)) or os.path.basename(nfo_path)
            try:
                status, detail = handle_nfo(db, nfo_path, [item.lower() for item in settings.media_exts], settings, log)
            except Exception as exc:  # noqa: BLE001
                summary["failed"] += 1
                summary["results"].append({"name": name, "status": "失败", "detail": str(exc)})
                _log_lines(log, "[失败] %s：%s" % (name, exc), "ERROR")
                continue
            if status == "完成":
                summary["updated"] += 1
                _log_lines(log, "[完成] %s → 已更新（%s）" % (name, detail))
            elif status == "跳过":
                summary["skipped"] += 1
                _log_lines(log, "[跳过] %s → %s" % (name, detail))
            else:
                summary["failed"] += 1
                _log_lines(log, "[失败] %s：%s" % (name, detail), "ERROR")
            summary["results"].append({"name": name, "status": status, "detail": detail})
    finally:
        try:
            db.close()
        except Exception:  # noqa: BLE001
            pass

    summary["finished_at"] = time.time()
    summary["duration"] = round(time.time() - started, 2)
    _log_lines(
        log,
        "同步结束：成功 %d，跳过 %d，失败 %d，用时 %.2f 秒"
        % (summary["updated"], summary["skipped"], summary["failed"], summary["duration"]),
    )
    return summary
