from __future__ import annotations

import asyncio
import contextlib
import hashlib
import logging
import os
import re
import json
import signal
import ssl
import subprocess
import sys
import tempfile
import threading
import time
import uuid
from datetime import datetime
from pathlib import Path
from typing import Literal
from urllib.parse import urlsplit, urlunsplit

import requests
import yaml
from croniter import croniter
from fastapi import Body, Cookie, Depends, FastAPI, File, UploadFile, HTTPException, Query, Request, Response, WebSocket, status
from fastapi.responses import FileResponse, HTMLResponse, RedirectResponse
from fastapi.staticfiles import StaticFiles
from pydantic import BaseModel, Field
from starlette.middleware.gzip import GZipMiddleware

from . import __version__
from .auth import (
    HTTP_SESSION_COOKIE,
    SESSION_COOKIES,
    SESSION_COOKIE,
    create_session,
    current_user,
    current_user_for,
    remove_session,
    require_admin,
    require_operator,
    session_cookie_name,
)
from .path_browse import PathBrowseError, browse_directory
from .path_history_api import router as path_history_router
from .scrape_status_api import router as scrape_status_router
from .login_security import login_context, login_limiter, origin_allowed
from .entry_tls import ListenerPlan, plan_listeners
from .config_merge import merge_config as _deep_merge
from .config_validation import load_base_config, migrate_translation_engines, validate_config_data, yaml_error_message
from .crawler_resolution import ensure_same_name_decisions, file_sha256, source_status
from .crawler_sources import RETIRED_CRAWLERS, built_in_paths, custom_paths
from .copy_crawlers import DEFAULT_COPY_CRAWLERS, describe_copy_sources, list_copy_sources
from .image_search_api import lifespan as image_search_lifespan, router as image_search_router
from .cookiecloud import CookieCloudError, cookiecloud_summary, fetch_cookiecloud, get_synced_cookies, sync_status, start_scheduler as start_cookiecloud_scheduler
from .storage import (
    CUSTOM_CRAWLERS_DIR,
    DATA_DIR,
    delete_auto_scrape_schedule_run,
    delete_preset,
    claim_auto_scrape_schedule_run,
    delete_user,
    ensure_seed_data,
    effective_crawler_selection,
    find_user,
    get_preset,
    get_disabled_built_in_crawlers,
    get_ffmpeg_settings,
    get_qbittorrent_settings,
    get_cookiecloud_settings,
    get_qbittorrent_management,
    get_same_name_choices,
    IS_FROZEN,
    VENDOR_DIR,
    list_presets,
    list_auto_scrape_schedules,
    list_downloaders,
    list_path_mappings,
    list_media_servers,
    list_users,
    now_iso,
    read_config,
    record_auto_scrape_schedule_result,
    record_auto_scrape_schedule_empty,
    skip_auto_scrape_schedule_run,
    load_auto_scrape_history,
    save_preset,
    save_same_name_choice,
    save_qbittorrent_settings,
    save_cookiecloud_settings,
    save_ffmpeg_settings,
    save_update_settings,
    save_disabled_built_in_crawlers,
    save_downloaders,
    save_path_mappings,
    save_auto_scrape_history,
    save_auto_scrape_schedules,
    save_media_servers,
    save_qbittorrent_management,
    upsert_user,
    verify_password,
    write_config,
)
from .qbittorrent import QbittorrentError, delete_torrent, list_downloads, set_share_limits, set_torrent_transfer_limits, test_connection
from .media import connection_error, list_media_libraries, overview_libraries, playback_links, sync_media_server, media_sessions, seek_media
from .fnos_bridge.playback import PlaybackUnavailable, playback_link as fnos_playback_link
from .tasks import NoScrapeTasksError, active_schedule_task_ids, cancel_task, create_tasks, delete_task, get_backdrop_path, get_cover_path, get_fanart_path, get_task, google_captcha_browser_active, google_cover_thumbnail, list_task_summaries, recover_interrupted_tasks, retry_task_images, restore_task_files, save_uploaded_cover, search_google_cover, select_google_cover, update_task_metadata
from .timeutils import local_now, timezone_name
from .artwork import image_response
from .avatars import avatar_directory, avatar_url
from . import library as film_library
from . import collection as collection_judge
from .media import catalog_task, catalog_image, catalog_movies, update_catalog_metadata, clear_catalog_cache
from .tasks import edit_task_artwork
from .task_store import overview_groups as load_overview_groups, run_counts, start_artwork_path_repair
from .movie_copy_api import router as movie_copy_router
from .channel_health_api import router as channel_health_router
from . import source_health
from . import updater
from . import ffmpeg_hwaccel
from . import local_preview
from . import cover_edit
from . import fanart_edit


_policy_lock = threading.RLock()
_policy_warning = False


def _apply_saved_ffmpeg_mode() -> None:
    global _policy_warning
    try:
        ffmpeg_hwaccel.set_mode(get_ffmpeg_settings().get('mode') or None)
        _policy_warning = False
    except (ValueError, OSError):
        logging.warning('FFmpeg settings unreadable or unsupported; preserving file and using fallback')
        _policy_warning = True
        ffmpeg_hwaccel.set_mode(None)


ensure_seed_data()
_apply_saved_ffmpeg_mode()
recover_interrupted_tasks()
local_preview.start_recovery()
start_artwork_path_repair()
updater.start_scheduler()
start_cookiecloud_scheduler()


@contextlib.asynccontextmanager
async def _lifespan(app):
    async with image_search_lifespan(app):
        try:
            source_health.start_scheduler()
        except Exception:  # noqa: BLE001 - probing is auxiliary to scraping
            logging.exception('渠道健康探活启动失败')
        try:
            yield
        finally:
            source_health.stop_scheduler()


app = FastAPI(title="JavSP WEB", version=__version__, lifespan=_lifespan)
app.add_middleware(GZipMiddleware, minimum_size=1024)
from .ai_router import router as ai_router
app.include_router(ai_router)
from .fnos_bridge_api import router as fnos_bridge_router
app.include_router(fnos_bridge_router)
app.include_router(path_history_router)
app.include_router(scrape_status_router)
app.include_router(movie_copy_router)
app.include_router(channel_health_router)
from .flaresolverr_api import router as flaresolverr_router
app.include_router(flaresolverr_router)
from .manual_browser_api import router as manual_browser_router
app.include_router(manual_browser_router)
from .extension_api import BackfillMetadata, router as extension_router
app.include_router(extension_router)
from .discovery_api import (javranking_schedule_tick, router as discovery_router,
                            schedule_tick as subscription_schedule_tick)
app.include_router(discovery_router)
app.include_router(image_search_router)
try:
    from .fnos_bridge import manager as fnos_bridge_manager

    fnos_bridge_manager.start()
except Exception:  # noqa: BLE001 - 同步器不可用时不影响主程序
    pass
WEB_DIR = Path(__file__).resolve().parent / "web"
ASSET_VERSION = hashlib.sha256(b''.join(path.read_bytes() for path in sorted((WEB_DIR / 'assets').iterdir()) if path.is_file())).hexdigest()[:16]
RELEASE_LABEL = os.environ.get("JAVSP_WEB_RELEASE_LABEL", "").strip()
NOVNC_DIR = Path(os.environ.get("JAVSP_NOVNC_DIR", "/usr/share/novnc"))
GOOGLE_VNC_HOST = os.environ.get("JAVSP_GOOGLE_VNC_HOST", "127.0.0.1")
GOOGLE_VNC_PORT = int(os.environ.get("JAVSP_GOOGLE_VNC_PORT", "5900"))


def _display_version() -> str:
    value = RELEASE_LABEL or __version__
    return re.sub(r"^[vV]+", "", str(value))


def _app_version() -> str:
    display = _display_version()
    return display if re.fullmatch(r'\d+\.\d+\.\d+(?:[-+].*)?', display) else re.sub(r'^[vV]+', '', __version__)


@app.middleware("http")
async def disable_asset_cache(request, call_next):
    response = await call_next(request)
    if request.url.path.startswith("/assets/"):
        hashed = request.url.path.startswith("/assets/next/assets/")
        response.headers["Cache-Control"] = "public, max-age=31536000, immutable" if request.query_params.get("v") == ASSET_VERSION or hashed else "public, no-cache"
    return response


app.mount("/assets", StaticFiles(directory=WEB_DIR / "assets"), name="assets")
app.mount("/google-browser", StaticFiles(directory=NOVNC_DIR, check_dir=False), name="google-browser")
IS_DOCKER = Path("/.dockerenv").exists() or os.environ.get("JAVSP_WEB_DOCKER") == "1"
CONTAINER_BROWSE_ROOT = Path("/")
VIDEO_EXTENSIONS = {".3gp", ".avi", ".f4v", ".flv", ".iso", ".m2ts", ".m4v", ".mkv", ".mov", ".mp4", ".mpeg", ".rm", ".rmvb", ".ts", ".vob", ".webm", ".wmv", ".strm", ".mpg"}
_auto_scrape_run_lock = threading.RLock()
_CRAWLER_TEST_MARKER = "JAVSP_WEB_CRAWLER_TEST "
_CRAWLER_TEST_SCRIPT = r'''
import json
import logging
import sys

MARKER = "JAVSP_WEB_CRAWLER_TEST "
logging.basicConfig(stream=sys.stdout, level=logging.INFO, format="%(levelname)s %(name)s: %(message)s")
name, input_value = sys.argv[-2:]
result = {"crawler": name, "input_value": input_value, "data": {}, "error": ""}
try:
    from javsp.datatype import MovieInfo
    from javsp.crawler_sources import custom_directory, custom_paths, load_crawler
    parse_data = load_crawler(name, custom_paths(custom_directory()).get(name)).parse_data
    movie = MovieInfo(input_value)
    from javsp.network_budget import network_deadline
    from javsp.flaresolverr import manual_budget
    from javsp.config import Cfg
    network = Cfg().network
    budget = 80
    if getattr(network, 'flaresolverr_enabled', False) is True:
        budget += 2 * (network.flaresolverr_timeout + 15)
    with network_deadline(manual_budget(network, budget)):
        parse_data(movie)
    result["data"] = vars(movie)
except Exception as exc:
    result["error"] = str(exc) or exc.__class__.__name__
print(MARKER + json.dumps(result, ensure_ascii=False, default=str))
'''


class LoginBody(BaseModel):
    username: str = Field(min_length=1, max_length=64)
    password: str = Field(min_length=1, max_length=256)


class UserBody(BaseModel):
    username: str = Field(min_length=1, max_length=64)
    password: str | None = Field(default=None, max_length=256)
    password_confirm: str | None = Field(default=None, max_length=256)
    role: str = "operator"
    old_username: str | None = None


class ConfigBody(BaseModel):
    content: str = Field(min_length=1)


class CookieCloudBody(BaseModel):
    enabled: bool = False
    server_url: str = Field(default="", max_length=2048)
    uuid: str = Field(default="", max_length=512)
    crypto_type: Literal["auto", "legacy", "aes-128-cbc-fixed"] = "auto"
    password: str | None = Field(default=None, max_length=2048)
    clear_password: bool = False
    sync_interval_minutes: int = Field(default=30, ge=1, le=1440)


class CustomCrawlerBody(BaseModel):
    name: str = Field(min_length=1, max_length=64, pattern=r"^[a-z][a-z0-9_]*$")
    source: str = Field(min_length=1, max_length=200_000)
    original_name: str | None = Field(default=None, max_length=64, pattern=r"^[a-z][a-z0-9_]*$")


class SourceVersionBody(BaseModel):
    choice: str


class CrawlerTestBody(BaseModel):
    name: str = Field(min_length=1, max_length=64, pattern=r"^[a-z][a-z0-9_]*$")
    input_value: str = Field(min_length=1, max_length=256)
    preset_id: str = Field(default='default', min_length=1, max_length=80)
    # The browser generates the id so it can open the same task while this
    # synchronous request waits for a manual verification.
    task_id: str | None = Field(default=None, min_length=1, max_length=64,
                                pattern=r"^[A-Za-z0-9_-]+$")


class TaskBody(BaseModel):
    input_directory: str = Field(min_length=1)
    preset_id: str = "default"
    input_files: list[str] | None = Field(default=None, min_length=1, max_length=10000)
    skip_scraped: bool = True
    backfill: BackfillMetadata | None = None


class TaskMetadataBody(BaseModel):
    dvdid: str = Field(default="", max_length=160)
    title: str = Field(default="", max_length=1000)
    plot: str = Field(default="", max_length=8000)
    actress: list[str] = Field(default_factory=list, max_length=100)
    director: str = Field(default="", max_length=300)
    producer: str = Field(default="", max_length=300)
    publisher: str = Field(default="", max_length=300)
    publish_date: str = Field(default="", max_length=32)
    apply_to_folder: bool = False


class CoverCropBody(BaseModel):
    x: float = Field(default=0, ge=0, le=1)
    y: float = Field(default=0, ge=0, le=1)
    width: float = Field(default=1, gt=0, le=1)
    height: float = Field(default=1, gt=0, le=1)


class CoverEditBody(BaseModel):
    rotation: int = Field(default=0, ge=-360, le=360)
    crop: CoverCropBody | None = None
    ratio: float = Field(default=1.5, ge=1.2, le=2.2)
    token: str | None = Field(default=None, max_length=32)
    source: Literal['poster', 'fanart'] = 'poster'


class CollectionBody(BaseModel):
    manual: Literal['collection', 'not_collection'] | None


class CollectionRulesBody(BaseModel):
    duration_threshold_minutes: int | None = Field(default=None, ge=1, le=10080)
    number_features: list[str] | None = Field(default=None, max_length=200)
    suffix_number_features: list[str] | None = Field(default=None, max_length=200)
    tag_names: list[str] | None = Field(default=None, max_length=200)


class PresetBody(BaseModel):
    name: str = Field(min_length=1, max_length=80)
    mode: Literal["yaml", "form"] = "form"
    content: str | None = None
    form: dict = Field(default_factory=dict)
    task_concurrency: int = Field(default=1, ge=1, le=32)


class PresetConvertBody(BaseModel):
    mode: Literal["yaml", "form"]
    content: str | None = None
    form: dict = Field(default_factory=dict)


class ProxyConnectivityTestBody(BaseModel):
    proxy_server: str | None = Field(default=None, max_length=2048)
    crawler_selection: dict | str | None = None
    preset_id: str = Field(default="default", max_length=80)
    timeout: str | None = Field(default=None, max_length=32)


class PathSelectBody(BaseModel):
    kind: Literal["file", "directory"] = "file"


class QbittorrentSettingsBody(BaseModel):
    url: str = Field(min_length=1, max_length=512)
    username: str = Field(min_length=1, max_length=128)
    password: str | None = Field(default=None, max_length=256)


class DownloaderBody(QbittorrentSettingsBody):
    name: str = Field(min_length=1, max_length=80)


class MediaServerBody(BaseModel):
    server_id: str | None = None
    name: str = Field(min_length=1, max_length=80)
    type: Literal["emby", "jellyfin"] = "emby"
    url: str = Field(min_length=1, max_length=512)
    external_url: str = Field(default="", max_length=512)
    api_key: str | None = Field(default=None, max_length=512)
    auto_scan: bool = False
    auto_scan_delay: int = Field(default=0, ge=0, le=86400)
    libraries: list[str] = Field(default_factory=list, max_length=100)


class AutoScrapeRuleBody(BaseModel):
    id: str | None = Field(default=None, max_length=64)
    enabled: bool = True
    tags: str = Field(default="", max_length=512)
    category: str = Field(default="", max_length=256)
    preset_id: str = Field(default="default", max_length=128)


class DownloadAutoScrapePathCheckBody(BaseModel):
    tags: str = Field(default="", max_length=512)
    category: str = Field(default="", max_length=256)


class AutoScrapeScheduleBody(BaseModel):
    name: str = Field(default="", max_length=80)
    enabled: bool = True
    cron: str = Field(min_length=1, max_length=160)
    input_directory: str = Field(min_length=1, max_length=2048)
    preset_id: str = Field(default="default", max_length=128)


class QbittorrentManagementBody(BaseModel):
    takeover_enabled: bool = False
    takeover_tags: str = Field(default="", max_length=512)
    takeover_category: str = Field(default="", max_length=256)
    ratio_limit: float = Field(default=-1, ge=-1, le=100000)
    seeding_time_limit: int = Field(default=-1, ge=-1, le=10_000_000)
    inactive_seeding_time_limit: int = Field(default=-1, ge=-1, le=10_000_000)
    download_limit_kib: int = Field(default=-1, ge=-1, le=10_000_000)
    upload_limit_kib: int = Field(default=-1, ge=-1, le=10_000_000)
    auto_remove: bool = False
    auto_scrape_enabled: bool = False
    auto_scrape_tags: str = Field(default="", max_length=512)
    auto_scrape_category: str = Field(default="", max_length=256)
    auto_scrape_preset_id: str = "default"
    auto_scrape_rules: list[AutoScrapeRuleBody] = Field(default_factory=list, max_length=100)


class PathMappingBody(BaseModel):
    source_path: str = Field(min_length=1, max_length=1024)
    target_path: str = Field(min_length=1, max_length=1024)


class PathMappingsBody(BaseModel):
    mappings: list[PathMappingBody] = Field(default_factory=list, max_length=100)


