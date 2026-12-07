"""同步执行：扫描 NFO → 写入飞牛影视数据库。"""
from __future__ import annotations

import hashlib
import json
import os
import time
from concurrent.futures import ThreadPoolExecutor, TimeoutError as FutureTimeout
from functools import cache
from typing import Callable

from . import nfo as nfo_parser
from . import state as sync_state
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


def handle_nfo(db: TrimDB, nfo_path: str, media_exts: list[str], settings: BridgeSettings | None = None, log: LogFn | None = None) -> tuple[str, str, str, str]:
    meta = nfo_parser.parse(nfo_path)
    if not meta:
        return "解析失败", "NFO 解析失败", "", ""

    directory = os.path.dirname(nfo_path)
    base_name = os.path.splitext(os.path.basename(nfo_path))[0]
    videos = find_videos(directory, base_name, media_exts)
    candidates = [name for name in os.listdir(directory) if os.path.splitext(name)[1].lower() in media_exts]
    mixed = len({movie_file_key(name) for name in candidates}) > 1
    if not videos and mixed:
        return "跳过", "目录内有多部影片，无法确定此 NFO 的对应视频；请使用同名 NFO 或每部影片独立目录", "", ""
    item = None
    matched_video = videos[0] if len(videos) == 1 else ""
    for video in videos:
        item = db.find_item_for_video(video, allow_directory=not mixed)
        if item:
            matched_video = video
            break
    if not item and not mixed:
        item = db.find_item_any_by_dir(directory)
    if not item:
        return "跳过", "飞牛影视里还没有这个条目", matched_video, ""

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
    return "完成", detail, matched_video, item["guid"]


MODE_LABELS = {
    "manual": "手动增量",
    "full": "全库",
    "scheduled": "定时",
    "scrape-batch": "刮削批次",
    "resume": "恢复批次",
}


def _candidates(settings: BridgeSettings, mode: str, scope: str, paths, log: LogFn,
                mutate: bool = True) -> tuple[list[dict], int, int, list[dict]]:
    """Resolve this run's NFO set. Incremental never walks media directories."""
    extensions = [item.lower() for item in settings.media_exts]
    if scope == "full":
        nfo_files = collect_nfo_files([item for item in settings.media_dirs if item], extensions)
        return ([{"key": sync_state.key(path), "nfo_path": path, "video_path": "", "reason": "full"}
                 for path in nfo_files], len(nfo_files), 0, [])

    if scope == "batch":
        if paths:
            rows = sync_state.for_paths(paths, extensions, "scrape-batch")
        else:
            rows = [{**row, "video_path": row.get("video_path", "")} for row in sync_state.pending_entries()]
        known = {row["key"]: row for row in sync_state.entries()}
        candidates = []
        unchanged = 0
        for row in rows:
            stored = known.get(row["key"])
            if stored and stored["status"] != "failed":
                current = sync_state.signature(row["nfo_path"], extensions)
                if current and current == stored["signature"]:
                    if mutate:
                        sync_state.clear_pending(row["key"])
                    unchanged += 1
                    continue
            candidates.append(row)
        return candidates, 0, unchanged, []

    known = sync_state.scan_entries(extensions)
    changed = [row for row in known if row["current_signature"] != row["signature"]]
    pending = sync_state.pending_entries()
    candidates: dict[str, dict] = {}
    unchanged = max(0, len(known) - len(changed))
    known_by_key = {row["key"]: row for row in known}
    for row in pending:
        stored = known_by_key.get(row["key"])
        if stored and stored["status"] != "failed":
            current = stored["current_signature"]
            if current and current == stored["signature"]:
                if mutate:
                    sync_state.clear_pending(row["key"])
                unchanged += 1
                continue
        candidates[row["key"]] = {**row, "nfo_path": row["nfo_path"], "reason": row.get("reason") or "retry"}
    for row in changed:
        if row["key"] not in candidates:
            candidates[row["key"]] = {**row, "nfo_path": row["nfo_path"],
                                      "video_path": row.get("video_path", ""), "reason": "changed"}
    if changed:
        _log_lines(log, "检测到 %d 条已知条目变更，%d 条待重试/待处理" % (len(changed), len(pending)))
    return list(candidates.values()), len(known), unchanged, known


