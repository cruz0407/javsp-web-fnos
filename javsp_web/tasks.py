from __future__ import annotations

import os
import copy
import io
import ipaddress
import json
import logging
import re
import shutil
import socket
import sqlite3
import subprocess
import sys
import threading
import time
import uuid
import xml.etree.ElementTree as ET
from pathlib import Path
from collections import deque
from typing import Iterable
from html import unescape
from itertools import chain
from urllib.parse import parse_qs, quote_plus, urljoin, urlparse

import yaml
import requests
from PIL import Image, ImageOps

from . import manual_copy
from .storage import CUSTOM_CRAWLERS_DIR, DATA_DIR, IS_FROZEN, VENDOR_DIR, delete_task_record, effective_crawler_selection, get_cookiecloud_settings, get_disabled_built_in_crawlers, get_preset, get_task_record, load_task_page, load_tasks, read_config, save_tasks, upsert_task, write_private_text
from .config_merge import merge_config as _deep_merge
from .config_validation import load_base_config, migrate_translation_engines, validate_config_data
from .crawler_sources import RETIRED_CRAWLERS
from .scrape_status import VIDEO_EXTENSIONS as _NFO_VIDEO_EXTENSIONS, is_scraped, movie_file_key, nfo_for_video
from . import source_health
from .cookiecloud import CookieCloudError, cookie_value, cookiecloud_summary, get_synced_cookies
from .timeutils import now_iso
from .vendor_access import ensure_vendor_path
from .nfo_copy import replace_text as _replace_nfo_text, write_copy_nfo
from .task_logs import build_log_entries, log_text, readable_error
from .artwork_validation import SakuraArtwork, StillDuplicates, check_response_artwork, is_placeholder, valid_artwork, validate_image


_lock = threading.RLock()
_queue_condition = threading.Condition(_lock)
_pending_tasks = deque()
_worker_threads = []
_worker_batches = {}
_GLOBAL_TASK_LIMIT = max(1, min(32, int(os.environ.get('JAVSP_WEB_TASK_WORKERS', '4'))))


class NoScrapeTasksError(ValueError):
    """The scan completed normally but found no eligible video files."""


class AllScrapedError(NoScrapeTasksError):
    """All selected videos already have NFO sidecars; this is a normal no-op."""


def _take_pending_task():
    for task in _pending_tasks:
        batch = str(task.get('batch_id') or task['id'])
        limit = max(1, min(32, int(task.get('task_concurrency') or 1)))
        if _worker_batches.get(batch, 0) < limit:
            _pending_tasks.remove(task)
            _worker_batches[batch] = _worker_batches.get(batch, 0) + 1
            return task, batch
    return None


def _task_worker():
    while True:
        with _queue_condition:
            selected = _take_pending_task()
            while selected is None:
                _queue_condition.wait()
                selected = _take_pending_task()
        task, batch = selected
        try:
            _run_task(task)
        except Exception as exc:
            task.update(status='failed', error=str(exc), finished_at=now_iso())
            try:
                _persist(task)
            except Exception:
                logging.exception('Unable to persist failed task %s', task['id'])
        finally:
            _logs.pop(task['id'], None)
            with _queue_condition:
                _worker_batches[batch] -= 1
                if not _worker_batches[batch]:
                    del _worker_batches[batch]
                _queue_condition.notify_all()


def _enqueue_task(task):
    with _queue_condition:
        _pending_tasks.append(task)
        if not _worker_threads:
            for index in range(_GLOBAL_TASK_LIMIT):
                thread = threading.Thread(target=_task_worker, name=f'scrape-worker-{index}', daemon=True)
                _worker_threads.append(thread)
                thread.start()
        _queue_condition.notify_all()
_processes: dict[str, subprocess.Popen] = {}
_logs: dict[str, list[str]] = {}
_deleted_tasks: set[str] = set()
_cancelled_tasks: set[str] = set()
# Recovery idempotency is per process *and* per persistent store: a task ID that
# was resumed in one data directory must still be recoverable in another (tests,
# alternate deployments sharing a long-lived process).
_recovered_once: set[tuple[str, str]] = set()
_google_captcha_sessions: dict[str, dict] = {}
_google_captcha_sessions_lock = threading.RLock()
_google_browser_session_lock = threading.Lock()
_TASK_COVERS_DIR = DATA_DIR / "task-covers"
_TASK_COOKIECLOUD_DIR = DATA_DIR / "task-cookiecloud"
_VIDEO_EXTENSIONS = {".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov", ".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm", ".mpg"}
_PROGRESS_RE = re.compile(r"^(?P<key>[^:]{1,120}):\s+(?P<percent>\d{1,3})%.*?(?:(?P<done>\d+)\s*/\s*(?P<total>\d+))?")
_IMAGE_EXTENSIONS = {".jpg", ".jpeg", ".png", ".webp"}
# Bounded per-scan I/O concurrency: fast on local disks, still gentle on a NAS.
_SCAN_WORKERS = max(1, min(16, int(os.environ.get('JAVSP_WEB_SCAN_WORKERS', '8') or 8)))
_CLASH_FAKE_IP_NETWORK = ipaddress.ip_network("198.18.0.0/15")
_TQDM_RE = re.compile(r"\d{1,3}%\|.*(?:\||$)|\b\d+(?:\.\d+)?(?:[KMGT]?i?B|B)\s*\[\d{2}:\d{2}")
_CRAWLER_TQDM_RE = re.compile(r"^(?P<name>javsp\.web\.[^:]+):\s*(?P<message>.*?)\s*:\s*\d{1,3}%\|")
_IMAGE_TRANSFER_RE = re.compile(r"^(?:Downloading extrafanart \d+ from url:|[^\s:]+\.(?:jpg|jpeg|png|webp):\s*\d+(?:\.\d+)?[KMGT]?i?B)", re.IGNORECASE)
_NATIVE_PROGRESS_LOG_RE = re.compile(r"^已下载剧照\s+\d+/\d+:")
_MAX_LOG_LINES = 5000
_MAX_DISPLAY_LOG_LINES = 1500
_GOOGLE_CAPTCHA_TIMEOUT = 300
_BYTE_SIZE_RE = re.compile(r"^\s*(?P<value>\d+(?:\.\d+)?)\s*(?P<unit>[kmgtpe]?i?b)?\s*$", re.IGNORECASE)
_COVER_CRAWLER_MARKER = "JAVSP_WEB_COVER_CRAWL "
_COVER_CRAWLER_SCRIPT = r'''
import yaml
import json
import os
from pathlib import Path
import sys

from javsp.datatype import MovieInfo
from javsp.crawler_sources import OPTIONAL_FIX_CRAWLERS, built_in_paths, crawler_site, custom_directory, custom_paths, load_crawler, migrate_selection

MARKER = "JAVSP_WEB_COVER_CRAWL "
built_ins, custom = built_in_paths(), custom_paths(custom_directory())
disabled = set(json.loads(os.environ.get("JAVSP_WEB_DISABLED_BUILT_INS", "[]")))
dvdid = sys.argv[-1]
names = (built_ins.keys() - disabled) | custom.keys()
try:
    config = yaml.safe_load(Path(sys.argv[-2]).read_text(encoding='utf-8')) or {}
    selection, _ = migrate_selection(config.get('crawler', {}).get('selection', {}), built_ins, custom, disabled)
    selected = dict.fromkeys(name for group in selection.values() for name in group if name in names)
except (OSError, AttributeError, TypeError, yaml.YAMLError):
    selected = {}
results = []
seen_sites = set()
for name in dict.fromkeys([*selected, *sorted(names)]):
    site = crawler_site(name)
    if (name in OPTIONAL_FIX_CRAWLERS and name not in selected) or site in seen_sites:
        continue
    seen_sites.add(site)
    try:
        parse_data = load_crawler(name, custom.get(name)).parse_data
        movie = MovieInfo(dvdid)
        parse_data(movie)
        for cover in (getattr(movie, "big_cover", None), getattr(movie, "cover", None)):
            if isinstance(cover, str) and cover.startswith(("http://", "https://")):
                results.append({"source": name, "image_url": cover, "referer_url": str(getattr(movie, "url", "") or ""), "title": str(getattr(movie, "title", "") or "")})
    except Exception as exc:
        results.append({"source": name, "error": exc.__class__.__name__})
print(MARKER + json.dumps({"results": results}, ensure_ascii=False))
'''


def _decode_output(raw: bytes) -> str:
    for encoding in ("utf-8", "gb18030", "cp932"):
        try:
            return raw.decode(encoding)
        except UnicodeDecodeError:
            continue
    return raw.decode("utf-8", errors="replace")


def _process_failure_reason(lines: list[str]) -> str:
    """Extract the worker's concrete failure before falling back to its exit code."""
    for raw in reversed(lines):
        marker = raw.find("JAVSP_PROGRESS ")
        if marker >= 0:
            try:
                event = json.loads(raw[marker + len("JAVSP_PROGRESS "):])
            except (TypeError, ValueError):
                event = None
            if isinstance(event, dict) and event.get("stage") == "movie" and event.get("status") == "failed":
                reason = str(event.get("error") or "").strip()
                if reason:
                    return reason
        line = raw.strip()
        if line.startswith("影片刮削失败:"):
            reason = line.split(":", 1)[1].strip()
            if reason:
                return reason
    return ""


def _task_name(input_path: str) -> str:
    path = Path(input_path)
    if path.is_file():
        return path.stem
    if path.is_dir():
        try:
            videos = sorted(
                (item for item in path.rglob("*") if item.is_file() and item.suffix.lower() in _VIDEO_EXTENSIONS),
                key=lambda item: str(item).lower(),
            )
            if videos:
                return videos[0].stem
        except OSError:
            pass
    return path.stem if path.suffix.lower() in _VIDEO_EXTENSIONS else (path.name or input_path)


def _file_size(input_path: str) -> int:
    try:
        path = Path(input_path)
        return path.stat().st_size if path.is_file() else 0
    except OSError:
        return 0


def _preset_task_concurrency(preset_id: str) -> int:
    preset = get_preset(preset_id) or get_preset("default") or {}
    try:
        return max(1, min(32, int(preset.get("task_concurrency", 1))))
    except (TypeError, ValueError):
        return 1


def _preset_config_data(preset_id: str) -> tuple[dict, dict]:
    preset = get_preset(preset_id) or get_preset("default")
    if not preset:
        raise ValueError("没有可用的刮削预设")
    try:
        data = load_base_config()
        if preset.get("mode") == "yaml":
            preset_data = yaml.safe_load(preset.get("content", "")) or {}
        else:
            preset_data = preset.get("form") or {}
        preset_data = migrate_translation_engines(preset_data if isinstance(preset_data, dict) else {})
        data = _deep_merge(data, preset_data)
    except yaml.YAMLError as exc:
        raise ValueError(f"预设 YAML 格式错误: {exc}") from exc
    data, warnings = effective_crawler_selection(data)
    try:
        validate_config_data(data)
    except ValueError as exc:
        raise ValueError(str(exc)) from exc
    return data, {**preset, 'crawler_warnings': warnings} if warnings else preset


def _minimum_size_bytes(config_data: dict) -> int:
    value = (config_data.get("scanner") or {}).get("minimum_size", 0)
    if isinstance(value, (int, float)):
        return max(0, int(value))
    match = _BYTE_SIZE_RE.match(str(value))
    if not match:
        raise ValueError("预设中的最小匹配文件大小无效")
    units = {"": 1, "b": 1, "kb": 1000, "mb": 1000**2, "gb": 1000**3, "tb": 1000**4, "pb": 1000**5,
             "kib": 1024, "mib": 1024**2, "gib": 1024**3, "tib": 1024**4, "pib": 1024**5}
    unit = (match.group("unit") or "").lower()
    if unit not in units:
        raise ValueError("预设中的最小匹配文件大小无效")
    return int(float(match.group("value")) * units[unit])


def _passes_minimum_size(path: Path, minimum_size: int, config_data: dict, stat=None) -> bool:
    """Apply the configured size threshold, with an optional STRM exemption."""
    scanner = config_data.get("scanner") or {}
    if path.suffix.lower() == ".strm" and scanner.get("strm_ignore_minimum_size", False):
        return True
    try:
        return (stat.st_size if stat is not None else path.stat().st_size) >= minimum_size
    except OSError:
        return False


def _scan_worker_count(total: int) -> int:
    return max(1, min(total, _SCAN_WORKERS))


def _discover_videos(input_path: Path, input_files: list[str] | None, scanner, only_match_media_types: bool,
                     internal_media_path, progress) -> tuple[list[Path], dict[Path, os.stat_result]]:
    """Enumerate the mount once and retain each directory entry's stat."""
    from javsp.avid import configured_media_type

    videos: list[Path] = []
    stats: dict[Path, os.stat_result] = {}

    def keep(path: Path, stat) -> None:
        if path.suffix.lower() not in _VIDEO_EXTENSIONS:
            return
        progress(len(videos), f"正在扫描，已发现 {len(videos)} 个视频文件")
        if only_match_media_types and configured_media_type(str(path), scanner) is None:
            return
        videos.append(path)
        stats[path] = stat

    if input_files is not None:
        for raw in input_files:
            item = Path(os.path.abspath(os.path.expanduser(raw.strip())))
            if internal_media_path(item):
                continue
            if item.suffix.lower() not in _VIDEO_EXTENSIONS or not item.is_file():
                raise ValueError(f"所选视频文件不存在或格式不支持: {item}")
            try:
                stat = item.stat()
            except OSError as exc:
                raise ValueError(f"所选视频文件无法访问: {item}（{exc}）") from exc
            keep(item, stat)
        return videos, stats
    pending = [input_path]
    while pending:
        folder = pending.pop()
        try:
            children = os.scandir(folder)
        except OSError as exc:
            if folder == input_path:
                raise ValueError(f"无法读取输入目录: {exc}") from exc
            continue
        with children:
            for entry in children:
                path = Path(entry.path)
                if internal_media_path(path):
                    continue
                try:
                    if entry.is_dir(follow_symlinks=False):
                        pending.append(path)
                        continue
                    if not entry.is_file():
                        continue
                    stat = entry.stat()
                except OSError:
                    continue
                keep(path, stat)
    return videos, stats


def _clean_log_lines(lines: list[str]) -> list[str]:
    cleaned: list[str] = []
    progress_indexes: dict[str, int] = {}
    for raw in lines:
        for part in raw.replace("\r", "\n").splitlines():
            line = part.strip()
            if not line:
                continue
            crawler_progress = _CRAWLER_TQDM_RE.match(line)
            if crawler_progress:
                # Web workers emit a structured crawler event for this state.
                # Retaining the terminal redraw would reintroduce tqdm noise.
                continue
            elif _IMAGE_TRANSFER_RE.match(line) or _TQDM_RE.search(line):
                continue
            if cleaned and cleaned[-1] == line:
                continue
            match = _PROGRESS_RE.match(line)
            if match:
                key = match.group("key").strip()
                if key in progress_indexes:
                    cleaned[progress_indexes[key]] = line
                    continue
                progress_indexes[key] = len(cleaned)
            cleaned.append(line)
    return cleaned


def _image_source_groups(value) -> list[dict]:
    if not isinstance(value, list):
        return []
    groups = []
    for group in value:
        if not isinstance(group, dict):
            continue
        urls = [str(url) for url in group.get('urls') or [] if url]
        if urls:
            groups.append({'source': str(group.get('source') or ''), 'urls': urls})
    return groups


def _record_fanart_result(images: dict, event: dict) -> None:
    status = event.get('status')
    current = event.get('current')
    if not current or status not in {'downloading', 'completed', 'duplicate', 'failed'}:
        return
    result = {'status': status}
    if status == 'failed':
        result['error'] = readable_error(str(event.get('error') or '图片下载失败'))
    images.setdefault('fanart_results', {})[str(current)] = result


def _rollback_fanart_results(images: dict) -> None:
    for result in images.get('fanart_results', {}).values():
        if result['status'] == 'completed':
            result['status'] = 'rolled_back'