class UpdateSettingsBody(BaseModel):
    check_enabled: bool = True
    auto_update: bool = False
    experience_program: bool = False
    check_interval_hours: int = Field(default=24, ge=1, le=168)


class FfmpegSettingsBody(BaseModel):
    mode: str = Field(min_length=1, max_length=32)


class FfmpegVerifyBody(BaseModel):
    mode: str | None = Field(default=None, max_length=32)
    reprobe: bool = False


def _ffmpeg_payload() -> dict:
    payload = dict(ffmpeg_hwaccel.status())
    if _policy_warning:
        payload['policy_warning'] = True
    payload["docker"] = IS_DOCKER
    return payload


@app.get("/api/ffmpeg/settings")
def read_ffmpeg_settings(_: dict = Depends(require_admin)) -> dict:
    with _policy_lock:
        return _ffmpeg_payload()


@app.put("/api/ffmpeg/settings")
def write_ffmpeg_settings(body: FfmpegSettingsBody, _: dict = Depends(require_admin)) -> dict:
    try:
        mode = ffmpeg_hwaccel.normalize_mode(body.mode)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    global _policy_warning
    with _policy_lock:
        try:
            save_ffmpeg_settings(mode)
        except (ValueError, OSError) as exc:
            raise HTTPException(500, '无法保存硬解策略，请检查文件格式、版本及写入权限') from exc
        _policy_warning = False
        ffmpeg_hwaccel.set_mode(mode)
        return _ffmpeg_payload()


@app.post("/api/ffmpeg/verify")
def verify_ffmpeg_settings(body: FfmpegVerifyBody | None = Body(default=None),
                           _: dict = Depends(require_admin)) -> dict:
    try:
        mode = ffmpeg_hwaccel.normalize_mode(
            body.mode if body and body.mode else ffmpeg_hwaccel.current_mode())
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    with _policy_lock:
        if body and body.reprobe:
            ffmpeg_hwaccel.reprobe()
        return ffmpeg_hwaccel.verify(mode)


@app.get("/api/runtime")
def runtime(_: dict = Depends(current_user)) -> dict:
    from .ai import settings as ai_settings
    config = ai_settings()
    return {"deployment": "docker" if IS_DOCKER else ("exe" if IS_FROZEN else "python"), "docker": IS_DOCKER, "version": _display_version(), "app_version": _app_version(), "timezone": timezone_name(), "ai_enabled": config["enabled"]}


@app.get("/api/update")
def update_status(_: dict = Depends(current_user)) -> dict:
    return updater.status()


@app.put("/api/update/settings")
def update_settings(body: UpdateSettingsBody, _: dict = Depends(require_admin)) -> dict:
    switching = body.experience_program != (updater.channel() == 'bata')
    save_update_settings(body.model_dump())
    response = updater.status()
    if switching:
        try:
            response['activation'] = updater.apply()
        except updater.UpdateError as exc:
            response['activation_error'] = str(exc)
        response.update(updater.status())
    return response


@app.post("/api/update/check")
def check_update(_: dict = Depends(require_admin)) -> dict:
    return updater.check(force=True)


@app.post("/api/update/apply")
def apply_update(_: dict = Depends(require_admin)) -> dict:
    try:
        return updater.apply()
    except updater.UpdateError as exc:
        raise HTTPException(status_code=409, detail=str(exc)) from exc


_native_path_lock = threading.Lock()


def _select_native_paths(kind: str, multiple: bool = False) -> list[str]:
    if IS_DOCKER:
        raise HTTPException(status_code=400, detail="容器环境请使用网页内的路径浏览器")
    if not _native_path_lock.acquire(blocking=False):
        raise HTTPException(status_code=409, detail="已有文件选择窗口打开，请先完成选择")
    root = None
    try:
        import tkinter as tk
        from tkinter import filedialog

        root = tk.Tk()
        root.withdraw()
        root.attributes("-topmost", True)
        if kind == "directory":
            selected = filedialog.askdirectory(parent=root, title="选择待刮削目录")
        else:
            choose = filedialog.askopenfilenames if multiple else filedialog.askopenfilename
            selected = choose(
                parent=root, title="选择待刮削视频文件（可按 Ctrl/Shift 多选）" if multiple else "选择待刮削视频文件",
                filetypes=[("视频文件", "*.3gp *.avi *.f4v *.flv *.iso *.m2ts *.m4v *.mkv *.mov *.mp4 *.mpeg *.rm *.rmvb *.ts *.vob *.webm *.wmv *.strm *.mpg"), ("所有文件", "*.*")],
            )
        return list(selected or []) if multiple and kind == "file" else ([selected] if selected else [])
    except Exception as exc:  # noqa: BLE001
        raise HTTPException(status_code=500, detail=f"无法打开系统选择窗口: {exc}") from exc
    finally:
        try:
            if root is not None:
                root.destroy()
        finally:
            _native_path_lock.release()


@app.post("/api/path/select")
def select_path(body: PathSelectBody, _: dict = Depends(current_user)) -> dict:
    paths = _select_native_paths(body.kind)
    return {"path": paths[0] if paths else None}


@app.post("/api/path/select-multi")
def select_multi_paths(body: PathSelectBody, _: dict = Depends(current_user)) -> dict:
    return {"paths": _select_native_paths(body.kind, multiple=True)}


@app.get("/api/path/options")
def path_options(_: dict = Depends(current_user)) -> list[dict]:
    """Compatibility endpoint kept for older Web clients.

    It intentionally exposes only the first level. New clients use
    ``/api/path/browse`` to navigate one directory at a time.
    """
    if not IS_DOCKER:
        return []
    root = CONTAINER_BROWSE_ROOT
    if not root.exists():
        return []
    options = [{"path": "/", "kind": "directory"}]
    try:
        for item in sorted(root.iterdir(), key=lambda item: (not item.is_dir(), item.name.casefold())):
            if item.is_dir() or (item.is_file() and item.suffix.lower() in VIDEO_EXTENSIONS):
                options.append({"path": item.as_posix(), "kind": "directory" if item.is_dir() else "file"})
    except OSError:
        return options
    return options


def _container_browse_path(path: str | None) -> Path:
    """Resolve an absolute or root-relative path inside the container."""
    root = CONTAINER_BROWSE_ROOT.resolve()
    requested = str(path or root).strip()
    requested_path = Path(requested)
    candidate = requested_path if requested_path.is_absolute() else root / requested_path
    resolved = candidate.resolve()
    try:
        resolved.relative_to(root)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail="路径必须位于容器文件系统内") from exc
    return resolved


@app.get("/api/path/browse")
def browse_path(path: str = Query(default="/", max_length=2048), _: dict = Depends(current_user)) -> dict:
    if not IS_DOCKER:
        raise HTTPException(status_code=400, detail="当前部署方式不需要浏览容器路径")
    try:
        return browse_directory(CONTAINER_BROWSE_ROOT, path, VIDEO_EXTENSIONS)
    except PathBrowseError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc


@app.get("/health")
def health() -> dict:
    return {"status": "ok", "version": __version__}


@app.get("/api/public-info")
def public_info() -> dict:
    return {"name": "JavSP WEB", "version": _display_version()}


@app.get("/login")
def login_page() -> HTMLResponse:
    document = (WEB_DIR / 'login.html').read_text(encoding='utf-8').replace('__ASSET_VERSION__', ASSET_VERSION)
    return HTMLResponse(document, headers={'Cache-Control': 'no-cache'})


_CLASSIC_REDIRECT = r"""<!doctype html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1">
<title>JavSP WEB</title><link rel="icon" href="/favicon.ico"></head>
<body><p>正在打开新版 JavSP WEB…</p><noscript><a href="/">打开新版</a></noscript>
<script>
(function () {
  const fixed = {
    overview: '/library', library: '/library', scrape: '/scrape', organize: '/scrape',
    dashboard: '/scrape?tab=tasks', tasks: '/scrape?tab=tasks', discover: '/discover',
    rankings: '/discover?tab=rankings', subscriptions: '/discover?tab=subscriptions',
    'image-search': '/image-search', downloads: '/downloads', 'ai-scrape': '/ai-scrape',
    settings: '/settings', maintenance: '/settings?tab=maintenance', 'fnos-bridge': '/fnos-bridge',
    presets: '/presets', crawlers: '/crawlers', 'crawler-config': '/crawlers',
    automation: '/scrape?tab=automation', 'auto-scrape': '/scrape?tab=automation'
  };
  const raw = location.hash.replace(/^#/, '');
  const split = raw.indexOf('?');
  const path = (split < 0 ? raw : raw.slice(0, split)).replace(/^\/+|\/+$/g, '');
  const query = split < 0 ? '' : raw.slice(split + 1);
  let target = fixed[path] || (path.startsWith('film/') ? '/film/' + path.slice(5)
    : path.startsWith('task/') ? '/task/' + path.slice(6) : '/library');
  if (query) target += (target.includes('?') ? '&' : '?') + query;
  location.replace('/#' + target);
})();
</script></body></html>
"""


@app.get("/")
def index_page() -> FileResponse:
    """The React workbench is the default application."""
    return FileResponse(WEB_DIR / "next.html", headers={"Cache-Control": "no-store"})


@app.get("/index.html")
def legacy_index() -> RedirectResponse:
    return RedirectResponse("/", status_code=307, headers={"Cache-Control": "no-store"})


@app.get("/classic")
def classic_page() -> HTMLResponse:
    """Redirect retired classic bookmarks, including their fragment, to the matching React page."""
    return HTMLResponse(_CLASSIC_REDIRECT, headers={"Cache-Control": "no-store"})


@app.get("/next")
def next_page() -> FileResponse:
    return FileResponse(WEB_DIR / "next.html", headers={"Cache-Control": "no-store"})


@app.get("/favicon.ico")
def favicon() -> FileResponse:
    return FileResponse(WEB_DIR / "assets" / "javsp-logo.ico", headers={"Cache-Control": "no-cache"})


@app.post("/api/auth/login")
def login(body: LoginBody, response: Response, request: Request) -> dict:
    client_ip, secure = login_context(request)
    with login_limiter.attempt(client_ip, body.username) as attempt:
        user = find_user(body.username)
        if not user or not verify_password(body.password, user["password"]):
            raise HTTPException(status_code=status.HTTP_401_UNAUTHORIZED, detail="用户名或密码错误")
        attempt.success = True
    response.set_cookie(session_cookie_name(secure), create_session(user), httponly=True, secure=secure, samesite="lax", max_age=43200)
    return {"username": user["username"], "role": user.get("role", "operator")}


@app.post("/api/auth/logout")
def logout(response: Response, request: Request) -> dict:
    for name in SESSION_COOKIES:
        remove_session(request.cookies.get(name))
    # Deleting the Secure name over HTTP is ignored by browsers, so an HTTP logout
    # cannot disturb the HTTPS session; the HTTP cookie is cleared either way.
    response.delete_cookie(SESSION_COOKIE, httponly=True, secure=True, samesite="lax")
    response.delete_cookie(HTTP_SESSION_COOKIE, httponly=True, secure=False, samesite="lax")
    return {"ok": True}


@app.get("/api/auth/me")
def me(user: dict = Depends(current_user)) -> dict:
    return user


@app.get("/api/users")
def users(_: dict = Depends(require_admin)) -> list[dict]:
    return list_users()


class ProfileBody(BaseModel):
    display_name: str = Field(min_length=1, max_length=32)
    avatar_id: str = Field(default="", max_length=32)


class CommunitySessionBody(ProfileBody):
    comment_token: str = Field(pattern=r"^[A-Za-z0-9_-]{40,100}$")
    comment_username: str = Field(min_length=1, max_length=24)


@app.put("/api/profile/community")
def save_community_session(body: CommunitySessionBody, response: Response, user: dict = Depends(current_user)) -> dict:
    """Cache this account's Worker session; public authorship is verified by the Worker."""
    from .storage import user_profile
    if not re.fullmatch(re.escape(body.comment_username) + r"#[A-Z0-9]{4}", body.display_name):
        raise HTTPException(status_code=422, detail="评论身份无效")
    if body.avatar_id and body.avatar_id not in avatar_directory():
        raise HTTPException(status_code=422, detail="请从头像库选择头像")
    response.headers["Cache-Control"] = "no-store"
    return user_profile(user["username"], community=body.model_dump())


@app.delete("/api/profile/community")
def clear_community_session(response: Response, user: dict = Depends(current_user)) -> dict:
    """Drop this account's cached comment session after signing out of the comment service."""
    from .storage import user_profile
    response.headers["Cache-Control"] = "no-store"
    return user_profile(user["username"], clear_community=True)


@app.get("/api/profile")
def get_profile(response: Response, user: dict = Depends(current_user)) -> dict:
    from .storage import user_profile
    response.headers["Cache-Control"] = "no-store"
    return user_profile(user["username"])


@app.put("/api/profile")
def save_profile(body: ProfileBody, response: Response, user: dict = Depends(current_user)) -> dict:
    from .storage import user_profile
    name = body.display_name.strip()
    if not name or any(ord(c) < 32 for c in name):
        raise HTTPException(status_code=422, detail="请填写有效的用户名")
    if body.avatar_id and body.avatar_id not in avatar_directory():
        raise HTTPException(status_code=422, detail="请从头像库选择头像")
    response.headers["Cache-Control"] = "no-store"
    return user_profile(user["username"], {"display_name": name, "avatar_id": body.avatar_id})


@app.get('/api/avatars/{avatar_id}')
def avatar_image(avatar_id: str) -> Response:
    url = avatar_url(avatar_id)
    if not url:
        raise HTTPException(404, '头像不存在')
    return Response(status_code=302, headers={'Location': url, 'Cache-Control': 'public, max-age=86400'})


def _validate_password_change(body: UserBody, required: bool = False) -> None:
    if required and not body.password:
        raise HTTPException(status_code=400, detail="新用户必须设置密码")
    if body.password and body.password != body.password_confirm:
        raise HTTPException(status_code=400, detail="两次输入的新密码不一致")


@app.post("/api/users")
def create_user(body: UserBody, _: dict = Depends(require_admin)) -> dict:
    if find_user(body.username):
        raise HTTPException(status_code=409, detail="用户名已存在")
    _validate_password_change(body, required=True)
    upsert_user(body.username, body.password, body.role)
    return {"ok": True}


@app.put("/api/users/{username}")
def update_user(username: str, body: UserBody, _: dict = Depends(require_admin)) -> dict:
    if not find_user(username):
        raise HTTPException(status_code=404, detail="用户不存在")
    _validate_password_change(body)
    if body.username != username and find_user(body.username):
        raise HTTPException(status_code=409, detail="用户名已存在")
    upsert_user(body.username, body.password, body.role, old_username=username)
    return {"ok": True}


@app.delete("/api/users/{username}")
def remove_user(username: str, user: dict = Depends(require_admin)) -> dict:
    if username == user["username"]:
        raise HTTPException(status_code=400, detail="不能删除当前登录账号")
    if not delete_user(username):
        raise HTTPException(status_code=400, detail="至少保留一个用户")
    return {"ok": True}


@app.get("/api/presets")
def presets(user: dict = Depends(current_user)) -> list[dict]:
    if user.get("role") == "admin":
        return [_public_preset(item) for item in list_presets()]
    return [_operator_preset(_public_preset(item)) for item in list_presets()]


@app.post("/api/presets/convert")
def convert_preset(body: PresetConvertBody, user: dict = Depends(current_user)) -> dict:
    result = _convert_preset(body)
    if user.get("role") == "admin":
        return result
    if "form" in result:
        return {**result, "form": _redact_config(result["form"])}
    return {**result, "content": _redacted_yaml(result.get("content") or "")}


