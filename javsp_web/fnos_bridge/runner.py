"""同步执行：扫描 NFO → 写入飞牛影视数据库。"""
from __future__ import annotations

import os
import time
from typing import Callable

from . import nfo as nfo_parser
from .config import BridgeSettings
from .trimdb import TrimDB

LogFn = Callable[[str], None]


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
    return candidates if len(candidates) == 1 else []


def collect_nfo_files(media_dirs: list[str], media_exts: list[str]) -> list[str]:
    """按目录收集 NFO，同一目录只保留一个（优先与正片同名的，其次非 movie.nfo）。"""
    by_dir: dict[str, str] = {}
    for root_dir in media_dirs:
        if not os.path.isdir(root_dir):
            continue
        for current, _dirs, files in os.walk(root_dir):
            if not files or os.path.basename(current).startswith("."):
                continue
            nfos = [name for name in files if name.lower().endswith(".nfo")]
            if not nfos:
                continue
            videos = [os.path.splitext(name)[0] for name in files if os.path.splitext(name)[1].lower() in media_exts]
            chosen = None
            for name in nfos:
                if os.path.splitext(name)[0] in videos:
                    chosen = name
                    break
            if chosen is None:
                for name in nfos:
                    if name.lower() != "movie.nfo":
                        chosen = name
                        break
            if chosen is None:
                chosen = nfos[0]
            by_dir[current] = os.path.join(current, chosen)
    return list(by_dir.values())


def handle_nfo(db: TrimDB, nfo_path: str, media_exts: list[str]) -> tuple[str, str]:
    meta = nfo_parser.parse(nfo_path)
    if not meta:
        return "解析失败", "NFO 解析失败"

    directory = os.path.dirname(nfo_path)
    base_name = os.path.splitext(os.path.basename(nfo_path))[0]
    videos = find_videos(directory, base_name, media_exts)

    item = None
    for video in videos:
        item = db.find_item_for_video(video)
        if item:
            break
    if not item:
        item = db.find_item_any_by_dir(directory)
    if not item:
        return "跳过", "飞牛影视里还没有这个条目"

    meta["nfo_path"] = nfo_path
    changed = db.update_item(item["guid"], meta)

    people = 0
    for order, actor in enumerate(meta["actors"]):
        person_guid = db.ensure_person(actor["name"], actor.get("thumb", ""))
        if person_guid:
            db.link_person(item["guid"], person_guid, order)
            people += 1

    tags = db.set_tags(item["guid"], meta["genres"])
    return "完成", "字段 %d，演员 %d，标签 %d" % (changed, people, tags)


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
                status, detail = handle_nfo(db, nfo_path, [item.lower() for item in settings.media_exts])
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