def _signature_or_previous(nfo_path: str, extensions: list[str], previous: str) -> str:
    current = sync_state.signature(nfo_path, extensions)
    return current or previous


class PlotBackfillError(ValueError):
    """A safe, user-facing plot backfill failure."""


def _backfill_info(nfo_path: str) -> dict | None:
    """Return the code to fetch when this NFO has no plot yet, else None.

    ``nfo_parser.parse`` folds ``outline`` into ``plot``, so an NFO that only
    carries a synopsis in ``outline`` is treated as already populated.
    """
    from .. import manual_copy
    from ..discovery import normalize_code

    if not os.path.isfile(nfo_path):
        return None
    meta = nfo_parser.parse(nfo_path)
    if not meta:
        return None
    if str(meta.get("plot") or "").strip():
        return None
    code = normalize_code(meta.get("num") or "")
    if not code:
        return None
    if manual_copy.get(code).get("plot"):
        return None
    return {"code": code}


def _plot_backfill_targets(rows, candidates) -> list[dict]:
    """Known NFOs with an empty plot; regular candidates get first priority."""
    candidates_by_key = {row["key"]: row for row in candidates}
    merged: dict[str, dict] = {
        row["key"]: row for row in rows
        if row.get("key") and row.get("nfo_path") and os.path.isfile(str(row["nfo_path"]))
    }
    merged.update(candidates_by_key)
    targets = []
    for entry_key, row in merged.items():
        info = _backfill_info(str(row.get("nfo_path") or ""))
        if not info:
            continue
        targets.append({**row, **info, "key": entry_key,
                        "candidate": entry_key in candidates_by_key})
    targets.sort(key=lambda item: (0 if item["candidate"] else 1,
                                   float(item.get("updated_at") or 0), item["key"]))
    return targets


def _nfo_name(nfo_path: str) -> str:
    return os.path.basename(os.path.dirname(nfo_path)) or os.path.basename(nfo_path)


def _call_with_timeout(callback, seconds: float):
    timeout_value = max(0.05, float(seconds))
    executor = ThreadPoolExecutor(max_workers=1, thread_name_prefix="fnos-plot")
    future = executor.submit(callback)
    try:
        return future.result(timeout=timeout_value)
    except FutureTimeout as exc:
        future.cancel()
        raise PlotBackfillError(
            "单条补抓超时（%g 秒），下次增量可重试。" % timeout_value) from exc
    finally:
        executor.shutdown(wait=False)


def _translated_plot(code: str) -> dict:
    """Fetch DMM/FANZA and translate through the default preset's engine chain."""
    from .. import copy_translate, movie_copy

    fetched = movie_copy.fetch_copy(code, preset_id="default")
    original = str((fetched.get("original") or {}).get("plot") or "").strip()
    if not original:
        raise movie_copy.CopyError(movie_copy.MISSING_PLOT)
    engines = copy_translate.engines_for_preset("default")
    translated, error, used = copy_translate.translate_values_with_engines(
        code, [], {"plot": original}, engines)
    plot = str((translated or {}).get("plot") or "").strip()
    if not plot:
        raise PlotBackfillError("简介翻译失败：%s" % (error or "没有可用的翻译引擎"))
    return {"plot": plot, "original": original, "translation_engine": used}


def _record_plot_failure(summary: dict, entry_key: str, nfo_path: str, name: str,
                         error: str, log: LogFn, result_index: dict[str, int]) -> None:
    summary["failed"] += 1
    summary["plot_backfill_failed"] += 1
    sync_state.mark_failure(entry_key, nfo_path, error)
    _log_lines(log, "[补简介失败] %s：%s" % (name, error), "ERROR")
    index = result_index.get(entry_key)
    if index is not None:
        summary["results"][index]["detail"] = (
            str(summary["results"][index].get("detail") or "") + "；补抓简介失败：" + error)
    else:
        summary["results"].append({"name": name + "（补简介）", "status": "失败", "detail": error})