def _convert_preset(body: PresetConvertBody) -> dict:
    base = _base_config()
    if body.mode == "yaml":
        if not body.content:
            raise HTTPException(status_code=400, detail="YAML 内容不能为空")
        try:
            parsed = yaml.safe_load(body.content) or {}
        except yaml.YAMLError as exc:
            raise HTTPException(status_code=400, detail=yaml_error_message(exc)) from exc
        if not isinstance(parsed, dict):
            raise HTTPException(status_code=400, detail="配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
        overrides = parsed
    else:
        overrides = _normalize_form(body.form, base)
    overrides = migrate_translation_engines(overrides if isinstance(overrides, dict) else {})
    config, warnings = effective_crawler_selection(_deep_merge(base, overrides))
    try:
        validate_config_data(config)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    if body.mode == "yaml":
        return {"form": config, "crawler_warnings": warnings}
    return {"content": yaml.safe_dump(config, allow_unicode=True, sort_keys=False), "crawler_warnings": warnings}


def _prepare_preset(body: PresetBody) -> dict:
    base = _base_config()
    if body.mode == "yaml":
        if not body.content:
            raise HTTPException(status_code=400, detail="YAML 预设不能为空")
        try:
            parsed = yaml.safe_load(body.content)
        except yaml.YAMLError as exc:
            raise HTTPException(status_code=400, detail=yaml_error_message(exc)) from exc
        if not isinstance(parsed, dict):
            raise HTTPException(status_code=400, detail="配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
    else:
        parsed = _normalize_form(body.form, base)
    parsed = migrate_translation_engines(parsed if isinstance(parsed, dict) else {})
    filtered, _ = effective_crawler_selection(parsed)
    effective, warnings = effective_crawler_selection(_deep_merge(base, parsed))
    try:
        validate_config_data(effective)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    content = body.content or ""
    if body.mode == "yaml" and filtered is not parsed:
        content = yaml.safe_dump(filtered, allow_unicode=True, sort_keys=False)
    return {"form": filtered if body.mode == "form" else {}, "content": content, "crawler_warnings": warnings}


def _drop_empty_strings(value):
    if isinstance(value, dict):
        return {
            key: cleaned
            for key, item in value.items()
            if (cleaned := _drop_empty_strings(item)) is not None
        }
    if isinstance(value, list):
        return [_drop_empty_strings(item) for item in value]
    if isinstance(value, str) and not value.strip():
        return None
    return value


def _coerce_like(value, template):
    if isinstance(value, dict):
        template = template if isinstance(template, dict) else {}
        return {key: _coerce_like(item, template.get(key)) for key, item in value.items()}
    if isinstance(value, str):
        if isinstance(template, str):
            return value
        try:
            parsed = yaml.safe_load(value)
        except yaml.YAMLError:
            parsed = value
        if parsed is None and value.strip() not in {"", "null", "~"}:
            return value
        return parsed
    return value


def _base_config() -> dict:
    return load_base_config()



def _built_in_crawler_paths() -> dict[str, Path]:
    return built_in_paths(VENDOR_DIR / 'javsp' / 'web')


def _crawler_decisions_context() -> tuple[dict, dict, set, dict]:
    built_ins = _built_in_crawler_paths()
    custom = custom_paths(CUSTOM_CRAWLERS_DIR)
    disabled = get_disabled_built_in_crawlers()
    ensure_same_name_decisions(built_ins, custom, disabled)
    return built_ins, custom, disabled, get_same_name_choices()


def _crawler_catalog() -> list[dict]:
    built_ins, custom, disabled, decisions = _crawler_decisions_context()
    sources: list[dict] = []
    for name in sorted((set(built_ins) - disabled) | set(custom)):
        status = source_status(name, built_ins, custom, disabled,
                               decision=decisions.get(name))
        sources.append({
            "name": name,
            "kind": "custom" if status["choice"] == "custom" else "built_in",
            **{key: status[key] for key in (
                "conflict", "choice", "explicit", "origin", "available", "reason",
                "warning", "built_in", "custom")},
        })
    return sources


def _available_crawler_names() -> set[str]:
    return {item["name"] for item in _crawler_catalog()}


def _copy_crawler_sources() -> list[dict]:
    built_ins, custom, disabled, decisions = _crawler_decisions_context()
    return list_copy_sources(built_ins, custom, disabled, decisions=decisions)


def _crawler_source(name: str) -> dict | None:
    if name in RETIRED_CRAWLERS or not re.fullmatch(r"[a-z][a-z0-9_]*", name):
        return None
    built_ins, custom, disabled, decisions = _crawler_decisions_context()
    if name not in built_ins and name not in custom:
        return None
    status = source_status(name, built_ins, custom, disabled,
                           decision=decisions.get(name))
    if not status["available"]:
        return {
            "name": name, "kind": "custom" if status["choice"] == "custom" else "built_in",
            "source": "", "effective": status["choice"], "versions": {},
            "available": False, "reason": status["reason"], "warning": status["warning"],
        }
    path = Path(built_ins[name]) if status["choice"] == "built_in" else Path(custom[name])
    versions = {}
    for kind, source_path in (("built_in", built_ins.get(name)), ("custom", custom.get(name))):
        if source_path is None:
            continue
        try:
            versions[kind] = {"source": Path(source_path).read_text(encoding="utf-8"),
                              "short_sha256": file_sha256(Path(source_path))[:12]}
        except OSError:
            continue
    return {
        "name": name,
        "kind": "custom" if status["choice"] == "custom" else "built_in",
        "source": Path(path).read_text(encoding="utf-8"),
        "effective": status["choice"],
        "explicit": status["explicit"],
        "versions": versions,
        "available": True,
        "reason": "",
        "warning": status["warning"],
    }


def _normalize_form(form: dict, base: dict | None = None) -> dict:
    base = base or _base_config()
    normalized = {}
    for section, value in form.items():
        if not isinstance(value, (str, dict)):
            raise HTTPException(status_code=400, detail=f"分类 {section} 必须是 YAML 文本或对象")
        if isinstance(value, str):
            try:
                value = yaml.safe_load(value) or {}
            except yaml.YAMLError as exc:
                raise HTTPException(status_code=400, detail=yaml_error_message(exc, section)) from exc
        if not isinstance(value, dict):
            raise HTTPException(status_code=400, detail=f"分类 {section} 应按“配置项: 内容”填写，不能是列表或一段普通文字")
        value = _drop_empty_strings(value) or {}
        normalized[section] = _coerce_like(value, base.get(section, {}))
    media_types = normalized.get("scanner", {}).get("media_types")
    selection = normalized.get("crawler", {}).get("selection")
    if isinstance(media_types, list) and isinstance(selection, dict):
        category_ids = {
            str(item.get("id") or "").strip().lower()
            for item in media_types
            if isinstance(item, dict) and str(item.get("id") or "").strip()
        }
        normalized["crawler"]["selection"] = {
            category_id: crawlers
            for category_id, crawlers in selection.items()
            if str(category_id).strip().lower() in category_ids
        }
    return normalized


def _public_preset(preset: dict) -> dict:
    result = dict(preset)
    try:
        result["task_concurrency"] = max(1, min(32, int(result.get("task_concurrency", 1))))
    except (TypeError, ValueError):
        result["task_concurrency"] = 1
    base = _base_config()
    parsed = {}
    if result.get("mode") == "form":
        parsed = migrate_translation_engines(result.get("form") or {})
        result["form"], _ = effective_crawler_selection(parsed)
        result["form_text"] = {
            section: yaml.safe_dump(value or {}, allow_unicode=True, sort_keys=False)
            for section, value in result["form"].items()
        }
    elif result.get("content"):
        try:
            parsed = yaml.safe_load(result["content"]) or {}
        except yaml.YAMLError:
            parsed = {}
        if isinstance(parsed, dict):
            parsed = migrate_translation_engines(parsed)
            filtered, _ = effective_crawler_selection(parsed)
            if filtered is not parsed:
                result["content"] = yaml.safe_dump(filtered, allow_unicode=True, sort_keys=False)
            result["form_text"] = {
                section: yaml.safe_dump(value or {}, allow_unicode=True, sort_keys=False)
                for section, value in filtered.items()
                if isinstance(value, dict)
            }
        else:
            parsed = {}
    result["form_values"], result["crawler_warnings"] = effective_crawler_selection(_deep_merge(base, parsed))
    copywriting = result["form_values"].get('copywriting') if isinstance(result["form_values"], dict) else None
    copy_value = copywriting.get('copy_crawlers') if isinstance(copywriting, dict) else None
    built_ins, custom, disabled, decisions = _crawler_decisions_context()
    description = describe_copy_sources(copy_value, built_ins, custom, disabled, decisions=decisions)
    result["copy_crawler_details"] = description["details"]
    result["copy_crawler_all_unavailable"] = description["all_unavailable"]
    result["crawler_warnings"] = list(dict.fromkeys([
        *(result.get("crawler_warnings") or []), *description["warnings"]]))
    return result


# Operators may run tasks with a preset but never read the credentials inside it.
_SENSITIVE_CONFIG_KEY = re.compile(
    r"pass(?:word|wd)?|secret|token|api[_-]?key|access[_-]?key|app[_-]?(?:id|key|secret)|"
    r"cookies?|authori[sz]ation|credential|private[_-]?key|session|signature|uuid",
    re.IGNORECASE,
)
_REDACTED = "********"


def _redact_url(value: str) -> str:
    try:
        parts = urlsplit(value)
    except ValueError:
        return value
    if not parts.scheme or not parts.netloc:
        return value
    netloc = parts.netloc
    if "@" in netloc:
        netloc = _REDACTED + "@" + netloc.rsplit("@", 1)[1]
    query = parts.query
    if query:
        query = "&".join(
            (pair.split("=", 1)[0] + "=" + _REDACTED) if "=" in pair and _SENSITIVE_CONFIG_KEY.search(pair.split("=", 1)[0]) else pair
            for pair in query.split("&")
        )
    return urlunsplit((parts.scheme, netloc, parts.path, query, parts.fragment))


def _redact_config(value, key: str = "", inherited: bool = False):
    sensitive = inherited or bool(key and _SENSITIVE_CONFIG_KEY.search(key))
    if isinstance(value, dict):
        return {k: _redact_config(v, str(k), sensitive) for k, v in value.items()}
    if isinstance(value, list):
        return [_redact_config(item, key, sensitive) for item in value]
    if sensitive and value is not None and value != "" and not isinstance(value, bool):
        return _REDACTED
    if isinstance(value, str):
        return _redact_url(value)
    return value


def _redacted_yaml(content: str) -> str:
    try:
        parsed = yaml.safe_load(content) if content else {}
    except yaml.YAMLError:
        return ""
    if not isinstance(parsed, dict):
        return ""
    return yaml.safe_dump(_redact_config(parsed), allow_unicode=True, sort_keys=False) if parsed else ""


def _operator_preset(preset: dict) -> dict:
    """Allow-list the preset fields an operator needs; secrets are masked."""
    result = {key: preset[key] for key in ("id", "name", "mode", "task_concurrency", "created_at", "updated_at") if key in preset}
    form = _redact_config(preset.get("form") or {})
    result["form"] = form
    result["form_values"] = _redact_config(preset.get("form_values") or {})
    result["content"] = _redacted_yaml(preset.get("content") or "")
    source = form if preset.get("mode") == "form" else (yaml.safe_load(result["content"]) if result["content"] else {})
    result["form_text"] = {
        section: yaml.safe_dump(value or {}, allow_unicode=True, sort_keys=False)
        for section, value in (source or {}).items()
        if isinstance(value, dict)
    }
    result["redacted"] = True
    result["crawler_warnings"] = preset.get("crawler_warnings", [])
    result["copy_crawler_details"] = preset.get("copy_crawler_details", [])
    result["copy_crawler_all_unavailable"] = bool(preset.get("copy_crawler_all_unavailable"))
    return result


_JAPAN_RESTRICTED_CRAWLERS = {
    "mgstage": ("MGStage", "mgstage.com"),
    "prestige": ("Prestige", "prestige-av.com"),
    "fc2": ("FC2", "adult.contents.fc2.com"),
    "fanza": ("FANZA", "dmm.co.jp"),
}
_GEO_IP_ENDPOINTS = ("https://ipwho.is/", "https://ipapi.co/json/")


def _proxy_test_timeout(value: str | None) -> int:
    """Keep the interactive test quick even if the preset has a long timeout."""
    match = re.fullmatch(r"PT(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?", str(value or "").strip(), re.IGNORECASE)
    if not match:
        return 6
    seconds = int(match.group(1) or 0) * 60 + float(match.group(2) or 0)
    return max(2, min(10, int(seconds or 6)))


def _selected_crawlers(value: dict | str | None) -> set[str]:
    if isinstance(value, str):
        try:
            value = yaml.safe_load(value) or {}
        except yaml.YAMLError:
            return set()
    if not isinstance(value, dict):
        return set()
    if isinstance(value.get("selection"), (dict, str)):
        return _selected_crawlers(value["selection"])
    selected: set[str] = set()
    for crawlers in value.values():
        if isinstance(crawlers, list):
            selected.update(str(crawler).strip().lower() for crawler in crawlers)
    return selected


def _proxy_connectivity_test(body: ProxyConnectivityTestBody) -> dict:
    raw_proxy = str(body.proxy_server or "").strip()
    if raw_proxy.lower() in {"", "null", "~"}:
        raw_proxy = ""
    if raw_proxy:
        parsed = urlsplit(raw_proxy)
        if parsed.scheme.lower() not in {"http", "https", "socks5", "socks5h"} or not parsed.hostname:
            raise HTTPException(status_code=400, detail="代理服务器地址必须是 http、https、socks5 或 socks5h 地址")

    session = requests.Session()
    session.trust_env = False
    if raw_proxy:
        session.proxies.update({"http": raw_proxy, "https": raw_proxy})
    result: dict[str, object] = {
        "route": "配置代理" if raw_proxy else "直连",
        "proxy_configured": bool(raw_proxy),
        "reachable": False,
        "ip": "",
        "country": "",
    }
    for endpoint in _GEO_IP_ENDPOINTS:
        try:
            response = session.get(endpoint, timeout=_proxy_test_timeout(body.timeout), headers={"Accept": "application/json"})
            response.raise_for_status()
            data = response.json()
            country = str(data.get("country_code") or data.get("country") or "").upper()
            if country:
                result.update({"reachable": True, "ip": str(data.get("ip") or "").strip(), "country": country})
                break
        except (requests.RequestException, ValueError, TypeError):
            continue

    selected_crawlers = _selected_crawlers(body.crawler_selection)
    if not selected_crawlers:
        preset = get_preset(body.preset_id)
        if preset:
            preset_values = _public_preset(preset).get("form_values") or {}
            selected_crawlers = _selected_crawlers((preset_values.get("crawler") or {}).get("selection"))
    restricted = [details for crawler, details in _JAPAN_RESTRICTED_CRAWLERS.items() if crawler in selected_crawlers]
    site_names = [name for name, _ in restricted]
    domains = [domain for _, domain in restricted]
    hint = ""
    if domains:
        rules = "\n".join(f"  - DOMAIN-SUFFIX,{domain},JP" for domain in sorted(set(domains)))
        hint = "Clash/Mihomo 覆写提示（先确保存在名为 JP 的日本策略组）：\nrules:\n" + rules
    result.update({
        "restricted_sites": site_names,
        "japan_required": bool(restricted),
        "japan_compatible": bool(result["reachable"] and result["country"] == "JP") if restricted else None,
        "clash_mihomo_hint": hint,
    })
    if site_names:
        site_text = "、".join(site_names)
        route_text = "直连" if not raw_proxy else "配置代理"
        if result["reachable"] and result["country"] == "JP":
            preflight = f"网络预检：正在检查 {site_text} 所需的出口地区\n网络预检通过：{site_text} 的{route_text}出口地区满足已知限制。"
        elif not result["reachable"]:
            preflight = (
                f"网络预检：正在检查 {site_text} 所需的出口地区\n"
                f"网络预检：无法查询{route_text}出口地区；将继续执行刮削。\n"
                f"网络预检警告：已启用的 {site_text} 存在日本地区访问限制，但无法查询{route_text}出口地区。"
                "这些爬虫可能返回 403、登录页或地区限制页面；刮削会继续，其他爬虫不受影响。"
            )
        else:
            preflight = (
                f"网络预检：正在检查 {site_text} 所需的出口地区\n"
                f"网络预检警告：已启用的 {site_text} 存在日本地区访问限制，但当前{route_text}出口地区为 {result['country']}。"
                "这些爬虫可能返回 403、登录页或地区限制页面；刮削会继续，其他爬虫不受影响。"
            )
    else:
        preflight = "网络预检：当前爬虫选择中没有需要日本出口地区的爬虫。"
    result["preflight_message"] = preflight
    return result


@app.post("/api/presets/network/proxy-test")
def test_preset_proxy_connectivity(body: ProxyConnectivityTestBody, _: dict = Depends(require_admin)) -> dict:
    return _proxy_connectivity_test(body)


@app.post("/api/presets")
def create_preset(body: PresetBody, _: dict = Depends(require_admin)) -> dict:
    prepared = _prepare_preset(body)
    form = prepared["form"]
    preset = {
        "id": uuid.uuid4().hex[:10],
        "name": body.name,
        "mode": body.mode,
        "content": prepared["content"],
        "form": form,
        "task_concurrency": body.task_concurrency,
        "created_at": now_iso(),
        "updated_at": now_iso(),
    }
    save_preset(preset)
    return {**_public_preset(preset), "crawler_warnings": prepared["crawler_warnings"]}


@app.put("/api/presets/{preset_id}")
def update_preset(preset_id: str, body: PresetBody, _: dict = Depends(require_admin)) -> dict:
    current = get_preset(preset_id)
    if not current:
        raise HTTPException(status_code=404, detail="预设不存在")
    prepared = _prepare_preset(body)
    form = prepared["form"]
    current.update({"name": body.name, "mode": body.mode, "content": prepared["content"], "form": form, "task_concurrency": body.task_concurrency, "updated_at": now_iso()})
    save_preset(current)
    return {**_public_preset(current), "crawler_warnings": prepared["crawler_warnings"]}


@app.delete("/api/presets/{preset_id}")
def remove_preset(preset_id: str, _: dict = Depends(require_admin)) -> dict:
    if not delete_preset(preset_id):
        raise HTTPException(status_code=400, detail="默认预设不能删除，或预设不存在")
    return {"ok": True}


# Kept as a compatibility API for integrations. The web UI uses presets instead.
@app.get("/api/config")
def get_config(_: dict = Depends(require_admin)) -> dict:
    content = read_config()
    try:
        parsed = yaml.safe_load(content) or {}
    except yaml.YAMLError as exc:
        parsed = {"_error": yaml_error_message(exc)}
    if isinstance(parsed, dict):
        effective, warnings = effective_crawler_selection(parsed)
        if effective is not parsed:
            content = yaml.safe_dump(effective, allow_unicode=True, sort_keys=False)
        return {"content": content, "parsed": effective, "crawler_warnings": warnings}
    return {"content": content, "parsed": parsed}


@app.get("/api/cookiecloud")
def get_cookiecloud(_: dict = Depends(require_admin)) -> dict:
    return {**get_cookiecloud_settings(), 'sync': sync_status()}


@app.put("/api/cookiecloud")
def update_cookiecloud(body: CookieCloudBody, _: dict = Depends(require_admin)) -> dict:
    if body.enabled and (not body.server_url.strip() or not body.uuid.strip()):
        raise HTTPException(status_code=400, detail="启用 CookieCloud 前请填写服务地址和 UUID")
    if body.enabled and body.clear_password:
        raise HTTPException(status_code=400, detail="启用 CookieCloud 时不能清除密码")
    if body.enabled and not (body.password or get_cookiecloud_settings(include_password=True).get("password")):
        raise HTTPException(status_code=400, detail="启用 CookieCloud 前请填写密码")
    saved = save_cookiecloud_settings(body.model_dump(exclude_none=True))
    return {**saved, 'sync': sync_status()}


@app.post("/api/cookiecloud/test")
def test_cookiecloud(body: CookieCloudBody, _: dict = Depends(require_admin)) -> dict:
    configured = get_cookiecloud_settings(include_password=True)
    settings = {**configured, **body.model_dump(exclude_none=True)}
    if not body.password:
        settings["password"] = configured.get("password", "")
    try:
        cookies = fetch_cookiecloud(settings)
    except CookieCloudError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"ok": True, **cookiecloud_summary(cookies)}


@app.post("/api/cookiecloud/sync")
def sync_cookiecloud(_: dict = Depends(require_admin)) -> dict:
    if not get_cookiecloud_settings()['enabled']:
        raise HTTPException(400, '请先保存并启用 CookieCloud')
    try:
        get_synced_cookies(force=True)
    except CookieCloudError as exc:
        raise HTTPException(400, str(exc)) from exc
    return {'ok': True, 'sync': sync_status()}


@app.get("/api/crawler-config")
@app.get("/api/crawlers", include_in_schema=False)
def get_crawler_config(_: dict = Depends(current_user)) -> dict:
    return {
        "crawlers": _crawler_catalog(),
        "disabled_built_ins": sorted(get_disabled_built_in_crawlers() - RETIRED_CRAWLERS.keys()),
        "retired_crawlers": list(RETIRED_CRAWLERS),
    }


@app.get("/api/crawler-config/names")
def get_crawler_config_names(_: dict = Depends(current_user)) -> dict:
    return {
        "crawlers": _crawler_catalog(),
        "disabled_built_ins": sorted(get_disabled_built_in_crawlers() - RETIRED_CRAWLERS.keys()),
        "retired_crawlers": list(RETIRED_CRAWLERS),
    }


@app.get("/api/copy-crawlers")
def get_copy_crawlers(_: dict = Depends(current_user)) -> dict:
    return {"sources": _copy_crawler_sources(), "defaults": list(DEFAULT_COPY_CRAWLERS)}


@app.get("/api/crawler-config/{name}")
def get_crawler_source(name: str, _: dict = Depends(require_admin)) -> dict:
    crawler = _crawler_source(name)
    if not crawler:
        raise HTTPException(status_code=404, detail="爬虫不存在或已移除")
    return crawler


@app.put("/api/crawler-config/{name}/version")
def switch_crawler_version(name: str, body: SourceVersionBody, _: dict = Depends(require_admin)) -> dict:
    if name in RETIRED_CRAWLERS or not re.fullmatch(r"[a-z][a-z0-9_]*", name):
        raise HTTPException(status_code=400, detail="爬虫名称无效")
    built_ins = _built_in_crawler_paths()
    custom = custom_paths(CUSTOM_CRAWLERS_DIR)
    if name not in built_ins and name not in custom:
        raise HTTPException(status_code=404, detail="爬虫不存在")
    choice = body.choice.strip()
    if choice == "auto":
        save_same_name_choice(name, None)
    elif choice in {"built_in", "custom"}:
        path = built_ins.get(name) if choice == "built_in" else custom.get(name)
        if path is None or not Path(path).is_file():
            raise HTTPException(status_code=409, detail="所选版本的文件不存在")
        if choice == "built_in" and name in get_disabled_built_in_crawlers():
            raise HTTPException(status_code=409, detail="所选内置版本已停用，请先恢复内置爬虫")
        save_same_name_choice(name, {
            "choice": choice, "explicit": True, "origin": "explicit",
            "built_in_sha256": file_sha256(built_ins.get(name)),
            "custom_sha256": file_sha256(custom.get(name)),
            "effective_sha256": file_sha256(path),
            "warning": "",
        })
    else:
        raise HTTPException(status_code=400, detail="请选择内置、自定义或自动解析")
    try:
        from . import source_health

        source_health.reset_source(name)
    except Exception:  # noqa: BLE001 - switching must not depend on health state
        logging.exception("切换爬虫版本后重置熔断失败")
    state = _crawler_source(name) or {"name": name}
    return {"ok": True, **state}


@app.put("/api/crawler-config/custom")
def save_custom_crawler(body: CustomCrawlerBody, _: dict = Depends(require_admin)) -> dict:
    if "def parse_data" not in body.source:
        raise HTTPException(status_code=400, detail="爬虫代码必须定义 parse_data(movie) 函数")
    try:
        compile(body.source, f"{body.name}.py", "exec")
    except SyntaxError as exc:
        raise HTTPException(status_code=400, detail=f"Python 语法错误: {exc.msg}（第 {exc.lineno} 行）") from exc
    CUSTOM_CRAWLERS_DIR.mkdir(parents=True, exist_ok=True)
    path = (CUSTOM_CRAWLERS_DIR / f"{body.name}.py").resolve()
    if path.parent != CUSTOM_CRAWLERS_DIR.resolve():
        raise HTTPException(status_code=400, detail="爬虫名称无效")
    original_name = body.original_name or ""
    if body.name in RETIRED_CRAWLERS:
        raise HTTPException(status_code=409, detail="该名称已退役，请使用其他名称")
    if body.name in _built_in_crawler_paths() and original_name != body.name:
        raise HTTPException(status_code=409, detail="爬虫名称已被内置爬虫使用，请使用其他名称")
    if path.exists() and original_name != body.name:
        raise HTTPException(status_code=409, detail="爬虫名称已存在，请使用其他名称")
    old_path = None
    if original_name and original_name != body.name:
        old_path = (CUSTOM_CRAWLERS_DIR / f"{original_name}.py").resolve()
        if old_path.parent != CUSTOM_CRAWLERS_DIR.resolve() or not old_path.is_file():
            raise HTTPException(status_code=404, detail="原自定义爬虫不存在，无法重命名")
    path.write_text(body.source, encoding="utf-8")
    if old_path:
        old_path.unlink()
    if body.name in _built_in_crawler_paths():
        built_path = _built_in_crawler_paths().get(body.name)
        save_same_name_choice(body.name, {
            "choice": "custom", "explicit": True, "origin": "explicit",
            "built_in_sha256": file_sha256(built_path),
            "custom_sha256": file_sha256(path),
            "effective_sha256": file_sha256(path),
            "warning": "",
        })
    return {"ok": True, "name": body.name}


@app.delete("/api/crawler-config/custom/{name}")
def delete_custom_crawler(name: str, _: dict = Depends(require_admin)) -> dict:
    if not re.fullmatch(r"[a-z][a-z0-9_]*", name):
        raise HTTPException(status_code=400, detail="爬虫名称无效")
    path = (CUSTOM_CRAWLERS_DIR / f"{name}.py").resolve()
    if path.parent != CUSTOM_CRAWLERS_DIR.resolve() or not path.is_file():
        raise HTTPException(status_code=404, detail="自定义爬虫不存在")
    path.unlink()
    if name in _built_in_crawler_paths():
        save_same_name_choice(name, None)
    return {"ok": True}


@app.delete("/api/crawler-config/built-in/{name}")
def disable_built_in_crawler(name: str, _: dict = Depends(require_admin)) -> dict:
    if name not in _built_in_crawler_paths():
        raise HTTPException(status_code=404, detail="内置爬虫不存在")
    disabled = get_disabled_built_in_crawlers()
    disabled.add(name)
    save_disabled_built_in_crawlers(disabled)
    return {"ok": True, "name": name}


@app.post("/api/crawler-config/built-in/{name}/restore")
def restore_built_in_crawler(name: str, _: dict = Depends(require_admin)) -> dict:
    if name not in _built_in_crawler_paths():
        raise HTTPException(status_code=404, detail="内置爬虫不存在")
    disabled = get_disabled_built_in_crawlers()
    disabled.discard(name)
    save_disabled_built_in_crawlers(disabled)
    return {"ok": True, "name": name}


@app.post("/api/crawler-config/test")
def test_crawler(body: CrawlerTestBody, _: dict = Depends(require_admin)) -> dict:
    """Run one crawler against an explicit ID and return every MovieInfo field."""
    crawler_names = _available_crawler_names()
    if body.name not in crawler_names:
        raise HTTPException(status_code=404, detail="爬虫不存在")
    value = body.input_value.strip()
    if not value:
        raise HTTPException(status_code=400, detail="请输入要测试的番号")
    preset = get_preset(body.preset_id)
    if not preset:
        raise HTTPException(status_code=404, detail='测试预设不存在')
    test_config = _public_preset(preset)['form_values']
    config_path = None
    cookiecloud_path = None
    cookiecloud_warning = ""
    task_id = body.task_id or 'crawler-test-' + uuid.uuid4().hex[:12]
    from .storage import delete_task_record, get_task_record, upsert_task

    if get_task_record(task_id, logs=False):
        raise HTTPException(status_code=409, detail="测试任务编号已被占用")
    browser_scope = task_id
    manual_network = test_config.get('network') or {}
    manual_enabled = manual_network.get('manual_browser_enabled') is True
    solver_enabled = manual_network.get('flaresolverr_enabled') is True
    test_timeout = 90 + (2 * (int(manual_network.get('flaresolverr_timeout', 60)) + 15) if solver_enabled else 0)
    test_timeout += (2 * (int(manual_network.get('manual_browser_timeout', 180)) + 5) if manual_enabled else 0)
    try:
        with tempfile.NamedTemporaryFile("w", encoding="utf-8", suffix=".yml", delete=False) as config_file:
            config_file.write(yaml.safe_dump(test_config, allow_unicode=True, sort_keys=False))
            config_path = config_file.name
        # One session-scoped task record: the inspector can open it by id while
        # this request waits, and its scope is exactly this task.
        upsert_task({
            "id": task_id, "task_type": "crawler_test",
            "name": f"单源测试：{body.name}", "file_name": value,
            "input_directory": "", "size_bytes": 0, "status": "running",
            "created_at": now_iso(), "started_at": now_iso(), "finished_at": None,
            "error": None, "source": "crawler_test",
            "preset_id": body.preset_id, "preset_name": preset.get("name") or body.preset_id,
            "config_path": config_path, "network": manual_network,
            "log_tail": [f"单源测试已开始：{body.name} 测试 {value}"],
            "crawler_test": {"crawler": body.name, "input_value": value, "preset_id": body.preset_id},
        })
        env = os.environ.copy()
        if manual_enabled:
            from .browser_manager import manager as browser_manager
            env.update(browser_manager.register_scope(browser_scope,int(manual_network.get('manual_browser_timeout',180))))
        env["PYTHONPATH"] = str(CUSTOM_CRAWLERS_DIR) + os.pathsep + str(VENDOR_DIR) + os.pathsep + env.get("PYTHONPATH", "")
        env["JAVSP_WEB_CUSTOM_CRAWLERS_DIR"] = str(CUSTOM_CRAWLERS_DIR)
        env["JAVSP_WEB_DATA_DIR"] = str(DATA_DIR.resolve())
        env["JAVSP_WEB_DISABLED_BUILT_INS"] = json.dumps(sorted(get_disabled_built_in_crawlers()))
        from .tasks import _crawler_choice_env

        env["JAVSP_WEB_SOURCE_CHOICES"] = json.dumps(
            _crawler_choice_env(test_config if isinstance(test_config, dict) else {},
                                extra_names=(body.name,)),
            ensure_ascii=False, sort_keys=True)
        settings = get_cookiecloud_settings(include_password=True)
        if settings.get("enabled"):
            try:
                cookies = get_synced_cookies(settings)
                with tempfile.NamedTemporaryFile("w", encoding="utf-8", suffix=".json", delete=False) as cookie_file:
                    json.dump(cookies, cookie_file, ensure_ascii=False)
                    cookiecloud_path = cookie_file.name
                env["JAVSP_COOKIECLOUD_FILE"] = cookiecloud_path
            except CookieCloudError as exc:
                cookiecloud_warning = f"CookieCloud 同步失败，测试将不携带登录 Cookie：{exc}"
        completed = subprocess.run(
            [sys.executable, "-c", _CRAWLER_TEST_SCRIPT, "-c", config_path, body.name, value],
            cwd=str(VENDOR_DIR),
            env=env,
            stdout=subprocess.PIPE,
            stderr=subprocess.STDOUT,
            timeout=test_timeout,
        )
        output = completed.stdout.decode("utf-8", errors="replace")
        result_line = next((line for line in reversed(output.splitlines()) if line.startswith(_CRAWLER_TEST_MARKER)), "")
        if not result_line:
            return {"crawler": body.name, "input_value": value, "task_id": task_id,
                    "data": {}, "error": "爬虫测试未返回结果", "output": output[-40_000:]}
        result = json.loads(result_line[len(_CRAWLER_TEST_MARKER):])
        result["task_id"] = task_id
        result["output"] = output.replace(result_line, "").strip()[-40_000:]
        if cookiecloud_warning:
            result["output"] = (cookiecloud_warning + "\n" + result["output"]).strip()
        return result
    except subprocess.TimeoutExpired:
        return {"crawler": body.name, "input_value": value, "task_id": task_id,
                "data": {}, "error": f"爬虫测试超时（{test_timeout} 秒）", "output": ""}
    except (OSError, ValueError, json.JSONDecodeError) as exc:
        return {"crawler": body.name, "input_value": value, "task_id": task_id,
                "data": {}, "error": str(exc) or exc.__class__.__name__, "output": ""}
    finally:
        if manual_enabled:
            from .browser_manager import manager as browser_manager
            browser_manager.close_scope(browser_scope)
        delete_task_record(task_id)
        if config_path:
            try:
                Path(config_path).unlink(missing_ok=True)
            except OSError:
                pass
        if cookiecloud_path:
            try:
                Path(cookiecloud_path).unlink(missing_ok=True)
            except OSError:
                pass


@app.put("/api/config")
def update_config(body: ConfigBody, _: dict = Depends(require_admin)) -> dict:
    try:
        parsed = yaml.safe_load(body.content)
    except yaml.YAMLError as exc:
        raise HTTPException(status_code=400, detail=yaml_error_message(exc)) from exc
    if not isinstance(parsed, dict):
        raise HTTPException(status_code=400, detail="配置文件最外层应按“配置项: 内容”填写，不能是列表或一段普通文字")
    try:
        validate_config_data(_deep_merge(_base_config(), parsed))
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    write_config(body.content)
    return {"ok": True}


@app.get("/api/tasks")
def tasks(request: Request, limit: int | None = Query(default=None, ge=1, le=500), offset: int = Query(default=0, ge=0),
          view: Literal['all', 'manual', 'overview'] = 'all', query: str = '',
          field: Literal['all', 'path', 'title', 'dvdid', 'actress'] = 'all', status: str = '',
          size_min: float | None = Query(default=None, ge=0), size_max: float | None = Query(default=None, ge=0),
          date_from: str = '', date_to: str = '', sort: Literal['created_at', 'added_at', 'updated_at', 'publish_date'] = 'created_at',
          direction: Literal['asc', 'desc'] = 'desc', group_by: Literal['', 'library', 'actress', 'producer', 'year', 'series'] = '',
          group: str = Query(default='', max_length=500),
          collection: Literal['', 'collection', 'not_collection', 'unjudged'] = '',
          _: dict = Depends(current_user)) -> Response:
    if view == 'overview':
        # created_at is the pre-fix name for the entry sort; it now means first entry.
        etag, payload = film_library.overview_page_json(
            limit or 24, offset, overview_libraries(),
            group_by=group_by, group=group, query=query,
            sort='added_at' if sort == 'created_at' else sort,
            direction=direction, collection=collection,
            scope=f"{_.get('username')}:{_.get('role')}")
        return _etag_json_parts(request, etag, payload)
    result = list_task_summaries(limit, offset, view=view, query=query, field=field, status=status,
                               size_min=size_min, size_max=size_max, date_from=date_from,
                               date_to=date_to, sort='publish_date' if sort == 'publish_date' else 'created_at',
                               direction=direction)
    if isinstance(result, dict):
        collection_judge.enrich_items(result.get('items') or [])
    else:
        collection_judge.enrich_items(result)
    return _etag_json(request, result)


def _etag_json_parts(request: Request, etag: str, payload: bytes) -> Response:
    headers = {'ETag': etag, 'Cache-Control': 'private, no-cache'}
    if request.headers.get('if-none-match') == etag:
        return Response(status_code=304, headers=headers)
    return Response(payload, media_type='application/json', headers=headers)


def _etag_json(request: Request, result: dict) -> Response:
    payload = json.dumps(result, ensure_ascii=False, separators=(',', ':')).encode('utf-8')
    etag = 'W/"' + hashlib.sha256(payload).hexdigest() + '"'
    headers = {'ETag': etag, 'Cache-Control': 'private, no-cache'}
    if request.headers.get('if-none-match') == etag:
        return Response(status_code=304, headers=headers)
    return Response(payload, media_type='application/json', headers=headers)


@app.get("/api/tasks/overview-groups")
def task_overview_groups(request: Request, by: Literal['all', 'library', 'actress', 'producer', 'year', 'series'] = 'all',
                         offset: int = Query(default=0, ge=0), limit: int = Query(default=24, ge=1, le=120),
                         query: str = Query(default='', max_length=200), actress_scope: Literal['existing','all'] = 'existing',
                         group: str = Query(default='', max_length=500),
                         _: dict = Depends(current_user)) -> Response:
    libraries = overview_libraries()
    etag, payload = film_library.overview_groups_json(
        by, offset, limit, query.strip(), libraries, actress_scope=actress_scope,
        group=group.strip(), scope=f"{_.get('username')}:{_.get('role')}")
    return _etag_json_parts(request, etag, payload)


@app.post("/api/tasks", status_code=202)
def start_task(body: TaskBody, _: dict = Depends(current_user)) -> dict:
    try:
        from .task_scans import submit_scan
        if body.backfill and (not body.backfill.title or body.input_files is not None
                              or Path(body.input_directory.strip()).suffix.lower() not in VIDEO_EXTENSIONS):
            raise ValueError('请补全标题并选择一个 NAS 上的视频文件')
        task = submit_scan(body.input_directory, body.preset_id, body.input_files,
                           skip_scraped=body.skip_scraped and not body.backfill,
                           **({'backfill': body.backfill.model_dump()} if body.backfill else {}))
        return {"tasks": [task], "count": 1, "scan": True, "reused": bool(task.get('reused')), "stopping":bool(task.get('stopping'))}
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc


@app.post("/api/tasks/plan", status_code=202)
def plan_task(body: TaskBody, _: dict = Depends(current_user)) -> dict:
    if body.backfill:
        raise HTTPException(status_code=400, detail="资料回填不适用智能计划")
    try:
        from .tasks import create_gap_plan

        task = create_gap_plan(body.input_directory, body.preset_id, body.input_files)
        return {"tasks": [task], "count": 0, "scan": False, "plan": True,
                "plan_id": task["id"], "reused": bool(task.get("reused"))}
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc


@app.post("/api/tasks/completed/clear")
def clear_completed_task_records(_: dict = Depends(current_user)) -> dict:
    from .tasks import clear_completed_tasks

    return clear_completed_tasks()


@app.post('/api/tasks/failed/clear')
def clear_failed_task_records(_: dict = Depends(current_user)) -> dict:
    from .tasks import clear_failed_tasks

    return clear_failed_tasks()


class BatchRetryBody(BaseModel):
    ids: list[str] = Field(min_length=1, max_length=50)


class BatchClearBody(BaseModel):
    ids: list[str] = Field(min_length=1, max_length=50)


@app.post('/api/tasks/retry-batch',status_code=202)
def retry_failed_tasks(body: BatchRetryBody, _: dict = Depends(require_operator)) -> dict:
    from .task_actions import retry_batch
    return retry_batch(body.ids)


@app.post('/api/tasks/clear-batch')
def clear_selected_task_records(body: BatchClearBody, _: dict = Depends(require_operator)) -> dict:
    from .tasks import clear_selected_tasks
    return clear_selected_tasks(body.ids)


@app.get('/api/tasks/selection')
def task_selection(view: Literal['all', 'manual'] = 'all', query: str = '',
                   field: Literal['all', 'path', 'title', 'dvdid', 'actress'] = 'all',
                   status: str = '', _: dict = Depends(current_user)) -> dict:
    from . import task_store
    return task_store.selection(query=query, field=field, status=status, view=view)


def _film_detail(task_id: str) -> dict | None:
    if task_id.startswith('media-'):
        item = catalog_task(task_id)
    else:
        from .task_store import catalog_added_at, catalog_detail

        item = get_task(task_id) or catalog_detail(task_id)
        # Key present means keep it, even when empty; only a missing key falls back.
        if item is not None and 'added_at' not in item:
            item['added_at'] = catalog_added_at(task_id)
    return collection_judge.enrich_item(item) if item else None


@app.get("/api/tasks/{task_id}")
def task(task_id: str, response: Response, user: dict = Depends(current_user)) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="任务不存在")
    response.headers['Cache-Control'] = 'no-store'
    item = local_preview.decorate(item)
    # Task snapshots carry the preset network/translation credentials needed
    # by workers; operators may view tasks but never read those secrets.
    if user.get('role') != 'admin':
        item = _redact_config(item)
    return item