def _progress_from_logs(lines: list[str]) -> dict:
    crawlers: dict[str, str] = {}
    crawler_details: dict[str, dict] = {}
    stages = {"concurrent": {"percent": 0, "done": 0, "total": 0}, "summary": {"percent": 0, "done": 0, "total": 0}, "images": {"percent": 0, "done": 0, "total": 0}}
    metadata: dict[str, object] = {}
    images = {
        "cover_done": 0,
        "cover_status": "pending",
        "fanart_done": 0,
        "fanart_total": 0,
        "fanart_status": "pending",
        "fanart_failures": [],
        "failed": False,
        "errors": [],
    }
    image_sources: dict[str, object] = {}
    output: dict[str, str] = {}
    copy_progress = {"status": "disabled", "source": "", "source_url": "",
                     "plot": "", "translated": False, "error": "", "source_version": {},
                     "attempts": [], "attempt_summary": None}
    live_images = False
    for line in lines:
        event_marker = line.find("JAVSP_PROGRESS ")
        if event_marker >= 0:
            try:
                event = json.loads(line[event_marker + len("JAVSP_PROGRESS "):])
            except json.JSONDecodeError:
                event = {}
            stage = event.get("stage")
            if stage in {"concurrent", "summary"}:
                stages[stage] = {"percent": round((event.get("done", 0) / event.get("total", 1)) * 100) if event.get("total") else 0, "done": event.get("done", 0), "total": event.get("total", 0)}
            elif stage == "images":
                done = int(event.get("done", 0) or 0)
                total = int(event.get("total", 0) or 0)
                if event.get("kind") == "cover":
                    images["cover_done"] = min(done, 1)
                    if event.get("status"):
                        images["cover_status"] = str(event["status"])
                elif event.get("kind") == "fanart":
                    images["fanart_done"] = max(images["fanart_done"], done)
                    images["fanart_total"] = max(images["fanart_total"], total)
                    _record_fanart_result(images, event)
                    if event.get("status"):
                        images["fanart_status"] = str(event["status"])
                    if event.get("status") == "failed" and event.get("current"):
                        current = int(event["current"])
                        if current not in images["fanart_failures"]:
                            images["fanart_failures"].append(current)
                if event.get("status") == "failed":
                    images["failed"] = True
                    images["errors"].append({"kind": event.get("kind"), "current": event.get("current"), "error": str(event.get("error") or "图片下载失败")})
                combined_done = images["cover_done"] + images["fanart_done"]
                combined_total = 1 + images["fanart_total"]
                stages["images"] = {"percent": round((combined_done / combined_total) * 100) if combined_total else 0, "done": combined_done, "total": combined_total}
            elif stage == "image_retry" and event.get("status") == "running":
                images["failed"] = False
                images["errors"] = []
                images["cover_status"] = "pending"
                images["fanart_status"] = "pending"
                images.update(fanart_done=0, fanart_results={})
                images["fanart_failures"] = []
            elif stage == "crawler" and event.get("name"):
                crawler_name = str(event["name"]).removeprefix("javsp.web.")
                status_labels = {"success": "完成", "failed": "失败", "timeout": "失败", "not_found": "未找到", "duplicate": "重复", "skipped": "已跳过"}
                if event.get("status") == "retrying":
                    crawlers[crawler_name] = f"重试 {event.get('attempt', 0)}/{event.get('total', '?')}"
                else:
                    crawlers[crawler_name] = status_labels.get(event.get("status"), "抓取中")
                crawler_details[crawler_name] = {key: value for key, value in event.items() if key in {"status", "dvdid", "title", "url", "reason", "attempt", "total"} and value not in (None, "")}
            elif stage == "copy":
                for key in ("status", "source", "source_url", "plot", "translated", "error",
                            "source_version", "attempts", "attempt_summary"):
                    if key in event:
                        copy_progress[key] = event[key]
                if isinstance(copy_progress.get("attempts"), list):
                    from .copy_crawlers import summarize_attempts

                    copy_progress["attempt_summary"] = summarize_attempts(copy_progress["attempts"])
            elif stage == "metadata":
                metadata = {key: value for key, value in event.items() if key in {"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "series", "field_sources", "plot", "score", "duration", "genre"} and value not in (None, "", [])}
            elif stage == "image_sources":
                image_sources = {"cover_urls": list(event.get("cover_urls") or []), "preview_pics": list(event.get("preview_pics") or [])}
                groups = _image_source_groups(event.get("preview_pic_groups"))
                if groups:
                    image_sources["preview_pic_groups"] = groups
                if isinstance(event.get("fanart_source"), dict):
                    image_sources["fanart_source"] = dict(event["fanart_source"])
            elif stage == "output":
                output = {key: str(event.get(key) or "") for key in {"save_dir", "fanart_file", "poster_file"}}
                live_images = live_images or event.get('live_images', False)
            elif stage in {'movie', 'images_rollback'}:
                if stage == 'images_rollback' or (live_images and event.get('status') == 'failed'):
                    images.update(cover_done=0, cover_status='failed', fanart_done=0, fanart_status='failed', failed=True)
                    _rollback_fanart_results(images)
                    stages['images'].update(done=0, percent=0)
                live_images = False
            continue
        match = _PROGRESS_RE.match(line)
        if not match:
            continue
        percent = int(match.group("percent"))
        counts = re.search(r"(\d+)\s*/\s*(\d+)", line)
        done = int(counts.group(1)) if counts else 0
        total = int(counts.group(2)) if counts else 0
        key = match.group("key").strip()
        if "并发" in key or "Crawler" in key or key.startswith("javsp.web."):
            stages["concurrent"] = {"percent": percent, "done": done, "total": total}
            if key.startswith("javsp.web."):
                crawlers[key.removeprefix("javsp.web.")] = "完成" if "完成" in line else ("重试中" if "重试" in line else "抓取中")
        elif "汇总" in key or "整理" in key:
            stages["summary"] = {"percent": percent, "done": done, "total": total}
        elif "下载" in key or "Downloading" in key or key.lower().endswith((".jpg", ".png", ".webp")):
            stages["images"] = {"percent": percent, "done": done, "total": total}
    if images['fanart_failures']:
        images['fanart_done'] = min(images['fanart_done'], max(0, images['fanart_total'] - len(images['fanart_failures'])))
        done, total = images['cover_done'] + images['fanart_done'], 1 + images['fanart_total']
        stages['images'] = {'done': done, 'total': total, 'percent': round(done / total * 100)}
    return {"stages": stages, "crawlers": crawlers, "crawler_details": crawler_details, "metadata": metadata,
            "images": images, "image_sources": image_sources, "output": output, "copy": copy_progress}


def _existing_artwork(path: Path) -> bool:
    try:
        return path.is_file()
    except OSError:
        return False


def _resolved_image_output(task: dict, output: dict | None = None) -> dict:
    """Repair stale image extensions using only exact sibling paths, never a tree scan."""
    output = dict(output if output is not None else task.get("image_output") or {})
    generated = (task.get("file_organizer") or {}).get("generated_files") or []
    for key in ("fanart_file", "poster_file"):
        value = str(output.get(key) or "").strip()
        if not value:
            continue
        original = Path(value)
        if _existing_artwork(original):
            continue
        candidates = [Path(str(path)) for path in generated if path]
        candidates = [path for path in candidates if path.parent == original.parent
                      and path.stem == original.stem and path.suffix.lower() in _IMAGE_EXTENSIONS]
        candidates += [original.with_suffix(ext) for ext in sorted(_IMAGE_EXTENSIONS)]
        for candidate in dict.fromkeys(candidates):
            if candidate != original and _existing_artwork(candidate):
                output[key] = str(candidate)
                break
    return output


def _artwork_availability(task: dict, output: dict) -> dict:
    overrides = task.get('artwork_override') or {}
    fallback = _TASK_COVERS_DIR / f"{task['id']}.jpg"
    if 'cover' in overrides:
        paths = [Path(path) for path in overrides['cover'] if _existing_artwork(Path(path))]
    else:
        paths = _cover_paths(str(task.get('input_directory') or ''), output)
    # Match the poster the cover endpoint can actually serve.
    cover_count = int(bool(paths)) + int(fallback not in paths and _existing_artwork(fallback))
    sources = task.get("image_sources") or (task.get("progress") or {}).get("image_sources") or {}
    expected_fanart = len(sources.get("preview_pics") or [])
    incomplete = (bool(sources.get("cover_urls")) and not cover_count) or (expected_fanart > int(task.get("fanart_count") or 0))
    return {"cover_count": cover_count, "image_retry_available": bool(
        incomplete and output.get("fanart_file") and not task.get("image_retry_running"))}


def _linked_film_title(record) -> str:
    if not isinstance(record, dict):
        return ''
    progress = record.get('progress') if isinstance(record.get('progress'), dict) else {}
    metadata = progress.get('metadata') if isinstance(progress.get('metadata'), dict) else {}
    override = record.get('metadata_override') if isinstance(record.get('metadata_override'), dict) else {}
    return str(override.get('title') or metadata.get('title') or record.get('title') or '').strip()


def _linked_copy_artwork(task: dict) -> None:
    """Expose the associated film's existing artwork on a plot-only copy task.

    Copy tasks never download images, so their own progress has no artwork. The
    stable ``library_id`` recorded at enqueue time points at the film record;
    read its poster/stills without touching files or the linked record.
    """
    film_id = str(task.get('library_id') or '').strip()
    task['linked_film_id'] = film_id
    if not film_id:
        task.update(linked_film_status='missing', linked_film_reason='任务未记录关联影片标识')
        return
    from .task_store import catalog_artwork_record

    try:
        linked = catalog_artwork_record(film_id)
    except (sqlite3.Error, ValueError, TypeError) as exc:
        logging.warning('读取补简介关联影片失败：%s', exc)
        linked = None
    if not linked:
        task.update(linked_film_status='missing', linked_film_reason='关联影片记录已不存在')
        return
    linked_title = _linked_film_title(linked)
    if not linked_title and not str(task.get('title') or '').strip():
        from .task_store import catalog_detail

        try:
            linked_title = _linked_film_title(catalog_detail(film_id))
        except (sqlite3.Error, ValueError, TypeError):
            linked_title = ''
    if linked_title and not str(task.get('title') or '').strip():
        task['title'] = linked_title
    output = {}
    if isinstance(linked.get('image_output'), dict):
        output.update(linked['image_output'])
    progress = linked.get('progress') if isinstance(linked.get('progress'), dict) else {}
    if isinstance(progress.get('output'), dict):
        output.update(progress['output'])
    output = _resolved_image_output(linked, output)
    overrides = linked.get('artwork_override') or {}
    if 'fanart' in overrides:
        stills = list(_unique_stills(Path(path) for path in overrides['fanart']
                                     if Path(path).is_file() and not is_placeholder(path)))
    else:
        stills = _fanart_paths(str(linked.get('input_directory') or ''), output)
    task.update(
        linked_film_status='available',
        linked_cover_count=int(_artwork_availability(linked, output).get('cover_count') or 0),
        linked_fanart_count=len(stills),
    )


def _task_progress(task: dict, lines: list[str]) -> dict:
    """Combine recent log progress with artwork data retained on the task itself."""
    progress = _progress_from_logs(lines)
    images = progress['images']
    if 'fanart_attempt' in task:
        attempt = task['fanart_attempt']
        images['fanart_total'] = attempt['total']
        images['fanart_done'] = attempt['done']
        images['fanart_results'] = attempt.get('fanart_results', {})
        failures = [
            {'kind': 'fanart', 'current': int(current), 'error': result['error']}
            for current, result in images['fanart_results'].items() if result['status'] == 'failed'
        ]
        images['fanart_failures'] = [failure['current'] for failure in failures]
        images['errors'] = [error for error in images['errors'] if error['kind'] != 'fanart'] + failures
        images['failed'] = images['failed'] or bool(failures)
    if task.get('subtitle_progress'):
        progress['subtitles'] = task['subtitle_progress']
    else:
        messages = [line for line in lines if line.startswith(('字幕已下载', '字幕跳过', '字幕下载失败', '飞牛已接受媒体库刷新', '飞牛字幕', '刮削后字幕处理失败'))]
        if messages:
            progress['subtitles'] = {'status': 'finished', 'messages': messages}
    sources = task.get("image_sources")
    if isinstance(sources, dict) and (sources.get("cover_urls") or sources.get("preview_pics") or sources.get("fanart_source")):
        progress["image_sources"] = {
            "cover_urls": list(sources.get("cover_urls") or []),
            "preview_pics": list(sources.get("preview_pics") or []),
        }
        groups = _image_source_groups(sources.get("preview_pic_groups"))
        if groups:
            progress["image_sources"]["preview_pic_groups"] = groups
        if isinstance(sources.get("fanart_source"), dict):
            progress["image_sources"]["fanart_source"] = dict(sources["fanart_source"])
    output = task.get("image_output")
    if isinstance(output, dict) and output.get("fanart_file"):
        progress["output"] = {key: str(output.get(key) or "") for key in {"save_dir", "fanart_file", "poster_file"}}
    progress["output"] = _resolved_image_output(task, progress.get("output") or {})
    override = task.get("metadata_override")
    if isinstance(override, dict):
        progress["metadata"].update({key: value for key, value in override.items() if key in {"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "plot"}})
    return progress


def _capture_task_artwork_event(task: dict, line: str) -> bool:
    """Persist image URLs and output targets before old log lines are trimmed."""
    marker = line.find("JAVSP_PROGRESS ")
    if marker < 0:
        return False
    try:
        event = json.loads(line[marker + len("JAVSP_PROGRESS "):])
    except json.JSONDecodeError:
        return False
    stage, status = event.get('stage'), event.get('status')
    if stage == 'image_retry' and status == 'running':
        task['fanart_attempt'] = {'total': event.get('total', 0), 'done': 0}
        return True
    if stage == 'images' and event.get('kind') == 'fanart':
        attempt = task.setdefault('fanart_attempt', {})
        attempt.update(total=event.get('total', 0), done=event.get('done', 0))
        _record_fanart_result(attempt, event)
        if status != 'completed' or not event.get('path'):
            return status in {'completed', 'duplicate', 'failed'}
    if stage == 'images_rollback' or (stage == 'movie' and status == 'failed' and task.get('live_artwork') is not None):
        if 'fanart_attempt' in task:
            task['fanart_attempt']['done'] = 0
            _rollback_fanart_results(task['fanart_attempt'])
            task.pop('live_artwork', None)
            return True
    if event.get('stage') == 'images' and event.get('status') == 'completed' and event.get('path'):
        kind = event.get('kind')
        if kind in ('cover', 'fanart'):
            artwork = task.setdefault('live_artwork', {})
            if kind == 'cover':
                artwork['cover'] = [event['path']]
            else:
                artwork.setdefault('fanart', []).append(event['path'])
            return True
    if event.get('stage') == 'movie' and event.get('status') in ('running', 'completed', 'failed'):
        return task.pop('live_artwork', None) is not None
    if event.get("stage") == "image_sources":
        previous = task.get("image_sources") if isinstance(task.get("image_sources"), dict) else {}
        task["image_sources"] = {
            "cover_urls": [str(url) for url in event.get("cover_urls") or [] if url],
            "preview_pics": [str(url) for url in event.get("preview_pics") or [] if url],
        }
        groups = _image_source_groups(event.get("preview_pic_groups"))
        if groups:
            task["image_sources"]["preview_pic_groups"] = groups
        fanart_source = event.get("fanart_source")
        if isinstance(fanart_source, dict):
            task["image_sources"]["fanart_source"] = dict(fanart_source)
        elif isinstance(previous.get("fanart_source"), dict):
            task["image_sources"]["fanart_source"] = dict(previous["fanart_source"])
        return True
    if event.get("stage") == "output":
        task["image_output"] = {key: str(event.get(key) or "") for key in {"save_dir", "fanart_file", "poster_file"}}
        if event.get('live_images'):
            task['live_artwork'] = {'cover': [], 'fanart': []}
        return True
    if event.get("stage") == "file_organizer":
        task["file_organizer"] = {
            "original_files": [str(path) for path in event.get("original_files") or [] if path],
            "organized_files": [str(path) for path in event.get("organized_files") or [] if path],
            "generated_files": [str(path) for path in event.get("generated_files") or [] if path],
            "preexisting_output": bool(event.get("preexisting_output")),
            "replaced_existing": bool(event.get("replaced_existing")),
        }
        return True
    return False


def _progress_event_message(event: dict) -> str | None:
    stage = event.get("stage")
    status = event.get("status")
    if stage == "scan":
        return "开始扫描影片文件" if status == "running" else f"扫描完成，识别到 {event.get('total', 0)} 部影片"
    if stage == "movie":
        if status == "running":
            files = "、".join(event.get("files") or [])
            return f"开始刮削 {event.get('index', 0)}/{event.get('total', 0)}: {files}".rstrip(": ")
        if status == "completed":
            if event.get("retained_existing"):
                return "保留已有影片及资料，本次整理已跳过，源影片未移动"
            title = event.get("title") or ""
            return f"影片刮削完成{': ' + title if title else ''}"
        if status == "failed":
            return f"影片刮削失败: {event.get('error') or '未知错误'}"
    if stage == "task" and status == "completed":
        return f"全部任务完成，共处理 {event.get('total', 0)} 部影片"
    if stage == "crawler":
        name = str(event.get("name") or "").removeprefix("javsp.web.")
        labels = {"running": "开始抓取", "success": "抓取完成", "failed": "抓取失败", "timeout": "抓取超时", "not_found": "未找到影片", "duplicate": "发现重复结果"}
        if status == "retrying":
            return f"{name}: 网络异常，正在重试（{event.get('attempt', 0)}/{event.get('total', '?')}）"
        if not name:
            return None
        message = f"{name}: {labels.get(status, '抓取中')}"
        if status == "success" and event.get("url"):
            return f"{message} · URL: {event['url']}"
        if event.get("reason"):
            return f"{message}: {event['reason']}"
        return message
    if stage == "summary":
        return "开始汇总影片数据" if not event.get("done") else "影片数据汇总完成"
    if stage == "metadata":
        title = event.get("title") or ""
        dvdid = event.get("dvdid") or ""
        return f"已取得影片信息{': ' + dvdid if dvdid else ''}{' - ' + title if title else ''}"
    if stage == "images":
        kind = event.get("kind")
        if kind == "cover":
            if status == "failed":
                return f"封面下载失败: {event.get('error') or '未知错误'}"
            return "开始下载封面" if not event.get("done") else "封面下载完成"
        if kind == "fanart":
            if status == "failed":
                return f"剧照下载失败（第 {event.get('current') or '?'} 张）: {event.get('error') or '未知错误'}"
            done, total = event.get("done", 0), event.get("total", 0)
            if event.get("status") == "downloading":
                return f"开始下载剧照 {event.get('current', done + 1)}/{total}"
            return f"剧照下载进度: {done}/{total}"
    if stage == "image_retry":
        labels = {"running": "正在重新下载图片", "completed": "图片重新下载完成", "failed": "图片重新下载失败"}
        return labels.get(status, "正在重新下载图片") + (f": {event.get('error')}" if event.get("error") else "")
    return None


def _display_log_lines(lines: list[str]) -> list[str]:
    return log_text(build_log_entries(lines))


def _cover_paths(input_path: str, output: dict | None = None) -> list[Path]:
    """Resolve the poster the list and detail actually show.

    The recorded ``poster_file`` is authoritative only while it exists: a
    re-scrape can leave the record pointing at a deleted or replaced file while
    a fresh poster sits next to the video. The scan keeps the bridge's stem
    order (poster before cover) and picks the newest file inside one group, so
    list, detail and fnOS cannot settle on different images.
    """
    target = Path(input_path)
    output = output or {}
    poster_value = str(output.get("poster_file") or "").strip()
    poster_file = Path(poster_value) if poster_value else None
    root_value = str(output.get("save_dir") or "").strip()
    if not str(input_path or "").strip() and not root_value:
        return []
    configured_root = Path(root_value) if root_value else None
    if configured_root and configured_root.is_dir():
        root = configured_root
        recursive = True
    elif target.is_dir():
        root = target
        recursive = True
    else:
        root = target.parent
        recursive = False
    stem = target.stem.casefold() if target.is_file() else ''
    try:
        own_folder = target.parent.resolve() if target.is_file() else None
    except OSError:
        own_folder = None
    names = {stem, stem + '-poster', stem + '-cover'} if stem else set()
    # A recorded path limits the repair scan to its own folder: a missing
    # custom poster must never trigger a recursive walk of a mounted library.
    scan_root = poster_file.parent if poster_file else root
    scan_recursive = False if poster_file else recursive

    def group(name: str) -> int | None:
        # Generic names only: a stem-specific poster belongs to the film
        # record, not to an unrelated copy/repair task in the same folder.
        if name == 'poster':
            return 0
        if name == 'cover':
            return 1
        return None

    found: dict[Path, tuple[int, float, str]] = {}

    def add(item: Path) -> None:
        rank = group(item.stem.casefold())
        if rank is None or not item.is_file() or item.suffix.lower() not in _IMAGE_EXTENSIONS:
            return
        parts = item.relative_to(scan_root).parts
        if len(parts) > 5:
            return
        # A shared output folder must not lend one film another film's poster.
        if scan_recursive and stem and len(parts) > 1:
            try:
                in_own_folder = own_folder is not None and item.resolve().is_relative_to(own_folder)
            except OSError:
                in_own_folder = False
            if not in_own_folder and not any(part.casefold() in names for part in parts[:-1]):
                return
        try:
            found[item] = (rank, item.stat().st_mtime, item.name.casefold())
        except OSError:
            return

    try:
        for item in (scan_root.rglob('*') if scan_recursive else scan_root.iterdir()):
            if item.is_dir():
                continue
            add(item)
    except OSError:
        return []
    if poster_file and _existing_artwork(poster_file):
        try:
            rank = group(poster_file.stem.casefold())
            found.setdefault(poster_file, (rank if rank is not None else -1,
                                          poster_file.stat().st_mtime,
                                          poster_file.name.casefold()))
        except OSError:
            pass
    ordered = sorted(found.items(), key=lambda pair: (pair[1][0], -pair[1][1], pair[1][2]))
    return [path for path, _ in ordered[:12]]


def _unique_stills(paths):
    seen = StillDuplicates()
    for path in paths:
        try:
            if seen.add(path):
                yield path
        except OSError:
            continue


def _live_artwork_paths(task: dict, kind: str) -> list[Path]:
    if task.get('status') != 'running':
        return []
    paths = (task.get('live_artwork') or {}).get(kind, ())
    return sorted((Path(path) for path in paths if _existing_artwork(Path(path))),
                  key=lambda path: (path.name.casefold(), str(path)))


def _live_poster_paths(task: dict) -> list[Path]:
    """Expose only the current run's poster; the downloaded cover source is stored as fanart."""
    output = task.get('image_output') if isinstance(task.get('image_output'), dict) else {}
    if not output:
        progress = task.get('progress') if isinstance(task.get('progress'), dict) else {}
        output = progress.get('output') if isinstance(progress.get('output'), dict) else {}
    target = str(_resolved_image_output(task, output).get('poster_file') or '').strip()
    if not target:
        return []
    key = os.path.normcase(os.path.abspath(target))
    return [path for path in _live_artwork_paths(task, 'cover')
            if os.path.normcase(os.path.abspath(str(path))) == key]


def _fanart_paths(input_path: str, output: dict | None = None, *, include_placeholders: bool = False) -> list[Path]:
    target = Path(input_path)
    root_value = str((output or {}).get("save_dir") or "").strip()
    configured_root = Path(root_value) if root_value else None
    if configured_root and configured_root.is_dir():
        root = configured_root
        recursive = False
    elif target.is_dir():
        root = target
        recursive = True
    else:
        root = target.parent
        recursive = False
    found: list[Path] = []
    try:
        candidates = root.rglob("*") if recursive else root.glob("extrafanart/*")
        for item in candidates:
            if item.is_file() and item.suffix.lower() in _IMAGE_EXTENSIONS and item.parent.name.lower() == "extrafanart" and len(item.relative_to(root).parts) <= 6:
                found.append(item)
    except OSError:
        return []
    ordered = sorted(found, key=lambda item: (item.name.casefold(), str(item)))
    return ordered if include_placeholders else list(_unique_stills(item for item in ordered if not is_placeholder(item)))


def _persist(task: dict) -> None:
    with _lock:
        task.pop("list_summary", None)
        task["updated_at"] = now_iso()
        upsert_task(task)


def list_tasks(task_ids: set[str] | None = None) -> list[dict]:
    with _lock:
        items = load_tasks(task_ids)
        if task_ids is not None:
            items = [item for item in items if str(item.get("id") or "") in task_ids]
        items = [_decorate_task(item) for item in items]
        active = [item for item in items if item.get("status") in {"queued", "running"}]
        completed = [item for item in items if item.get("status") not in {"queued", "running"}]
        # Keep the live queue in its recorded enqueue order even after _persist rewrites tasks.json.
        active.sort(key=lambda item: str(item.get("created_at") or ""))
        completed.sort(key=lambda item: str(item.get("created_at") or ""), reverse=True)
        return active + completed


def _decorate_task(item: dict) -> dict:
    if item.get("task_type") == "scan":
        from .task_scans import decorate_scan
        return decorate_scan(item)
    if item.get("task_type") == "gap":
        # One batch summary only; children own all repair progress.
        item.update(title="", cover_count=0, fanart_count=0, image_retry_available=False,
                    restore_available=False, progress={}, log_entries=[])
        return item
    item["file_name"] = str(item.get("file_name") or _task_name(item.get("input_directory", "")))
    item["size_bytes"] = int(item["size_bytes"] if item.get("size_bytes") is not None else _file_size(item.get("input_directory", "")))
    cleaned_logs = _clean_log_lines((_logs.get(item["id"]) or item.get("log_tail") or [])[-_MAX_LOG_LINES:])
    item["progress"] = _task_progress(item, cleaned_logs)
    image_progress = item["progress"]
    stored_title = str(item.get("title") or "").strip()
    metadata_title = item["progress"]["metadata"].get("title") or ""
    # Plot-only copy tasks store the film title from the NFO/gap plan; failed
    # copies have no metadata event, so keep that title instead of dropping it.
    item["title"] = metadata_title or (stored_title if item.get("task_type") == "copy" else "")
    item["name"] = item["title"] if item.get("status") == "succeeded" and item["title"] else item["file_name"]
    item["log_entries"] = build_log_entries(cleaned_logs, item.get("status", ""), item.get("error") or "", bool(item.get("image_retry_running")), organizer=item.get("file_organizer"))[-_MAX_DISPLAY_LOG_LINES:]
    item["log_tail"] = log_text(item["log_entries"])
    for detail in item["progress"].get("crawler_details", {}).values():
        if detail.get("reason"):
            detail["reason"] = readable_error(detail["reason"])
    if item.get("status") == "failed":
        error = str(item.get("error") or "").strip()
        if "JavSP 退出码:" in error and any("个抓取器均未获取到影片信息" in line for line in cleaned_logs):
            error = "抓取器均未获取到影片信息"
            item["error"] = error
        item["error"] = readable_error(error) if error else ""
    if item.get("status") == "succeeded":
        for key in ("concurrent", "summary"):
            stage = item["progress"]["stages"][key]
            stage["percent"] = 100
            if not stage["total"]:
                stage["done"], stage["total"] = 1, 1
        images = item["progress"]["images"]
        image_stage = item["progress"]["stages"]["images"]
        if not images['failed'] and not item.get('image_retry_running'):
            image_stage["percent"] = 100
            if not image_stage["total"]:
                image_stage["done"], image_stage["total"] = 1, 1
    images = image_progress['images']
    if (item.get('status') == 'succeeded' or item.get('image_retry_running')) and image_progress.get('output', {}).get('save_dir'):
        images['fanart_done'] = len(_fanart_paths(item.get('input_directory', ''), image_progress['output']))
    output = image_progress.get("output") or {}
    item["fanart_count"] = int(image_progress.get("images", {}).get("fanart_done") or 0)
    item.update(_artwork_availability(item, output))
    if item.get('status') in {'queued', 'running'}:
        item['cover_count'] = len(_live_poster_paths(item))
    if item.get('live_artwork'):
        live_stills = _live_artwork_paths(item, 'fanart')
        item['fanart_count'] = len(live_stills) if 'fanart' in item['live_artwork'] else len(_fanart_paths(item.get('input_directory', ''), output))
    item.pop('live_artwork', None)
    overrides = item.get('artwork_override') or {}
    if 'fanart' in overrides:
        stills = (Path(path) for path in overrides['fanart'])
        item['fanart_count'] = sum(1 for _ in _unique_stills(
            path for path in stills if path.is_file() and not is_placeholder(path)))
        images['fanart_done'] = item['fanart_count']
    if item.get('status') == 'succeeded' and images['cover_status'] == 'failed':
        from .incremental import valid_image

        poster_paths = ([Path(path) for path in overrides['cover']] if 'cover' in overrides
                        else _cover_paths(item.get('input_directory', ''), output))
        valid_covers = sum(valid_image(path) for path in poster_paths)
        if valid_covers:
            item['cover_count'] = valid_covers
            images.update(cover_done=1, cover_status='completed')
            images['errors'] = [error for error in images['errors'] if error.get('kind') != 'cover']
            images['failed'] = bool(images['errors'])
    if item.get('status') == 'succeeded' and not images['failed'] and not item.get('image_retry_running'):
        image_progress['stages']['images']['percent'] = 100
    organizer = item.get("file_organizer") if isinstance(item.get("file_organizer"), dict) else {}
    item["restore_available"] = bool(organizer.get("original_files") and organizer.get("organized_files")
                                     and not organizer.get("preexisting_output") and not organizer.get("replaced_existing")
                                     and organizer.get("original_files") != organizer.get("organized_files"))
    return item


def _task_list_summary(item: dict) -> dict:
    """Keep polling payloads independent from task logs and source URLs."""
    progress = item.get("progress") if isinstance(item.get("progress"), dict) else {}
    image_sources = progress.get("image_sources") if isinstance(progress.get("image_sources"), dict) else {}
    output = progress.get("output") if isinstance(progress.get("output"), dict) else {}
    return {
        key: item.get(key)
        for key in (
            "id", "name", "input_directory", "status", "created_at", "started_at", "finished_at",
            "return_code", "error", "batch_id", "task_concurrency", "source", "schedule_id",
            "preset_id", "preset_name", "file_name", "size_bytes", "title", "cover_count",
            "fanart_count", "image_retry_available", "image_retry_running", "google_cover_search_running", "restore_available", "image_retry_started_at", "updated_at",
            "task_type", "scan", "gap_batch", "gap_plan", "incremental_outcome", "incremental_reason",
        )
    } | {
        "has_artwork_sources": bool(image_sources.get("cover_urls") or image_sources.get("preview_pics") or item.get('artwork_override')),
        "progress": {
            "stages": progress.get("stages") or {},
            "crawlers": progress.get("crawlers") or {},
            "crawler_details": progress.get("crawler_details") or {},
            "metadata": progress.get("metadata") or {},
            "images": progress.get("images") or {},
            "subtitles": progress.get("subtitles") or {},
            "output": {"save_dir": str(output.get("save_dir") or "")},
        }
    }


def _stored_task_summary(item: dict) -> dict:
    """Create a legacy summary without parsing a completed task's log history."""
    output = _resolved_image_output(item)
    image_sources = item.get("image_sources") if isinstance(item.get("image_sources"), dict) else {}
    cover_count = _artwork_availability(item, output)["cover_count"]
    metadata = item.get("metadata_override") if isinstance(item.get("metadata_override"), dict) else {}
    file_name = str(item.get("file_name") or Path(str(item.get("input_directory") or "")).name)
    title = str(item.get("title") or metadata.get("title") or "")
    succeeded = item.get("status") == "succeeded"
    return {
        key: item.get(key)
        for key in (
            "id", "input_directory", "status", "created_at", "started_at", "finished_at",
            "return_code", "error", "batch_id", "task_concurrency", "source", "schedule_id",
            "preset_id", "preset_name", "size_bytes", "image_retry_running",
        )
    } | {
        "name": title if succeeded and title else file_name,
        "file_name": file_name,
        "title": title,
        "cover_count": cover_count,
        "fanart_count": int(item.get("fanart_count") or 0),
        "image_retry_available": False,
        "restore_available": bool((item.get("file_organizer") or {}).get("original_files") and (item.get("file_organizer") or {}).get("organized_files")
                                  and not (item.get("file_organizer") or {}).get("preexisting_output") and not (item.get("file_organizer") or {}).get("replaced_existing")),
        "has_artwork_sources": bool(cover_count or item.get("fanart_count") or image_sources.get("cover_urls") or image_sources.get("preview_pics")),
        "progress": {
            "stages": {
                "concurrent": {"percent": 100 if succeeded else 0, "done": 1 if succeeded else 0, "total": 1 if succeeded else 0},
                "summary": {"percent": 100 if succeeded else 0, "done": 1 if succeeded else 0, "total": 1 if succeeded else 0},
                "images": {"percent": 100 if succeeded else 0, "done": 1 if succeeded else 0, "total": 1 if succeeded else 0},
            },
            "crawlers": {},
            "crawler_details": {},
            "metadata": metadata,
            "images": {"cover_done": cover_count, "cover_status": "done" if cover_count else "pending", "fanart_done": int(item.get("fanart_count") or 0), "fanart_total": int(item.get("fanart_count") or 0), "fanart_status": "done" if succeeded else "pending", "fanart_failures": [], "failed": False, "errors": []},
            "output": {"save_dir": str(output.get("save_dir") or "")},
        },
    }


def summary_for_storage(item: dict) -> dict:
    # Presentation must never replace persisted raw event lines.
    import copy
    return _task_list_summary(_decorate_task(copy.deepcopy(item)))


def list_task_summaries(limit: int | None = None, offset: int = 0, **filters):
    from . import task_store
    if limit is not None:
        return load_task_page(limit, offset, **filters)
    return task_store.summaries()



def _available_cover_candidates(task: dict) -> list[dict]:
    candidates = task.get("google_cover_candidates") or []
    if not candidates:
        return candidates
    disabled = get_disabled_built_in_crawlers() | RETIRED_CRAWLERS.keys()
    return [item for item in candidates if item.get("source") not in disabled]


def get_task(task_id: str) -> dict | None:
    task = next(iter(list_tasks({task_id})), None)
    if task is None:
        from .task_store import catalog_detail

        task = catalog_detail(task_id)
    if task is not None:
        from .manual_verification_task import describe as manual_verification_state

        task["manual_verification"] = manual_verification_state(task)
    if task and task.get("task_type") == "copy":
        _linked_copy_artwork(task)
    if task and task.get("google_cover_candidates"):
        task["google_cover_candidates"] = _available_cover_candidates(task)
    if not task or task.get('status') in ('queued', 'running') or task.get('image_retry_running') or task.get('task_type') in ('scan', 'gap'):
        return task
    _attach_nfo_series(task)
    # Real files win over stale task records; one folder listing on detail only.
    task["nfo_status"], nfo_file = _nfo_presence(task)
    if nfo_file:
        task["nfo_file"] = nfo_file
    # Inspect only the opened detail, not every row on each polling request.
    output = task['progress'].get('output') or {}
    overrides = task.get('artwork_override') or {}
    paths = ([Path(p) for p in overrides['fanart'] if Path(p).is_file()] if 'fanart' in overrides
             else _fanart_paths(task.get('input_directory', ''), output, include_placeholders=True))
    bad = [path for path in paths if is_placeholder(path)]
    task['fanart_count'] = sum(1 for _ in _unique_stills(path for path in paths if path not in bad))
    from .task_store import update_fanart_count
    from .subtitles import local_subtitles

    update_fanart_count(task_id, task['fanart_count'])
    task['subtitle_files'] = local_subtitles(task)
    images = task['progress'].setdefault('images', {'errors': []})
    images['fanart_done'] = task['fanart_count']
    if bad and not task['fanart_count']:
        task['progress'].setdefault('stages', {})
        images.update(failed=True, fanart_status='failed')
        message = f'检测到 {len(bad)} 张已有占位图，已从有效剧照中排除；原文件保留，可重试补图'
        images.setdefault('errors', []).append({'kind': 'fanart', 'current': None, 'error': message})
        done, total = int(images.get('cover_done') or 0) + task['fanart_count'], 1 + max(int(images.get('fanart_total') or 0), len(paths))
        task['progress']['stages']['images'] = {'done': done, 'total': total, 'percent': round(done / total * 100)}
    task.update(_artwork_availability(task, output))
    if (not task['image_retry_available'] and output.get('fanart_file')
            and (not task['cover_count'] or not task['fanart_count'])):
        artwork, _, stills_enabled = _task_artwork_fallback(task, task['progress'])
        task['image_retry_available'] = artwork is not None and (
            not task['cover_count'] or (stills_enabled and not task['fanart_count']))
    return task


_EDITABLE_METADATA_KEYS = {"dvdid", "title", "actress", "director", "producer", "publisher", "publish_date", "plot"}


def _metadata_folder(task: dict) -> Path:
    output = task.get("image_output") if isinstance(task.get("image_output"), dict) else {}
    save_dir = str(output.get("save_dir") or "").strip()
    if not save_dir:
        progress_output = (task.get("progress") or {}).get("output") if isinstance(task.get("progress"), dict) else {}
        save_dir = str((progress_output or {}).get("save_dir") or "").strip()
    if save_dir:
        return Path(save_dir)
    target = Path(str(task.get("input_directory") or ""))
    return target if target.is_dir() else target.parent


def _task_video_paths(task: dict) -> list[Path]:
    organizer = task.get("file_organizer") if isinstance(task.get("file_organizer"), dict) else {}
    values = organizer.get("organized_files") or task.get("input_files") or []
    paths = [Path(str(value)) for value in values if str(value or "").strip()]
    if not paths:
        raw = str(task.get("input_directory") or "").strip()
        if raw and Path(raw).suffix.casefold() in _NFO_VIDEO_EXTENSIONS:
            paths = [Path(raw)]
    return paths


def _explicit_task_nfo(task: dict) -> Path | None:
    raw = str(task.get("nfo_file") or "").strip()
    if raw and Path(raw).suffix.casefold() == ".nfo":
        return Path(raw)
    organizer = task.get("file_organizer") if isinstance(task.get("file_organizer"), dict) else {}
    for value in organizer.get("generated_files") or []:
        candidate = Path(str(value))
        if candidate.suffix.casefold() == ".nfo":
            return candidate
    return None


def _resolve_task_nfo(task: dict, *, for_write: bool = False) -> Path | None:
    """Pick the one NFO bound to this task/video; None means missing or ambiguous.

    The scan decision (``nfo_file``) and organizer output win over folder
    guesses.  Otherwise only a same-stem NFO or a single-film movie.nfo/single
    NFO is accepted, and a mixed folder never silently picks the alphabetical
    first file.
    """
    explicit = _explicit_task_nfo(task)
    if explicit is not None:
        return explicit
    folder = _metadata_folder(task)
    try:
        entries = [item for item in folder.iterdir() if item.is_file()] if folder.is_dir() else []
    except OSError:
        entries = []
    nfos = sorted((item for item in entries if item.suffix.casefold() == ".nfo"),
                  key=lambda item: (item.name.casefold(), str(item)))
    videos = _task_video_paths(task)
    if not nfos:
        return folder / "movie.nfo" if for_write else None
    if videos:
        stems = {video.stem.casefold() for video in videos}
        exact = [item for item in nfos if item.stem.casefold() in stems]
        if len(exact) == 1:
            return exact[0]
        if len(exact) > 1:
            return None
        if len({movie_file_key(video) for video in videos}) == 1:
            movie_nfo = next((item for item in nfos if item.name.casefold() == "movie.nfo"), None)
            if movie_nfo is not None:
                return movie_nfo
            if len(nfos) == 1:
                return nfos[0]
        return None
    if len(nfos) == 1:
        return nfos[0]
    return next((item for item in nfos if item.name.casefold() == "movie.nfo"), None)


def _validate_task_nfo_target(task: dict, path: Path, dvdid: str) -> str:
    """Refuse a write that would land on another film's NFO or title id."""
    folder = _metadata_folder(task)
    videos = _task_video_paths(task)
    video_stems = {video.stem.casefold() for video in videos}
    try:
        folder_files = [item for item in folder.iterdir() if item.is_file()] if folder.is_dir() else []
    except OSError:
        folder_files = []
    stem = path.stem.casefold()
    if videos and stem not in video_stems and path.name.casefold() != "movie.nfo":
        other = any(item.stem.casefold() == stem and item.stem.casefold() not in video_stems
                    and item.suffix.casefold() in _NFO_VIDEO_EXTENSIONS for item in folder_files)
        if other:
            return "NFO 与任务影片不匹配，未写入"
    explicit = _explicit_task_nfo(task)
    explicitly_bound = explicit is not None and explicit == path
    if path.name.casefold() == "movie.nfo" and not explicitly_bound:
        folder_videos = [item for item in folder_files if item.suffix.casefold() in _NFO_VIDEO_EXTENSIONS]
        if len({movie_file_key(item) for item in folder_videos}) > 1:
            return "目录包含多部影片，无法安全写入 movie.nfo"
    code = str(dvdid or "").strip()
    if code and path.is_file():
        try:
            if path.stat().st_size > 2 * 1024 * 1024:
                return ""
            root = ET.parse(path).getroot()
        except (OSError, ET.ParseError):
            return ""
        if root.tag == "movie":
            identifiers = [str(node.text or "").strip() for node in root.findall("uniqueid")
                           if (node.get("type") or "").casefold() in ("num", "cid")
                           and str(node.text or "").strip()]
            if identifiers:
                from .incremental import identity as film_identity

                expected = film_identity(code)
                if expected and not any(film_identity(value) == expected for value in identifiers):
                    return "NFO 影片标识与任务不一致，未写入"
    return ""


def _nfo_presence(task: dict) -> tuple[str, str]:
    """Report the NFO in the task folder as present, missing, or unknown."""
    progress = task.get("progress") if isinstance(task.get("progress"), dict) else {}
    progress_output = progress.get("output") if isinstance(progress.get("output"), dict) else {}
    output = task.get("image_output") if isinstance(task.get("image_output"), dict) else {}
    if not (output.get("save_dir") or progress_output.get("save_dir") or task.get("input_directory")):
        return "unknown", ""
    folder = _metadata_folder(task)
    try:
        if not folder.is_dir():
            return "unknown", ""
    except OSError:
        return "unknown", ""
    chosen = _resolve_task_nfo(task)
    if chosen is not None and chosen.is_file():
        return "present", str(chosen)
    try:
        entries = [path for path in folder.iterdir() if path.suffix.casefold() == ".nfo" and path.is_file()]
    except OSError:
        return "unknown", ""
    if not entries:
        return "missing", ""
    return "unknown", ""


def _metadata_nfo_path(task: dict) -> Path:
    resolved = _resolve_task_nfo(task, for_write=True)
    if resolved is None:
        raise ValueError("目录中存在多个 NFO，无法确定与当前影片绑定的文件")
    return resolved


def _nfo_detail_root(task: dict):
    """Return the matching movie NFO root for a detail read, else None."""
    path = _resolve_task_nfo(task)
    if path is None:
        return None
    try:
        if path.stat().st_size > 2 * 1024 * 1024:
            return None
        root = ET.parse(path).getroot()
    except (OSError, ET.ParseError):
        return None
    if root.tag != "movie":
        root = root.find("movie")
        if root is None:
            return None
    metadata = (task.get("progress") or {}).get("metadata") or {}
    dvdid = str(metadata.get("dvdid") or "").strip()
    identifiers = [str(node.text or "").strip() for node in root.findall("uniqueid")
                   if (node.get("type") or "").casefold() in ("num", "cid") and str(node.text or "").strip()]
    if dvdid and identifiers:
        from .incremental import identity as film_identity

        expected = film_identity(dvdid)
        if expected and not any(film_identity(value) == expected for value in identifiers):
            return None
    return root


def _nfo_series(task: dict) -> str:
    root = _nfo_detail_root(task)
    if root is None:
        return ""
    node = root.find("set/name")
    value = node.text if node is not None else root.findtext("set")
    return str(value or "").strip()


def _nfo_actors(root) -> list[str]:
    names = []
    for actor in root.findall("actor"):
        name = actor.findtext("name")
        if name and name.strip():
            names.append(name.strip())
    return names


def _attach_nfo_series(task: dict) -> None:
    """Fill a legacy detail record's series/actors from its NFO without guessing."""
    if task.get("task_type") == "media" or str(task.get("id") or "").startswith("media-"):
        return
    if not isinstance(task.get("progress"), dict):
        task["progress"] = {}
    metadata = task["progress"].get("metadata")
    if not isinstance(metadata, dict):
        metadata = task["progress"]["metadata"] = {}
    override = task.get("metadata_override") if isinstance(task.get("metadata_override"), dict) else {}
    needs_series = not metadata.get("series")
    needs_actors = "actress" not in override and not metadata.get("actress")
    if not needs_series and not needs_actors:
        return
    root = _nfo_detail_root(task)
    if root is None:
        return
    if needs_series:
        node = root.find("set/name")
        value = node.text if node is not None else root.findtext("set")
        if value and value.strip():
            metadata["series"] = value.strip()
    if needs_actors:
        actors = _nfo_actors(root)
        if actors:
            metadata["actress"] = actors


def _write_metadata_nfo(task: dict, metadata: dict[str, object]) -> Path:
    nfo_path = _metadata_nfo_path(task)
    explicit_dvdid = str(metadata.get("dvdid") or "").strip()
    dvdid = "" if explicit_dvdid else str(task.get("dvdid") or "")
    problem = _validate_task_nfo_target(task, nfo_path, dvdid)
    if problem:
        raise ValueError(problem)
    nfo_path.parent.mkdir(parents=True, exist_ok=True)
    try:
        tree = ET.parse(nfo_path)
    except FileNotFoundError:
        root = ET.Element("movie")
        tree = ET.ElementTree(root)
    except (OSError, ET.ParseError) as exc:
        raise ValueError("NFO 已存在但无法读取或解析，已保留原文件") from exc
    else:
        root = tree.getroot()
        if root.tag != "movie":
            raise ValueError("NFO 根节点不是 movie，已保留原文件")

    for tag, key in (("title", "title"), ("plot", "plot"), ("director", "director"),
                     ("studio", "producer"), ("publisher", "publisher"),
                     ("premiered", "publish_date")):
        if key in metadata:
            _replace_nfo_text(root, tag, str(metadata.get(key) or ""))
    if "dvdid" in metadata:
        for item in list(root.findall("uniqueid")):
            if item.get("type") == "num":
                root.remove(item)
        dvdid = str(metadata.get("dvdid") or "")
        if dvdid:
            ET.SubElement(root, "uniqueid", {"type": "num", "default": "true"}).text = dvdid
    if "actress" in metadata:
        for item in list(root.findall("actor")):
            root.remove(item)
        for actress in metadata.get("actress") or []:
            name = str(actress).strip()
            if not name:
                continue
            actor = ET.SubElement(root, "actor")
            ET.SubElement(actor, "name").text = name
    ET.indent(tree, space="  ")
    temporary = nfo_path.with_suffix(nfo_path.suffix + ".tmp")
    tree.write(temporary, encoding="utf-8", xml_declaration=True)
    temporary.replace(nfo_path)
    return nfo_path


def _manual_task_metadata(task: dict) -> dict:
    metadata = (task.get('progress') or {}).get('metadata') if isinstance(task.get('progress'), dict) else {}
    if not isinstance(metadata, dict) or not metadata:
        try:
            metadata = _progress_from_logs(task.get('log_tail') or []).get('metadata') or {}
        except Exception:
            metadata = {}
    return metadata if isinstance(metadata, dict) else {}


def _manual_identity(task: dict, metadata: dict | None = None) -> str:
    override = task.get('metadata_override') if isinstance(task.get('metadata_override'), dict) else {}
    meta = metadata if isinstance(metadata, dict) else _manual_task_metadata(task)
    backfill = task.get('backfill') if isinstance(task.get('backfill'), dict) else {}
    dvdid = override.get('dvdid') or meta.get('dvdid') or backfill.get('dvdid')
    return manual_copy.identify(dvdid, meta.get('cid'))


def _remember_manual_copy(task: dict, values: dict[str, object]) -> None:
    """Store only title/plot fields the user changed; originals stay scrape-owned."""
    identity = _manual_identity(task)
    if not identity:
        return
    changed = {
        key: str(values[key] or '').strip()
        for key in ('title', 'plot')
        if key in values and str(values.get(key) or '').strip()
    }
    cleared = [key for key in ('title', 'plot') if key in values and not str(values.get(key) or '').strip()]
    try:
        if changed:
            manual_copy.update(identity, None, changed)
        if cleared:
            manual_copy.remove(identity, None, cleared)
    except OSError:
        logging.exception('人工文案标记写入失败')


def _backfill_manual_copy() -> None:
    """Carry pre-existing task overrides into the durable field-level marker."""
    from . import task_store

    try:
        records = task_store.manual_override_records()
    except Exception:
        logging.exception('无法读取历史人工文案记录')
        return
    for payload, summary in records:
        override = payload.get('metadata_override') if isinstance(payload, dict) else None
        if not isinstance(override, dict):
            continue
        progress = summary.get('progress') if isinstance(summary, dict) else {}
        meta = progress.get('metadata') if isinstance(progress, dict) else {}
        meta = meta if isinstance(meta, dict) else {}
        dvdid = str(override.get('dvdid') or meta.get('dvdid') or '').strip()
        cid = str(meta.get('cid') or '').strip()
        identity = manual_copy.identify(dvdid, cid)
        if not identity or manual_copy.get(identity):
            continue
        values = {
            key: override.get(key)
            for key in ('title', 'plot')
            if isinstance(override.get(key), str) and override.get(key).strip()
        }
        if values:
            manual_copy.update(identity, None, values)


def _effective_manual_value(task: dict, metadata: dict, key: str) -> str:
    override = task.get('metadata_override') if isinstance(task.get('metadata_override'), dict) else {}
    if key in override:
        return str(override.get(key) or '')
    return str(metadata.get(key) or '')


def update_task_metadata(task_id: str, values: dict[str, object], apply_to_folder: bool = False) -> dict | None:
    with _lock:
        task = get_task_record(task_id)
        catalog_record = False
        if not task:
            from .task_store import catalog_detail, update_catalog_metadata

            task = catalog_detail(task_id)
            catalog_record = task is not None
        if not task or task.get("status") in {"queued", "running"}:
            return None
        existing = task.get("metadata_override")
        metadata: dict[str, object] = dict(existing) if isinstance(existing, dict) else {}
        before = _manual_task_metadata(task)
        previous = {key: _effective_manual_value(task, before, key) for key in ("title", "plot")}
        # Only fields explicitly supplied by the editor are replaced. Older
        # clients that omit plot keep the saved copy instead of blanking it.
        manual_changes: dict[str, object] = {}
        for key in _EDITABLE_METADATA_KEYS:
            if key not in values:
                continue
            value = values.get(key)
            if key == "actress":
                metadata[key] = [str(item).strip() for item in (value or []) if str(item).strip()]
            else:
                metadata[key] = str(value or "").strip()
            if key in previous and metadata[key] != previous[key]:
                manual_changes[key] = metadata[key]
        task["metadata_override"] = metadata
        nfo_path = None
        nfo_error = ""
        if apply_to_folder:
            # Write only fields owned by the explicit override.  Tags absent
            # from it stay untouched, so a partial edit or actor backfill never
            # blanks other NFO fields or drops existing actors.
            try:
                nfo_path = _write_metadata_nfo(task, metadata)
            except ValueError as exc:
                nfo_error = readable_error(str(exc))
        if catalog_record:
            update_catalog_metadata(task_id, metadata, metadata)
        else:
            logs = _logs.setdefault(task_id, list(task.get("log_tail") or []))
            logs.append("已手动更新影片资料" + (f"并同步 NFO：{nfo_path}" if nfo_path else ""))
            if nfo_error:
                logs.append("NFO 未更新：" + nfo_error)
            task["log_tail"] = _clean_log_lines(logs)[-_MAX_LOG_LINES:]
            _persist(task)
        _remember_manual_copy(task, manual_changes)
        return {"metadata": metadata, "nfo_path": str(nfo_path) if nfo_path else "",
                "nfo_error": nfo_error}


def update_task_copy(task_id: str, values: dict[str, str]) -> dict | None:
    """Merge a confirmed plot into the task override without touching the title."""
    with _lock:
        task = get_task_record(task_id)
        if not task or task.get("status") in {"queued", "running"}:
            return None
        plot = values.get("plot")
        if not isinstance(plot, str) or not plot.strip():
            raise ValueError("请选择要保存的简介")
        existing = task.get("metadata_override")
        metadata: dict[str, object] = dict(existing) if isinstance(existing, dict) else {}
        metadata["plot"] = plot.strip()
        task["metadata_override"] = metadata
        dvdid = str(metadata.get("dvdid") or (_manual_task_metadata(task) or {}).get("dvdid") or "")
        nfo_values = {"plot": plot.strip()}
        original_plot = values.get("original_plot")
        if isinstance(original_plot, str) and original_plot.strip():
            nfo_values["originalplot"] = original_plot.strip()
        nfo_path, nfo_error = _write_copy_nfo(task, nfo_values, dvdid)
        logs = _logs.setdefault(task_id, list(task.get("log_tail") or []))
        logs.append("已保存影片简介" + (f"，NFO：{nfo_path}" if nfo_path and not nfo_error else ""))
        if nfo_error:
            logs.append("简介已保存，NFO 未更新：" + nfo_error)
        task["log_tail"] = _clean_log_lines(logs)[-_MAX_LOG_LINES:]
        _persist(task)
        _remember_manual_copy(task, {"plot": plot.strip()})
        return {"metadata": {"plot": metadata["plot"]}, "nfo_path": nfo_path, "nfo_error": nfo_error}


def _write_copy_nfo(task: dict, values: dict[str, str], dvdid: str = "") -> tuple[str, str]:
    """Update the saved plot tag, leaving title and every other NFO field untouched."""
    image_output = task.get("image_output") if isinstance(task.get("image_output"), dict) else {}
    progress_output = ((task.get("progress") or {}).get("output") or {}) if isinstance(task.get("progress"), dict) else {}
    if not (image_output.get("save_dir") or progress_output.get("save_dir") or str(task.get("input_directory") or "").strip()):
        return "", "影片记录缺少本地目录，未写入 NFO"
    try:
        path = _metadata_nfo_path(task)
    except ValueError as exc:
        return "", readable_error(str(exc))
    problem = _validate_task_nfo_target(task, path, dvdid or str(task.get("dvdid") or ""))
    if problem:
        return str(path), problem
    try:
        write_copy_nfo(path, values, dvdid)
        return str(path), ""
    except Exception as exc:
        logging.exception('影片文案已保存，但 NFO 写入失败')
        return str(path), readable_error(str(exc))


def update_film_copy(task_id: str, values: dict[str, str]) -> dict | None:
    """Save copy for a live task or a durable library record with no task row."""
    task = get_task_record(task_id)
    if task:
        if task.get("status") in {"queued", "running"}:
            raise ValueError("任务仍在运行，请等待完成后再保存文案")
        result = update_task_copy(task_id, values)
        if result is None:
            return None
        metadata = _manual_task_metadata(task)
        return {"target": "task", "film_id": task_id, "dvdid": str(metadata.get("dvdid") or ""), **result}
    from .task_store import catalog_detail, update_catalog_copy

    record = catalog_detail(task_id)
    if not record:
        return None
    if record.get("status") in {"queued", "running"}:
        raise ValueError("影片记录仍在处理中，请等待完成后再保存文案")
    metadata = dict((record.get("progress") or {}).get("metadata") or {})
    override = record.get("metadata_override")
    if isinstance(override, dict):
        metadata.update(override)
    plot = values.get("plot")
    if isinstance(plot, str) and plot.strip():
        metadata["plot"] = plot.strip()
    updated = update_catalog_copy(task_id, {"plot": metadata.get("plot", "")} if metadata.get("plot") else {})
    if updated is None:
        return None
    nfo_values = {"plot": metadata["plot"]} if metadata.get("plot") else {}
    original_plot = values.get("original_plot")
    if isinstance(original_plot, str) and original_plot.strip():
        nfo_values["originalplot"] = original_plot.strip()
    nfo_path, nfo_error = _write_copy_nfo(record, nfo_values, str(metadata.get("dvdid") or ""))
    _remember_manual_copy(record, {"plot": metadata["plot"]} if metadata.get("plot") else {})
    return {"target": "library", "film_id": task_id, "dvdid": str(metadata.get("dvdid") or ""),
            "metadata": {"plot": metadata.get("plot", "")} if metadata.get("plot") else {},
            "nfo_path": nfo_path, "nfo_error": nfo_error}


def _restore_plan(task: dict) -> dict | None:
    organizer = task.get("file_organizer") if isinstance(task.get("file_organizer"), dict) else {}
    if organizer.get("preexisting_output") or organizer.get("replaced_existing"):
        return None
    original_files = [Path(path) for path in organizer.get("original_files") or []]
    organized_files = [Path(path) for path in organizer.get("organized_files") or []]
    generated_files = [Path(path) for path in organizer.get("generated_files") or []]
    if original_files == organized_files:
        return None
    if not original_files or len(original_files) != len(organized_files) or any(not path.is_file() for path in organized_files):
        return None
    if all(not path.exists() for path in original_files):
        mode = "move"
    elif all(original.exists() and os.path.samefile(original, organized) for original, organized in zip(original_files, organized_files)):
        mode = "hardlink"
    else:
        return None
    return {"mode": mode, "original_files": original_files, "organized_files": organized_files, "generated_files": generated_files}


def restore_task_files(task_id: str) -> bool:
    with _lock:
        task = get_task_record(task_id)
        if not task or task.get("status") in {"queued", "running"} or task.get("image_retry_running"):
            return False
        plan = _restore_plan(task)
        if not plan:
            return False
        moved: list[tuple[Path, Path]] = []
        try:
            if plan["mode"] == "move":
                for organized, original in zip(plan["organized_files"], plan["original_files"]):
                    original.parent.mkdir(parents=True, exist_ok=True)
                    shutil.move(str(organized), str(original))
                    moved.append((original, organized))
            else:
                for organized in plan["organized_files"]:
                    organized.unlink()
            output_root = Path((task.get("image_output") or {}).get("save_dir") or "")
            removable = [path for path in plan["generated_files"] if path.is_file()]
            if output_root.is_dir():
                removable.extend(path for path in _fanart_paths('', {'save_dir': str(output_root)}, include_placeholders=True) if not is_placeholder(path))
            for path in dict.fromkeys(removable):
                path.unlink(missing_ok=True)
            fanart_dir = output_root / "extrafanart"
            if fanart_dir.is_dir() and not any(fanart_dir.iterdir()):
                fanart_dir.rmdir()
            if output_root.is_dir() and not any(output_root.iterdir()):
                output_root.rmdir()
            task["restored_at"] = now_iso()
            _logs.setdefault(task_id, list(task.get("log_tail") or [])).append("已还原原始影片文件并移除本次刮削生成文件")
            task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
            _persist(task)
            return True
        except OSError:
            for original, organized in reversed(moved):
                if original.exists() and not organized.exists():
                    shutil.move(str(original), str(organized))
            return False


def active_schedule_task_ids(schedule_id: str) -> list[str]:
    """Return unfinished tasks created by one scheduled rule."""
    with _lock:
        return [
            str(task["id"])
            for task in load_tasks()
            if str(task.get("schedule_id") or "") == schedule_id
            and (task.get("status") in {"queued", "running"} or task.get("image_retry_running"))
        ]


def get_cover_path(task_id: str, index: int, *, include_existing: bool = False) -> Path | None:
    """Resolve one poster path.

    `include_existing` keeps the library/detail view on artwork that is already
    on disk while a task runs. The workbench keeps the strict current-run
    poster so it never paints the downloaded fanart source as a poster.
    """
    task = get_task_record(task_id, logs=False)
    if task is None:
        from .task_store import catalog_artwork_record
        task = catalog_artwork_record(task_id)
    if not task or index < 0:
        return None
    if task.get('status') in {'queued', 'running'}:
        live_posters = _live_poster_paths(task)
        if live_posters or not include_existing:
            return live_posters[index] if index < len(live_posters) else None
    if 'cover' in (task.get('artwork_override') or {}):
        paths = [Path(p) for p in task['artwork_override']['cover'] if Path(p).is_file()]
        if task_id.startswith('indexed-') and task['artwork_override']['cover']:
            video = Path(task['input_directory'])
            if not any(path.stem.casefold() in {'poster', video.stem.casefold() + '-poster'} for path in paths):
                from .media_index import lookup

                artwork = (lookup(video) or {}).get('artwork') or {}
                if artwork.get('poster_file'):
                    paths = _cover_paths(str(video), _resolved_image_output(task, artwork))
        return paths[index] if index < len(paths) else None
    output = task.get("image_output") or {}
    if not output:
        legacy = get_task_record(task_id) or task
        output = _task_progress(legacy, legacy.get("log_tail") or []).get("output") or {}
    output = _resolved_image_output(task, output)
    paths = _cover_paths(task.get("input_directory", ""), output)
    fallback_cover = _TASK_COVERS_DIR / f"{task_id}.jpg"
    if _existing_artwork(fallback_cover) and fallback_cover not in paths:
        paths.append(fallback_cover)
    return paths[index] if index < len(paths) else None


def get_fanart_path(task_id: str, index: int) -> Path | None:
    task = get_task_record(task_id, logs=False)
    if task is None:
        from .task_store import catalog_artwork_record
        task = catalog_artwork_record(task_id)
    if not task or index < 0:
        return None
    live_stills = _live_artwork_paths(task, 'fanart')
    if live_stills or (task.get('status') == 'running' and 'fanart' in (task.get('live_artwork') or {})):
        return live_stills[index] if index < len(live_stills) else None
    if 'fanart' in (task.get('artwork_override') or {}):
        paths = list(_unique_stills(Path(p) for p in task['artwork_override']['fanart'] if Path(p).is_file() and not is_placeholder(p)))
        return paths[index] if index < len(paths) else None
    output = task.get('image_output') or (task.get('progress') or {}).get('output') or {}
    if not output:
        legacy = get_task_record(task_id) or task
        output = _task_progress(legacy, legacy.get("log_tail") or []).get("output") or {}
    paths = _fanart_paths(task.get("input_directory", ""), output)
    return paths[index] if index < len(paths) else None


def get_backdrop_path(task_id: str) -> Path | None:
    """Return a wide fanart file, never a poster or an extra still."""
    task = get_task_record(task_id, logs=False)
    if task is None:
        from .task_store import catalog_artwork_record
        task = catalog_artwork_record(task_id)
    if not task:
        return None
    output = dict((task.get("progress") or {}).get("output") or {})
    if isinstance(task.get("image_output"), dict):
        output.update({key: value for key, value in task["image_output"].items() if value})
    if not str(output.get("fanart_file") or "").strip():
        legacy = get_task_record(task_id) or task
        output = _task_progress(legacy, legacy.get("log_tail") or []).get("output") or output
    output = _resolved_image_output(task, output)
    value = str(output.get("fanart_file") or "").strip()
    path = Path(value) if value else None
    if path and path.suffix.lower() in _IMAGE_EXTENSIONS and _existing_artwork(path):
        return path
    # A stale or missing record still shows the film's own adjacent wide fanart.
    # Only the film folder itself is scanned; a shared folder that holds several
    # videos needs a stem-specific fanart so one film cannot borrow another's.
    target = Path(str(task.get("input_directory") or ""))
    root = target if target.is_dir() else target.parent
    stem = target.stem.casefold() if target.is_file() else ''
    try:
        videos = [item for item in root.iterdir()
                  if item.suffix.lower() in _VIDEO_EXTENSIONS and item.is_file()]
    except OSError:
        videos = []
    patterns = ["fanart.*"] + ([f"{stem}-fanart.*"] if stem else [])
    try:
        for pattern in patterns:
            for candidate in sorted(root.glob(pattern)):
                if candidate.suffix.lower() not in _IMAGE_EXTENSIONS or not _existing_artwork(candidate):
                    continue
                if stem and len(videos) > 1 and candidate.stem.casefold() != f"{stem}-fanart":
                    continue
                return candidate
    except OSError:
        pass
    return None


def edit_task_artwork(task_id, kind, index, content=None, delete=False):
    """Keep a complete explicit image list after a manual edit, including removals."""
    if kind not in ('cover', 'fanart') or index < -1 or (delete and index < 0):
        raise ValueError('图片位置无效')
    with _lock:
        task = get_task_record(task_id)
        if not task or task.get('status') in ('queued', 'running') or task.get('image_retry_running'):
            raise ValueError('任务不存在或仍在运行中')
        get_path = get_cover_path if kind == 'cover' else get_fanart_path
        paths = []
        for number in range(1000):
            path = get_path(task_id, number)
            if path is None:
                break
            paths.append(path)
        if index >= len(paths):
            raise ValueError('图片不存在，请刷新后重试')
        if delete:
            # Retain the removed file in a hidden backup for recoverability.
            path = paths.pop(index)
            backup = path.parent / '.javsp-artwork-backup'
            backup.mkdir(exist_ok=True)
            shutil.copy2(path, backup / (uuid.uuid4().hex + path.suffix))
            path.unlink()
        else:
            if not content or len(content) > 16 * 1024 * 1024:
                raise ValueError('图片为空或超过 16 MB')
            with Image.open(io.BytesIO(content)) as image:
                image.verify()
            folder = _metadata_folder(task)
            if index >= 0:
                destination = paths[index]
                backup = destination.parent / '.javsp-artwork-backup'
                backup.mkdir(exist_ok=True)
                shutil.copy2(destination, backup / (uuid.uuid4().hex + destination.suffix))
                # Always write JPEG bytes to a JPEG path.
                if destination.suffix.lower() not in ('.jpg', '.jpeg'):
                    old = destination
                    destination = old.with_name(old.stem + '-edited-' + uuid.uuid4().hex[:8] + '.jpg')
                    paths[index] = destination
            else:
                destination = folder / ('poster-' + uuid.uuid4().hex[:8] + '.jpg') if kind == 'cover' else folder / 'extrafanart' / ('manual-' + uuid.uuid4().hex + '.jpg')
                paths.append(destination)
            _write_selected_cover(content, destination)
        task.setdefault('artwork_override', {})[kind] = list(map(str, paths))
        task['fanart_count' if kind == 'fanart' else 'cover_count'] = len(paths)
        _persist(task)
        return True


def _build_task_config(task_id: str, input_directory: str, preset_id: str, input_files: list[str] | None = None, snapshot: tuple[dict, dict] | None = None) -> tuple[Path, str]:
    data, preset = copy.deepcopy(snapshot or _preset_config_data(preset_id))
    scanner = data.setdefault("scanner", {})
    scanner["input_directory"] = input_directory
    scanner["input_files"] = input_files
    scanner["manual"] = False
    # Incremental decisions are made per movie in the web worker, not by directory NFO presence.
    scanner["skip_nfo_dir"] = False
    path = DATA_DIR / "task-config" / f"{task_id}.yml"
    path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    write_private_text(path, yaml.safe_dump(data, allow_unicode=True, sort_keys=False))
    return path, str(preset.get("name") or preset_id)


def create_task(
    input_directory: str,
    preset_id: str = "default",
    *,
    batch_id: str | None = None,
    task_concurrency: int | None = None,
    source: str = "manual",
    schedule_id: str | None = None,
    input_files: list[str] | None = None,
    _snapshot: tuple[dict, dict] | None = None,
    _defer: bool = False,
) -> dict:
    input_directory = os.path.abspath(os.path.expanduser(input_directory.strip()))
    if not input_directory or not os.path.exists(input_directory):
        raise ValueError("输入路径不存在")
    if not os.path.isdir(input_directory) and not os.path.isfile(input_directory):
        raise ValueError("输入路径不是目录或文件")
    snapshot = _snapshot or _preset_config_data(preset_id)
    config_data, preset = snapshot
    minimum_size = _minimum_size_bytes(config_data)
    selected = [os.path.abspath(path) for path in input_files] if input_files else None
    if selected and any(not Path(path).is_file() for path in selected):
        raise ValueError("分 P 文件不存在，请重新扫描目录")
    if os.path.isfile(input_directory) and not any(_passes_minimum_size(Path(path), minimum_size, config_data) for path in (selected or [input_directory])):
        raise ValueError(f"影片文件小于预设的最小匹配文件大小，未创建任务（至少 {minimum_size} 字节）")
    task_id = uuid.uuid4().hex[:12]
    task = {
        "id": task_id,
        "name": _task_name(input_directory),
        "file_name": _task_name(input_directory),
        "size_bytes": sum(_file_size(path) for path in selected) if selected else _file_size(input_directory),
        "input_directory": input_directory,
        "input_files": selected,
        "status": "queued",
        "created_at": now_iso(),
        "started_at": None,
        "finished_at": None,
        "return_code": None,
        "error": None,
        "batch_id": batch_id or task_id,
        "task_concurrency": task_concurrency or _preset_task_concurrency(preset_id),
        "source": source,
        "schedule_id": schedule_id,
    }
    config_path, preset_name = _build_task_config(task_id, input_directory, preset_id, selected, snapshot)
    task["config_path"] = str(config_path)
    task["preset_id"] = preset_id
    task["preset_name"] = preset_name
    copywriting = config_data.get('copywriting') if isinstance(config_data.get('copywriting'), dict) else {}
    task["copywriting_enabled"] = bool(copywriting.get('fetch')) and bool(_copy_crawler_names(config_data))
    task["copywriting_translate"] = bool(copywriting.get('translate'))
    task["copy_crawlers"] = _copy_crawler_names(config_data)
    _logs[task_id] = [f"任务已排队: {input_directory}", *preset.get('crawler_warnings', ())]
    task["log_tail"] = list(_logs[task_id])
    if not _defer:
        _persist(task)
        _enqueue_task(task)
    return task


def create_tasks(
    input_directory: str,
    preset_id: str = "default",
    *,
    source: str = "manual",
    schedule_id: str | None = None,
    input_files: list[str] | None = None,
    skip_scraped: bool = False,
) -> list[dict]:
    prepared = _prepare_tasks(input_directory, preset_id, source=source, schedule_id=schedule_id, input_files=input_files, skip_scraped=skip_scraped)
    from .task_store import upsert_many
    from .task_actions import filter_active_children
    from .task_scans import discard_prepared
    with _queue_condition:
        prepared,skipped=filter_active_children(prepared)
        discard_prepared(skipped)
        upsert_many(prepared)
        for task in prepared:
            _enqueue_task(task)
    return prepared


def _plan_scope(input_directory: str, preset_id: str, input_files: list[str] | None) -> tuple:
    from .task_actions import path_key

    if input_files:
        return ('files', preset_id, tuple(sorted({path_key(path) for path in input_files})))
    return ('path', preset_id, path_key(input_directory))


def _plan_items(decisions: list[dict]) -> list[dict]:
    items = []
    for decision in decisions:
        state = str(decision.get('state') or 'review')
        items.append({
            'path': str(decision.get('path') or ''),
            'name': str(decision.get('name') or ''),
            'files': list(decision.get('files') or []),
            'state': state,
            'label': str(decision.get('label') or ''),
            'reason': str(decision.get('reason') or ''),
            'gaps': list(decision.get('gaps') or []),
            'actions': list(decision.get('actions') or []),
            'missing_kinds': list(decision.get('missing_kinds') or []),
            'availability': dict(decision.get('availability') or {}),
            'preview_missing': bool(decision.get('preview_missing')),
            'preview_reason': str(decision.get('preview_reason') or ''),
            'readonly': bool(decision.get('readonly')),
            'manual_plot': bool(decision.get('manual_plot')),
            'manual_title': bool(decision.get('manual_title')),
            'submit': state in ('new', 'copy', 'repair', 'preview'),
        })
    return items


def _plan_summary(decisions: list[dict]) -> dict:
    from collections import Counter

    states = Counter(str(decision.get('state') or '') for decision in decisions)
    gap_counts = Counter(gap for decision in decisions for gap in decision.get('gaps') or [])
    items = _plan_items(decisions)
    return {
        'checked': len(decisions), 'items_total': len(decisions), 'items': items[:200],
        'counts': dict(states), 'gap_counts': dict(gap_counts),
        'gap_total': sum(len(decision.get('gaps') or []) for decision in decisions),
        'skipped_complete': states.get('complete', 0),
        'skipped_attention': states.get('review', 0) + states.get('deferred', 0),
    }


def _plan_decisions(input_directory: str, preset_id: str = 'default',
                    input_files: list[str] | None = None, *,
                    on_progress=None, on_decision=None, on_total=None) -> list[dict]:
    """Read-only local gap decisions; never creates tasks, configs or indexes."""
    return _prepare_tasks(input_directory, preset_id, input_files=input_files, skip_scraped=True,
                          plan_only=True, review_guard=False, on_progress=on_progress,
                          on_decision=on_decision, on_total=on_total)


def create_gap_plan(input_directory: str, preset_id: str = 'default',
                    input_files: list[str] | None = None) -> dict:
    """Persist a background smart plan and return immediately; no mount I/O here."""
    paths = input_files if input_files is not None else [input_directory]
    if not paths or any(not isinstance(path, str) or not path.strip() or '\0' in path for path in paths):
        raise ValueError('请选择目录或视频文件')
    paths = list(dict.fromkeys(os.path.abspath(os.path.expanduser(path.strip())) for path in paths))
    directory = paths[0]
    scope = _plan_scope(directory, preset_id, input_files)
    from .task_actions import active_records
    with _queue_condition:
        for active in active_records():
            if (active.get('task_type') == 'gap' and active.get('gap_plan') is not None
                    and active.get('status') in ('queued', 'running')
                    and _plan_scope(active.get('input_directory') or '', active.get('preset_id') or '',
                                    active.get('input_files')) == scope):
                return {**active, 'reused': True}
        _config_data, preset = _preset_config_data(preset_id)
        plan_id = uuid.uuid4().hex[:12]
        name = f'智能补漏：{Path(directory).name or directory}'
        task = {
            'id': plan_id, 'task_type': 'gap', 'name': name, 'file_name': name,
            'size_bytes': 0, 'input_directory': directory,
            'input_files': paths if input_files is not None else None,
            'status': 'queued', 'created_at': now_iso(), 'started_at': None, 'finished_at': None,
            'error': None, 'batch_id': plan_id, 'task_concurrency': 1,
            'source': 'manual', 'schedule_id': None,
            'preset_id': preset_id, 'preset_name': preset.get('name') or preset_id,
            'gap_plan': {
                'phase': 'queued', 'message': '已排队，等待后台只读检查本地资料',
                'checked': 0, 'total': 0, 'items_total': 0, 'items': [],
                'counts': {}, 'gap_counts': {}, 'gap_total': 0,
                'created': 0, 'skipped_complete': 0, 'skipped_attention': 0,
                'skipped_active': 0, 'failed': 0, 'failures': [],
            },
            'log_tail': [f'智能计划已排队：{directory}'],
        }
        _persist(task)
        _enqueue_task(task)
    return {**task, 'reused': False}


def _plan_children(decisions: list[dict], plan_id: str, preset_id: str, preset: dict,
                   config_data: dict, snapshot: tuple[dict, dict], concurrency: int, *,
                   check_cancelled=None, on_progress=None) -> tuple[list[dict], list[dict]]:
    children: list[dict] = []
    failures: list[dict] = []
    try:
        for decision in decisions:
            if check_cancelled:
                check_cancelled()
            state = str(decision.get('state') or '')
            if state not in ('new', 'copy', 'repair', 'preview'):
                continue
            paths = [str(path) for path in (decision.get('files') or [decision.get('path')]) if path]
            if not paths or any(not Path(path).is_file() for path in paths):
                failures.append({'name': str(decision.get('name') or Path(decision.get('path') or '').name),
                                 'reason': '影片文件已不可访问，请重新检查'})
                continue
            try:
                children.extend(_child_tasks_for_decision(
                    paths, decision, preset_id=preset_id, preset=preset, batch_id=plan_id,
                    source='manual', schedule_id=None, config_data=config_data,
                    snapshot=snapshot, concurrency=concurrency, recheck_new=False))
            except (OSError, ValueError) as exc:
                failures.append({'name': str(decision.get('name') or Path(paths[0]).name), 'reason': str(exc)})
            if on_progress:
                on_progress(len(children), failures)
        return children, failures
    except BaseException:
        from .task_scans import discard_prepared

        discard_prepared(children)
        raise


def _gap_batch_payload(decisions: list[dict], created: int, skipped_active: int,
                       failures: list[dict]) -> dict:
    from collections import Counter

    states = Counter(str(decision.get('state') or '') for decision in decisions)
    gap_counts = Counter(gap for decision in decisions for gap in decision.get('gaps') or [])
    gap_total = sum(len(decision.get('gaps') or []) for decision in decisions)
    skipped_complete = states.get('complete', 0)
    skipped_attention = states.get('review', 0) + states.get('deferred', 0)
    message = (f'本地缺口计划完成：检查 {len(decisions)} 部，发现 {gap_total} 项缺口；'
               f'直接创建 {created} 个修复子任务，跳过完整片 {skipped_complete} 部。')
    if skipped_attention:
        message += f'另有 {skipped_attention} 部需人工检查，未创建任务。'
    if skipped_active:
        message += f'跳过 {skipped_active} 个正在处理的影片。'
    if failures:
        message += f' {len(failures)} 项无法创建任务。'
    return {
        'total_films': len(decisions), 'gap_total': gap_total,
        'gap_counts': dict(gap_counts), 'created_tasks': created,
        'skipped_complete': skipped_complete, 'skipped_attention': skipped_attention,
        'skipped_active': skipped_active, 'failed': len(failures),
        'failures': failures[:50], 'message': message,
    }


def run_gap_plan(task: dict) -> None:
    """Background smart plan: read-only local checks, then create only repair children."""
    from .task_scans import ScanCancelled, discard_prepared

    task_id = str(task['id'])
    decisions: list[dict] = []
    children: list[dict] = []
    failures: list[dict] = []
    committed = False
    last_update = 0.0

    def cancelled() -> bool:
        return task_id in _cancelled_tasks or task_id in _deleted_tasks

    def check_cancelled() -> None:
        if cancelled():
            raise ScanCancelled()

    def update(force: bool = False, **values) -> None:
        nonlocal last_update
        now = time.monotonic()
        if not force and now - last_update < 0.8:
            return
        last_update = now
        with _queue_condition:
            check_cancelled()
            task['gap_plan'].update(values)
            _persist(task)

    def progress(_count, message):
        update(message=message)

    def on_total(total):
        update(force=True, total=total, message=f'本地检查：0/{total}')

    def on_decision(decision):
        decisions.append(decision)
        update(**{key: value for key, value in _plan_summary(decisions).items()})

    def child_progress(created, current_failures):
        update(created=created, failed=len(current_failures), failures=current_failures[:50],
               message=f'正在创建修复任务：已准备 {created} 个')

    try:
        with _queue_condition:
            check_cancelled()
            task.update(status='running', started_at=now_iso())
            task['gap_plan'].update(phase='scanning', message='正在只读检查本地资料，不会联网')
            task.setdefault('log_tail', []).append('开始只读检查本地 NFO、标题/简介、海报、横图、剧照与预览')
            _persist(task)
        decisions = _plan_decisions(task['input_directory'], task['preset_id'],
                                    task.get('input_files'), on_progress=progress,
                                    on_decision=on_decision, on_total=on_total)
        with _queue_condition:
            check_cancelled()
            task['gap_plan'].update(phase='creating', message='正在创建修复任务',
                                    **_plan_summary(decisions))
            _persist(task)
        snapshot = _preset_config_data(task['preset_id'])
        config_data, preset = snapshot
        try:
            concurrency = max(1, min(32, int(preset.get('task_concurrency', 1))))
        except (TypeError, ValueError):
            concurrency = 1
        children, failures = _plan_children(
            decisions, task_id, task['preset_id'], preset, config_data, snapshot, concurrency,
            check_cancelled=check_cancelled, on_progress=child_progress)
        from .task_actions import filter_active_children
        from .task_store import upsert_many

        with _queue_condition:
            check_cancelled()
            kept, skipped = filter_active_children(children)
            discard_prepared(skipped)
            payload = _gap_batch_payload(decisions, len(kept), len(skipped), failures)
            task.update(status='succeeded', finished_at=now_iso(), error=None, gap_batch=payload)
            task['gap_plan'].update(phase='done', checked=len(decisions), total=len(decisions),
                                    created=len(kept), skipped_active=len(skipped),
                                    failed=len(failures), failures=failures[:50],
                                    message=payload['message'])
            log = task.setdefault('log_tail', [])
            log.append(payload['message'])
            if kept:
                log.append('已创建子任务：' + '、'.join(f"{child.get('name') or child['id']}（{child['id']}）"
                                                       for child in kept[:20]))
            if failures:
                log.extend(f'{item["name"]}：{item["reason"]}' for item in failures[:20])
            task['log_tail'] = _clean_log_lines(log)[-_MAX_LOG_LINES:]
            upsert_many([*kept, task])
            committed = True
            for child in kept:
                _enqueue_task(child)
    except ScanCancelled:
        # cancel_task has already persisted the cancelled status and message.
        pass
    except (NoScrapeTasksError, AllScrapedError, ValueError, OSError) as exc:
        _fail_gap_plan(task, f'智能计划失败：{exc}')
    except Exception as exc:
        logging.exception('Smart plan %s failed', task_id)
        _fail_gap_plan(task, f'智能计划失败：{exc}')
    finally:
        if not committed:
            discard_prepared(children)
        with _queue_condition:
            _cancelled_tasks.discard(task_id)
            _deleted_tasks.discard(task_id)


def _fail_gap_plan(task: dict, message: str) -> None:
    task_id = str(task['id'])
    with _queue_condition:
        if task_id in _cancelled_tasks or task_id in _deleted_tasks:
            return
        task.update(status='failed', finished_at=now_iso(), error=message)
        task['gap_plan'].update(phase='done', message=message)
        task.setdefault('log_tail', []).append(message)
        task['log_tail'] = _clean_log_lines(task['log_tail'])[-_MAX_LOG_LINES:]
        _persist(task)


_FULL_CODE_RE = re.compile(r'((?:\d{1,4})?[A-Z]{2,12})[-_ ]?(\d{2,8})', re.I)


def _copy_code_for(nfo_code: str, video_name: str) -> str:
    """Prefer the filename's full code when the NFO kept only the series part."""
    match = _FULL_CODE_RE.search(str(video_name or '').upper())
    candidate = f'{match.group(1)}-{match.group(2)}' if match else ''
    code = str(nfo_code or '').strip()
    if not code:
        return candidate
    if candidate and candidate.upper() != code.upper() and candidate.upper().endswith(code.upper()):
        return candidate
    return code


def _copy_crawler_names(config_data: dict) -> list[str]:
    from .copy_crawlers import resolve_copy_crawlers

    copywriting = config_data.get('copywriting') if isinstance(config_data.get('copywriting'), dict) else {}
    value = copywriting.get('copy_crawlers')
    return resolve_copy_crawlers(value) if value is not None else resolve_copy_crawlers(None)


def _copy_source_summary(config_data: dict) -> str:
    from .copy_crawlers import source_label

    names = _copy_crawler_names(config_data)
    return ' → '.join(source_label(name) for name in names)


def _crawler_choice_env(config_data: dict, extra_names: Iterable[str] = ()) -> dict[str, str]:
    """Resolve same-name versions once for the worker process."""
    from .crawler_resolution import (decisions_from_settings, ensure_same_name_decisions,
                                     source_choice_map)
    from .crawler_sources import built_in_paths, custom_paths
    from .storage import CUSTOM_CRAWLERS_DIR, VENDOR_DIR, get_disabled_built_in_crawlers

    built_ins = built_in_paths(VENDOR_DIR / 'javsp' / 'web')
    custom = custom_paths(CUSTOM_CRAWLERS_DIR)
    disabled = get_disabled_built_in_crawlers()
    names = list(_copy_crawler_names(config_data))
    selection = (config_data.get('crawler') or {}).get('selection')
    if isinstance(selection, dict):
        names.extend(str(value).strip() for values in selection.values() if isinstance(values, list)
                     for value in values if str(value).strip())
    names.extend(str(name).strip() for name in extra_names if str(name).strip())
    from .crawler_sources import RETIRED_CRAWLERS

    names = [RETIRED_CRAWLERS.get(name, name) for name in names]
    ensure_same_name_decisions(built_ins, custom, disabled)
    return source_choice_map(names, built_ins, custom, disabled,
                             decisions=decisions_from_settings())


def _smart_plan_fields(decision: dict, config_data: dict, manual_records: dict | None = None) -> dict:
    """Describe every local gap and the action the smart scan will take."""
    from .incremental import GAP_LABELS

    state = str(decision.get('state') or '')
    plot = str(decision.get('nfo_plot') or '').strip()
    identity = str(decision.get('nfo_number') or decision.get('identity') or '').strip()
    if manual_records is not None:
        manual = manual_records.get(identity) if identity else {}
    else:
        manual = manual_copy.get(identity) if identity else {}
    manual = manual if isinstance(manual, dict) else {}
    manual_plot = bool(str(manual.get('plot') or '').strip())
    manual_title = bool(str(manual.get('title') or '').strip())
    source_summary = _copy_source_summary(config_data)
    gaps, actions = [], []

    def add(values, item):
        if item and item not in values:
            values.append(item)

    if not decision.get('nfo'):
        add(gaps, 'NFO')
    elif not decision.get('nfo_title'):
        add(gaps, '标题')
    if state != 'new':
        for kind in decision.get('missing_kinds') or []:
            add(gaps, GAP_LABELS.get(str(kind), str(kind)))
        if not plot:
            add(gaps, '简介')
        if decision.get('preview_missing'):
            add(gaps, '预览')
    if state == 'new':
        add(actions, '正常刮削')
    elif state == 'copy':
        add(actions, f'补抓简介（{source_summary}）')
    elif state == 'repair':
        add(actions, '补齐缺失图片')
    elif state == 'preview':
        add(actions, '本地生成预览（不联网）')
    elif state in ('review', 'deferred'):
        add(actions, '不自动处理，请查看原因')
    elif state == 'complete':
        add(actions, '跳过')
    if state == 'repair' and decision.get('copy_needed'):
        add(actions, f'补抓简介（{source_summary}）')
    if state in ('copy', 'repair') and decision.get('preview_missing'):
        add(actions, '本地生成预览（不联网）')
    if decision.get('readonly') and state in ('new', 'copy', 'repair'):
        actions.insert(0, '目录只读，无法写入缺失资料')
    return {**decision, 'gaps': gaps, 'actions': actions, 'manual_plot': manual_plot,
            'manual_title': manual_title, 'readonly': bool(decision.get('readonly'))}


def _copy_plot_decision(decision: dict, config_data: dict, manual_records: dict | None = None) -> dict:
    """Keep smart scans from skipping a missing plot when copywriting is on."""
    if decision.get('state') not in ('complete', 'repair', 'preview') or not decision.get('nfo'):
        return _smart_plan_fields(decision, config_data, manual_records)
    reason = str(decision.get('reason') or '')
    def with_reason(extra):
        return {**decision, 'reason': reason + ('；' if reason else '') + extra}
    plot = str(decision.get('nfo_plot') or '').strip()
    copywriting = config_data.get('copywriting') if isinstance(config_data.get('copywriting'), dict) else {}
    sources = _copy_crawler_names(config_data)
    enabled = bool(copywriting.get('fetch')) and bool(sources)
    if plot:
        current = with_reason('NFO 简介已存在') if decision['state'] == 'complete' and '简介已存在' not in reason else decision
        return _smart_plan_fields(current, config_data, manual_records)
    if not enabled:
        if not copywriting.get('fetch'):
            return _smart_plan_fields(with_reason('智能跳过：NFO 缺少简介；预设未开启简介抓取'), config_data, manual_records)
        return _smart_plan_fields(with_reason('智能跳过：NFO 缺少简介；预设的文案爬虫列表为空'), config_data, manual_records)
    identity = str(decision.get('nfo_number') or decision.get('identity') or '').strip()
    manual = ((manual_records.get(identity) if manual_records is not None else manual_copy.get(identity)) if identity else {}) or {}
    if manual.get('plot'):
        return _smart_plan_fields(with_reason('智能跳过：NFO 缺少简介；人工简介已保护'), config_data, manual_records)
    if decision.get('readonly'):
        from .incremental import LABELS
        return _smart_plan_fields({**with_reason('智能跳过：NFO 缺少简介；目录只读，无法写入'),
                                   'state': 'review', 'label': LABELS['review']}, config_data, manual_records)
    if decision['state'] == 'repair':
        return _smart_plan_fields({**with_reason('另需按预设补抓简介'), 'copy_needed': True}, config_data, manual_records)
    from .incremental import LABELS
    return _smart_plan_fields({**with_reason('NFO 缺少简介，按预设补抓简介（' + _copy_source_summary(config_data) + '）'),
                               'state': 'copy', 'label': LABELS['copy']}, config_data, manual_records)


def _make_copy_task(paths: list[str], decision: dict, preset_id: str, preset: dict, batch_id: str,
                    source: str, schedule_id: str | None, config_data: dict) -> dict:
    from .incremental import Inspector

    video = Path(paths[0])
    nfo = Path(str(decision['nfo']))
    task_id = uuid.uuid4().hex[:12]
    copywriting = config_data.get('copywriting') if isinstance(config_data.get('copywriting'), dict) else {}
    translator = config_data.get('translator') if isinstance(config_data.get('translator'), dict) else {}
    engines = translator.get('translation_engines')
    if not engines:
        engine = translator.get('engine')
        engines = [engine] if isinstance(engine, dict) and engine.get('name') else []
    task = {
        'id': task_id, 'task_type': 'copy',
        'name': f"补简介：{video.name}", 'file_name': video.name,
        'size_bytes': sum(_file_size(path) for path in paths),
        'input_directory': str(video), 'input_files': [str(path) for path in paths],
        'status': 'queued', 'created_at': now_iso(), 'started_at': None, 'finished_at': None,
        'error': None, 'batch_id': batch_id, 'task_concurrency': 1,
        'source': source, 'schedule_id': schedule_id,
        'preset_id': preset_id, 'preset_name': preset.get('name') or preset_id,
        'copywriting_enabled': True, 'copywriting_translate': bool(copywriting.get('translate')),
        'copy_crawlers': _copy_crawler_names(config_data),
        'translation_engines': engines, 'network': config_data.get('network') or {},
        'copy_config': {
            'network': copy.deepcopy(config_data.get('network') or {}),
            'crawler': copy.deepcopy(config_data.get('crawler') or {}),
        },
        'nfo_file': str(nfo),
        'dvdid': _copy_code_for(str(decision.get('nfo_number') or decision.get('identity') or ''), video.name),
        'title': str(decision.get('nfo_title') or ''), 'library_id': Inspector.discovery_id(video),
        'log_tail': [f'任务已排队：补抓简介 {video.name}：{_copy_source_summary(config_data)}'],
    }
    return task


def _make_preview_task(paths: list[str], decision: dict, preset_id: str, preset: dict, batch_id: str,
                       source: str, schedule_id: str | None, config_data: dict) -> dict:
    video = Path(paths[0])
    return {
        'id': uuid.uuid4().hex[:12], 'task_type': 'preview',
        'name': f'补预览：{video.name}', 'file_name': video.name,
        'size_bytes': sum(_file_size(path) for path in paths),
        'input_directory': str(video), 'input_files': [str(path) for path in paths],
        'status': 'queued', 'created_at': now_iso(), 'started_at': None, 'finished_at': None,
        'error': None, 'batch_id': batch_id, 'task_concurrency': 1,
        'source': source, 'schedule_id': schedule_id,
        'preset_id': preset_id, 'preset_name': preset.get('name') or preset_id,
        'incremental_reason': str(decision.get('reason') or ''),
        'preview_gap': True, 'preview_reason': str(decision.get('preview_reason') or ''),
        'log_tail': [f'任务已排队：本地生成预览（不联网）：{decision.get("reason") or "缺少 preview.jpg"}'],
    }


def _child_tasks_for_decision(paths: list[str], decision: dict, *, preset_id: str, preset: dict,
                              batch_id: str, source: str, schedule_id: str | None,
                              config_data: dict, snapshot: tuple[dict, dict], concurrency: int,
                              backfill: dict | None = None, recheck_new: bool = False) -> list[dict]:
    """Build the one child that owns a planned film, if it needs repair."""
    state = str(decision.get('state') or '')
    if state == 'copy':
        task = _make_copy_task(paths, decision, preset_id, preset, batch_id, source,
                               schedule_id, config_data)
        task['preview_gap'] = bool(decision.get('preview_missing'))
        task['preview_reason'] = str(decision.get('preview_reason') or '')
        return [task]
    if state == 'repair':
        from .artwork_repair import make_task
        task = make_task(paths, preset_id, batch_id, source, decision, config_data)
        if decision.get('copy_needed'):
            # One child owns the film: repair artwork, then reuse the plot-only
            # copy path instead of racing two tasks.
            copy_task = _make_copy_task(paths, decision, preset_id, preset, batch_id, source,
                                        schedule_id, config_data)
            for key in ('nfo_file', 'dvdid', 'title', 'copywriting_enabled', 'copywriting_translate',
                        'copy_crawlers', 'translation_engines', 'network', 'copy_config', 'library_id',
                        'preset_id', 'preset_name'):
                task[key] = copy_task.get(key)
            task['copy_gap'] = True
            task['log_tail'].append('补图后按预设补抓简介')
        task['preview_gap'] = bool(decision.get('preview_missing'))
        task['preview_reason'] = str(decision.get('preview_reason') or '')
        return [task]
    if state == 'preview':
        return [_make_preview_task(paths, decision, preset_id, preset, batch_id,
                                   source, schedule_id, config_data)]
    if state != 'new':
        return []
    task = create_task(str(paths[0]), preset_id, batch_id=batch_id, task_concurrency=concurrency,
                       source=source, schedule_id=schedule_id, input_files=[str(path) for path in paths],
                       _snapshot=snapshot, _defer=True)
    if backfill:
        task['backfill'] = backfill
    if recheck_new:
        task['incremental_check'] = True
    return [task]


def _prepare_tasks(
    input_directory: str,
    preset_id: str = "default",
    *,
    source: str = "manual",
    schedule_id: str | None = None,
    input_files: list[str] | None = None,
    batch_id: str | None = None,
    on_progress=None,
    skip_scraped: bool = False,
    on_decision=None,
    on_subtitle_messages=None,
    backfill: dict | None = None,
    review_guard: bool = False,
    plan_only: bool = False,
    on_total=None,
) -> list[dict]:
    """Discover and prepare a complete batch before making any child runnable.

    ``plan_only`` runs the same grouping and local completeness checks but never
    writes indexes, creates child tasks/configs, syncs subtitles or scans the
    network; it returns the per-film decisions themselves.
    """
    if not plan_only:
        try:
            _backfill_manual_copy()
        except Exception:
            logging.exception('回填历史人工文案保护失败')

    def progress(count, message):
        if on_progress:
            on_progress(count, message)

    progress(0, "正在检查输入路径")
    from .scrape_status import internal_media_path
    input_path = Path(os.path.abspath(os.path.expanduser(input_directory.strip())))
    if internal_media_path(input_path) or any(internal_media_path(p) for p in input_files or []):
        raise ValueError('整理事务/恢复目录不能作为影片输入，请先恢复对应任务')
    if input_files is None and not input_path.exists():
        raise ValueError("输入路径不存在")
    snapshot = _preset_config_data(preset_id)
    config_data, preset = snapshot
    minimum_size = _minimum_size_bytes(config_data)
    ensure_vendor_path()
    from javsp.avid import configured_media_type
    from javsp.config import Cfg
    scanner = Cfg.model_validate(config_data).scanner
    only_match_media_types = scanner.only_match_media_types
    try:
        concurrency = max(1, min(32, int(preset.get("task_concurrency", 1))))
    except (TypeError, ValueError):
        concurrency = 1
    batch_id = batch_id or uuid.uuid4().hex[:12]
    if backfill:
        input_files = [str(input_path)]
    if input_files is None and input_path.is_file():
        if only_match_media_types and configured_media_type(str(input_path), scanner) is None:
            raise ValueError("文件名未匹配任何影片分类规则，已跳过扫描")
        from javsp.multipart import media_identity, part_number

        if (source == 'download' or input_path.suffix.lower() not in _VIDEO_EXTENSIONS
                or part_number(input_path, scanner) is None):
            if not _passes_minimum_size(input_path, minimum_size, config_data):
                raise ValueError(f"影片文件小于预设的最小匹配文件大小，未创建任务（至少 {minimum_size} 字节）")
            input_files = [str(input_path)]
        # A direct part path represents the movie. The shared grouping validator
        # rejects ambiguous same-ID copies. Explicit manifests stay exact and a
        # completed download must never collect a different unfinished download.
        else:
            identity = media_identity(input_path, scanner)
            input_files = []
            try:
                for sibling in input_path.parent.iterdir():
                    progress(len(input_files), "正在收集同目录的分 P 文件")
                    if (sibling.suffix.lower() in _VIDEO_EXTENSIONS
                            and media_identity(sibling, scanner) == identity and sibling.is_file()):
                        input_files.append(str(sibling))
            except OSError as exc:
                raise ValueError(f"无法读取输入目录: {exc}") from exc
            if os.path.normcase(str(input_path)) not in {os.path.normcase(path) for path in input_files}:
                raise ValueError("分 P 文件不存在，请重新扫描目录")
    if input_files is None and not input_path.is_dir():
        raise ValueError("输入路径不是目录或文件")
    try:
        video_files, video_stats = _discover_videos(input_path, input_files, scanner,
                                                    only_match_media_types, internal_media_path, progress)
        video_files.sort(key=lambda item: str(item).lower())
    except OSError as exc:
        raise ValueError(f"无法读取输入目录: {exc}") from exc
    if not video_files:
        raise NoScrapeTasksError("输入目录中未找到符合预设最小匹配文件大小的影片文件")
    # Some mounted filesystems can expose the same file through more than one
    # directory entry. A duplicate task races against its own output directory.
    unique_videos: list[Path] = []
    seen_paths: set[str] = set()
    for video in video_files:
        progress(len(video_files), "正在检查重复路径并合并分 P 文件")
        try:
            identity = os.path.normcase(os.path.realpath(str(video)))
        except OSError:
            # CloudDrive2/WinFsp 等虚拟挂载盘不支持 GetFinalPathNameByHandle
            #（返回 WinError 1005），回退到词法级路径去重。
            identity = os.path.normcase(os.path.abspath(str(video)))
        if identity in seen_paths:
            continue
        seen_paths.add(identity)
        unique_videos.append(video)
    from javsp.multipart import group_files

    decisions=[]
    if skip_scraped:
        from .incremental import LABELS
        from javsp.multipart import media_identity
        buckets={}
        for video in unique_videos:
            kind,avid=media_identity(video,scanner)
            key=(str(video.parent),kind,avid) if avid else (str(video),)
            buckets.setdefault(key,[]).append(video)
        groups=[];ambiguous=0
        for paths in buckets.values():
            try:groups.extend(group_files(paths,scanner))
            except ValueError as exc:
                ambiguous+=1
                decision={'state':'review','label':LABELS['review'],'reason':str(exc),'path':str(paths[0]),'name':paths[0].name,
                          'files':list(map(str,paths)),'gaps':['分组歧义'],'actions':['不自动处理，请查看原因'],'readonly':False}
                decisions.append(decision)
                if on_decision:on_decision(decision)
                progress(len(video_files),'待检查：'+str(exc))
        if not groups and ambiguous:
            if plan_only:
                return decisions
            raise AllScrapedError(f'智能检查完成，{ambiguous} 组影片的分 P / 同番号副本有歧义，未自动处理，请查看原因。')
    else:
        groups = group_files(unique_videos, scanner)
    # A short final part belongs to the movie when another part meets the limit.
    eligible = []
    for paths in groups:
        for path in paths:
            progress(len(video_files), "正在检查影片文件大小")
            if _passes_minimum_size(path, minimum_size, config_data, video_stats.get(path)):
                eligible.append(paths)
                break
    groups = eligible
    if not groups:
        raise NoScrapeTasksError("输入目录中未找到符合预设最小匹配文件大小的影片文件")
    if on_total:
        on_total(len(groups))
    from concurrent.futures import ThreadPoolExecutor
    from .incremental import Inspector

    # One inspector for the whole scan: folder listings, stats, NFO parses,
    # index lookups and image probes are shared instead of repeated per film.
    inspector = None
    if skip_scraped or review_guard:
        from . import media_index

        from .task_store import catalog_artwork_records

        candidate_records, candidate_identities = media_index.candidates_for(unique_videos)
        # Known discovery records in one query; new ones are written in one transaction.
        discovered = catalog_artwork_records([Inspector.discovery_id(paths[0]) for paths in groups])
        inspector = Inspector(config_data, include_active=False, stat_cache=video_stats,
                              media_records=media_index.records_for(unique_videos),
                              legacy_records=media_index.legacy_evidence_for(unique_videos),
                              candidate_records=candidate_records,
                              candidate_identities=candidate_identities,
                              discovered=discovered, batch_index=not plan_only,
                              batch_validations=not plan_only)
    if review_guard and not skip_scraped:
        # Forced rescans bypass incremental classification, so keep its
        # review/deferred veto here: inspect every group before any child task,
        # config or queue entry exists. learn=False keeps the guard read-only.
        from .incremental import LABELS

        def guard(paths):
            return [inspector.classify(path, learn=False) for path in paths]

        blocked = []
        workers = _scan_worker_count(len(groups))
        with ThreadPoolExecutor(max_workers=workers, thread_name_prefix='forced-scan-guard') as executor:
            for start in range(0, len(groups), workers):
                batch = groups[start:start + workers]
                progress(len(video_files), f'强制重刮前检查 {start + 1}/{len(groups)}')
                for paths, results in zip(batch, executor.map(guard, batch)):
                    risky = next((item for item in results if item['state'] in ('review', 'deferred')), None)
                    if risky:
                        blocked.append((paths, risky, any(item['state'] == 'review' for item in results)))
        if blocked:
            details = '；'.join(f"{Path(paths[0]).name}：{item.get('reason') or LABELS[item['state']]}"
                               for paths, item, _ in blocked[:8])
            more = f'，另有 {len(blocked) - 8} 组' if len(blocked) > 8 else ''
            state = 'review' if any(review for _, _, review in blocked) else 'deferred'
            raise ValueError(f"强制重刮已终止：{len(blocked)} 组影片需要人工确认（{LABELS[state]}）。"
                             f"{details}{more}。未创建子任务。")
    prepared = []
    manual_records = manual_copy.all_records() if skip_scraped else None
    def checked_groups():
        if not skip_scraped:
            yield from ((paths, None) for paths in groups)
            return

        def check(paths):
            return inspector.classify_group(
                paths, cached=not plan_only, learn=not plan_only)

        workers = _scan_worker_count(len(groups))
        with ThreadPoolExecutor(max_workers=workers, thread_name_prefix='incremental-scan') as executor:
            for start in range(0, len(groups), workers):
                progress(len(video_files), f'正在检查影片 {start + 1}/{len(groups)}')
                batch = groups[start:start + workers]
                yield from zip(batch, executor.map(check, batch))

    from contextlib import closing

    try:
        with closing(checked_groups()) as checks:
            for paths, decision in checks:
                if decision is None:
                    progress(len(video_files), f"正在准备影片任务 {len(prepared) + 1}/{len(groups)}")
                    prepared.append(create_task(str(paths[0]), preset_id, batch_id=batch_id, task_concurrency=concurrency,
                                               source=source, schedule_id=schedule_id, input_files=[str(path) for path in paths],
                                               _snapshot=snapshot, _defer=True))
                    if backfill:
                        prepared[-1]['backfill'] = backfill
                    continue
                if decision is not None:
                    if skip_scraped:
                        decision = _copy_plot_decision(decision, config_data, manual_records)
                    decisions.append(decision)
                    if plan_only:
                        if on_decision:
                            on_decision(decision)
                        progress(len(video_files), decision['label'] + '：' + paths[0].name + ' · ' + decision['reason'])
                        continue
                    if decision['state'] in ('complete', 'repair') and config_data.get('summarizer', {}).get('download_subtitles', True):
                        from .subtitles import sync_subtitles

                        from .subtitles import _PART
                        identifier = decision.get('identity') or paths[0].stem
                        if not _PART.search(paths[0].stem):
                            messages = sync_subtitles([(identifier, list(map(str, paths)))],
                                                      diagnostics=on_subtitle_messages is not None)
                        else:
                            messages = []
                        if on_subtitle_messages is not None:
                            on_subtitle_messages(messages)
                        else:
                            for message in messages:
                                progress(len(video_files), message)
                    if on_decision:
                        from .subtitles import local_subtitles

                        on_decision({**decision, 'subtitles': local_subtitles({'input_files': paths})})
                    progress(len(video_files), decision['label'] + '：' + paths[0].name + ' · ' + decision['reason'])
                    if decision['state'] == 'copy':
                        progress(len(video_files), '补抓简介：' + Path(paths[0]).name)
                    child_tasks = _child_tasks_for_decision(
                        paths, decision, preset_id=preset_id, preset=preset, batch_id=batch_id,
                        source=source, schedule_id=schedule_id, config_data=config_data,
                        snapshot=snapshot, concurrency=concurrency, backfill=backfill,
                        recheck_new=skip_scraped)
                    if child_tasks:
                        if decision['state'] == 'new':
                            progress(len(video_files), f"正在准备影片任务 {len(prepared) + 1}/{len(groups)}")
                        prepared.extend(child_tasks)
        if inspector is not None and not plan_only:
            try:
                inspector.flush_index()
                inspector.flush_validations()
            except (OSError, sqlite3.Error):
                logging.exception('影片索引批量写入失败')
        if plan_only:
            return decisions
        progress(len(video_files), f"扫描完成，正在提交 {len(prepared)} 个影片任务")
        if not prepared and decisions:
            from collections import Counter
            counts=Counter(d['label'] for d in decisions)
            raise AllScrapedError('智能检查完成，没有需要自动处理的影片：'+ '，'.join(f'{k} {v}' for k,v in counts.items())+'。待检查项请查看原因；不会自动覆盖。')
    except BaseException:
        from .task_scans import discard_prepared
        discard_prepared(prepared)
        raise
    return prepared


def _log_copy_attempts(logs: list[str], attempts: list[dict]) -> None:
    from .copy_crawlers import attempt_result, attempt_status_label

    for attempt in attempts:
        label = str(attempt.get('label') or attempt.get('source') or '')
        if attempt.get('status') == 'success':
            logs.append(f'文案来源已采用：{label}')
        else:
            outcome = attempt_status_label(attempt_result(attempt))
            logs.append(f'文案来源已跳过：{label}：{outcome}（{attempt.get("reason") or "未命中"}）')


def _copy_task_config(task: dict) -> dict | None:
    """Return the preset snapshot captured when this copy task was queued.

    Legacy records queued before snapshots existed return None so the caller
    falls back to reading the current preset once.
    """
    snapshot = task.get('copy_config')
    if isinstance(snapshot, dict) and snapshot:
        return snapshot
    return None


def _run_copy_task(task: dict) -> None:
    """Fetch and write only the plot for an existing NFO."""
    task_id = task['id']
    logs = _logs.setdefault(task_id, list(task.get('log_tail') or []))
    def event(stage: str, **payload) -> None:
        logs.append('JAVSP_PROGRESS ' + json.dumps({'stage': stage, **payload}, ensure_ascii=False))
    with _queue_condition:
        if task_id in _deleted_tasks:
            _deleted_tasks.discard(task_id)
            return
        if task_id in _cancelled_tasks:
            _cancelled_tasks.discard(task_id)
            task.update(status='cancelled', error=None, finished_at=now_iso())
            return
        task.update(status='running', started_at=now_iso())
        _persist(task)
    from . import copy_translate, movie_copy
    from .browser_manager import manager as browser_manager
    from .manual_verification_task import network_options

    options = network_options(task)
    manual_env = browser_manager.register_scope(task_id, options['timeout']) if options['enabled'] else None
    try:
        file_name = str(task.get('file_name') or '')
        if not file_name:
            paths = task.get('input_files') or [task.get('input_directory') or '']
            file_name = Path(str(paths[0])).name
        code = _copy_code_for(str(task.get('dvdid') or ''), file_name)
        if not code:
            raise ValueError('影片缺少番号，无法补抓简介')
        stored_code = str(task.get('dvdid') or '').strip()
        manual_entry = manual_copy.get(code)
        if stored_code and stored_code != code:
            manual_entry = manual_entry or manual_copy.get(stored_code)
        if manual_entry.get('plot'):
            event('copy', status='skipped', error='人工简介已保护，未覆盖。')
            logs.append('人工简介已保护，未补抓简介')
            task.update(status='succeeded', error=None, finished_at=now_iso())
            return
        try:
            fetched = movie_copy.fetch_copy(code, preset_id=str(task.get('preset_id') or 'default'),
                                            network=task.get('network') or {},
                                            crawlers=task.get('copy_crawlers'),
                                            config=_copy_task_config(task), manual=manual_env)
        finally:
            if manual_env:
                browser_manager.close_scope(task_id)
        if task_id in _cancelled_tasks or task.get('status') == 'cancelled':
            task.update(status='cancelled', error=None, finished_at=now_iso())
            return
        attempts = getattr(fetched, 'attempts', None) or []
        _log_copy_attempts(logs, attempts)
        original = str((fetched.get('original') or {}).get('plot') or '').strip()
        if not original:
            raise movie_copy.CopyError(movie_copy.MISSING_PLOT)
        plot, copy_status, copy_error, used = original, 'success', '', ''
        if task.get('copywriting_translate'):
            translated, copy_error, used = copy_translate.translate_values_with_engines(
                code, [], {'plot': original}, task.get('translation_engines') or [])
            if translated and translated.get('plot'):
                plot, copy_status = translated['plot'], 'translated'
            else:
                copy_status = 'translation_failed'
        from .copy_crawlers import source_label as copy_source_label, summarize_attempts

        # Commit point: cancellation, deletion and manual protection are
        # re-checked under the queue lock before touching the NFO or task
        # state, so a cancel during translation can never be overwritten by
        # the success path.
        with _queue_condition:
            if task_id in _deleted_tasks:
                _deleted_tasks.discard(task_id)
                return
            if task_id in _cancelled_tasks or task.get('status') == 'cancelled':
                task.update(status='cancelled', error=None, finished_at=now_iso())
                return
            manual_entry = manual_copy.get(code)
            if stored_code and stored_code != code:
                manual_entry = manual_entry or manual_copy.get(stored_code)
            if manual_entry.get('plot'):
                event('copy', status='skipped', error='人工简介已保护，未覆盖。')
                logs.append('人工简介已保护，未补抓简介')
                task.update(status='succeeded', error=None, finished_at=now_iso())
                return
            nfo_path, nfo_error = _write_copy_nfo(task, {'plot': plot, 'originalplot': original}, code)
            if nfo_error:
                message = '简介已抓取，但 NFO 写入失败：' + nfo_error
                event('copy', status='failed', error=message)
                logs.append(message)
                task.update(status='failed', error=message, finished_at=now_iso())
                return
            event('copy', status=copy_status, source=str(fetched.get('source') or 'dmm'),
                  source_url=str(fetched.get('source_url') or ''), plot=original,
                  translated=copy_status == 'translated', error=copy_error, translation_engine=used,
                  source_version=fetched.get('source_version') or {},
                  attempts=attempts, attempt_summary=summarize_attempts(attempts))
            title = str(task.get('title') or '')
            try:
                root = ET.parse(nfo_path).getroot()
                title = (root.findtext('title') or title).strip()
            except (OSError, ET.ParseError):
                pass
            event('metadata', dvdid=code, title=title, plot=plot)
            library_id = str(task.get('library_id') or '')
            if library_id:
                try:
                    from . import task_store
                    task_store.update_catalog_copy(library_id, {'plot': plot}, manual=False)
                except Exception:
                    logging.exception('补简介后更新影片库记录失败')
                    logs.append('简介已写入 NFO，但影片库记录更新失败')
            source_name = str(fetched.get('source') or 'dmm')
            logs.append(f'已补抓 {copy_source_label(source_name)} 简介并写入 NFO：' + nfo_path)
            if copy_status == 'translation_failed':
                logs.append('简介翻译失败，已保留日文原文：' + (copy_error or '翻译失败'))
            task.update(status='succeeded', error=None, finished_at=now_iso(), nfo_path=nfo_path)
        _notify_fnos_after_scrape(task)
    except movie_copy.CopyError as exc:
        from .copy_crawlers import summarize_attempts

        if task_id in _cancelled_tasks or task.get('status') == 'cancelled':
            task.update(status='cancelled', error=None, finished_at=now_iso())
            return
        attempts = getattr(exc, 'attempts', None) or []
        _log_copy_attempts(logs, attempts)
        summary = summarize_attempts(attempts)
        event('copy', status='failed', error=str(exc), attempts=attempts, attempt_summary=summary)
        logs.append('补抓简介失败：' + str(exc))
        task.update(status='failed', error=str(exc), finished_at=now_iso(),
                    copy_attempt_summary=summary)
    except Exception as exc:
        if task_id in _cancelled_tasks or task.get('status') == 'cancelled':
            task.update(status='cancelled', error=None, finished_at=now_iso())
            return
        logging.exception('补抓简介失败')
        message = '补抓简介失败，请查看服务日志'
        event('copy', status='failed', error=message)
        logs.append(message + '：' + type(exc).__name__)
        task.update(status='failed', error=message, finished_at=now_iso())
    finally:
        if manual_env:
            browser_manager.close_scope(task_id)
        _queue_gap_preview(task)
        task['log_tail'] = _clean_log_lines(logs)[-_MAX_LOG_LINES:]
        task['progress'] = _task_progress(task, task['log_tail'])
        _cancelled_tasks.discard(task_id)
        _persist(task)


def _rewrite_copy_plot_after_scrape(task: dict) -> None:
    """Ensure a full scrape publishes the plot even when organization is skipped."""
    progress = task.get('progress') if isinstance(task.get('progress'), dict) else {}
    copy = progress.get('copy') if isinstance(progress.get('copy'), dict) else {}
    metadata = progress.get('metadata') if isinstance(progress.get('metadata'), dict) else {}
    if copy.get('status') not in {'success', 'translated', 'translation_failed'}:
        return
    plot = str(metadata.get('plot') or '').strip()
    if not plot:
        return
    original = str(copy.get('plot') or plot).strip()
    path, error = _write_copy_nfo(task, {'plot': plot, 'originalplot': original},
                                  str(metadata.get('dvdid') or task.get('dvdid') or ''))
    if error:
        _logs.setdefault(task['id'], []).append('简介已抓取，但 NFO 写入失败：' + error)
    else:
        _logs.setdefault(task['id'], []).append('已确认简介写入 NFO：' + path)


def _queue_gap_preview(task: dict) -> None:
    """Start local preview generation after a successful plot/artwork repair."""
    if not task.get('preview_gap') or task.get('status') != 'succeeded':
        return
    logs = _logs.setdefault(task['id'], list(task.get('log_tail') or []))
    try:
        from . import local_preview

        video = local_preview.resolve_video(task)
        if video is None:
            logs.append('预览图未生成：未找到本地视频文件')
            return
        gap = local_preview.preview_gap(video)
        if not gap['missing']:
            logs.append('预览图已存在，跳过生成')
            return
        queued = local_preview.queue(str(task['id']), task, force=False,
                                     log=lambda message: logging.info('%s', message))
        logs.append('影片预览图已按缺口加入本地生成队列（不联网）' if queued
                    else '影片预览图已在生成中，未重复排队')
    except Exception:
        logging.exception('影片预览图排队失败')
        logs.append('影片预览图排队失败，已保留已有结果')


def _run_preview_task(task: dict) -> None:
    """Fill only a missing preview.jpg through the existing local preview backend."""
    task_id = task['id']
    logs = _logs.setdefault(task_id, list(task.get('log_tail') or []))
    with _queue_condition:
        if task_id in _deleted_tasks:
            _deleted_tasks.discard(task_id)
            return
        if task_id in _cancelled_tasks:
            _cancelled_tasks.discard(task_id)
            return
        task.update(status='running', started_at=now_iso())
        _persist(task)
    try:
        from . import local_preview
        from .local_preview import PreviewError

        video = local_preview.resolve_video(task)
        if video is None:
            raise PreviewError('未找到可用的本地视频文件，请确认影片未移走且当前环境可以访问该目录')
        gap = local_preview.preview_gap(video)
        if not gap['missing']:
            logs.append('预览图已存在，跳过生成')
            task.update(status='succeeded', error=None, finished_at=now_iso())
            return
        result = local_preview.generate(task_id, task, force=False, log=logs.append)
        if task_id in _cancelled_tasks:
            task.update(status='cancelled', error=None)
            logs.append('预览图生成已停止；已生成的文件保留')
            return
        if result.reused:
            logs.append('预览图已存在，跳过生成')
        else:
            logs.append(f'本地预览图已生成：{result.frames_done}/{result.frames_total} 帧')
        task.update(status='succeeded', error=None, finished_at=now_iso())
    except PreviewError as exc:
        task.update(status='failed', error=str(exc))
        logs.append('本地预览图生成失败：' + str(exc))
    except Exception:
        logging.exception('本地预览图生成失败')
        message = '本地预览图生成失败，请查看服务日志'
        task.update(status='failed', error=message)
        logs.append(message)
    finally:
        task['log_tail'] = _clean_log_lines(logs)[-_MAX_LOG_LINES:]
        task['progress'] = _task_progress(task, task['log_tail'])
        _cancelled_tasks.discard(task_id)
        _persist(task)


def _run_task(task: dict) -> None:
    if task.get('task_type') == 'copy':
        _run_copy_task(task)
        return
    if task.get('task_type')=='artwork_repair':
        from .artwork_repair import run
        run(task)
        if task.get('copy_gap') and task.get('status') == 'succeeded':
            _run_copy_task(task)
        else:
            _queue_gap_preview(task)
        return
    if task.get('task_type') == 'preview':
        _run_preview_task(task)
        return
    if task.get("task_type") == "scan":
        from .task_scans import run_scan
        run_scan(task)
        return
    if task.get("task_type") == "gap" and task.get("gap_plan") is not None:
        run_gap_plan(task)
        return
    if task.get('incremental_check'):
        from .incremental import Inspector
        decision=Inspector(include_active=False).classify_group(task.get('input_files') or [task['input_directory']])
        if decision['state']!='new':
            with _queue_condition:
                if task['id'] in _deleted_tasks:return
                task.update(status='cancelled' if task['id'] in _cancelled_tasks else 'succeeded',finished_at=now_iso(),error=None)
                task['log_tail'].append('执行前重新检查，未启动刮削：'+decision['reason'])
                task['incremental_outcome']=decision['state'];task['incremental_reason']=decision['reason'];_persist(task)
                _cancelled_tasks.discard(task['id'])
            return
    # The fixed worker pool owns both global and batch reservations, releasing
    # them even when setup or persistence fails.
    with _queue_condition:
        if task["id"] in _deleted_tasks:
            _deleted_tasks.discard(task["id"])
            return
        if task["id"] in _cancelled_tasks:
            _cancelled_tasks.discard(task["id"])
            return
    task["status"] = "running"
    task["started_at"] = now_iso()
    _persist(task)
    command = [sys.executable, "--run-javsp", "-c", task["config_path"]] if IS_FROZEN else [sys.executable, "-m", "javsp", "-c", task["config_path"]]
    env = os.environ.copy()
    env["PYTHONPATH"] = os.pathsep.join((str(CUSTOM_CRAWLERS_DIR), str(VENDOR_DIR), str(Path(__file__).resolve().parent.parent), env.get("PYTHONPATH", "")))
    env["JAVSP_WEB_DATA_DIR"] = str(DATA_DIR.resolve())
    env["JAVSP_WEB_DISABLED_BUILT_INS"] = json.dumps(sorted(get_disabled_built_in_crawlers()))
    env["JAVSP_WEB_CUSTOM_CRAWLERS_DIR"] = str(CUSTOM_CRAWLERS_DIR.resolve())
    try:
        worker_config = yaml.safe_load(Path(task["config_path"]).read_text(encoding="utf-8")) or {}
    except (OSError, yaml.YAMLError):
        worker_config = {}
    env["JAVSP_WEB_SOURCE_CHOICES"] = json.dumps(
        _crawler_choice_env(worker_config if isinstance(worker_config, dict) else {}),
        ensure_ascii=False, sort_keys=True)
    if task.get('backfill'):
        env['JAVSP_BACKFILL'] = json.dumps(task['backfill'])
    # The embedded worker reports structured events; terminal tqdm redraws are disabled.
    env["JAVSP_PROGRESS"] = "1"
    # Circuit-breaker skips are decided here (the Web process owns health state)
    # and applied at the crawler boundary without changing any source adapter.
    skipped_sources = source_health.skipped_sources()
    skipped_reasons = source_health.skip_details()
    env["JAVSP_WEB_SKIP_SOURCES"] = json.dumps(skipped_sources)
    env["JAVSP_WEB_SKIP_REASONS"] = json.dumps(skipped_reasons, ensure_ascii=False)
    env["JAVSP_WEB_SKIP_FILE"] = str(source_health.skip_file())
    if skipped_sources:
        _logs.setdefault(task["id"], []).append(
            "渠道熔断/不可用，本次跳过: " + "；".join(
                f'{name}（{skipped_reasons.get(name) or "状态未判定"}）'
                for name in skipped_sources
            )
        )
    # Per-process capability: workers can request only their own manual session.
    from .browser_manager import manager as browser_manager
    manual_timeout = 180
    subtitles_enabled = True
    try:
        task_config = yaml.safe_load(Path(task['config_path']).read_text(encoding='utf-8')) or {}
        subtitles_enabled = (task_config.get('summarizer') or {}).get('download_subtitles', True)
        task_network = task_config.get('network') or {}
        if task_network.get('manual_browser_enabled') is True:
            manual_timeout = int(task_network.get('manual_browser_timeout') or 180)
    except (OSError, yaml.YAMLError, AttributeError, TypeError, ValueError):
        pass
    env.update(browser_manager.register_scope(str(task['id']), manual_timeout))
    cookiecloud_file: Path | None = None
    settings = get_cookiecloud_settings(include_password=True)
    if settings.get("enabled"):
        try:
            cookies = get_synced_cookies(settings)
            _TASK_COOKIECLOUD_DIR.mkdir(parents=True, exist_ok=True, mode=0o700)
            cookiecloud_file = _TASK_COOKIECLOUD_DIR / f"{task['id']}.json"
            write_private_text(cookiecloud_file, json.dumps(cookies, ensure_ascii=False))
            env["JAVSP_COOKIECLOUD_FILE"] = str(cookiecloud_file)
            summary = cookiecloud_summary(cookies)
            _logs.setdefault(task["id"], []).append(f"CookieCloud 已同步：{summary['domains']} 个站点，{summary['cookies']} 条 Cookie")
        except (CookieCloudError, OSError, ValueError) as exc:
            _logs.setdefault(task["id"], []).append(f"CookieCloud 同步失败，继续使用其他凭据：{exc}")
    process = None
    subtitle_media = []
    try:
        # Keep process creation and cancellation registration atomic so a queued
        # task cannot start after it has been cancelled.
        diagnostic_dir = DATA_DIR / "task-logs"
        diagnostic_dir.mkdir(parents=True, exist_ok=True)
        env["JAVSP_DIAGNOSTIC_LOG"] = str(diagnostic_dir / f"{task['id']}.log")
        with _lock:
            if task["id"] in _cancelled_tasks:
                return
            process = subprocess.Popen(
                command,
                cwd=str(VENDOR_DIR),
                env=env,
                stdout=subprocess.PIPE,
                stderr=subprocess.STDOUT,
                text=False,
                bufsize=0,
            )
            _processes[task["id"]] = process
        assert process.stdout is not None
        last_persist = 0.0
        for raw_line in process.stdout:
            decoded = _decode_output(raw_line)
            segments = decoded.split("\r")
            line = next((part for part in reversed(segments) if part.strip()), "").rstrip("\n")
            if not line:
                continue
            logs = _logs.setdefault(task["id"], [])
            if logs and logs[-1] == line:
                continue
            logs.append(line)
            if len(logs) > _MAX_LOG_LINES:
                del logs[:-_MAX_LOG_LINES]
            marker = 'JAVSP_PROGRESS '
            event = None
            if marker in line:
                try:
                    event = json.loads(line.split(marker, 1)[1])
                except ValueError:
                    event = None
            if isinstance(event, dict):
                if event.get('stage') == 'crawler':
                    source_health.note_crawler_event(event)
                if subtitles_enabled and str(event.get('stage', '')).startswith('subtitle_'):
                    if event.get('stage') == 'subtitle_running':
                        task['subtitle_progress'] = {'status': 'running', 'messages': []}
                    elif event.get('stage') == 'subtitle_media':
                        subtitle_media.extend(Path(path) for path in event['files'])
                        _logs[task['id']].extend(event['messages'])
                        task['subtitle_progress'] = {'status': 'finished', 'messages': event['messages']}
            artwork_changed = _capture_task_artwork_event(task, line)
            if artwork_changed or time.monotonic() - last_persist >= 0.5:
                task["log_tail"] = list(logs)
                task["progress"] = _task_progress(task, task["log_tail"])
                _persist(task)
                last_persist = time.monotonic()
        code = process.wait()
        task["return_code"] = code
        cancelled = task["id"] in _cancelled_tasks or task.get("status") == "cancelled"
        if subtitle_media and not cancelled:
            messages = list(task['subtitle_progress']['messages'])
            try:
                from .subtitles import refresh_fnos_subtitles

                result = refresh_fnos_subtitles(subtitle_media)
            except Exception:
                logging.exception('刮削后字幕登记失败')
                result = '刮削后字幕登记失败，请查看服务日志'
            messages.append(result)
            task['subtitle_progress'] = {'status': 'finished', 'messages': messages}
            _logs.setdefault(task['id'], []).append(result)
            cancelled = task['id'] in _cancelled_tasks or task.get('status') == 'cancelled'
        elif not cancelled and not subtitles_enabled:
            task['subtitle_progress'] = {'status': 'disabled', 'messages': []}
        elif task.get('subtitle_progress', {}).get('status') == 'running':
            task['subtitle_progress'] = {'status': 'finished', 'messages': ['影片未发布，字幕未登记']}
        task["status"] = "cancelled" if cancelled else ("succeeded" if code == 0 else "failed")
        if cancelled:
            task["error"] = None
            _logs.setdefault(task["id"], []).append("任务已停止")
        elif code == 0:
            _logs.setdefault(task["id"], []).append("JavSP 执行完成")
        else:
            no_result = any("个抓取器均未获取到影片信息" in line for line in _logs.get(task["id"], []))
            reason = _process_failure_reason(_logs.get(task["id"], []))
            task["error"] = "抓取器均未获取到影片信息" if no_result else (reason or f"JavSP 执行失败（退出码: {code}）")
            _logs.setdefault(task["id"], []).append(task["error"])
    except Exception as exc:  # noqa: BLE001
        if process is not None and process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
        task["status"] = "failed"
        task["error"] = str(exc)
        _logs.setdefault(task["id"], []).append(f"启动失败: {exc}")
    finally:
        if process is not None and process.returncode:
            output = (task.get('image_output') or {}).get('save_dir')
            if output:
                from javsp.transaction_recovery import recover

                try:
                    recover(output, confirmed_stopped=True, expected_pid=process.pid)
                except (OSError, ValueError) as exc:
                    _logs.setdefault(task['id'], []).append(f'清理中断的整理事务失败：{exc}')
            if (task.get('live_artwork') or {}).keys() == {'cover', 'fanart'}:
                _logs.setdefault(task['id'], []).append('JAVSP_PROGRESS {"stage":"images_rollback"}')
        if cookiecloud_file:
            try:
                cookiecloud_file.unlink(missing_ok=True)
            except OSError:
                pass
        browser_manager.close_scope(str(task['id']))
        task["finished_at"] = now_iso()
        task["log_tail"] = _clean_log_lines(_logs.get(task["id"], []))[-_MAX_LOG_LINES:]
        task.pop('live_artwork', None)
        task["progress"] = _task_progress(task, task["log_tail"])
        if task.get("status") == "succeeded" and task.get("copywriting_enabled") and task.get("task_type", "scrape") == "scrape":
            _rewrite_copy_plot_after_scrape(task)
            task["log_tail"] = _clean_log_lines(_logs.get(task["id"], []))[-_MAX_LOG_LINES:]
            task["progress"] = _task_progress(task, task["log_tail"])
        if task.get("status") == "succeeded" and task.get("task_type", "scrape") == "scrape":
            _generate_fc2_local_stills(task)
            task["log_tail"] = _clean_log_lines(_logs.get(task["id"], []))[-_MAX_LOG_LINES:]
            task["progress"] = _task_progress(task, task["log_tail"])
        _processes.pop(task["id"], None)
        _cancelled_tasks.discard(task["id"])
        if task.get("status") == "succeeded":
            # Sidecar judgment only; a failure here must not change scrape status.
            try:
                from .collection import auto_judge_task

                auto_judge_task(task)
            except Exception:
                logging.exception("刮削完成后判定合集失败，已保留刮削结果")
        if task.get("status") == "succeeded" and task.get("task_type", "scrape") == "scrape":
            _queue_local_preview(task)
        _persist(task)
        _logs.pop(task["id"], None)
        _remember_media_after_success(task)
        _notify_fnos_after_scrape(task)
        if task.get("status") == "succeeded":
            try:
                from .media import auto_sync_media_servers

                threading.Thread(target=auto_sync_media_servers, name=f"media-sync-{task['id']}", daemon=True).start()
            except ImportError:
                pass


def _generate_fc2_local_stills(task: dict) -> None:
    """Opt-in FC2 frame extraction after a successful scrape; failures are log-only."""
    try:
        from .local_stills import LocalStillsError, generate, settings, task_fc2_code

        if not task_fc2_code(task):
            return
        enabled, count = settings(task)
        if not enabled:
            return
        result = generate(task, count, log=lambda message: _logs.setdefault(task['id'], []).append(message))
        _logs.setdefault(task['id'], []).append(result.message)
    except LocalStillsError as exc:
        _logs.setdefault(task['id'], []).append(f'FC2 本地剧照未生成：{exc}')
    except Exception:  # Extraction is a sidecar; the scrape result stays successful.
        logging.exception('FC2 本地剧照生成失败')
        _logs.setdefault(task['id'], []).append('FC2 本地剧照生成失败，已保留刮削结果，请查看服务日志')


def _queue_local_preview(task: dict) -> None:
    """Start collage generation in the background; a failure never changes the scrape."""
    try:
        from . import local_preview

        queued = local_preview.queue(str(task['id']), task, force=False,
                                     log=lambda message: logging.info('%s', message))
        if queued:
            logs = _logs.setdefault(task['id'], list(task.get('log_tail') or []))
            logs.append('影片预览图已加入后台生成队列')
            task['log_tail'] = list(logs)
    except Exception:
        logging.exception('影片预览图排队失败，已保留刮削结果')


def _remember_media_after_success(task: dict) -> None:
    if task.get('status')!='succeeded':return
    try:
        from .media_index import remember_task
        remember_task(task)
    except Exception:
        logging.exception('智能处理索引更新失败，未改变刮削结果')


def _notify_fnos_after_scrape(task: dict) -> None:
    if task.get("status") != "succeeded" or task.get("task_type", "scrape") not in ('scrape','artwork_repair','copy'):
        return
    try:
        from .fnos_bridge.manager import manager

        organizer = task.get('file_organizer') or {}
        paths = organizer.get('organized_files') or task.get('input_files') or [task.get('input_directory')]
        manager.notify_scrape_completed([path for path in paths if path])
    except Exception:  # The scrape has already succeeded and been persisted.
        logging.exception("无法安排刮削后飞牛同步")


def _append_task_event(task: dict, stage: str, **payload: object) -> None:
    line = "JAVSP_PROGRESS " + json.dumps({"stage": stage, **payload}, ensure_ascii=False, separators=(",", ":"))
    logs = _logs.setdefault(task["id"], list(task.get("log_tail") or []))
    logs.append(line)
    _logs[task["id"]] = _clean_log_lines(logs)[-_MAX_LOG_LINES:]
    task["log_tail"] = _logs[task["id"]]
    _capture_task_artwork_event(task, line)
    task["progress"] = _task_progress(task, task["log_tail"])


def _download_retry_image(url: str, destination: Path, *, seen_stills=None, proxies=None) -> bool:
    if not url.startswith(("http://", "https://")):
        raise ValueError("图片地址无效")
    destination.parent.mkdir(parents=True, exist_ok=True)
    headers = {"User-Agent": "JavSP-WEB/0.1", "Referer": url[:url.find("/", 8) + 1]}
    response = _request_public_image(url, proxies or {}, headers=headers, stream=True,
                                     timeout=45, with_cookies=False)
    temporary = destination.with_suffix(destination.suffix + ".part")
    try:
        check_response_artwork(response, url)
        total = 0
        with temporary.open("wb") as file:
            for chunk in response.iter_content(chunk_size=64 * 1024):
                if not chunk:
                    continue
                total += len(chunk)
                if total > 32 * 1024 * 1024:
                    raise ValueError('图片文件超过 32 MiB')
                file.write(chunk)
        validate_image(temporary, min_side=8)
        if seen_stills is not None and not seen_stills.add(temporary):
            return False
        temporary.replace(destination)
        return True
    finally:
        response.close()
        if temporary.exists():
            temporary.unlink(missing_ok=True)


def _pick_retry_cover(urls, destination: Path, *, proxies=None):
    """Measure retry candidates and publish the best landscape image."""
    import tempfile
    from javsp.fanart_select import MAX_PROBES, choose, ordered_urls, probe

    ordered = ordered_urls(urls)
    if not ordered:
        return None
    destination = Path(destination)
    destination.parent.mkdir(parents=True, exist_ok=True)
    measured = []
    with tempfile.TemporaryDirectory(prefix='.javsp-retry-fanart-', dir=destination.parent) as temporary:
        for index, url in enumerate(ordered[:MAX_PROBES]):
            target = Path(temporary) / f'candidate-{index}.jpg'
            try:
                if proxies:
                    _download_retry_image(url, target, proxies=proxies)
                else:
                    _download_retry_image(url, target)
                measured.append(probe(url, target, order=index))
            except (OSError, ValueError, SyntaxError, Image.DecompressionBombError, requests.RequestException):
                continue
        best = choose(measured)
        if not best:
            return None
        temporary = destination.with_suffix(destination.suffix + '.part')
        try:
            shutil.copyfile(best['path'], temporary)
            validate_image(temporary)
            os.replace(temporary, destination)
        finally:
            temporary.unlink(missing_ok=True)
        return best


def _task_proxy(task: dict) -> dict[str, str]:
    """Use the same per-task proxy setting as the JavSP worker."""
    config_path = Path(str(task.get("config_path") or ""))
    try:
        config = yaml.safe_load(config_path.read_text(encoding="utf-8")) or {}
        proxy = str((config.get("network") or {}).get("proxy_server") or "").strip()
    except (OSError, yaml.YAMLError, AttributeError):
        proxy = ""
    return {"http": proxy, "https": proxy} if proxy else {}


def _identifier_token(value: str) -> str:
    """Normalize a movie identifier for matching search-result metadata."""
    return re.sub(r"[^a-z0-9]", "", value.lower())


def _is_public_image_url(value: str, proxies: dict[str, str]) -> bool:
    """Reject local/private targets before the server fetches a chosen image."""
    parsed = urlparse(value)
    if parsed.scheme not in {"http", "https"} or not parsed.hostname:
        return False
    try:
        addresses = {item[4][0] for item in socket.getaddrinfo(parsed.hostname, None, type=socket.SOCK_STREAM)}
    except socket.gaierror:
        return False
    for address in addresses:
        try:
            ip = ipaddress.ip_address(address)
        except ValueError:
            return False
        # Clash Fake-IP is a DNS indirection for public hosts.  It must be
        # accepted even when Clash is running in transparent/TUN mode, where
        # the application has no explicit proxy URL configured.
        if not ip.is_global and ip not in _CLASH_FAKE_IP_NETWORK:
            return False
    return True


def _image_cookiecloud_cookies(url: str) -> dict[str, str]:
    """Return only CookieCloud cookies whose domain can be sent to an image host."""
    settings = get_cookiecloud_settings(include_password=True)
    if not settings.get("enabled"):
        return {}
    host = (urlparse(url).hostname or "").lower()
    if not host:
        return {}
    try:
        synced = get_synced_cookies(settings)
    except CookieCloudError:
        return {}
    result: dict[str, str] = {}
    for domain, cookies in synced.items():
        normalized = str(domain).strip().lstrip(".").lower()
        if host == normalized or host.endswith("." + normalized):
            result.update({str(name): cookie_value(value) for name, value in cookies.items()})
    return result


def _response_is_redirect(response) -> bool:
    status = getattr(response, "status_code", None)
    if isinstance(status, int):
        return status in (301, 302, 303, 307, 308)
    return getattr(response, "is_redirect", False) is True


def _request_public_image(url: str, proxies: dict[str, str], referer_url: str = "", *,
                          stream: bool = False, timeout: int = 30, headers: dict[str, str] | None = None,
                          with_cookies: bool = True) -> requests.Response:
    """Fetch an image while validating every redirect target against SSRF."""
    if headers is None:
        headers = {
            "User-Agent": "Mozilla/5.0 (compatible; JavSP-WEB/1.0)",
            "Accept": "image/avif,image/webp,image/apng,image/svg+xml,image/*,*/*;q=0.8",
            "Referer": referer_url if referer_url.startswith(("http://", "https://")) else "https://www.google.com/",
        }
    for _ in range(5):
        if not _is_public_image_url(url, proxies):
            raise ValueError("图片地址不是可公开访问的地址")
        cookies = _image_cookiecloud_cookies(url) if with_cookies else None
        response = requests.get(url, headers=headers, cookies=cookies, proxies=proxies,
                                timeout=timeout, stream=stream, allow_redirects=False)
        if _response_is_redirect(response):
            location = response.headers.get("Location")
            response.close()
            if not location:
                raise ValueError("图片重定向地址无效")
            url = urljoin(url, location)
            continue
        response.raise_for_status()
        return response
    raise ValueError("图片重定向次数过多")


def _append_candidate(candidates: list[dict], seen: set[str], query: str, url: str, source: str, title: str = "", width: int = 0, height: int = 0, context: str = "", thumbnail_url: str = "") -> None:
    if not url.startswith(("http://", "https://")) or len(url) > 4096 or url in seen:
        return
    token = _identifier_token(query)
    searchable = _identifier_token(" ".join((url, title, context)))
    if token not in searchable:
        return
    if width and height:
        ratio = width / height
        if width < 120 or height < 160 or not 0.35 <= ratio <= 1.1:
            return
    seen.add(url)
    candidates.append({
        "image_url": url,
        "thumbnail_url": thumbnail_url if thumbnail_url.startswith(("http://", "https://")) and len(thumbnail_url) <= 4096 else url,
        "source": source,
        "title": title[:160],
        "width": width,
        "height": height,
    })


def _google_thumbnail_url(context: str) -> str:
    """Prefer Google's CDN thumbnail near a result over a hotlink-protected original."""
    for match in re.finditer(r"https?://[^\"'\s<>]+", context):
        value = match.group(0).rstrip("\\,;)")
        hostname = (urlparse(value).hostname or "").lower()
        if hostname.endswith(("gstatic.com", "googleusercontent.com")):
            return value
    return ""


def _google_image_urls(page: str) -> list[tuple[str, str]]:
    """Extract original links first, then Google-hosted thumbnails as a fallback."""
    decoded = (unescape(page).replace("\\/", "/").replace("\\u003d", "=").replace("\\u0026", "&")
               .replace("\\x2f", "/").replace("\\x3d", "=").replace("\\x26", "&"))
    originals: list[tuple[str, str]] = []
    thumbnails: list[tuple[str, str]] = []
    for match in re.finditer(r"https?://[^\"'\s<>]+", decoded):
        value = match.group(0).rstrip("\\,;)")
        context = decoded[max(0, match.start() - 1200):match.end() + 1200]
        parsed = urlparse(value)
        hostname = (parsed.hostname or "").lower()
        is_google_host = hostname == "google.com" or hostname.startswith("www.google.") or hostname.endswith(".google.com")
        if is_google_host and parsed.path == "/imgres":
            original = parse_qs(parsed.query).get("imgurl", [""])[0]
            if original:
                originals.append((unescape(original), context))
        elif parsed.netloc.endswith("gstatic.com") and parsed.path.startswith("/images"):
            thumbnails.append((value, context))
        elif not is_google_host and not hostname.endswith(("gstatic.com", "googleusercontent.com")):
            originals.append((value, context))
    return originals + thumbnails


def _google_captcha_present(driver) -> bool:
    page = driver.page_source
    return "/sorry/" in driver.current_url or "captcha-form" in page


def _wait_for_google_captcha(task_id: str, task: dict, driver) -> None:
    if os.environ.get("JAVSP_GOOGLE_BROWSER_VNC") != "1":
        raise RuntimeError("Google 验证需要启用浏览器远程操作环境")
    session = {"driver": driver, "lock": threading.RLock()}
    with _google_captcha_sessions_lock:
        _google_captcha_sessions[task_id] = session
    task["google_cover_search_status"] = "captcha"
    task["google_cover_search_error"] = "Google 要求验证，请在浏览器窗口中直接完成验证码"
    _logs.setdefault(task_id, list(task.get("log_tail") or [])).append("Google 要求验证，等待用户操作真实浏览器会话")
    task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
    _persist(task)
    deadline = time.monotonic() + _GOOGLE_CAPTCHA_TIMEOUT
    try:
        while time.monotonic() < deadline:
            with session["lock"]:
                if not _google_captcha_present(driver):
                    task["google_cover_search_status"] = "running"
                    task["google_cover_search_error"] = ""
                    _logs[task_id].append("Google 验证已完成，继续读取图片搜索结果")
                    task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
                    _persist(task)
                    return
            time.sleep(0.5)
        raise RuntimeError("Google 验证等待超时，请重新搜索封面")
    finally:
        with _google_captcha_sessions_lock:
            if _google_captcha_sessions.get(task_id) is session:
                _google_captcha_sessions.pop(task_id, None)


def google_captcha_browser_active(task_id: str) -> bool:
    with _google_captcha_sessions_lock:
        session = _google_captcha_sessions.get(task_id)
    return bool(session) and os.environ.get("JAVSP_GOOGLE_BROWSER_VNC") == "1"


def _google_images_with_chromium(query: str, proxies: dict[str, str], task_id: str = "", task: dict | None = None) -> str:
    """Drive a rendered Google Images page and return its visible image URLs."""
    try:
        from selenium import webdriver
        from selenium.webdriver.chrome.options import Options
        from selenium.webdriver.support.ui import WebDriverWait
    except ImportError as exc:
        raise RuntimeError("浏览器搜索组件不可用") from exc
    from .browser_manager import ReapingChromeService

    binary = os.environ.get("JAVSP_GOOGLE_CHROMIUM", "").strip()
    if not binary:
        binary = next((path for candidate in ("chromium", "chromium-browser", "google-chrome") if (path := shutil.which(candidate))), "")
    if not binary:
        raise RuntimeError("Chromium 不可用")
    driver_binary = os.environ.get("JAVSP_GOOGLE_CHROMEDRIVER", "").strip()
    if not driver_binary:
        driver_binary = next((path for candidate in ("chromedriver", "chromium-driver") if (path := shutil.which(candidate))), "")
    if not driver_binary:
        raise RuntimeError("ChromeDriver 不可用")

    proxy = str(proxies.get("https") or proxies.get("http") or "").strip()
    if proxy.lower().startswith("socks5h://"):
        proxy = "socks5://" + proxy[len("socks5h://"):]
    search_url = f"https://www.google.com/search?tbm=isch&safe=off&filter=0&hl=zh-CN&gl=JP&q={quote_plus(query)}"
    interactive_browser = os.environ.get("JAVSP_GOOGLE_BROWSER_VNC") == "1"
    options = Options()
    options.binary_location = binary
    for argument in (
        "--no-sandbox",
        "--disable-gpu",
        "--disable-dev-shm-usage",
        "--no-first-run",
        "--no-default-browser-check",
        "--disable-background-networking",
        "--disable-quic",
        "--disable-blink-features=AutomationControlled",
        "--window-size=1440,1800",
        "--lang=zh-CN",
        "--user-agent=Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
    ):
        options.add_argument(argument)
    if not interactive_browser:
        options.add_argument("--headless=new")
    options.add_experimental_option("excludeSwitches", ["enable-automation"])
    if proxy:
        options.add_argument(f"--proxy-server={proxy}")

    if not _google_browser_session_lock.acquire(timeout=30):
        raise RuntimeError("Google 浏览器正在供其他任务操作，请稍后重试")
    desktop_lease = None
    if interactive_browser:
        # Headed Google shares :99 with the Go manual browser: hold the
        # cross-process desktop lease as well (study §4.7). An absent or
        # lease-incapable supervisor keeps the legacy in-process behaviour.
        from .browser_manager import acquire_desktop_lease
        try:
            desktop_lease = acquire_desktop_lease(timeout=30)
        except Exception:
            _google_browser_session_lock.release()
            raise
    driver = None
    try:
        if interactive_browser:
            from .browser_manager import wait_for_x11_display
            if not wait_for_x11_display():
                raise RuntimeError("X 显示不可用，Google 浏览器无法启动")
        driver = webdriver.Chrome(service=ReapingChromeService(executable_path=driver_binary), options=options)
        if interactive_browser:
            driver.set_window_position(0, 0)
            driver.set_window_size(1440, 900)
        driver.set_page_load_timeout(18)
        driver.execute_cdp_cmd(
            "Page.addScriptToEvaluateOnNewDocument",
            {"source": "Object.defineProperty(navigator, 'webdriver', {get: () => undefined});"},
        )
        driver.get(search_url)
        wait = WebDriverWait(driver, 12, poll_frequency=0.25)
        wait.until(lambda browser: browser.execute_script("return document.readyState") in ("interactive", "complete"))
        # Google lazily materializes result images while the page is scrolled.
        driver.execute_script("window.scrollTo(0, Math.min(document.body.scrollHeight, window.innerHeight * 2));")
        wait.until(lambda browser: browser.execute_script(
            """
            return location.pathname.includes('/sorry/') || document.querySelector('#captcha-form') ||
              document.querySelectorAll('a[href*=' + JSON.stringify('imgurl=') + '], a[href*=' + JSON.stringify('/imgres') + ']').length > 0 ||
              document.documentElement.innerHTML.includes('imgurl') ||
              Array.from(document.images).some((image) => {
                const width = image.naturalWidth || image.width || 0;
                const height = image.naturalHeight || image.height || 0;
                return /^https?:/.test(image.currentSrc || image.src) && width >= 120 && height >= 160;
              });
            """
        ))
        visible_urls = driver.execute_script(
            """
            const urls = new Set();
            for (const link of document.querySelectorAll('a[href]')) {
              try {
                const parsed = new URL(link.href, location.href);
                const original = parsed.searchParams.get('imgurl');
                if (original && /^https?:/i.test(original)) urls.add(original);
              } catch (_) {}
            }
            for (const image of document.images) {
              const url = image.currentSrc || image.src || '';
              const width = image.naturalWidth || image.width || 0;
              const height = image.naturalHeight || image.height || 0;
              const ratio = height ? width / height : 0;
              if (/^https?:/i.test(url) && width >= 120 && height >= 160 && ratio >= 0.35 && ratio <= 1.1) urls.add(url);
            }
            return Array.from(urls).slice(0, 80);
            """
        )
        page = driver.page_source
        if _google_captcha_present(driver):
            if not task_id or task is None:
                raise RuntimeError("Google 要求浏览器完成验证码")
            _wait_for_google_captcha(task_id, task, driver)
            wait.until(lambda browser: browser.execute_script("return document.readyState") in ("interactive", "complete"))
            driver.execute_script("window.scrollTo(0, Math.min(document.body.scrollHeight, window.innerHeight * 2));")
            time.sleep(0.8)
            visible_urls = driver.execute_script(
                """
                const urls = new Set();
                for (const link of document.querySelectorAll('a[href]')) {
                  try {
                    const parsed = new URL(link.href, location.href);
                    const original = parsed.searchParams.get('imgurl');
                    if (original && /^https?:/i.test(original)) urls.add(original);
                  } catch (_) {}
                }
                for (const image of document.images) {
                  const url = image.currentSrc || image.src || '';
                  const width = image.naturalWidth || image.width || 0;
                  const height = image.naturalHeight || image.height || 0;
                  const ratio = height ? width / height : 0;
                  if (/^https?:/i.test(url) && width >= 120 && height >= 160 && ratio >= 0.35 && ratio <= 1.1) urls.add(url);
                }
                return Array.from(urls).slice(0, 80);
                """
            )
            page = driver.page_source
        if visible_urls:
            page += "\n" + json.dumps(visible_urls, ensure_ascii=False)
        if not page.strip() or (not visible_urls and not _google_image_urls(page)):
            raise RuntimeError("Google 浏览器页面未显示图片结果")
        return page
    except RuntimeError:
        raise
    except Exception as exc:
        raise RuntimeError(f"Chromium 执行失败：{exc.__class__.__name__}") from exc
    finally:
        if driver is not None:
            try:
                driver.quit()
            except Exception:
                pass
        if desktop_lease is not None:
            desktop_lease.release()
        _google_browser_session_lock.release()


def _search_google_image_candidates(query: str, proxies: dict[str, str] | None = None, task_id: str = "", task: dict | None = None) -> list[dict]:
    """Return image candidates exclusively from Google Images result pages."""
    if not query:
        return []
    candidates: list[dict] = []
    seen: set[str] = set()
    headers = {
        "User-Agent": "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/126.0.0.0 Safari/537.36",
        "Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,image/avif,image/webp,*/*;q=0.8",
        "Accept-Language": "zh-CN,zh;q=0.9,ja;q=0.8,en;q=0.7",
    }
    image_query = query
    session = requests.Session()
    session.headers.update(headers)
    # Google may serve a JavaScript-only failure page on one regional endpoint.
    # All of these URLs are Google Images, not third-party search providers.
    proxies = proxies or {}
    requests_to_try = (
        ("https://www.google.com/search", {"q": image_query, "tbm": "isch", "safe": "off", "filter": "0"}),
        ("https://www.google.com/search", {"q": image_query, "udm": "2", "safe": "off", "filter": "0"}),
    )
    failures: list[str] = []
    for url, params in requests_to_try:
        try:
            response = session.get(url, params=params, proxies=proxies, timeout=8)
            response.raise_for_status()
            result_urls = _google_image_urls(response.text)
            if not result_urls:
                failures.append(f"{urlparse(url).netloc} 未返回图片数据")
                continue
            for image_url, context in result_urls:
                # The Google query itself is the exact movie identifier. CDN URLs
                # commonly omit that identifier, so URL-text matching would discard
                # valid results before the user can choose one.
                _append_candidate(candidates, seen, query, image_url, "Google", title=query, context=context, thumbnail_url=_google_thumbnail_url(context))
                if len(candidates) == 12:
                    return candidates
            if candidates:
                return candidates
            failures.append(f"{urlparse(url).netloc} 返回的图片与番号不匹配")
        except requests.RequestException as exc:
            failures.append(f"{urlparse(url).netloc}: {exc.__class__.__name__}")
    try:
        rendered_page = _google_images_with_chromium(query, proxies, task_id=task_id, task=task)
        result_urls = _google_image_urls(rendered_page)
        if not result_urls:
            failures.append("Google Chromium 未返回图片数据")
        for image_url, context in result_urls:
            _append_candidate(candidates, seen, query, image_url, "Google", title=query, context=context, thumbnail_url=_google_thumbnail_url(context))
            if len(candidates) == 12:
                return candidates
        if candidates:
            return candidates
    except (OSError, RuntimeError) as exc:
        failures.append(f"Google Chromium: {exc}")
    if failures:
        raise ValueError("Google 图片搜索未向服务器返回可用结果（" + "；".join(failures) + "）")
    return candidates


def _task_cover_query(task: dict) -> str:
    metadata = (task.get("progress") or {}).get("metadata") or {}
    if str(metadata.get("dvdid") or "").strip():
        return str(metadata["dvdid"]).strip()
    for value in (task.get("input_directory"), task.get("file_name"), task.get("name")):
        match = re.search(r"(?<!\d)(\d{6}[-_]\d{2,3}|[A-Za-z]{2,10}[-_]\d{2,5})(?!\d)", str(value or ""))
        if match:
            return match.group(1).replace("_", "-")
    return ""


def _google_cover_destination(task: dict) -> Path:
    """Return the output poster path, or the task cover cache before output exists."""
    output = task.get("image_output") if isinstance(task.get("image_output"), dict) else {}
    poster_file = str(output.get("poster_file") or "").strip()
    if poster_file:
        return Path(poster_file)
    save_dir = str(output.get("save_dir") or "").strip()
    if save_dir:
        return Path(save_dir) / "poster.jpg"
    return _TASK_COVERS_DIR / f"{task['id']}.jpg"


def _is_t66y_candidate(candidate: dict | None) -> bool:
    return str((candidate or {}).get("source") or "").strip().lower() == "t66y"


def _t66y_poster(image: Image.Image) -> Image.Image:
    """Turn t66y's landscape DMM image into the requested right-side poster."""
    target_width, target_height = 378, 538
    source_width = min(image.width, max(1, round(image.height * target_width / target_height)))
    source = image.crop((image.width - source_width, 0, image.width, image.height))
    return source.resize((target_width, target_height), Image.Resampling.LANCZOS)


def _write_selected_cover(content: bytes, destination: Path | io.BytesIO, candidate: dict | None = None) -> None:
    with Image.open(io.BytesIO(content)) as image:
        image = ImageOps.exif_transpose(image).convert("RGB")
        if _is_t66y_candidate(candidate):
            image = _t66y_poster(image)
        if isinstance(destination, Path):
            destination.parent.mkdir(parents=True, exist_ok=True)
        image.save(destination, "JPEG", quality=92)


def _looks_like_image_url(url: str) -> bool:
    parsed = urlparse(url)
    return parsed.scheme in {"http", "https"} and Path(parsed.path).suffix.lower() in _IMAGE_EXTENSIONS


def save_uploaded_cover(task_id: str, content: bytes) -> bool:
    """Validate a browser-uploaded cover and save it to the task's poster path."""
    if not content or len(content) > 16 * 1024 * 1024:
        return False
    with _lock:
        task = get_task_record(task_id)
        if not task or task.get("google_cover_search_running") or get_cover_path(task_id, 0):
            return False
        try:
            destination = _google_cover_destination(task)
            with Image.open(io.BytesIO(content)) as image:
                image.verify()
            _write_selected_cover(content, destination)
        except (OSError, ValueError):
            return False
        output = task.setdefault("image_output", {})
        output["poster_file"] = str(destination)
        output.setdefault("save_dir", str(destination.parent))
        task["google_cover_search_running"] = False
        task["google_cover_search_status"] = "selected"
        task["google_cover_candidates"] = []
        _logs.setdefault(task_id, list(task.get("log_tail") or [])).append(f"本机浏览器选择的封面已保存：{destination}")
        task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
        _persist(task)
        return True


def _search_google_cover(task: dict) -> None:
    task_id = str(task["id"])
    cookiecloud_file: Path | None = None
    try:
        query = _task_cover_query(task)
        if not query:
            raise ValueError("未能从任务中识别影片番号")
        task["google_cover_search_status"] = "running"
        task["google_cover_search_error"] = ""
        _logs.setdefault(task_id, list(task.get("log_tail") or [])).append(f"正在使用可用爬虫搜索封面：{query}")
        task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
        _persist(task)
        env = os.environ.copy()
        env["PYTHONPATH"] = str(CUSTOM_CRAWLERS_DIR) + os.pathsep + str(VENDOR_DIR) + os.pathsep + env.get("PYTHONPATH", "")
        env["JAVSP_WEB_CUSTOM_CRAWLERS_DIR"] = str(CUSTOM_CRAWLERS_DIR)
        env["JAVSP_WEB_DISABLED_BUILT_INS"] = json.dumps(sorted(get_disabled_built_in_crawlers()))
        env["JAVSP_WEB_DATA_DIR"] = str(DATA_DIR.resolve())
        try:
            cover_config = yaml.safe_load(Path(task["config_path"]).read_text(encoding="utf-8")) or {}
        except (OSError, yaml.YAMLError):
            cover_config = {}
        env["JAVSP_WEB_SOURCE_CHOICES"] = json.dumps(
            _crawler_choice_env(cover_config if isinstance(cover_config, dict) else {}),
            ensure_ascii=False, sort_keys=True)
        settings = get_cookiecloud_settings(include_password=True)
        if settings.get("enabled"):
            try:
                cookies = get_synced_cookies(settings)
                _TASK_COOKIECLOUD_DIR.mkdir(parents=True, exist_ok=True, mode=0o700)
                cookiecloud_file = _TASK_COOKIECLOUD_DIR / f"{task_id}-cover-{uuid.uuid4().hex}.json"
                write_private_text(cookiecloud_file, json.dumps(cookies, ensure_ascii=False))
                env["JAVSP_COOKIECLOUD_FILE"] = str(cookiecloud_file)
                summary = cookiecloud_summary(cookies)
                _logs[task_id].append(f"封面搜索已同步 CookieCloud：{summary['domains']} 个站点，{summary['cookies']} 条 Cookie")
            except (CookieCloudError, OSError, ValueError) as exc:
                _logs[task_id].append(f"封面搜索 CookieCloud 同步失败，继续使用其他凭据：{exc}")
        completed = subprocess.run(
            [sys.executable, "-c", _COVER_CRAWLER_SCRIPT, "-c", str(task["config_path"]), query],
            cwd=str(VENDOR_DIR), env=env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, timeout=180,
        )
        output = completed.stdout.decode("utf-8", errors="replace")
        result_line = next((line for line in reversed(output.splitlines()) if line.startswith(_COVER_CRAWLER_MARKER)), "")
        if not result_line:
            raise ValueError("爬虫封面搜索未返回结果")
        result = json.loads(result_line[len(_COVER_CRAWLER_MARKER):])
        candidates, seen = [], set()
        for item in result.get("results") or []:
            url = str(item.get("image_url") or "") if isinstance(item, dict) else ""
            if not _looks_like_image_url(url) or len(url) > 4096 or url in seen:
                continue
            seen.add(url)
            candidates.append({"image_url": url, "thumbnail_url": url, "referer_url": str(item.get("referer_url") or ""), "source": str(item.get("source") or "爬虫"), "title": str(item.get("title") or "")[:160]})
        if not candidates:
            raise ValueError("已配置爬虫未返回可下载封面")
        task["google_cover_candidates"] = [{"id": f"image-{i + 1}", **item} for i, item in enumerate(candidates[:12])]
        task["google_cover_search_status"] = "succeeded"
        task["google_cover_search_running"] = False
        _persist(task)
        return
    except (OSError, subprocess.TimeoutExpired, json.JSONDecodeError, TypeError, ValueError) as exc:
        _logs.setdefault(task_id, list(task.get("log_tail") or [])).append(f"爬虫搜索封面失败：{exc}")
        task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
        task["google_cover_search_status"] = "failed"
        task["google_cover_search_error"] = "已配置爬虫未返回可下载封面，请查看任务日志"
    finally:
        if cookiecloud_file:
            try:
                cookiecloud_file.unlink(missing_ok=True)
            except OSError:
                pass
        task["google_cover_search_running"] = False
        _persist(task)


def search_google_cover(task_id: str) -> bool:
    with _lock:
        task = get_task_record(task_id)
        if not task or task.get("google_cover_search_running") or get_cover_path(task_id, 0):
            return False
        task["google_cover_search_running"] = True
        task["google_cover_search_status"] = "queued"
        task["google_cover_search_error"] = ""
        task["google_cover_candidates"] = []
        task["google_cover_search_started_at"] = now_iso()
        _persist(task)
    threading.Thread(target=_search_google_cover, args=(task,), name=f"google-cover-{task_id}", daemon=True).start()
    return True


def select_google_cover(task_id: str, candidate_id: str) -> bool:
    with _lock:
        task = get_task_record(task_id)
        if not task or task.get("google_cover_search_running") or get_cover_path(task_id, 0):
            return False
        candidate = next((item for item in _available_cover_candidates(task) if item.get("id") == candidate_id), None)
        url = str(candidate.get("image_url") or "") if isinstance(candidate, dict) else ""
        referer_url = str(candidate.get("referer_url") or "") if isinstance(candidate, dict) else ""
        if not url.startswith(("http://", "https://")) or len(url) > 4096:
            return False
        task["google_cover_search_running"] = True
        task["google_cover_search_status"] = "downloading"
        _persist(task)

    def download() -> None:
        try:
            destination = _google_cover_destination(task)
            response = _request_public_image(url, _task_proxy(task), referer_url)
            with Image.open(io.BytesIO(response.content)) as image:
                image.verify()
            _write_selected_cover(response.content, destination, candidate)
            output = task.setdefault("image_output", {})
            output["poster_file"] = str(destination)
            output.setdefault("save_dir", str(destination.parent))
            _logs.setdefault(task_id, list(task.get("log_tail") or [])).append(f"爬虫封面下载成功：{destination}")
            task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
            task["google_cover_search_status"] = "selected"
            task["google_cover_selected_id"] = candidate_id
            task["google_cover_candidates"] = []
        except (OSError, requests.RequestException, ValueError) as exc:
            task["google_cover_search_status"] = "failed"
            task["google_cover_search_error"] = f"图片下载失败：{exc}"
        finally:
            task["google_cover_search_running"] = False
            _persist(task)

    threading.Thread(target=download, name=f"google-cover-download-{task_id}", daemon=True).start()
    return True


def google_cover_thumbnail(task_id: str, candidate_id: str) -> tuple[bytes, str] | None:
    """Serve a candidate image through the task's network route for browser previews."""
    task = get_task(task_id)
    if not task:
        return None
    candidate = next((item for item in task.get("google_cover_candidates") or [] if item.get("id") == candidate_id), None)
    url = str((candidate or {}).get("thumbnail_url") or (candidate or {}).get("image_url") or "")
    if not url.startswith(("http://", "https://")) or len(url) > 4096:
        return None
    referer_url = str((candidate or {}).get("referer_url") or "")
    response = _request_public_image(url, _task_proxy(task), referer_url)
    content = response.content
    if not content or len(content) > 16 * 1024 * 1024:
        raise ValueError("候选封面图片无效或过大")
    with Image.open(io.BytesIO(content)) as image:
        image.verify()
    if _is_t66y_candidate(candidate):
        preview = io.BytesIO()
        _write_selected_cover(content, preview, candidate)
        return preview.getvalue(), "image/jpeg"
    media_type = response.headers.get("Content-Type", "").split(";", 1)[0].lower()
    return content, media_type if media_type.startswith("image/") else "image/jpeg"


def _rebuild_retry_poster(fanart_file: Path, poster_file: Path) -> None:
    from javsp.poster_crop import crop_poster

    with Image.open(fanart_file) as source:
        image = ImageOps.exif_transpose(source).convert("RGB")
        poster = crop_poster(image)
        poster_file.parent.mkdir(parents=True, exist_ok=True)
        poster.save(poster_file)


def _task_artwork_fallback(task, progress):
    number = (progress.get('metadata') or {}).get('dvdid')
    if not task.get('config_path'):
        return None, {}, True
    try:
        config = yaml.safe_load(Path(task['config_path']).read_text(encoding='utf-8')) or {}
        settings = config.get('summarizer') or {}
        proxy = (config.get('network') or {}).get('proxy_server')
        proxies = {'http': proxy, 'https': proxy} if proxy else {}
        stills_enabled = (settings.get('extra_fanarts') or {}).get('enabled', True)
        if number and (settings.get('cover') or {}).get('sakura_fallback', True):
            return SakuraArtwork(number, proxies=proxies), proxies, stills_enabled
        return None, proxies, stills_enabled
    except (OSError, yaml.YAMLError, AttributeError):
        return None, {}, True


def _retry_task_images(task: dict, progress: dict) -> None:
    errors: list[str] = []
    completed = False
    sources = progress["image_sources"]
    output = progress["output"]
    cover_urls = [str(url) for url in sources.get("cover_urls", []) if url]
    preview_pics = [str(url) for url in sources.get("preview_pics", []) if url]
    fanart_file = Path(output["fanart_file"])
    poster_file = Path(output.get("poster_file") or fanart_file.with_name("poster" + fanart_file.suffix))
    save_dir = Path(output.get("save_dir") or fanart_file.parent)
    from javsp.stills_select import (FILL_ADOPT, FILL_NEXT, fill_verdict, primary_selection,
                                     rank_groups, untried_urls)
    source_groups = rank_groups(sources.get('preview_pic_groups') or [])
    try:
        artwork, proxies, stills_enabled = _task_artwork_fallback(task, progress)
        fanart_dir = save_dir / 'extrafanart'
        existing = _fanart_paths(task.get('input_directory', ''), output)
        seen = StillDuplicates()
        for still in existing:
            if valid_artwork(still):
                seen.add(still)
        primary, backups = primary_selection(preview_pics, source_groups) if stills_enabled else ([], [])
        from_artwork = not stills_enabled
        if stills_enabled and not primary and artwork is not None and not seen.digests:
            primary = list(artwork.urls('stills'))
            from_artwork = True
        preview_pics = list(primary)
        total = len(preview_pics)
        _append_task_event(task, 'image_retry', status='running', total=total)
        if cover_urls or artwork is not None:
            from javsp.fanart_select import describe
            from javsp.organization import manual_fanart_protected, manual_poster_preserved

            cover_downloaded = valid_artwork(poster_file)
            cover_errors = []
            current_source = sources.get('fanart_source') if isinstance(sources.get('fanart_source'), dict) else {}
            manual_poster = manual_poster_preserved(poster_file.parent, poster_file)
            primary_url = cover_urls[0] if cover_urls else ''
            current_url = str(current_source.get('url') or '')
            improve_fanart = bool(cover_urls) and not manual_fanart_protected(fanart_file.parent) and not bool(
                current_source.get('source_complete')) and bool(primary_url) and (
                not current_url or current_url != primary_url)
            if not cover_downloaded or improve_fanart:
                _append_task_event(task, 'images', kind='cover', done=0, total=1, status='downloading')
                if valid_artwork(fanart_file) and not improve_fanart:
                    if not manual_poster:
                        _rebuild_retry_poster(fanart_file, poster_file)
                    cover_downloaded = True
                else:
                    fallback_cover = artwork.urls('cover') if artwork is not None else ()
                    chosen = _pick_retry_cover([*cover_urls, *fallback_cover], fanart_file, proxies=proxies)
                    if chosen:
                        if chosen['url'] not in cover_urls:
                            cover_urls.append(chosen['url'])
                        info = describe(chosen['url'], fanart_file)
                        info['source_complete'] = True
                        sources['fanart_source'] = info
                        task['fanart_source'] = dict(info)
                        task['image_sources'] = sources
                        if manual_poster:
                            cover_downloaded = True
                        else:
                            try:
                                _rebuild_retry_poster(fanart_file, poster_file)
                            except (OSError, ValueError) as exc:
                                cover_errors.append(f'封面：{exc}')
                            else:
                                cover_downloaded = True
                    else:
                        cover_errors.append('封面：未能下载有效横版主图')
            if cover_downloaded:
                _append_task_event(task, 'images', kind='cover', done=1, total=1, status='completed', path=str(poster_file))
                _persist(task)
            else:
                error = cover_errors[-1] if cover_errors else '封面：未能下载有效封面'
                errors.append(error)
                _append_task_event(task, 'images', kind='cover', done=0, total=1, status='failed', error=error)

        done = 0
        missing = []
        tried = set()

        def event(index, status, **details):
            _append_task_event(task, 'images', kind='fanart', done=done, total=total, status=status,
                               current=index + 1, **details)

        def publish(index, url):
            nonlocal done
            target = fanart_dir / f'{index}.png'
            event(index, 'downloading')
            try:
                if not _download_retry_image(url, target, seen_stills=seen, proxies=proxies):
                    return ''
            except (OSError, ValueError, SyntaxError, Image.DecompressionBombError) as exc:
                return str(exc) or type(exc).__name__
            preview_pics[index] = url
            done += 1
            event(index, 'completed', path=str(target))
            _persist(task)
            return None

        existing_indexes = {index for index in range(total) if valid_artwork(fanart_dir / f'{index}.png')}
        done = len(existing_indexes)
        for index in sorted(existing_indexes):
            event(index, 'completed', path=str(fanart_dir / f'{index}.png'))
        tried.update(preview_pics)
        for index, url in enumerate(preview_pics):
            if index in existing_indexes:
                continue
            failure = publish(index, url)
            if failure:
                missing.append((index, failure))
            elif failure == '':
                event(index, 'duplicate')

        def fill_group(urls, missing):
            started_with = done
            attempted = failures = 0
            used = []
            for _, url in untried_urls(urls, tried):
                if not missing:
                    break
                tried.add(url)
                attempted += 1
                index, failure = missing[0]
                result = publish(index, url)
                if result is None:
                    missing.pop(0)
                    used.append(url)
                elif result == '':
                    continue
                else:
                    failures += 1
                    missing[0] = (index, str(result))
            return fill_verdict(missing, attempted, failures, started_with, used), used

        def fill_missing(missing):
            """Fill failures from the remaining source groups, then from the artwork page."""
            for group in backups:
                verdict, used = fill_group(group['urls'], missing)
                if verdict == FILL_ADOPT:
                    return [], used
                if verdict != FILL_NEXT:
                    return missing, None
            if missing and artwork is not None and not from_artwork:
                verdict, used = fill_group(list(artwork.urls('stills')), missing)
                if verdict == FILL_ADOPT:
                    return [], used
            return missing, None

        leftover, adopted = fill_missing(missing)
        if adopted is not None:
            preview_pics = list(adopted)
            total = done = len(preview_pics)
            attempt = task.get('fanart_attempt')
            if isinstance(attempt, dict):
                attempt.update(total=total, done=done)
                results = attempt.get('fanart_results')
                if isinstance(results, dict):
                    for key in [key for key in results if int(key) > total]:
                        results.pop(key, None)
            _append_task_event(task, 'images', kind='fanart', done=done, total=total)
        for index, failure in leftover:
            event(index, 'failed', error=failure)
            if not done and not seen.digests:
                errors.append(f'剧照：{failure}')
        _append_task_event(task, 'image_sources', cover_urls=cover_urls,
                           preview_pics=preview_pics if stills_enabled else sources.get('preview_pics', []),
                           preview_pic_groups=source_groups,
                           fanart_source=sources.get('fanart_source'))
        if errors:
            _append_task_event(task, "image_retry", status="failed", error="；".join(errors[-3:]))
        else:
            _append_task_event(task, "image_retry", status="completed")
            completed = True
    except Exception as exc:  # noqa: BLE001
        _append_task_event(task, "image_retry", status="failed", error=str(exc))
    finally:
        task["image_retry_running"] = False
        task["image_retry_finished_at"] = now_iso()
        task.pop('live_artwork', None)
        _persist(task)
        if completed:
            _remember_media_after_success(task)
            _notify_fnos_after_scrape(task)


def retry_task_images(task_id: str) -> bool:
    with _lock:
        task = get_task_record(task_id)
        if not task or task.get("status") == "running" or task.get("image_retry_running"):
            return False
        raw_logs = _clean_log_lines((_logs.get(task_id) or task.get("log_tail") or [])[-_MAX_LOG_LINES:])
        progress = _task_progress(task, raw_logs)
        sources = progress["image_sources"]
        output = progress["output"]
        has_image_source = bool(sources.get('cover_urls') or sources.get('preview_pics') or
                                _task_artwork_fallback(task, progress)[0] is not None)
        if not (has_image_source and output.get("fanart_file")):
            return False
        task["image_retry_running"] = True
        task["image_retry_started_at"] = now_iso()
        _logs[task_id] = raw_logs
        _persist(task)
    threading.Thread(target=_retry_task_images, args=(task, progress), name=f"image-retry-{task_id}", daemon=True).start()
    return True


def cancel_task(task_id: str) -> bool:
    with _queue_condition:
        task = get_task(task_id)
        if not task or task.get("status") not in {"queued", "running"}:
            return False
        _cancelled_tasks.add(task_id)
        from .browser_manager import manager as browser_manager
        browser_manager.close_scope(task_id)
        process = _processes.get(task_id)
        if process and process.poll() is None:
            process.terminate()
        task["status"] = "cancelled"
        task["finished_at"] = now_iso()
        task["error"] = None
        if task.get('task_type') == 'gap' and isinstance(task.get('gap_plan'), dict):
            task['gap_plan'].update(phase='done', message='已取消，未创建修复子任务')
        _logs.setdefault(task_id, list(task.get("log_tail") or [])).append("任务已停止")
        task["log_tail"] = _clean_log_lines(_logs[task_id])[-_MAX_LOG_LINES:]
        _persist(task)
        _queue_condition.notify_all()
        return True


def _recovery_key(task_id: str) -> tuple[str, str]:
    from .storage import TASKS_DB_FILE

    try:
        store = str(TASKS_DB_FILE.resolve())
    except OSError:
        store = str(TASKS_DB_FILE)
    return store, task_id


def recover_interrupted_tasks() -> int:
    """Resume scrape tasks that lost their worker process during a service restart."""
    from .task_store import recoverable, upsert_many
    to_resume: list[dict] = []
    with _queue_condition:
        tasks = recoverable()
        changed = 0
        for task in tasks:
            if task.get("status") not in {"queued", "running"} and not task.get("google_cover_search_running") and not task.get("image_retry_running"):
                continue
            logs = _logs.setdefault(str(task.get("id") or ""), list(task.get("log_tail") or []))
            if task.get("image_retry_running"):
                task["image_retry_running"] = False
                logs.append("服务重启，图片下载已中止，可重新下载")
                changed += 1
            if task.get("status") in {"running", "queued"}:
                was_running = task.get("status") == "running"
                task_id = str(task.get("id") or "")
                recovery_key = _recovery_key(task_id) if task_id else None
                if recovery_key and recovery_key in _recovered_once:
                    # ``python -m javsp_web.server`` imports this module once as
                    # __main__ and once through uvicorn's import string. Recovery
                    # must stay idempotent within the same process.
                    continue
                try:
                    recovery_count = max(0, int(task.get("recovery_count") or 0))
                except (TypeError, ValueError):
                    recovery_count = 0
                task["status"] = "queued"
                task["started_at"] = None
                task["finished_at"] = None
                task["return_code"] = None
                task["error"] = None
                task["recovery_count"] = recovery_count + 1
                task["recovered_at"] = now_iso()
                if recovery_key:
                    _recovered_once.add(recovery_key)
                logs.append("服务重启，正在重新排队并恢复刮削任务" if was_running else "服务重启，已恢复排队中的刮削任务")
                to_resume.append(task)
                changed += 1
            if task.get("google_cover_search_running"):
                task["google_cover_search_running"] = False
                task["google_cover_search_status"] = "failed"
                task["google_cover_search_error"] = "服务重启后搜索已中止，请重试"
                logs.append("爬虫封面搜索已因服务重启中止，请重试")
                changed += 1
            task["log_tail"] = _clean_log_lines(logs)[-_MAX_LOG_LINES:]
        if changed:
            upsert_many(tasks)
            _queue_condition.notify_all()
    for task in to_resume:
        _enqueue_task(task)
    return changed


def clear_completed_tasks() -> dict:
    from .task_store import completed_ids

    return _clear_idle_tasks(completed_ids(), 'succeeded')


def clear_failed_tasks() -> dict:
    from .task_store import failed_ids

    return _clear_idle_tasks(failed_ids(), 'failed')


def _clear_idle_tasks(candidates, status):
    from .artwork_repair import running_jobs
    from .task_store import delete_idle

    with _lock:
        eligible = [task_id for task_id in candidates if task_id not in _processes and task_id not in running_jobs]
        removed = delete_idle(eligible, status) if eligible else {}
        deleted = [task_id for task_id in eligible if task_id in removed]
        for task_id in deleted:
            _logs.pop(task_id, None)
    if any(removed.values()):
        folder = (DATA_DIR / 'task-config').resolve()
        for config_path in removed.values():
            _unlink_task_config(config_path, folder)
    return {'deleted': len(deleted), 'deleted_ids': deleted, 'skipped': len(candidates) - len(deleted)}


def clear_selected_tasks(task_ids) -> dict:
    """Clear only the selected idle terminal workbench rows, never a status-wide sweep."""
    from .artwork_repair import running_jobs
    from .task_store import delete_selected

    with _lock:
        active = set(_processes) | set(running_jobs) | set(_cancelled_tasks)
        outcome = delete_selected(list(dict.fromkeys(task_ids)), active)
        for task_id in outcome['deleted_ids']:
            _logs.pop(task_id, None)
        folder = (DATA_DIR / 'task-config').resolve()
        for config_path in outcome['config_paths'].values():
            _unlink_task_config(config_path, folder)
    return {'deleted': len(outcome['deleted_ids']), 'deleted_ids': outcome['deleted_ids'],
            'skipped': outcome['skipped']}


def delete_task(task_id: str) -> bool:
    with _lock:
        from .artwork_repair import running_jobs
        if task_id in _processes or task_id in running_jobs:
            return False
        task = get_task_record(task_id)
        if not task or task.get("status") == "running":
            return False
        if task.get("status") == "queued":
            _deleted_tasks.add(task_id)
        delete_task_record(task_id)
        _logs.pop(task_id, None)
        config_path = task.get('config_path')
        if config_path:
            _unlink_task_config(config_path, (DATA_DIR / 'task-config').resolve())
        return True


def _unlink_task_config(config_path, folder):
    if not config_path:
        return
    try:
        path = Path(config_path).resolve()
        if path.parent == folder:
            path.unlink(missing_ok=True)
    except OSError:
        pass


def clean_task_configs() -> None:
    folder = DATA_DIR / "task-config"
    if folder.exists():
        shutil.rmtree(folder, ignore_errors=True)