def _backfill_plots(db: TrimDB, settings: BridgeSettings, extensions: list[str],
                    targets: list[dict], summary: dict, log: LogFn,
                    handled_videos: dict[str, str], result_index: dict[str, int], mode: str) -> None:
    """Fetch and write plots for this run's targets, then update fnOS in the same run."""
    if not targets:
        return
    limit = max(1, int(settings.plot_backfill_limit))
    for target in targets[:limit]:
        nfo_path = str(target.get("nfo_path") or "")
        entry_key = str(target.get("key") or "")
        name = _nfo_name(nfo_path)
        # Re-check right before the network call: never overwrite a plot or a
        # manual marker written after candidate discovery.
        info = _backfill_info(nfo_path)
        if not info:
            continue
        code = info["code"]
        _log_lines(log, "[补简介] %s（%s）抓取 DMM/FANZA 简介" % (name, code))
        try:
            result = _call_with_timeout(
                lambda: _translated_plot(code), settings.plot_backfill_timeout)
        except PlotBackfillError as exc:
            _record_plot_failure(summary, entry_key, nfo_path, name, str(exc), log, result_index)
            continue
        except Exception as exc:  # noqa: BLE001 - one movie must not stop the batch
            from .. import movie_copy

            error = str(exc) if isinstance(exc, movie_copy.CopyError) else "补抓简介失败，请查看服务日志"
            _record_plot_failure(summary, entry_key, nfo_path, name, error, log, result_index)
            continue
        try:
            from ..nfo_copy import write_copy_nfo

            write_copy_nfo(nfo_path, {"plot": result["plot"], "originalplot": result["original"]})
        except Exception as exc:  # noqa: BLE001
            _record_plot_failure(summary, entry_key, nfo_path, name,
                                 "简介已抓取，但 NFO 写入失败：%s" % exc, log, result_index)
            continue
        try:
            status, detail, video, item_guid = handle_nfo(db, nfo_path, extensions, settings, log)
        except Exception as exc:  # noqa: BLE001
            _record_plot_failure(summary, entry_key, nfo_path, name,
                                 "简介已写入 NFO，但飞牛影视同步失败：%s" % exc, log, result_index)
            continue
        engine = result.get("translation_engine") or "Google → MyMemory"
        if status == "完成":
            signature_value = sync_state.signature(nfo_path, extensions)
            sync_state.mark_success(entry_key, nfo_path, video, item_guid, signature_value, mode)
            summary["plot_backfilled"] += 1
            if video:
                handled_videos[video] = video
            message = "已补抓 DMM/FANZA 简介并写入 NFO 与飞牛影视（%s）" % engine
            index = result_index.get(entry_key)
            if index is None:
                summary["updated"] += 1
                summary["results"].append({"name": name, "status": "完成", "detail": message})
                result_index[entry_key] = len(summary["results"]) - 1
            else:
                summary["results"][index]["detail"] = (
                    str(summary["results"][index].get("detail") or "") + "；" + message)
            _log_lines(log, "[补简介完成] %s → %s" % (name, message))
        elif status == "跳过":
            summary["plot_backfill_skipped"] += 1
            message = "已补抓简介并写入 NFO；飞牛影视未找到条目，下次增量会重试入库"
            _log_lines(log, "[补简介] %s → %s" % (name, message), "WARN")
            index = result_index.get(entry_key)
            if index is None:
                summary["results"].append({"name": name, "status": "跳过", "detail": message})
            else:
                summary["results"][index]["detail"] = (
                    str(summary["results"][index].get("detail") or "") + "；" + message)
        else:
            _record_plot_failure(
                summary, entry_key, nfo_path, name,
                "简介已写入 NFO，但飞牛影视同步失败：%s" % detail, log, result_index)