@app.put('/api/tasks/{task_id}/collection')
def update_task_collection(task_id: str, body: CollectionBody, _: dict = Depends(require_operator)) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail='影片不存在')
    try:
        result = collection_judge.set_manual(item, body.manual)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {'ok': True, 'collection': result}


@app.post('/api/tasks/{task_id}/collection/recompute')
def recompute_task_collection(task_id: str, _: dict = Depends(require_operator)) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail='影片不存在')
    return {'ok': True, 'collection': collection_judge.judge_item(item)}


@app.post('/api/library/collection/recompute')
def recompute_library_collection(_: dict = Depends(require_operator)) -> dict:
    return {'updated': collection_judge.recompute_all(), 'collection_rules': collection_judge.rules_public()}


@app.get('/api/library/collection/rules')
def collection_rules(_: dict = Depends(current_user)) -> dict:
    return collection_judge.rules_public()


@app.put('/api/library/collection/rules')
def update_collection_rules(body: CollectionRulesBody, _: dict = Depends(require_admin)) -> dict:
    try:
        rules = collection_judge.save_rules(body.model_dump(exclude_none=True))
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {'ok': True, 'rules': rules.public()}


@app.get("/api/tasks/{task_id}/children")
def task_children(task_id: str, _: dict = Depends(current_user)) -> dict:
    from .task_store import children

    items = children(task_id)
    return {'items': items, 'total': len(items)}


@app.get("/api/tasks/{task_id}/playback")
def task_playback(task_id: str, request: Request, _: dict = Depends(current_user)) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(404, "任务不存在")
    try:
        links = playback_links(item)
    except Exception as exc:
        raise HTTPException(400, "媒体库读取失败：" + connection_error(exc)) from exc
    if not links:
        try:
            links = [fnos_playback_link(item, request.headers.get('host', ''))]
        except PlaybackUnavailable as exc:
            raise HTTPException(404, f"未在绑定媒体库中找到影片。{exc}") from exc
    return {"links": links}


@app.get("/api/tasks/{task_id}/playback/sessions")
def task_playback_sessions(task_id: str, _: dict = Depends(current_user)) -> dict:
    item = _film_detail(task_id)
    if not item: raise HTTPException(404, "任务不存在")
    try: return {"sessions": media_sessions(item)}
    except Exception as exc: raise HTTPException(400, "媒体库会话读取失败：" + connection_error(exc)) from exc


class PlaybackSeekBody(BaseModel):
    server_id: str = Field(min_length=1, max_length=128)
    session_id: str = Field(min_length=1, max_length=256)
    seconds: int = Field(ge=0, le=604800)


@app.post("/api/tasks/{task_id}/playback/seek")
def task_playback_seek(task_id: str, body: PlaybackSeekBody, _: dict = Depends(current_user)) -> dict:
    item = _film_detail(task_id)
    if not item: raise HTTPException(404, "任务不存在")
    try:
        seek_media(item, body.server_id, body.session_id, body.seconds)
    except ValueError as exc: raise HTTPException(400, "媒体库跳转失败：" + str(exc)) from exc
    except Exception as exc: raise HTTPException(400, "媒体库跳转失败：" + connection_error(exc)) from exc
    return {"ok": True, "seconds": body.seconds}


@app.patch("/api/tasks/{task_id}/metadata")
def update_task_details(task_id: str, body: TaskMetadataBody, _: dict = Depends(current_user)) -> dict:
    values = body.model_dump(exclude_unset=True)
    if task_id.startswith('media-'):
        try:
            return {'ok': True, **update_catalog_metadata(task_id, values)}
        except Exception as exc:
            raise HTTPException(400, '媒体库资料保存失败：' + connection_error(exc)) from exc
    result = update_task_metadata(task_id, values, body.apply_to_folder)
    if result is None:
        raise HTTPException(status_code=400, detail="任务不存在，或任务仍在运行中")
    return {"ok": True, **result}


@app.get("/api/tasks/{task_id}/cover/{index:int}")
def task_cover(task_id: str, index: int, request: Request, thumbnail: bool = False,
               width: int | None = Query(None, ge=64, le=2560),
               scope: Literal['library', 'task'] = 'library', _: dict = Depends(current_user)) -> Response:
    if task_id.startswith('media-'):
        return _media_image_response(task_id, 'cover', index, request, thumbnail)
    # The workbench needs the current run's real poster; the library and film
    # detail keep showing artwork that already exists locally or on the bound
    # media server while a task is still queued or running.
    path = get_cover_path(task_id, index, include_existing=scope == 'library')
    if not path or not path.is_file():
        fallback = _media_cover_for_task(task_id, index, request, thumbnail) if scope == 'library' else None
        if fallback is not None:
            return fallback
        raise HTTPException(status_code=404, detail="封面不存在")
    try:
        return image_response(path, request, thumbnail, width=width, portrait=True)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail="图片尺寸无效") from exc


def _cover_edit_context(task_id: str) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="影片不存在")
    try:
        return cover_edit.context_for(task_id, item)
    except cover_edit.CoverEditError as exc:
        raise HTTPException(status_code=exc.status_code, detail=str(exc)) from exc


def _cover_edit_result(call, *args):
    try:
        return call(*args)
    except cover_edit.CoverEditError as exc:
        raise HTTPException(status_code=exc.status_code, detail=str(exc)) from exc
    except (OSError, ValueError) as exc:
        raise HTTPException(status_code=400, detail=f"封面调整失败：{exc}") from exc


@app.get("/api/tasks/{task_id}/cover/edit")
def cover_edit_info(task_id: str, source: Literal['poster', 'fanart'] = 'poster',
                    _: dict = Depends(require_operator)) -> dict:
    return _cover_edit_result(cover_edit.info, _cover_edit_context(task_id), source)


@app.get("/api/tasks/{task_id}/cover/edit/original")
def cover_edit_original(task_id: str, source: Literal['poster', 'fanart'] = 'poster',
                        _: dict = Depends(require_operator)) -> Response:
    content, media_type = _cover_edit_result(cover_edit.original, _cover_edit_context(task_id), source)
    return Response(content=content, media_type=media_type, headers={'Cache-Control': 'private, no-cache'})


@app.get("/api/tasks/{task_id}/cover/edit/prepared")
def cover_edit_prepared(task_id: str, source: Literal['poster', 'fanart'] = 'poster',
                        _: dict = Depends(require_operator)) -> Response:
    content, media_type = _cover_edit_result(cover_edit.prepared, _cover_edit_context(task_id), source)
    return Response(content=content, media_type=media_type, headers={'Cache-Control': 'private, no-cache'})


@app.post("/api/tasks/{task_id}/cover/edit/rotate")
def cover_edit_rotate(task_id: str, body: CoverEditBody, _: dict = Depends(require_operator)) -> dict:
    context = _cover_edit_context(task_id)
    return _cover_edit_result(cover_edit.preview, context, body.rotation,
                              body.crop.model_dump() if body.crop else None, body.source)


@app.post("/api/tasks/{task_id}/cover/edit/crop")
def cover_edit_crop(task_id: str, body: CoverEditBody, _: dict = Depends(require_operator)) -> dict:
    context = _cover_edit_context(task_id)
    return _cover_edit_result(cover_edit.preview, context, body.rotation,
                              body.crop.model_dump() if body.crop else None, body.source)


@app.post("/api/tasks/{task_id}/cover/edit/reset")
def cover_edit_reset(task_id: str, source: Literal['poster', 'fanart'] = 'poster',
                     _: dict = Depends(require_operator)) -> dict:
    context = _cover_edit_context(task_id)
    return _cover_edit_result(cover_edit.preview, context, 0, None, source)


@app.post("/api/tasks/{task_id}/cover/edit/save")
def cover_edit_save(task_id: str, body: CoverEditBody, _: dict = Depends(require_operator)) -> dict:
    context = _cover_edit_context(task_id)
    return _cover_edit_result(cover_edit.save, context, body.rotation,
                              body.crop.model_dump() if body.crop else None, body.source)


@app.post("/api/tasks/{task_id}/cover/edit/restore")
def cover_edit_restore(task_id: str, _: dict = Depends(require_operator)) -> dict:
    context = _cover_edit_context(task_id)
    return _cover_edit_result(cover_edit.restore, context)


def _fanart_edit_context(task_id: str) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="影片不存在")
    try:
        return fanart_edit.context_for(task_id, item)
    except cover_edit.CoverEditError as exc:
        raise HTTPException(status_code=exc.status_code, detail=str(exc)) from exc


def _fanart_edit_result(call, *args):
    try:
        return call(*args)
    except cover_edit.CoverEditError as exc:
        raise HTTPException(status_code=exc.status_code, detail=str(exc)) from exc
    except (OSError, ValueError) as exc:
        raise HTTPException(status_code=400, detail=f"横版主图调整失败：{exc}") from exc


@app.get("/api/tasks/{task_id}/cover/edit/fanart")
def fanart_edit_info(task_id: str, _: dict = Depends(require_operator)) -> dict:
    return _fanart_edit_result(fanart_edit.info, _fanart_edit_context(task_id))


@app.get("/api/tasks/{task_id}/cover/edit/fanart/candidates")
def fanart_edit_candidates(task_id: str, _: dict = Depends(require_operator)) -> dict:
    return _fanart_edit_result(fanart_edit.candidates, _fanart_edit_context(task_id))


@app.get("/api/tasks/{task_id}/cover/edit/fanart/original")
def fanart_edit_original(task_id: str, _: dict = Depends(require_operator)) -> Response:
    content, media_type = _fanart_edit_result(fanart_edit.original, _fanart_edit_context(task_id))
    return Response(content=content, media_type=media_type, headers={'Cache-Control': 'private, no-cache'})


@app.get("/api/tasks/{task_id}/cover/edit/fanart/selected")
def fanart_edit_selected(task_id: str, _: dict = Depends(require_operator)) -> Response:
    content, media_type = _fanart_edit_result(fanart_edit.selected_bytes, _fanart_edit_context(task_id))
    return Response(content=content, media_type=media_type, headers={'Cache-Control': 'private, no-cache'})


@app.post("/api/tasks/{task_id}/cover/edit/fanart/rotate")
def fanart_edit_rotate(task_id: str, body: CoverEditBody, _: dict = Depends(require_operator)) -> dict:
    context = _fanart_edit_context(task_id)
    return _fanart_edit_result(fanart_edit.preview, context, body.rotation,
                               body.crop.model_dump() if body.crop else None, body.ratio)


@app.post("/api/tasks/{task_id}/cover/edit/fanart/crop")
def fanart_edit_crop(task_id: str, body: CoverEditBody, _: dict = Depends(require_operator)) -> dict:
    context = _fanart_edit_context(task_id)
    return _fanart_edit_result(fanart_edit.preview, context, body.rotation,
                               body.crop.model_dump() if body.crop else None, body.ratio)


@app.post("/api/tasks/{task_id}/cover/edit/fanart/select")
def fanart_edit_select(task_id: str, body: CoverEditBody, _: dict = Depends(require_operator)) -> dict:
    if not body.token:
        raise HTTPException(status_code=400, detail="请选择候选横版图")
    context = _fanart_edit_context(task_id)
    return _fanart_edit_result(fanart_edit.select, context, body.token)


@app.post("/api/tasks/{task_id}/cover/edit/fanart/deselect")
def fanart_edit_deselect(task_id: str, _: dict = Depends(require_operator)) -> dict:
    return _fanart_edit_result(fanart_edit.deselect, _fanart_edit_context(task_id))


@app.post("/api/tasks/{task_id}/cover/edit/fanart/save")
def fanart_edit_save(task_id: str, body: CoverEditBody, _: dict = Depends(require_operator)) -> dict:
    context = _fanart_edit_context(task_id)
    return _fanart_edit_result(fanart_edit.save, context, body.rotation,
                               body.crop.model_dump() if body.crop else None, body.ratio)


@app.post("/api/tasks/{task_id}/cover/edit/fanart/restore")
def fanart_edit_restore(task_id: str, _: dict = Depends(require_operator)) -> dict:
    return _fanart_edit_result(fanart_edit.restore, _fanart_edit_context(task_id))