def run_once(settings: BridgeSettings, log: LogFn, dry_run: bool = False, *,
             mode: str = "full", scope: str | None = None, paths=None, resumed: bool = False) -> dict:
    """执行一次同步；mode=manual/scheduled/scrape-batch/full，返回结构化结果。"""
    started = time.time()
    mode = "manual" if mode == "incremental" else (mode or "full")
    if scope is None:
        scope = {"full": "full", "scrape-batch": "batch"}.get(
            mode, "full" if mode == "scheduled" and settings.schedule_mode == "full" else "incremental")
    state_stats = sync_state.stats()
    summary = {
        "dry_run": bool(dry_run),
        "mode": mode,
        "mode_label": MODE_LABELS.get(mode, mode),
        "scope": scope,
        "resumed": bool(resumed),
        "baseline_created": False,
        "auto_full": False,
        "checked": 0,
        "unchanged": 0,
        "pending_before": state_stats["pending"],
        "pending_after": state_stats["pending"],
        "subtitles": 0,
        "batch_id": "",
        "started_at": time.time(),
        "finished_at": None,
        "duration": 0.0,
        "found": 0,
        "updated": 0,
        "skipped": 0,
        "failed": 0,
        "plot_backfill_total": 0,
        "plot_backfill_planned": 0,
        "plot_backfilled": 0,
        "plot_backfill_failed": 0,
        "plot_backfill_skipped": 0,
        "plot_backfill_samples": [],
        "results": [],
        "error": "",
    }
    if scope != "full" and not state_stats["baseline_at"]:
        scope = "full"
        summary["scope"] = scope
        summary["auto_full"] = True
        _log_lines(log, "尚无增量基线，本次自动执行一次全库同步并建立基线", "WARN")

    media_dirs = [item for item in settings.media_dirs if item]
    _log_lines(log, "开始%s同步（范围：%s）媒体目录 %s" % (
        MODE_LABELS.get(mode, mode),
        {"full": "全库", "batch": "本批刮削路径", "incremental": "增量"}.get(scope, scope),
        ", ".join(media_dirs) or "(未配置)"),
    )
    if settings.path_map:
        for container, host in settings.path_map.items():
            _log_lines(log, "路径映射：%s → %s" % (container, host))

    extensions = [item.lower() for item in settings.media_exts]
    candidates, checked, unchanged, known = _candidates(settings, mode, scope, paths, log, mutate=not dry_run)
    summary["checked"] = checked
    summary["unchanged"] = unchanged

    missing = [row for row in candidates if not os.path.isfile(row["nfo_path"])]
    for row in missing:
        candidates.remove(row)
        sync_state.forget(row["key"])
        name = os.path.basename(os.path.dirname(row["nfo_path"])) or os.path.basename(row["nfo_path"])
        summary["failed"] += 1
        _log_lines(log, "[失败] %s：NFO 已不存在，已移出增量队列" % name, "ERROR")
        summary["results"].append({"name": name, "status": "失败", "detail": "NFO 已不存在，已移出增量队列"})

    backfill_targets = _plot_backfill_targets(
        known if scope == "incremental" else candidates, candidates
    ) if settings.plot_backfill_enabled else []
    limit = max(1, int(settings.plot_backfill_limit))
    planned_backfills = backfill_targets[:limit]
    pure_backfills = [row for row in planned_backfills if not row["candidate"]]
    summary["plot_backfill_total"] = len(backfill_targets)
    summary["plot_backfill_planned"] = len(planned_backfills)
    summary["plot_backfill_samples"] = [_nfo_name(row["nfo_path"]) for row in planned_backfills[:5]]
    if backfill_targets:
        _log_lines(log, "检测到 %d 条 NFO 缺少简介，本批计划补抓 %d 条%s" % (
            len(backfill_targets), len(planned_backfills),
            "（样本：%s）" % "、".join(summary["plot_backfill_samples"]) if summary["plot_backfill_samples"] else ""))
    if dry_run:
        for row in planned_backfills:
            summary["results"].append({
                "name": _nfo_name(row["nfo_path"]), "status": "待补抓",
                "detail": "NFO 缺少简介（%s）；正式同步将抓取并翻译 DMM/FANZA 简介，写入 NFO 与飞牛影视" % row["code"],
            })

    summary["found"] = len(candidates) + len(pure_backfills)
    if not candidates and (dry_run or not pure_backfills):
        _log_lines(log, "没有需要同步的变更" if scope != "full" else "没有找到 NFO 文件")
        if scope == "full" and not dry_run:
            sync_state.record_baseline(0)
            summary["baseline_created"] = True
        summary["pending_after"] = sync_state.pending_count()
        summary["finished_at"] = time.time()
        summary["duration"] = round(time.time() - started, 2)
        return summary

    batch_id = "" if dry_run else sync_state.begin_batch(
        mode, scope, len(candidates) + len(pure_backfills), resumed=resumed)
    summary["batch_id"] = batch_id
    _log_lines(log, "本次处理 %d 条%s" % (summary["found"], "（试运行）" if dry_run else ""))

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
        summary["failed"] += summary["found"]
        summary["finished_at"] = time.time()
        summary["duration"] = round(time.time() - started, 2)
        if batch_id:
            sync_state.finish_batch(batch_id, summary)
        return summary

    handled_videos: dict[str, str] = {}
    result_index: dict[str, int] = {}
    try:
        for candidate in candidates:
            nfo_path = candidate["nfo_path"]
            entry_key = candidate["key"]
            previous_signature = candidate.get("signature", "")
            name = os.path.basename(os.path.dirname(nfo_path)) or os.path.basename(nfo_path)
            try:
                status, detail, video, item_guid = handle_nfo(db, nfo_path, extensions, settings, log)
            except Exception as exc:  # noqa: BLE001
                summary["failed"] += 1
                summary["results"].append({"name": name, "status": "失败", "detail": str(exc)})
                _log_lines(log, "[失败] %s：%s" % (name, exc), "ERROR")
                if not dry_run:
                    sync_state.mark_failure(entry_key, nfo_path, str(exc))
                continue
            current_signature = _signature_or_previous(nfo_path, extensions, previous_signature)
            if status == "完成":
                summary["updated"] += 1
                if video:
                    handled_videos[video] = video
                _log_lines(log, "[完成] %s → 已更新（%s）" % (name, detail))
                if not dry_run:
                    sync_state.mark_success(entry_key, nfo_path, video, item_guid, current_signature, mode)
            elif status == "跳过":
                summary["skipped"] += 1
                _log_lines(log, "[跳过] %s → %s" % (name, detail))
                if not dry_run:
                    sync_state.mark_skipped(entry_key, nfo_path, video, current_signature, mode)
            else:
                summary["failed"] += 1
                _log_lines(log, "[失败] %s：%s" % (name, detail), "ERROR")
                if not dry_run:
                    sync_state.mark_failure(entry_key, nfo_path, detail)
            summary["results"].append({"name": name, "status": status, "detail": detail})
            result_index[entry_key] = len(summary["results"]) - 1
        if not dry_run and planned_backfills:
            _backfill_plots(db, settings, extensions, planned_backfills, summary, log,
                            handled_videos, result_index, mode)
    finally:
        try:
            db.close()
        except Exception:  # noqa: BLE001
            pass

    if not dry_run and settings.sync_subtitles and handled_videos:
        from ..subtitles import refresh_fnos_subtitles

        try:
            message = refresh_fnos_subtitles(list(handled_videos))
        except Exception as exc:  # noqa: BLE001 - metadata sync already succeeded
            message = "飞牛字幕刷新失败：%s" % exc
        try:
            summary["subtitles"] = int(message.split("登记 ", 1)[1].split(" 条", 1)[0]) if "登记 " in message else 0
        except (IndexError, ValueError):
            summary["subtitles"] = 0
        _log_lines(log, message, "WARN" if message.startswith("飞牛字幕刷新失败") else "INFO")

    if scope == "full" and not dry_run:
        sync_state.record_baseline(len(candidates))
        summary["baseline_created"] = True

    summary["pending_after"] = sync_state.pending_count()
    if batch_id:
        sync_state.finish_batch(batch_id, summary)
    summary["finished_at"] = time.time()
    summary["duration"] = round(time.time() - started, 2)
    _log_lines(
        log,
        "同步结束（%s/%s）：成功 %d（补简介 %d），跳过 %d，失败 %d，用时 %.2f 秒"
        % (summary["mode_label"], "全库" if scope == "full" else ("本批" if scope == "batch" else "增量"),
           summary["updated"], summary["plot_backfilled"], summary["skipped"],
           summary["failed"], summary["duration"]),
    )
    return summary