@app.get("/api/tasks/{task_id}/fanart/{index:int}")
def task_fanart(task_id: str, index: int, request: Request, width: int | None = Query(None, ge=64, le=2560),
                _: dict = Depends(current_user)) -> Response:
    if task_id.startswith('media-'):
        return _media_image_response(task_id, 'fanart', index, request)
    path = get_fanart_path(task_id, index)
    if not path or not path.is_file():
        raise HTTPException(status_code=404, detail="剧照不存在")
    try:
        return image_response(path, request, width=width)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail="图片尺寸无效") from exc


@app.get("/api/tasks/{task_id}/backdrop")
def task_backdrop(task_id: str, request: Request, width: int | None = Query(None, ge=64, le=2560),
                  _: dict = Depends(current_user)) -> Response:
    if task_id.startswith('media-'):
        return _media_image_response(task_id, 'fanart', 0, request)
    path = get_backdrop_path(task_id)
    if not path:
        fallback = _media_backdrop_for_task(task_id, request)
        if fallback is not None:
            return fallback
        raise HTTPException(status_code=404, detail="背景图不存在")
    try:
        return image_response(path, request, width=width)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail="图片尺寸无效") from exc


def _folder_key(value) -> str:
    return str(value or '').replace('\\', '/').rstrip('/').casefold()


def _task_folder(task: dict) -> str:
    output = ((task or {}).get('progress') or {}).get('output') or {}
    folder = _folder_key(output.get('save_dir'))
    if folder:
        return folder
    source = _folder_key((task or {}).get('input_directory'))
    return source.rsplit('/', 1)[0] if '/' in source else ''


def _folder_aliases(folder: str) -> set[str]:
    """Translate one container path into the media server's mounted path."""
    aliases = {folder}
    for mapping in list_path_mappings():
        remote, local = _folder_key(mapping.get('source_path')), _folder_key(mapping.get('target_path'))
        if not (remote and local):
            continue
        for source, target in ((remote, local), (local, remote)):
            if folder == source or folder.startswith(source + '/'):
                aliases.add(target + folder[len(source):])
    return aliases


def _local_cover_for_media(task_id, index, request, thumbnail):
    """Use a locally scraped cover when the media server has no Primary image."""
    if index != 0:
        return None
    folder = _task_folder(catalog_task(task_id))
    if not folder:
        return None
    aliases = _folder_aliases(folder)
    from . import task_store
    for local in task_store.summaries():
        if str(local.get('id') or '').startswith('media-') or _task_folder(local) not in aliases:
            continue
        path = get_cover_path(str(local['id']), index, include_existing=True)
        if path and path.is_file():
            return image_response(path, request, thumbnail)
    return None


def _unique_media_movie(task: dict) -> dict | None:
    """Match one bound media movie; ambiguous shared folders must not cross images."""
    if not task:
        return None
    folder = _task_folder(task)
    if not folder:
        return None
    try:
        movies, _ = catalog_movies()
    except Exception:
        return None
    aliases = _folder_aliases(folder)
    matches = [movie for movie in movies if _task_folder(movie) in aliases]
    if len(matches) <= 1:
        return matches[0] if matches else None
    identifier = str(((task.get('progress') or {}).get('metadata') or {}).get('dvdid') or '').strip().casefold()
    exact = [movie for movie in matches
             if identifier and str(((movie.get('progress') or {}).get('metadata') or {}).get('dvdid') or '').strip().casefold() == identifier]
    return exact[0] if len(exact) == 1 else None


def _media_cover_for_task(task_id, index, request, thumbnail):
    """Use the bound media server's cover when the local task artwork is missing."""
    if index != 0:
        return None
    movie = _unique_media_movie(get_task(task_id))
    if not movie:
        return None
    try:
        return _media_image_response(movie['id'], 'cover', index, request, thumbnail, local_fallback=False)
    except Exception:
        return None


def _media_backdrop_for_task(task_id, request):
    """Use the bound media server's wide backdrop when the local fanart is missing."""
    movie = _unique_media_movie(get_task(task_id))
    if not movie:
        return None
    try:
        return _media_image_response(movie['id'], 'fanart', 0, request)
    except Exception:
        return None


def _media_image_response(task_id, kind, index, request: Request | None = None, thumbnail: bool = False, local_fallback: bool = True):
    try:
        response = catalog_image(task_id, kind, index, thumbnail=thumbnail)
        payload = response.content
        etag = '"' + hashlib.sha256(payload).hexdigest() + '"'
        headers = {'Cache-Control': 'private, no-cache', 'ETag': etag}
        if request is not None and request.headers.get('if-none-match') in (etag, '*'):
            return Response(status_code=304, headers=headers)
        return Response(payload, media_type=response.headers.get('Content-Type', 'image/jpeg'), headers=headers)
    except Exception as exc:
        if local_fallback and kind == 'cover' and request is not None:
            try:
                fallback = _local_cover_for_media(task_id, index, request, thumbnail)
            except Exception:
                fallback = None
            if fallback is not None:
                return fallback
        raise HTTPException(404, '媒体库图片读取失败') from exc


@app.put('/api/tasks/{task_id}/artwork/{kind}/{index}')
async def put_task_artwork(task_id: str, kind: Literal['cover', 'fanart'], index: int,
                           file: UploadFile = File(...), _: dict = Depends(current_user)):
    content = await file.read(16 * 1024 * 1024 + 1)
    try:
        if index < -1 or not content or len(content) > 16 * 1024 * 1024:
            raise ValueError('图片位置无效或文件超过 16 MB')
        if task_id.startswith('media-'):
            import io
            from PIL import Image, ImageOps
            with Image.open(io.BytesIO(content)) as image:
                image = ImageOps.exif_transpose(image).convert('RGB')
                buffer = io.BytesIO()
                image.save(buffer, 'JPEG', quality=92)
            catalog_image(task_id, kind, index, content=buffer.getvalue())
        else:
            edit_task_artwork(task_id, kind, index, content)
    except (OSError, ValueError, requests.RequestException) as exc:
        raise HTTPException(400, '图片保存失败，请确认文件格式、影片状态及媒体库写入权限') from exc
    return {'ok': True}


@app.delete('/api/tasks/{task_id}/artwork/{kind}/{index}')
def remove_task_artwork(task_id: str, kind: Literal['cover', 'fanart'], index: int, _: dict = Depends(current_user)):
    try:
        if index < 0:
            raise ValueError('图片位置无效')
        if task_id.startswith('media-'):
            catalog_image(task_id, kind, index, delete=True)
        else:
            edit_task_artwork(task_id, kind, index, delete=True)
    except (OSError, ValueError, requests.RequestException) as exc:
        raise HTTPException(400, '图片删除失败，请刷新后重试并确认写入权限') from exc
    return {'ok': True}


def _public_media_server(server: dict) -> dict:
    return {
        "id": server.get("id", ""),
        "name": server.get("name", ""),
        "type": server.get("type", "emby"),
        "url": server.get("url", ""),
        "external_url": server.get("external_url", ""),
        "api_key_set": bool(server.get("api_key")),
        "auto_scan": bool(server.get("auto_scan")),
        "auto_scan_delay": int(server.get("auto_scan_delay", 0) or 0),
        "libraries": list(server.get("libraries") or []),
    }


def _media_server_from_body(body: MediaServerBody, current: dict | None = None) -> dict:
    current = current or {}
    return {
        "id": current.get("id") or uuid.uuid4().hex,
        "name": body.name.strip(),
        "type": body.type,
        "url": body.url.strip().rstrip("/"),
        "external_url": body.external_url.strip().rstrip("/"),
        "api_key": body.api_key.strip() if body.api_key else current.get("api_key", ""),
        "auto_scan": body.auto_scan,
        "auto_scan_delay": body.auto_scan_delay,
        "libraries": [str(value).strip() for value in body.libraries if str(value).strip()],
    }


def _validate_media_server(server: dict, require_library: bool = True) -> None:
    try:
        libraries = list_media_libraries(server)
    except Exception as exc:  # noqa: BLE001
        raise HTTPException(status_code=400, detail="媒体服务器连接失败: " + connection_error(exc)) from exc
    available = {item["id"] for item in libraries}
    selected = set(server.get("libraries") or [])
    if require_library and available and not selected:
        raise HTTPException(status_code=400, detail="请选择要管理的媒体库")
    if selected - available:
        raise HTTPException(status_code=400, detail="选择的媒体库不存在或已失效，请重新读取")
    server["available_libraries"] = libraries


def _find_media_server(server_id: str) -> tuple[int, dict] | tuple[None, None]:
    for index, server in enumerate(list_media_servers()):
        if server.get("id") == server_id:
            return index, server
    return None, None


@app.get("/api/media-servers")
def get_media_servers(_: dict = Depends(require_admin)) -> list[dict]:
    return [_public_media_server(server) for server in list_media_servers()]


@app.post("/api/media-servers")
def create_media_server(body: MediaServerBody, _: dict = Depends(require_admin)) -> dict:
    server = _media_server_from_body(body)
    _validate_media_server(server)
    server.pop("available_libraries", None)
    servers = list_media_servers()
    servers.append(server)
    save_media_servers(servers)
    clear_catalog_cache()
    return _public_media_server(server)


@app.put("/api/media-servers/{server_id}")
def update_media_server(server_id: str, body: MediaServerBody, _: dict = Depends(require_admin)) -> dict:
    index, current = _find_media_server(server_id)
    if current is None or index is None:
        raise HTTPException(status_code=404, detail="媒体服务器不存在")
    server = _media_server_from_body(body, current)
    _validate_media_server(server)
    server.pop("available_libraries", None)
    servers = list_media_servers()
    servers[index] = server
    save_media_servers(servers)
    clear_catalog_cache()
    return _public_media_server(server)


@app.delete("/api/media-servers/{server_id}")
def remove_media_server(server_id: str, _: dict = Depends(require_admin)) -> dict:
    servers = [server for server in list_media_servers() if server.get("id") != server_id]
    if len(servers) == len(list_media_servers()):
        raise HTTPException(status_code=404, detail="媒体服务器不存在")
    save_media_servers(servers)
    clear_catalog_cache()
    return {"ok": True}


@app.post("/api/media-servers/{server_id}/sync")
def sync_configured_media_server(server_id: str, _: dict = Depends(require_admin)) -> dict:
    _, server = _find_media_server(server_id)
    if server is None:
        raise HTTPException(status_code=404, detail="媒体服务器不存在")
    try:
        clear_catalog_cache()
        return sync_media_server(server)
    except Exception as exc:  # noqa: BLE001
        raise HTTPException(status_code=400, detail="媒体库同步失败: " + connection_error(exc)) from exc


@app.post("/api/media-servers/libraries")
def probe_media_server_libraries(body: MediaServerBody, _: dict = Depends(require_admin)) -> dict:
    current = {}
    if body.server_id:
        _, current = _find_media_server(body.server_id)
        current = current or {}
    server = _media_server_from_body(body, current)
    try:
        return {"libraries": list_media_libraries(server)}
    except Exception as exc:  # noqa: BLE001
        raise HTTPException(status_code=400, detail="媒体服务器连接失败: " + connection_error(exc)) from exc


def _public_qbittorrent_settings(settings: dict) -> dict:
    return {
        "url": settings.get("url", "http://127.0.0.1:8080"),
        "username": settings.get("username", ""),
        "password_set": bool(settings.get("password")),
    }


def _qbittorrent_settings_from_body(body: QbittorrentSettingsBody, current: dict) -> dict:
    return {
        "url": body.url.strip().rstrip("/"),
        "username": body.username.strip(),
        "password": body.password if body.password else current.get("password", ""),
    }


@app.get("/api/qbittorrent/settings")
def get_qbittorrent_config(_: dict = Depends(require_admin)) -> dict:
    return _public_qbittorrent_settings(get_qbittorrent_settings())


@app.put("/api/qbittorrent/settings")
def update_qbittorrent_config(body: QbittorrentSettingsBody, _: dict = Depends(require_admin)) -> dict:
    current = get_qbittorrent_settings()
    settings = _qbittorrent_settings_from_body(body, current)
    try:
        test_connection(settings)
    except QbittorrentError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    save_qbittorrent_settings(settings)
    return _public_qbittorrent_settings(settings)


@app.post("/api/qbittorrent/test")
def test_qbittorrent_config(body: QbittorrentSettingsBody, _: dict = Depends(require_admin)) -> dict:
    current = get_qbittorrent_settings()
    try:
        result = test_connection(_qbittorrent_settings_from_body(body, current))
    except QbittorrentError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"ok": True, **result}


def _public_downloader(settings: dict) -> dict:
    return {
        "id": settings.get("id", ""),
        "name": settings.get("name", "qBittorrent"),
        "type": "qbittorrent",
        "url": settings.get("url", ""),
        "username": settings.get("username", ""),
        "password_set": bool(settings.get("password")),
    }


def _downloader_from_body(body: DownloaderBody, current: dict | None = None) -> dict:
    current = current or {}
    return {
        "id": current.get("id") or uuid.uuid4().hex,
        "name": body.name.strip(),
        "type": "qbittorrent",
        "url": body.url.strip().rstrip("/"),
        "username": body.username.strip(),
        "password": body.password if body.password else current.get("password", ""),
    }


def _find_downloader(downloader_id: str) -> tuple[int, dict] | tuple[None, None]:
    for index, downloader in enumerate(list_downloaders()):
        if downloader.get("id") == downloader_id:
            return index, downloader
    return None, None


@app.get("/api/downloaders")
def get_downloaders(_: dict = Depends(require_admin)) -> list[dict]:
    return [_public_downloader(downloader) for downloader in list_downloaders()]


@app.post("/api/downloaders")
def create_downloader(body: DownloaderBody, _: dict = Depends(require_admin)) -> dict:
    downloader = _downloader_from_body(body)
    try:
        test_connection(downloader)
    except QbittorrentError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    downloaders = list_downloaders()
    downloaders.append(downloader)
    save_downloaders(downloaders)
    return _public_downloader(downloader)


@app.put("/api/downloaders/{downloader_id}")
def update_downloader(downloader_id: str, body: DownloaderBody, _: dict = Depends(require_admin)) -> dict:
    index, current = _find_downloader(downloader_id)
    if current is None or index is None:
        raise HTTPException(status_code=404, detail="下载器不存在")
    downloader = _downloader_from_body(body, current)
    try:
        test_connection(downloader)
    except QbittorrentError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    downloaders = list_downloaders()
    downloaders[index] = downloader
    save_downloaders(downloaders)
    return _public_downloader(downloader)


@app.post("/api/downloaders/test")
def test_downloader(body: DownloaderBody, _: dict = Depends(require_admin)) -> dict:
    try:
        result = test_connection(_downloader_from_body(body))
    except QbittorrentError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"ok": True, **result}


@app.post("/api/downloaders/{downloader_id}/test")
def test_saved_downloader(downloader_id: str, body: DownloaderBody, _: dict = Depends(require_admin)) -> dict:
    _, current = _find_downloader(downloader_id)
    if current is None:
        raise HTTPException(status_code=404, detail="下载器不存在")
    try:
        result = test_connection(_downloader_from_body(body, current))
    except QbittorrentError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"ok": True, **result}


@app.delete("/api/downloaders/{downloader_id}")
def remove_downloader(downloader_id: str, _: dict = Depends(require_admin)) -> dict:
    downloaders = list_downloaders()
    filtered = [downloader for downloader in downloaders if downloader.get("id") != downloader_id]
    if len(filtered) == len(downloaders):
        raise HTTPException(status_code=404, detail="下载器不存在")
    save_downloaders(filtered)
    return {"ok": True}


def _public_qbittorrent_management(settings: dict) -> dict:
    rules = _auto_scrape_rules(settings)
    first_rule = rules[0] if rules else {"enabled": False, "tags": "", "category": "", "preset_id": "default"}
    return {
        "takeover_enabled": bool(settings.get("takeover_enabled")),
        "takeover_tags": settings.get("takeover_tags", ""),
        "takeover_category": settings.get("takeover_category", ""),
        "ratio_limit": settings.get("ratio_limit", -1),
        "seeding_time_limit": settings.get("seeding_time_limit", -1),
        "inactive_seeding_time_limit": settings.get("inactive_seeding_time_limit", -1),
        "download_limit_kib": settings.get("download_limit_kib", -1),
        "upload_limit_kib": settings.get("upload_limit_kib", -1),
        "auto_remove": bool(settings.get("auto_remove")),
        # Keep the legacy values in responses for clients from older packaged builds.
        "auto_scrape_enabled": bool(first_rule.get("enabled")),
        "auto_scrape_tags": first_rule.get("tags", ""),
        "auto_scrape_category": first_rule.get("category", ""),
        "auto_scrape_preset_id": first_rule.get("preset_id", "default"),
        "auto_scrape_rules": rules,
    }


def _managed_download(item: dict, management: dict) -> bool:
    if not management.get("takeover_enabled"):
        return False
    tags = {value.strip() for value in str(management.get("takeover_tags") or "").split(",") if value.strip()}
    item_tags = {value.strip() for value in str(item.get("tags") or "").split(",") if value.strip()}
    category = str(management.get("takeover_category") or "").strip()
    return (not tags or bool(tags & item_tags)) and (not category or item.get("category") == category)


def _apply_transfer_limits() -> tuple[int, list[str]]:
    management = get_qbittorrent_management()
    if not management.get("takeover_enabled"):
        return 0, []
    applied = 0
    errors: list[str] = []
    for settings in list_downloaders():
        try:
            managed = [item for item in list_downloads(settings) if _managed_download(item, management)]
            for item in managed:
                set_torrent_transfer_limits(settings, item["hash"], int(management.get("download_limit_kib", -1)), int(management.get("upload_limit_kib", -1)))
            expected_download = 0 if int(management.get("download_limit_kib", -1)) < 0 else int(management["download_limit_kib"]) * 1024
            expected_upload = 0 if int(management.get("upload_limit_kib", -1)) < 0 else int(management["upload_limit_kib"]) * 1024
            refreshed = {item["hash"]: item for item in list_downloads(settings)}
            for item in managed:
                actual = refreshed.get(item["hash"])
                if not actual or actual.get("download_limit") != expected_download or actual.get("upload_limit") != expected_upload:
                    errors.append(f"{settings.get('name') or '下载器'}: qBittorrent 未确认 {item['name']} 的限速设置")
                    continue
                applied += 1
        except QbittorrentError as exc:
            errors.append(f"{settings.get('name') or '下载器'}: {exc}")
    return applied, errors


def _auto_scrape_rules(management: dict) -> list[dict]:
    """Return the new multi-rule representation, upgrading a legacy saved rule."""
    rules: list[dict] = []
    raw_rules = management.get("auto_scrape_rules")
    if isinstance(raw_rules, list):
        for raw in raw_rules:
            if not isinstance(raw, dict):
                continue
            rules.append({
                "id": str(raw.get("id") or uuid.uuid4().hex[:12]),
                "enabled": bool(raw.get("enabled", True)),
                "tags": str(raw.get("tags") or "").strip(),
                "category": str(raw.get("category") or "").strip(),
                "preset_id": str(raw.get("preset_id") or "default").strip() or "default",
            })
    if not rules and management.get("auto_scrape_enabled"):
        rules.append({
            "id": "legacy-default",
            "enabled": True,
            "tags": str(management.get("auto_scrape_tags") or "").strip(),
            "category": str(management.get("auto_scrape_category") or "").strip(),
            "preset_id": str(management.get("auto_scrape_preset_id") or "default").strip() or "default",
        })
    return rules


def _auto_scrape_match(item: dict, rule: dict) -> bool:
    if not rule.get("enabled") or float(item.get("progress", 0) or 0) < 100:
        return False
    return _auto_scrape_download_matches(item, rule)


def _auto_scrape_download_matches(item: dict, rule: dict) -> bool:
    tags = {value.strip() for value in str(rule.get("tags") or "").split(",") if value.strip()}
    item_tags = {value.strip() for value in str(item.get("tags") or "").split(",") if value.strip()}
    category = str(rule.get("category") or "").strip()
    return (not tags or bool(tags & item_tags)) and (not category or item.get("category") == category)


def _map_download_path(source_path: str, mappings: list[dict]) -> str:
    source = str(source_path or "").strip().replace("\\", "/").rstrip("/")
    if not source:
        return ""
    for mapping in sorted(mappings, key=lambda item: len(str(item.get("source_path") or "")), reverse=True):
        source_root = str(mapping.get("source_path") or "").strip().replace("\\", "/").rstrip("/")
        target_root = str(mapping.get("target_path") or "").strip().rstrip("/\\")
        if not source_root or not target_root:
            continue
        insensitive = os.name == "nt" or ":" in source_root
        compared_source = source.lower() if insensitive else source
        compared_root = source_root.lower() if insensitive else source_root
        if compared_source == compared_root or compared_source.startswith(compared_root + "/"):
            suffix = source[len(source_root):].lstrip("/")
            return os.path.normpath(os.path.join(target_root, *suffix.split("/"))) if suffix else os.path.normpath(target_root)
    return source_path


def _check_download_auto_scrape_path(rule: dict) -> dict:
    """Probe current qBittorrent paths before a download-auto-scrape rule is added."""
    mappings = list_path_mappings()
    candidates = 0
    accessible = 0
    issues: list[str] = []
    for downloader in list_downloaders():
        try:
            downloads = list_downloads(downloader)
        except QbittorrentError as exc:
            issues.append(f"{downloader.get('name') or '下载器'} 无法读取：{exc}")
            continue
        for item in downloads:
            if not _auto_scrape_download_matches(item, rule):
                continue
            source_path = str(item.get("content_path") or "").strip()
            if not source_path:
                continue
            candidates += 1
            mapped_path = _map_download_path(source_path, mappings)
            if os.path.exists(mapped_path):
                accessible += 1
            else:
                name = str(item.get("name") or item.get("hash") or "未命名任务")
                issues.append(f"{name}：{source_path} 无法映射到当前环境可访问的文件")
    return {
        "ok": not any("无法映射" in issue for issue in issues),
        "candidates": candidates,
        "accessible": accessible,
        "issues": issues,
        "message": "未找到可验证的现有下载任务；规则已允许创建，首个匹配任务会再次校验路径。" if not candidates else "路径映射可识别当前匹配下载任务。",
    }


def _auto_scrape_downloads(downloader: dict, downloads: list[dict], management: dict) -> None:
    rules = [rule for rule in _auto_scrape_rules(management) if rule.get("enabled")]
    if not rules:
        return
    mappings = list_path_mappings()
    history = load_auto_scrape_history()
    changed = False
    for item in downloads:
        # A completed download starts at most one scrape. The first matching rule
        # defines the preset so broad fallback rules can safely be placed last.
        rule = next((candidate for candidate in rules if _auto_scrape_match(item, candidate)), None)
        if rule is None:
            continue
        key = f"{downloader.get('id')}:{item.get('hash')}"
        if key in history:
            continue
        preset_id = rule["preset_id"]
        if not get_preset(preset_id):
            continue
        mapped_path = _map_download_path(str(item.get("content_path") or ""), mappings)
        if not mapped_path or not os.path.exists(mapped_path):
            continue
        try:
            created = create_tasks(mapped_path, preset_id, source="download", skip_scraped=True)
        except NoScrapeTasksError:
            created = []
        except ValueError:
            continue
        history[key] = {
            "id": key,
            "created_at": now_iso(),
            "downloader_id": str(downloader.get("id") or ""),
            "downloader_name": str(downloader.get("name") or "下载器"),
            "rule_id": str(rule.get("id") or ""),
            "download_name": str(item.get("name") or ""),
            "download_path": str(item.get("content_path") or ""),
            "path": mapped_path,
            "preset_id": preset_id,
            "task_ids": [task["id"] for task in created],
        }
        changed = True
    if changed:
        save_auto_scrape_history(history)


def _auto_remove_downloads(settings: dict, downloads: list[dict], management: dict) -> list[str]:
    removed: list[str] = []
    for item in downloads:
        if not management.get("auto_remove") or item.get("progress", 0) < 100:
            continue
        ratio_limit = float(management.get("ratio_limit", -1))
        seed_limit = int(management.get("seeding_time_limit", -1))
        inactive_limit = int(management.get("inactive_seeding_time_limit", -1))
        reached = (ratio_limit >= 0 and item.get("ratio", 0) >= ratio_limit) or (seed_limit >= 0 and item.get("seeding_time", 0) >= seed_limit * 60) or (inactive_limit >= 0 and item.get("inactive_seeding_time", 0) >= inactive_limit * 60)
        if reached:
            delete_torrent(settings, item["hash"])
            removed.append(item["hash"])
    return removed


@app.get("/api/downloads/settings")
def get_download_management(_: dict = Depends(require_admin)) -> dict:
    return _public_qbittorrent_management(get_qbittorrent_management())


@app.post("/api/downloads/auto-scrape/path-check")
def check_download_auto_scrape_path(body: DownloadAutoScrapePathCheckBody, _: dict = Depends(require_admin)) -> dict:
    return _check_download_auto_scrape_path({"enabled": True, "tags": body.tags.strip(), "category": body.category.strip()})


@app.get("/api/download-auto-scrape-runs")
def download_auto_scrape_runs(_: dict = Depends(require_admin)) -> list[dict]:
    runs = [
        {**entry, "id": str(entry.get("id") or run_id)}
        for run_id, entry in load_auto_scrape_history().items()
        if isinstance(entry, dict)
    ]
    return run_counts(sorted(runs, key=lambda item: str(item.get("created_at") or ""), reverse=True))


@app.put("/api/downloads/settings")
def update_download_management(body: QbittorrentManagementBody, _: dict = Depends(require_admin)) -> dict:
    management = body.model_dump()
    management["takeover_tags"] = management["takeover_tags"].strip()
    management["takeover_category"] = management["takeover_category"].strip()
    rules: list[dict] = []
    seen_rule_ids: set[str] = set()
    for rule in body.auto_scrape_rules:
        rule_id = (rule.id or uuid.uuid4().hex[:12]).strip()
        if not rule_id or rule_id in seen_rule_ids:
            rule_id = uuid.uuid4().hex[:12]
        seen_rule_ids.add(rule_id)
        preset_id = rule.preset_id.strip() or "default"
        if not get_preset(preset_id):
            raise HTTPException(status_code=400, detail="指定的刮削预设不存在")
        rules.append({
            "id": rule_id,
            "enabled": rule.enabled,
            "tags": rule.tags.strip(),
            "category": rule.category.strip(),
            "preset_id": preset_id,
        })
    management["auto_scrape_rules"] = rules
    # Preserve a meaningful legacy snapshot for an older executable sharing data.
    first_rule = rules[0] if rules else {"enabled": False, "tags": "", "category": "", "preset_id": "default"}
    management["auto_scrape_enabled"] = bool(first_rule["enabled"])
    management["auto_scrape_tags"] = first_rule["tags"]
    management["auto_scrape_category"] = first_rule["category"]
    management["auto_scrape_preset_id"] = first_rule["preset_id"]
    save_qbittorrent_management(management)
    applied, errors = _apply_transfer_limits()
    return {**_public_qbittorrent_management(management), "limit_applied_count": applied, "limit_apply_errors": errors}


@app.get("/api/downloads")
def downloads(_: dict = Depends(current_user)) -> dict:
    from .download_cache import snapshots
    management = get_qbittorrent_management()
    result = snapshots(list_downloaders())
    for snapshot in result:
        snapshot.pop('checked', None)
        for item in snapshot['items']:
            item['managed'] = _managed_download(item, management)
    return {"takeover_enabled": bool(management.get("takeover_enabled")), "downloaders": result}


@app.get("/api/path-mappings")
def get_path_mappings(_: dict = Depends(require_admin)) -> dict:
    return {"mappings": list_path_mappings()}


@app.put("/api/path-mappings")
def update_path_mappings(body: PathMappingsBody, _: dict = Depends(require_admin)) -> dict:
    mappings = [{"id": uuid.uuid4().hex[:12], "source_path": item.source_path.strip(), "target_path": item.target_path.strip()} for item in body.mappings]
    save_path_mappings(mappings)
    return {"mappings": mappings}


@app.delete("/api/downloads/{downloader_id}/{torrent_hash}")
def remove_managed_download(downloader_id: str, torrent_hash: str, _: dict = Depends(require_admin)) -> dict:
    management = get_qbittorrent_management()
    _, settings = _find_downloader(downloader_id)
    if settings is None:
        raise HTTPException(status_code=404, detail="下载器不存在")
    try:
        managed_hashes = {item["hash"] for item in list_downloads(settings) if _managed_download(item, management)}
        if torrent_hash not in managed_hashes:
            raise HTTPException(status_code=404, detail="该任务不在当前接管范围内")
        delete_torrent(settings, torrent_hash)
    except QbittorrentError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"ok": True}


def _schedule_next_run(cron: str) -> str | None:
    try:
        return croniter(cron, local_now()).get_next(datetime).isoformat(timespec="minutes")
    except (TypeError, ValueError, KeyError):
        return None


def _public_auto_scrape_schedule(schedule: dict) -> dict:
    return {**schedule, "runs": run_counts(schedule.get('runs') or []), "next_run_at": _schedule_next_run(str(schedule.get("cron") or ""))}


def _validate_auto_scrape_schedule(body: AutoScrapeScheduleBody) -> tuple[str, str, str]:
    cron = body.cron.strip()
    input_directory = body.input_directory.strip()
    preset_id = body.preset_id.strip() or "default"
    if not croniter.is_valid(cron):
        raise HTTPException(status_code=400, detail="Cron 表达式无效，请使用标准五段格式，例如：0 2 * * *")
    path = Path(os.path.abspath(os.path.expanduser(input_directory)))
    if not path.is_dir():
        raise HTTPException(status_code=400, detail="自动刮削目录不存在或不是文件夹")
    if not get_preset(preset_id):
        raise HTTPException(status_code=400, detail="指定的刮削预设不存在")
    return cron, str(path), preset_id


def _find_auto_scrape_schedule(schedule_id: str) -> tuple[int, dict | None]:
    schedules = list_auto_scrape_schedules()
    for index, schedule in enumerate(schedules):
        if schedule.get("id") == schedule_id:
            return index, schedule
    return -1, None


def _run_auto_scrape_schedule(schedule_id: str, run_key: str) -> tuple[dict, list[dict]]:
    # A slow scrape must not cause the same cron rule to pile up new batches.
    # The lock also closes the small race between the active-task check and creation.
    with _auto_scrape_run_lock:
        active_ids = active_schedule_task_ids(schedule_id)
        if active_ids:
            skipped = skip_auto_scrape_schedule_run(schedule_id, run_key, "上一次定时刮削尚未完成，已跳过本次运行")
            if not skipped:
                raise ValueError("本次定时运行已处理")
            return skipped, []
        claimed = claim_auto_scrape_schedule_run(schedule_id, run_key)
        if not claimed:
            raise ValueError("无法创建定时自动刮削运行记录")
        try:
            created = create_tasks(
                str(claimed["input_directory"]),
                str(claimed["preset_id"]),
                source="schedule",
                schedule_id=str(claimed["id"]),
                skip_scraped=True,
            )
        except ValueError as exc:
            if isinstance(exc, NoScrapeTasksError):
                record_auto_scrape_schedule_empty(str(claimed["id"]), "未发现符合条件的影片，已跳过本次运行")
                claimed["last_result"] = "未发现符合条件的影片，已跳过本次运行"
                return claimed, []
            record_auto_scrape_schedule_result(str(claimed["id"]), f"执行失败：{exc}")
            raise
        except Exception as exc:  # noqa: BLE001
            record_auto_scrape_schedule_result(str(claimed["id"]), f"执行异常：{exc}")
            raise
        record_auto_scrape_schedule_result(str(claimed["id"]), f"已创建 {len(created)} 个任务", [str(task["id"]) for task in created])
        return claimed, created


@app.get("/api/auto-scrape-schedules")
def get_auto_scrape_schedules(_: dict = Depends(require_admin)) -> list[dict]:
    return [_public_auto_scrape_schedule(schedule) for schedule in list_auto_scrape_schedules()]


@app.post("/api/auto-scrape-schedules")
def create_auto_scrape_schedule(body: AutoScrapeScheduleBody, _: dict = Depends(require_admin)) -> dict:
    cron, input_directory, preset_id = _validate_auto_scrape_schedule(body)
    schedules = list_auto_scrape_schedules()
    now = now_iso()
    schedule = {
        "id": uuid.uuid4().hex[:12],
        "name": body.name.strip() or Path(input_directory).name or "自动刮削规则",
        "enabled": body.enabled,
        "cron": cron,
        "input_directory": input_directory,
        "preset_id": preset_id,
        "created_at": now,
        "updated_at": now,
        "last_run_key": "",
        "last_run_at": "",
        "last_result": "尚未执行",
        "runs": [],
    }
    schedules.append(schedule)
    save_auto_scrape_schedules(schedules)
    return _public_auto_scrape_schedule(schedule)


@app.put("/api/auto-scrape-schedules/{schedule_id}")
def update_auto_scrape_schedule(schedule_id: str, body: AutoScrapeScheduleBody, _: dict = Depends(require_admin)) -> dict:
    cron, input_directory, preset_id = _validate_auto_scrape_schedule(body)
    index, existing = _find_auto_scrape_schedule(schedule_id)
    if existing is None:
        raise HTTPException(status_code=404, detail="自动刮削规则不存在")
    schedules = list_auto_scrape_schedules()
    schedule = {
        **existing,
        "name": body.name.strip() or Path(input_directory).name or "自动刮削规则",
        "enabled": body.enabled,
        "cron": cron,
        "input_directory": input_directory,
        "preset_id": preset_id,
        "updated_at": now_iso(),
    }
    schedules[index] = schedule
    save_auto_scrape_schedules(schedules)
    return _public_auto_scrape_schedule(schedule)


@app.post("/api/auto-scrape-schedules/{schedule_id}/run", status_code=202)
def run_auto_scrape_schedule_now(schedule_id: str, _: dict = Depends(require_admin)) -> dict:
    _, schedule = _find_auto_scrape_schedule(schedule_id)
    if schedule is None:
        raise HTTPException(status_code=404, detail="自动刮削规则不存在")
    try:
        claimed, created = _run_auto_scrape_schedule(schedule_id, f"manual-{uuid.uuid4().hex}")
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    skipped = not created and claimed.get("last_result") == "上一次定时刮削尚未完成，已跳过本次运行"
    return {"schedule_id": schedule_id, "run_id": claimed["last_run_key"], "count": len(created), "task_ids": [task["id"] for task in created], "skipped": skipped, "message": claimed.get("last_result", "")}


@app.delete("/api/auto-scrape-schedules/{schedule_id}/runs/{run_id}")
def delete_auto_scrape_run(schedule_id: str, run_id: str, _: dict = Depends(require_admin)) -> dict:
    if not delete_auto_scrape_schedule_run(schedule_id, run_id):
        raise HTTPException(status_code=404, detail="运行记录不存在")
    return {"ok": True}


@app.delete("/api/auto-scrape-schedules/{schedule_id}")
def delete_auto_scrape_schedule(schedule_id: str, _: dict = Depends(require_admin)) -> dict:
    schedules = list_auto_scrape_schedules()
    filtered = [schedule for schedule in schedules if schedule.get("id") != schedule_id]
    if len(filtered) == len(schedules):
        raise HTTPException(status_code=404, detail="自动刮削规则不存在")
    save_auto_scrape_schedules(filtered)
    return {"ok": True}


def _auto_scrape_schedule_worker() -> None:
    while True:
        now = local_now()
        minute_key = now.strftime("%Y-%m-%dT%H:%M")
        for schedule in list_auto_scrape_schedules():
            if not schedule.get("enabled"):
                continue
            try:
                due = croniter.match(str(schedule.get("cron") or ""), now)
            except (TypeError, ValueError, KeyError):
                continue
            if not due:
                continue
            try:
                _run_auto_scrape_schedule(str(schedule["id"]), minute_key)
            except Exception:
                # The execution helper has already saved the failure detail.
                continue
        try:
            subscription_schedule_tick()
        except (OSError, ValueError):
            logging.getLogger(__name__).exception('无法读取订阅调度记录')
        try:
            javranking_schedule_tick()
        except (OSError, ValueError):
            logging.getLogger(__name__).exception('无法读取 JavRanking 调度记录')
        # Wake frequently enough after start-up, while the minute claim prevents repeats.
        time.sleep(10)


threading.Thread(target=_auto_scrape_schedule_worker, name="auto-scrape-scheduler", daemon=True).start()


def _qbittorrent_management_worker() -> None:
    while True:
        try:
            management = get_qbittorrent_management()
            if management.get("takeover_enabled") or any(rule.get("enabled") for rule in _auto_scrape_rules(management)):
                for settings in list_downloaders():
                    try:
                        downloads = list_downloads(settings)
                        managed = [item for item in downloads if _managed_download(item, management)]
                        if management.get("takeover_enabled"):
                            for item in managed:
                                set_torrent_transfer_limits(
                                    settings,
                                    item["hash"],
                                    int(management.get("download_limit_kib", -1)),
                                    int(management.get("upload_limit_kib", -1)),
                                )
                                set_share_limits(settings, item["hash"], management)
                            _auto_remove_downloads(settings, managed, management)
                        _auto_scrape_downloads(settings, downloads, management)
                    except QbittorrentError:
                        continue
        except QbittorrentError:
            pass
        time.sleep(60)


threading.Thread(target=_qbittorrent_management_worker, name="qbittorrent-management", daemon=True).start()


@app.post("/api/tasks/{task_id}/cancel")
def stop_task(task_id: str, _: dict = Depends(current_user)) -> dict:
    if not cancel_task(task_id):
        raise HTTPException(status_code=400, detail="任务当前不可取消")
    return {"ok": True}


@app.post("/api/tasks/{task_id}/images/retry")
def retry_images(task_id: str, _: dict = Depends(current_user)) -> dict:
    if not retry_task_images(task_id):
        raise HTTPException(status_code=400, detail="该任务没有可重新下载的失败图片，或图片重试正在进行")
    return {"ok": True}


@app.post("/api/tasks/{task_id}/stills/generate")
def generate_task_local_stills(task_id: str, count: int | None = Query(default=None, ge=1, le=24),
                               _: dict = Depends(current_user)) -> dict:
    from .local_stills import DEFAULT_COUNT, LocalStillsError, generate, settings, task_fc2_code

    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="影片不存在")
    if task_id.startswith("media-") or item.get("task_type") == "media":
        raise HTTPException(status_code=400, detail="媒体库影片请在本地刮削记录中生成剧照")
    if not task_fc2_code(item):
        raise HTTPException(status_code=400, detail="仅 FC2 影片支持生成 FC2 本地剧照")
    if item.get("status") != "succeeded":
        raise HTTPException(status_code=400, detail="仅已完成的影片可手动生成本地剧照")
    _, configured = settings(item)
    try:
        result = generate(item, count or configured or DEFAULT_COUNT)
    except LocalStillsError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    from .task_store import update_fanart_count

    update_fanart_count(task_id, result.total)
    return {"ok": True, "generated": result.generated, "reused": result.reused, "count": result.total,
            "skipped": result.skipped, "message": result.message}


@app.get("/api/tasks/{task_id}/preview")
def task_preview(task_id: str, request: Request, _: dict = Depends(current_user)) -> Response:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="任务不存在")
    path = local_preview.preview_path(task_id, item)
    if not path or not path.is_file():
        raise HTTPException(status_code=404, detail="预览图尚未生成")
    return image_response(path, request)


@app.get("/api/tasks/{task_id}/preview/status")
def task_preview_status(task_id: str, _: dict = Depends(current_user)) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="任务不存在")
    return local_preview.public_status(task_id, item)


@app.post("/api/tasks/{task_id}/preview", status_code=202)
def queue_task_preview(task_id: str, columns: int = Query(default=local_preview.FRAME_COLUMNS, ge=1,
                                                          le=local_preview.MAX_FRAMES),
                       _: dict = Depends(current_user)) -> dict:
    item = _film_detail(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="任务不存在")
    local_preview.queue(task_id, item, force=True, columns=columns)
    return {"status": "queued"}


@app.post("/api/tasks/{task_id}/cover/search", status_code=202)
@app.post("/api/tasks/{task_id}/cover/google-search", status_code=202, include_in_schema=False)
def search_task_cover_with_google(task_id: str, _: dict = Depends(current_user)) -> dict:
    if not search_google_cover(task_id):
        raise HTTPException(status_code=400, detail="任务不存在、封面已存在，或爬虫封面搜索正在进行")
    return {"ok": True}


@app.post("/api/tasks/{task_id}/cover/upload")
async def upload_task_cover(task_id: str, file: UploadFile = File(...), _: dict = Depends(current_user)) -> dict:
    content = await file.read(16 * 1024 * 1024 + 1)
    if not save_uploaded_cover(task_id, content):
        raise HTTPException(status_code=400, detail="封面文件无效、过大，或该任务已有封面")
    return {"ok": True}


@app.get("/api/tasks/{task_id}/cover/candidates")
@app.get("/api/tasks/{task_id}/cover/google-candidates", include_in_schema=False)
def google_cover_candidates(task_id: str, _: dict = Depends(current_user)) -> dict:
    task = get_task(task_id)
    if not task:
        raise HTTPException(status_code=404, detail="任务不存在")
    return {"candidates": task.get("google_cover_candidates") or [], "status": task.get("google_cover_search_status") or "idle", "error": task.get("google_cover_search_error") or ""}


@app.get("/api/tasks/{task_id}/cover/candidates/{candidate_id}/thumbnail")
def google_cover_candidate_thumbnail(task_id: str, candidate_id: str, _: dict = Depends(current_user)) -> Response:
    try:
        image = google_cover_thumbnail(task_id, candidate_id)
    except (OSError, requests.RequestException, ValueError) as exc:
        raise HTTPException(status_code=502, detail="候选封面预览下载失败") from exc
    if not image:
        raise HTTPException(status_code=404, detail="候选封面不存在")
    content, media_type = image
    return Response(content=content, media_type=media_type, headers={"Cache-Control": "private, max-age=300"})


@app.websocket("/api/tasks/{task_id}/cover/browser")
async def google_cover_browser(task_id: str, websocket: WebSocket) -> None:
    from .vnc_proxy import forward_vnc
    def allowed():
        if not origin_allowed(websocket.headers.get('origin'), websocket.headers.get('host')): return False
        try:
            current_user_for(websocket)
            return google_captcha_browser_active(task_id)
        except HTTPException:
            return False
    await forward_vnc(websocket, allowed)


@app.post("/api/tasks/{task_id}/cover/select")
@app.post("/api/tasks/{task_id}/cover/google-select", include_in_schema=False)
def select_task_cover_with_google(task_id: str, body: dict, _: dict = Depends(current_user)) -> dict:
    candidate_id = str(body.get("candidate_id") or "")
    if not candidate_id or not select_google_cover(task_id, candidate_id):
        raise HTTPException(status_code=400, detail="封面候选项无效或下载正在进行")
    return {"ok": True}


@app.post("/api/tasks/{task_id}/restore")
def restore_files(task_id: str, _: dict = Depends(current_user)) -> dict:
    if not restore_task_files(task_id):
        raise HTTPException(status_code=400, detail="无法还原：原文件已存在、整理后文件不存在，或任务没有完整的整理记录")
    return {"ok": True}


@app.post('/api/library/delete')
def remove_library_entries(ids: list[str] = Body(...), _: dict = Depends(current_user)) -> dict:
    from .task_store import delete_catalog_entries

    return {'removed': delete_catalog_entries(ids)}


@app.post('/api/library/repair')
def repair_library_entries(_: dict = Depends(current_user)) -> dict:
    from .task_store import repair_catalog

    return {'removed': repair_catalog()}


@app.delete("/api/tasks/{task_id}")
def remove_task(task_id: str, _: dict = Depends(current_user)) -> dict:
    if not delete_task(task_id):
        raise HTTPException(status_code=400, detail="任务不存在或仍在运行，请先停止任务")
    return {"ok": True}


NEXT_SPA_PATHS = frozenset({
    'library', 'film', 'discover', 'rankings', 'subscriptions', 'image-search',
    'organize', 'task', 'downloads', 'ai-scrape', 'settings', 'fnos-bridge',
    'scrape', 'presets', 'crawlers', 'automation', 'crawler-config',
    'auto-scrape', 'overview', 'dashboard', 'tasks',
})
NEXT_SPA_PREFIXES = ('film/', 'organize/', 'task/')


# Registered last: only known client routes become the React shell; unknown paths and
# /api, /assets, /classic, /login, /health keep their existing 404 or handler.
@app.get('/{path:path}', include_in_schema=False)
def next_spa_fallback(path: str, request: Request) -> RedirectResponse:
    normalized = path.strip('/')
    if normalized not in NEXT_SPA_PATHS and not normalized.startswith(NEXT_SPA_PREFIXES):
        raise HTTPException(status_code=404, detail='页面不存在')
    query = f'?{request.url.query}' if request.url.query else ''
    return RedirectResponse(f'/#/{normalized}{query}', status_code=307, headers={'Cache-Control': 'no-store'})


def _bind_listener(host: str, port: int, label: str):
    """Bind before serving so a conflict is reported once, with the port named."""
    import socket

    family = socket.AF_INET6 if ":" in host else socket.AF_INET
    sock = socket.socket(family=family, type=socket.SOCK_STREAM)
    if os.name == "nt" and hasattr(socket, "SO_EXCLUSIVEADDRUSE"):
        # Windows SO_REUSEADDR lets a second process steal the same port.
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_EXCLUSIVEADDRUSE, 1)
    else:
        sock.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    try:
        sock.bind((host, port))
    except OSError as exc:
        sock.close()
        raise SystemExit(f"{label} 无法监听 {host}:{port}：{exc}") from None
    sock.set_inheritable(True)
    return sock


def _stop_servers(servers) -> None:
    for server in servers:
        server.should_exit = True


def _install_shutdown_signals(loop, servers):
    previous = {}

    def stop(*_args) -> None:
        try:
            loop.call_soon_threadsafe(_stop_servers, servers)
        except RuntimeError:
            pass

    for name in ("SIGINT", "SIGTERM", "SIGBREAK"):
        signum = getattr(signal, name, None)
        if signum is None:
            continue
        try:
            previous[signum] = signal.getsignal(signum)
            signal.signal(signum, stop)
        except (OSError, ValueError):
            previous.pop(signum, None)
    return previous


def _restore_shutdown_signals(previous) -> None:
    for signum, handler in previous.items():
        try:
            signal.signal(signum, handler)
        except (OSError, ValueError):
            pass


async def _serve_dual(plan: ListenerPlan) -> None:
    """Serve the same app on HTTP and HTTPS with one lifespan and one process.

    The HTTP listener owns FastAPI's lifespan. The HTTPS listener runs with
    ``lifespan="off"`` so schedulers, the image index and shutdown hooks execute
    exactly once. Both use the same app instance and in-memory session store.
    """
    import uvicorn

    assert plan.tls_port is not None
    https_config = uvicorn.Config(
        app,
        host=plan.host,
        port=plan.tls_port,
        reload=False,
        proxy_headers=False,  # Preserve the socket peer for our explicit proxy allowlist.
        lifespan="off",
        timeout_graceful_shutdown=30,
        **plan.tls_options,
    )
    try:
        https_config.load()
    except (OSError, ssl.SSLError, ValueError) as exc:
        raise SystemExit(f"HTTPS 证书或私钥无效：{exc}") from None
    http_config = uvicorn.Config(
        app,
        host=plan.host,
        port=plan.http_port,
        reload=False,
        proxy_headers=False,
        lifespan="on",
        timeout_graceful_shutdown=30,
    )
    http_config.load()

    class _DualServer(uvicorn.Server):
        @contextlib.contextmanager
        def capture_signals(self):
            # One signal handler stops both listeners; uvicorn must not nest two.
            yield

    http_server = _DualServer(http_config)
    tls_server = _DualServer(https_config)
    servers = [http_server, tls_server]
    http_socket = _bind_listener(plan.host, plan.http_port, "HTTP")
    try:
        tls_socket = _bind_listener(plan.host, plan.tls_port, "HTTPS")
    except BaseException:
        http_socket.close()
        raise

    loop = asyncio.get_running_loop()
    previous_signals = _install_shutdown_signals(loop, servers)
    tasks = []
    logger = logging.getLogger("uvicorn.error")
    try:
        http_task = asyncio.create_task(http_server.serve(sockets=[http_socket]))
        tasks.append(http_task)
        deadline = loop.time() + 120
        while not http_server.started and not http_task.done():
            if loop.time() > deadline:
                raise SystemExit(f"主 HTTP 监听启动超时：{plan.host}:{plan.http_port}")
            await asyncio.sleep(0.05)
        if not http_server.started:
            try:
                http_task.result()
            except SystemExit:
                raise SystemExit(
                    f"主 HTTP 监听启动失败：{plan.host}:{plan.http_port}，详见上方日志"
                ) from None
            raise SystemExit(f"主 HTTP 监听未能启动：{plan.host}:{plan.http_port}")
        tls_task = asyncio.create_task(tls_server.serve(sockets=[tls_socket]))
        tasks.append(tls_task)
        deadline = loop.time() + 120
        while not tls_server.started and not tls_task.done():
            if loop.time() > deadline:
                raise SystemExit(f"HTTPS 监听启动超时：{plan.host}:{plan.tls_port}")
            await asyncio.sleep(0.05)
        if not tls_server.started:
            try:
                tls_task.result()
            except SystemExit:
                raise SystemExit(
                    f"HTTPS 监听启动失败：{plan.host}:{plan.tls_port}，详见上方日志"
                ) from None
            raise SystemExit(f"HTTPS 监听未能启动：{plan.host}:{plan.tls_port}")
        logger.info("HTTP 监听 %s:%s，HTTPS 监听 %s:%s（同一进程、共用 lifespan）",
                    plan.host, plan.http_port, plan.host, plan.tls_port)
        _, pending = await asyncio.wait(tasks, return_when=asyncio.FIRST_COMPLETED)
        _stop_servers(servers)
        if pending:
            await asyncio.wait(pending)
    finally:
        _stop_servers(servers)
        for task in tasks:
            if not task.done():
                task.cancel()
        await asyncio.gather(*tasks, return_exceptions=True)
        _restore_shutdown_signals(previous_signals)
        for sock in (http_socket, tls_socket):
            try:
                sock.close()
            except OSError:
                pass

    for task in tasks:
        if task.cancelled():
            continue
        failure = task.exception()
        if failure is None:
            continue
        if isinstance(failure, SystemExit):
            raise SystemExit(
                f"双监听启动失败：HTTP {plan.host}:{plan.http_port} 或 HTTPS {plan.host}:{plan.tls_port}"
                " 未能启动，请检查端口占用与证书；详见上方日志"
            ) from None
        raise failure


def _run_dual(plan: ListenerPlan) -> None:
    try:
        asyncio.run(_serve_dual(plan))
    except KeyboardInterrupt:
        pass


def run() -> None:
    import uvicorn

    try:
        plan = plan_listeners()
    except ValueError as exc:
        raise SystemExit(f"监听配置无效：{exc}") from None
    if plan.dual_tls:
        _run_dual(plan)
        return
    uvicorn.run(
        "javsp_web.server:app",
        host=plan.host,
        port=plan.http_port,
        reload=False,
        proxy_headers=False,  # Preserve the socket peer for our explicit proxy allowlist.
        **plan.tls_options,
    )


if __name__ == "__main__":
    run()
