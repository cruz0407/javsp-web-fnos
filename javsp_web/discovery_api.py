"""Authenticated next-workspace discovery and subscription endpoints."""
from datetime import datetime
import hashlib
import re
import secrets
import threading
import time
from typing import Any, Literal
from urllib.parse import parse_qs, urlsplit, urlunsplit

from fastapi import APIRouter, Depends, File, HTTPException, Query, Request, Response, UploadFile
from fastapi.responses import JSONResponse
from pydantic import BaseModel, ConfigDict, Field
from starlette.concurrency import run_in_threadpool

from . import javranking, library, sakura_install, storage
from .auth import current_user, require_admin, session_token_for
from .browser_manager import manager as manual_manager
from .discovery import (ACTOR_ID, JAVDB, JAVLIBRARY_BOARDS, JAVLIBRARY_HOSTS, JAVLIBRARY_MODES,
                        Inventory, PAGED_SOURCES, RANKING_MAX_PAGES, RANKING_PAGE_SIZE,
                        RANKING_SOURCE_PERIODS, RankingCache, RankingSelectionError, SourceError,
                        WebCatalog, _cookiecloud_cookies, _safe_url, normalize_code, ranking_page_url,
                        utc_time)
from .extension_package import ExtensionPackageError, build_extension_zip
from .sakura_contracts import KEY_PATTERN
from .sakura_host import (PluginError, REQUIRED_FILES, RevisionConflict,
                          SettingsValidationError, _present_secrets, _public_settings,
                          configured_host)
from .sakura_market import MarketError, configured_market
from .subscriptions import Subscriptions, public_row

router = APIRouter(dependencies=[Depends(current_user)])
catalog = WebCatalog()
plugin_host = configured_host()
market = configured_market(plugin_host)
# Shared feed seam for #112: append its JavRanking provider here and its four
# boards join the same source list, cache keys, refresh path and UI. The DMM
# monthly source adds one period per published YYYY-MM directory.
javranking_provider = javranking.JavRankingProvider(
    storage.DATA_DIR / 'javranking-awarded.json',
    months_path=storage.DATA_DIR / 'javranking-months.json',
    months_fetch=javranking.fetch_markdown)
ranking_providers = (javranking_provider,)
rankings = RankingCache(storage.DATA_DIR / 'rankings-cache.json', plugin_host=plugin_host,
                        providers=ranking_providers)
javranking_sync = javranking.JavRankingSync(storage.DATA_DIR / 'javranking-schedule.json', rankings,
                                            monthly=javranking_provider.catalog)
subscriptions = Subscriptions(storage.DATA_DIR / 'subscriptions.json', catalog, plugin_host=plugin_host)


class CreateSubscription(BaseModel):
    kind: Literal['film', 'actor']
    value: str = Field(min_length=1, max_length=250)


class PauseSubscription(BaseModel):
    paused: bool


class JavRankingScheduleBody(BaseModel):
    enabled: bool
    cron: str = Field(default=javranking.DEFAULT_CRON, max_length=120)


class RankingImportRequest(BaseModel):
    model_config = ConfigDict(extra='forbid', strict=True)
    source: Literal['javlibrary_top', 'javlibrary_wanted']
    period: Literal['monthly', 'all']


class RankingImportItem(BaseModel):
    model_config = ConfigDict(extra='forbid', str_strip_whitespace=True)
    rank: int | None = Field(default=None, ge=1, le=1000)
    code: str = Field(min_length=1, max_length=80)
    title: str = Field(default='', max_length=500)
    source_url: str = Field(default='', max_length=2048)
    cover: str = Field(default='', max_length=1024)


class RankingImportBody(BaseModel):
    model_config = ConfigDict(extra='forbid', str_strip_whitespace=True)
    token: str = Field(min_length=20, max_length=200)
    source: Literal['javlibrary_top', 'javlibrary_wanted']
    period: Literal['monthly', 'all']
    page_url: str = Field(min_length=1, max_length=2048)
    import_scope: Literal['first_page', 'full'] = 'first_page'
    page: int | None = Field(default=1, ge=1)
    items: list[RankingImportItem] = Field(min_length=1, max_length=1000)


class RankingImportCancel(BaseModel):
    model_config = ConfigDict(extra='forbid', strict=True)
    token: str = Field(min_length=20, max_length=200)


class RankingVerificationBody(BaseModel):
    model_config = ConfigDict(extra='forbid', strict=True)
    source: str = Field(min_length=1, max_length=200)
    period: str = Field(min_length=1, max_length=32)


RANKING_VERIFICATION_TTL = 300
RANKING_VERIFICATION_CONTINUE_SECONDS = 25.0
RANKING_VERIFICATION_PAGE_SECONDS = 15.0
_RANKING_VERIFICATION_TERMINAL = ('done', 'expired', 'cancelled', 'failed')
_ranking_verifications: dict[str, dict[str, Any]] = {}
_ranking_verification_lock = threading.Lock()


RANKING_IMPORT_TTL = 300
RANKING_IMPORT_MIN_ITEMS = 20
_RANKING_IMPORT_MAX = 512
_ranking_imports: dict[str, dict[str, Any]] = {}
_ranking_import_ids: dict[str, str] = {}
_ranking_import_lock = threading.Lock()


class PluginConfigBody(BaseModel):
    model_config = ConfigDict(extra='forbid', strict=True)
    revision: str = Field(default='', max_length=64)
    metadata: bool = False
    ranking: bool = False
    actor_movies: bool = False
    network: bool = False
    settings: dict[str, Any] = Field(default_factory=dict)
    settings_mode: Literal['merge', 'replace'] = 'merge'


_FLAGS = ('metadata', 'actor_movies', 'ranking', 'network')
_INSTALL_STATUS = {
    'token_invalid': 404,
    'token_expired': 410,
    'upload_too_large': 413,
    'read_only': 409,
    'install_failed': 500,
    'io_error': 500,
    'plugin_error': 500,
    'settings_invalid': 422,
    'zip_invalid': 422,
    'zip_unsafe': 422,
    'zip_structure': 422,
    'zip_too_large': 422,
    'manifest_invalid': 422,
    'api_version': 422,
    'python_version': 422,
    'dependency_missing': 422,
    'dependency_unsupported': 422,
    'system_unsupported': 422,
    'abi_incompatible': 422,
    'arch_incompatible': 422,
    'interpreter_missing': 500,
    'interpreter_unavailable': 500,
}


def _install_error(status_code, code, detail):
    return JSONResponse(status_code=status_code, content={'detail': detail, 'code': code})


def _install_exception(exc):
    return _install_error(_INSTALL_STATUS.get(exc.code, 500), exc.code, str(exc))


def _install_admin(user):
    if user.get('role') != 'admin':
        return _install_error(403, 'forbidden', '需要管理员权限')
    return None


async def _read_plugin_upload(file):
    payload = bytearray()
    try:
        while True:
            chunk = await file.read(64 * 1024)
            if not chunk:
                break
            payload.extend(chunk)
            if len(payload) > sakura_install.MAX_ARCHIVE_BYTES:
                raise PluginError('upload_too_large')
    finally:
        await file.close()
    return bytes(payload)


def _plugin_state(plugin_id, config, status):
    if status.get('error'):
        return None, status['error'], status.get('error_code')
    try:
        prepared = plugin_host.prepare(plugin_id, settings=config.get('settings', {}),
                                       network=config.get('network', False))
    except PluginError as exc:
        return None, str(exc), exc.code
    if prepared.get('settings_errors'):
        error = PluginError('settings_invalid', plugin_id)
        return prepared, str(error), error.code
    if prepared.get('describe_error'):
        error = PluginError(prepared['describe_error'], plugin_id)
        return prepared, str(error), error.code
    return prepared, None, None


def _declared_capabilities(prepared):
    describe = (prepared or {}).get('describe') or {}
    return {'metadata': bool(describe.get('metadata')),
            'actor_movies': bool(describe.get('actor_movies')),
            'ranking': bool(describe.get('boards')),
            'network': True}


def _diagnostics(prepared):
    prepared = prepared or {}
    describe = prepared.get('describe') or {}
    return {'boards': describe.get('boards') or [],
            'unsupported': describe.get('unsupported') or [],
            'ignored_jobs': describe.get('ignored_jobs') or 0,
            'python_version': describe.get('python_version'),
            'settings_errors': prepared.get('settings_errors') or []}


def _plugin_summary(plugin_id, config, status, prepared, error, error_code):
    manifest = status.get('manifest') or {}
    return {
        'id': plugin_id,
        'mounted': bool(status.get('mounted')),
        'configured': bool(config),
        'display_name': manifest.get('display_name') or plugin_id,
        'version': manifest.get('version'),
        'description': manifest.get('description'),
        'author': manifest.get('author'),
        'homepage': manifest.get('homepage'),
        'manifest': manifest,
        'missing_files': status.get('missing_files') or [],
        'compatible': error is None,
        'error_code': error_code,
        'error': error,
        'config': {name: bool(config.get(name, False)) for name in _FLAGS},
        'capabilities': _declared_capabilities(prepared),
        'diagnostics': _diagnostics(prepared),
    }


def _settings_error_detail(exc):
    parts = []
    for item in exc.errors[:5]:
        loc = '.'.join(str(part) for part in item.get('loc') or ())
        message = str(item.get('msg') or '无效值')
        parts.append(f'{loc}：{message}' if loc else message)
    return '自定义设置无效' + ('：' + '；'.join(parts) if parts else '')


def _settings_summary(settings):
    types = {}
    for value in settings.values():
        if value is None:
            kind = 'null'
        elif isinstance(value, bool):
            kind = 'boolean'
        elif isinstance(value, (int, float)):
            kind = 'number'
        elif isinstance(value, list):
            kind = 'array'
        elif isinstance(value, dict):
            kind = 'object'
        else:
            kind = 'string'
        types[kind] = types.get(kind, 0) + 1
    return {'field_count': len(settings), 'types': types}


def inventory():
    items, _ = library.local_catalog()
    return Inventory(items)


def schedule_tick():
    subscriptions.enqueue(due_only=True)


def javranking_schedule_tick():
    return javranking_sync.tick()


def _require_editor(user):
    if user.get('role') not in ('admin', 'operator', 'editor'):
        raise HTTPException(403, '需要管理员或编辑权限')


def _ranking_session_cookie(request):
    token = session_token_for(request)
    if not token:
        raise HTTPException(401, '未登录')
    return token


def _ranking_session_digest(cookie):
    return hashlib.sha256(cookie.encode()).digest()


def _drop_ranking_import(token):
    record = _ranking_imports.pop(token, None)
    if record:
        _ranking_import_ids.pop(record.get('request_id'), None)


def _prune_ranking_imports(now):
    for token, record in list(_ranking_imports.items()):
        expiry = max(record['expires_at'], record.get('used_at') or 0) + 3600
        if expiry <= now:
            _drop_ranking_import(token)
    while len(_ranking_imports) >= _RANKING_IMPORT_MAX:
        oldest = min(_ranking_imports, key=lambda key: _ranking_imports[key]['created_at'])
        _drop_ranking_import(oldest)


def _import_page_url(source, period, value):
    try:
        parts = urlsplit(value)
    except ValueError as exc:
        raise HTTPException(422, '回传页面地址无效') from exc
    host = (parts.hostname or '').lower()
    if (parts.scheme not in ('http', 'https') or parts.username or parts.password
            or not any(host == base or host.endswith('.' + base) for base in JAVLIBRARY_HOSTS)):
        raise HTTPException(422, '回传页面必须来自 f101w.com 或 javlibrary.com')
    board = JAVLIBRARY_BOARDS[source]
    if parts.path.rstrip('/').rsplit('/', 1)[-1] != board:
        raise HTTPException(422, '回传页面与榜单来源不一致')
    query = parse_qs(parts.query)
    if (query.get('mode') or [''])[0] != str(JAVLIBRARY_MODES[period]):
        raise HTTPException(422, '回传页面周期与导入请求不一致')
    if (query.get('page') or ['1'])[0] not in ('', '1'):
        raise HTTPException(422, '请在榜单第一页回传，避免只导入部分排名')
    return urlunsplit((parts.scheme, parts.netloc, parts.path, parts.query, ''))


def _import_items(rows, page_url):
    if len(rows) < RANKING_IMPORT_MIN_ITEMS:
        raise HTTPException(422, f'回传榜单仅 {len(rows)} 条，至少需要 {RANKING_IMPORT_MIN_ITEMS} 条；'
                                 '请确认页面已完整加载并停留在第一页')
    items = []
    seen = set()
    for index, row in enumerate(rows, 1):
        code = normalize_code(row.code)
        if not code:
            raise HTTPException(422, f'第 {index} 条番号格式无效：{row.code[:40]}')
        if code in seen:
            raise HTTPException(422, f'番号 {code} 重复，榜单顺序或页面不完整')
        if row.rank is not None and row.rank != index:
            raise HTTPException(422, f'第 {index} 条排名为 {row.rank}，与页面顺序不一致')
        seen.add(code)
        items.append({'rank': index, 'code': code, 'title': row.title or code,
                      'source_url': _safe_url(page_url, row.source_url, JAVLIBRARY_HOSTS)
                      if row.source_url else '',
                      'cover': _safe_url(page_url, row.cover, (*JAVLIBRARY_HOSTS, 'dmm.co.jp'))
                      if row.cover else '', 'released_at': ''})
    return items


@router.get('/api/discovery/ranking-extension.zip')
def download_ranking_extension() -> Response:
    try:
        content, filename = build_extension_zip()
    except ExtensionPackageError as exc:
        raise HTTPException(503, str(exc)) from exc
    return Response(content=content, media_type='application/zip', headers={
        'Content-Disposition': f'attachment; filename="{filename}"',
        'Cache-Control': 'no-store',
        'X-Content-Type-Options': 'nosniff',
    })


@router.post('/api/discovery/rankings/import-requests', status_code=201)
def create_ranking_import_request(body: RankingImportRequest, request: Request, response: Response,
                                  user: dict = Depends(current_user)):
    _require_editor(user)
    cookie = _ranking_session_cookie(request)
    token = secrets.token_urlsafe(32)
    request_id = secrets.token_urlsafe(16)
    now = time.time()
    page_url = ranking_page_url(body.source, body.period, 1)
    with _ranking_import_lock:
        _prune_ranking_imports(now)
        _ranking_imports[token] = {'request_id': request_id, 'source': body.source, 'period': body.period,
                                   'session': _ranking_session_digest(cookie),
                                   'username': user['username'], 'created_at': now,
                                   'expires_at': now + RANKING_IMPORT_TTL, 'used_at': None,
                                   'imported_at': None, 'count': 0}
        _ranking_import_ids[request_id] = token
    response.headers['Cache-Control'] = 'no-store'
    return {'token': token, 'request_id': request_id, 'source': body.source, 'period': body.period,
            'source_url': page_url, 'expires_at': utc_time(now + RANKING_IMPORT_TTL),
            'ttl_seconds': RANKING_IMPORT_TTL}


@router.post('/api/discovery/rankings/import-cancel')
def cancel_ranking_import(body: RankingImportCancel, request: Request, response: Response,
                          user: dict = Depends(current_user)):
    _require_editor(user)
    cookie = _ranking_session_cookie(request)
    digest = _ranking_session_digest(cookie)
    with _ranking_import_lock:
        record = _ranking_imports.get(body.token)
        if record and secrets.compare_digest(record['session'], digest):
            _drop_ranking_import(body.token)
    response.headers['Cache-Control'] = 'no-store'
    return {'ok': True}


@router.get('/api/discovery/rankings/import-status/{request_id}')
def ranking_import_status(request_id: str, request: Request, response: Response,
                          user: dict = Depends(current_user)):
    _require_editor(user)
    cookie = _ranking_session_cookie(request)
    now = time.time()
    with _ranking_import_lock:
        token = _ranking_import_ids.get(request_id) if len(request_id) <= 200 else None
        record = _ranking_imports.get(token) if token else None
        if not record or not secrets.compare_digest(record['session'], _ranking_session_digest(cookie)):
            raise HTTPException(404, '导入请求不存在或不属于当前登录')
        state = 'used' if record['used_at'] else 'expired' if record['expires_at'] <= now else 'pending'
        payload = {'request_id': request_id, 'state': state, 'source': record['source'],
                   'period': record['period'], 'expires_at': utc_time(record['expires_at']),
                   'count': record['count'], 'imported_at': record['imported_at']}
    response.headers['Cache-Control'] = 'no-store'
    return payload


@router.post('/api/discovery/rankings/import')
def import_ranking(body: RankingImportBody, request: Request, response: Response,
                   user: dict = Depends(current_user)):
    _require_editor(user)
    cookie = _ranking_session_cookie(request)
    digest = _ranking_session_digest(cookie)

    def check(now):
        record = _ranking_imports.get(body.token)
        if not record or not secrets.compare_digest(record['session'], digest):
            raise HTTPException(404, '导入请求不存在或不属于当前登录')
        if record['used_at']:
            raise HTTPException(410, '导入请求已使用，请重新从 JavSP 发起浏览器刷新')
        if record['expires_at'] <= now:
            raise HTTPException(410, '导入请求已过期，请重新从 JavSP 发起浏览器刷新')
        if body.source != record['source'] or body.period != record['period']:
            raise HTTPException(422, '回传的榜单来源或周期与导入请求不一致')
        return record

    with _ranking_import_lock:
        check(time.time())
    if body.import_scope == 'first_page' and body.page not in (None, 1):
        raise HTTPException(422, '首页回传必须使用第 1 页')
    if body.import_scope == 'first_page' and len(body.items) > 200:
        raise HTTPException(422, '首页回传超过 200 条，请确认页面范围')
    page_url = _import_page_url(body.source, body.period, body.page_url)
    items = _import_items(body.items, page_url)
    with _ranking_import_lock:
        record = check(time.time())
        try:
            chart = rankings.import_items(body.source, body.period, items, url=page_url,
                                          imported_by=user['username'], scope=body.import_scope,
                                          page=body.page or 1)
        except RankingSelectionError as exc:
            raise HTTPException(422, str(exc)) from exc
        record['used_at'] = time.time()
        record['imported_at'] = chart['imported_at']
        record['count'] = len(items)
    response.headers['Cache-Control'] = 'no-store'
    return {'ok': True, 'source': body.source, 'period': body.period, 'count': len(items),
            'import_scope': chart['import_scope'], 'page': chart['imported_page'],
            'imported_count': chart['imported_count'], 'total_items': chart['total_items'],
            'is_complete': chart['is_complete'], 'imported_at': chart['imported_at'],
            'fetched_at': chart['fetched_at'], 'source_url': page_url}


@router.get('/api/discovery/javranking/schedule', dependencies=[Depends(require_admin)])
def javranking_schedule():
    return javranking_sync.settings()


@router.put('/api/discovery/javranking/schedule', dependencies=[Depends(require_admin)])
def save_javranking_schedule(body: JavRankingScheduleBody):
    try:
        return javranking_sync.configure(body.enabled, body.cron)
    except ValueError as exc:
        raise HTTPException(400, str(exc)) from exc


@router.post('/api/discovery/javranking/refresh', status_code=202)
def refresh_javranking():
    return {'refreshing': True, 'started': javranking_sync.refresh_all()}


@router.get('/api/discovery/sources')
def list_sources():
    return {'sources': rankings.sources()}


@router.get('/api/discovery/plugins', dependencies=[Depends(require_admin)])
def plugin_diagnostics():
    try:
        entries = plugin_host.entries()
    except PluginError as exc:
        raise HTTPException(422, str(exc)) from exc
    plugins = []
    for plugin_id, config in entries.items():
        try:
            capabilities = plugin_host.describe(plugin_id)
        except PluginError as exc:
            plugins.append({'id': plugin_id, 'error_code': exc.code, 'error': str(exc)})
        else:
            plugins.append({'id': plugin_id, **capabilities,
                            'actor_movies_enabled': config.get('actor_movies', False) and capabilities['actor_movies']})
    return {'plugins': plugins}


@router.get('/api/sakura/plugins', dependencies=[Depends(require_admin)])
def plugin_management():
    try:
        entries = plugin_host.entries()
        revision = plugin_host.revision()
        package_ids = plugin_host.package_ids()
    except PluginError as exc:
        raise HTTPException(422, str(exc)) from exc
    plugins = []
    for plugin_id in sorted(set(package_ids) | set(entries)):
        config = entries.get(plugin_id, {})
        try:
            status = plugin_host.package_status(plugin_id)
        except PluginError as exc:
            status = {'mounted': False, 'manifest': None, 'missing_files': [],
                      'error_code': exc.code, 'error': str(exc)}
        prepared, error, error_code = _plugin_state(plugin_id, config, status)
        plugins.append(_plugin_summary(plugin_id, config, status, prepared, error, error_code))
    return {'root': str(plugin_host.root), 'config_file': str(plugin_host.config),
            'required_files': list(REQUIRED_FILES), 'revision': revision, 'plugins': plugins}


@router.post('/api/sakura/plugins/install/preflight')
async def plugin_install_preflight(file: UploadFile | None = File(default=None),
                                   user: dict = Depends(current_user)):
    forbidden = _install_admin(user)
    if forbidden is not None:
        return forbidden
    if file is None:
        return _install_error(422, 'upload_missing', '请选择插件 ZIP 文件')
    try:
        payload = await _read_plugin_upload(file)
        return await run_in_threadpool(
            sakura_install.SakuraInstaller(plugin_host).preflight, payload)
    except PluginError as exc:
        return _install_exception(exc)
    except OSError:
        return _install_error(500, 'io_error', '读取插件包失败')


@router.post('/api/sakura/plugins/install/confirm')
async def plugin_install_confirm(request: Request, user: dict = Depends(current_user)):
    forbidden = _install_admin(user)
    if forbidden is not None:
        return forbidden
    try:
        body = await request.json()
    except (TypeError, ValueError):
        return _install_error(400, 'invalid_request', '请求必须是 JSON 对象')
    if not isinstance(body, dict) or not isinstance(body.get('token'), str) or not body['token']:
        return _install_error(422, 'invalid_request', '缺少安装预检令牌')
    try:
        return await run_in_threadpool(
            sakura_install.SakuraInstaller(plugin_host).confirm, body['token'])
    except PluginError as exc:
        return _install_exception(exc)


@router.get('/api/sakura/plugins/{plugin_id}', dependencies=[Depends(require_admin)])
def plugin_detail(plugin_id: str):
    try:
        entries = plugin_host.entries()
        revision = plugin_host.revision()
        status = plugin_host.package_status(plugin_id)
    except PluginError as exc:
        raise HTTPException(422 if exc.code == 'settings_invalid' else 404, str(exc)) from exc
    if not status.get('mounted') and plugin_id not in entries:
        raise HTTPException(404, '插件不存在')
    config = entries.get(plugin_id, {})
    prepared, error, error_code = _plugin_state(plugin_id, config, status)
    manifest = status.get('manifest') or {}
    schema = (prepared or {}).get('schema')
    sensitive = (prepared or {}).get('sensitive') or []
    settings = config.get('settings', {})
    if schema is not None:
        public_settings = _public_settings(settings, sensitive)
        present = _present_secrets(settings, sensitive)
        hidden = False
    else:
        public_settings = {}
        present = []
        hidden = True
    return {**_plugin_summary(plugin_id, config, status, prepared, error, error_code),
            'revision': revision, 'root': str(plugin_host.root),
            'config_file': str(plugin_host.config), 'required_files': list(REQUIRED_FILES),
            'settings': public_settings, 'settings_hidden': hidden,
            'settings_summary': _settings_summary(settings),
            'sensitive': sensitive, 'sensitive_set': present,
            'settings_schema': schema,
            'settings_errors': (prepared or {}).get('settings_errors') or []}


@router.put('/api/sakura/plugins/{plugin_id}', dependencies=[Depends(require_admin)])
def save_plugin_settings(plugin_id: str, body: PluginConfigBody):
    try:
        revision, entry = plugin_host.save_plugin(
            plugin_id, flags={name: getattr(body, name) for name in _FLAGS},
            settings=body.settings, settings_mode=body.settings_mode, revision=body.revision)
    except RevisionConflict as exc:
        raise HTTPException(409, str(exc)) from exc
    except SettingsValidationError as exc:
        raise HTTPException(422, _settings_error_detail(exc)) from exc
    except PluginError as exc:
        raise HTTPException(422, str(exc)) from exc
    except ValueError as exc:
        raise HTTPException(422, str(exc)) from exc
    return {'ok': True, 'plugin_id': plugin_id, 'revision': revision,
            'config': {name: bool(entry.get(name, False)) for name in _FLAGS}}


def _market_error(exc):
    return JSONResponse(status_code=exc.status,
                        content={'detail': str(exc), 'code': exc.code})


def _market_forbidden(user):
    if user.get('role') != 'admin':
        return JSONResponse(status_code=403,
                            content={'detail': '需要管理员权限', 'code': 'forbidden'})
    return None


@router.get('/api/sakura/market')
def market_listing(search: str = Query(default='', max_length=120), refresh: bool = False,
                   user: dict = Depends(current_user)):
    forbidden = _market_forbidden(user)
    if forbidden is not None:
        return forbidden
    try:
        return market.list_plugins(search=search, refresh=refresh)
    except MarketError as exc:
        return _market_error(exc)


@router.post('/api/sakura/market/install/preflight')
async def market_install_preflight(request: Request, user: dict = Depends(current_user)):
    forbidden = _market_forbidden(user)
    if forbidden is not None:
        return forbidden
    try:
        body = await request.json()
    except (TypeError, ValueError):
        return JSONResponse(status_code=400,
                            content={'detail': '请求必须是 JSON 对象', 'code': 'invalid_request'})
    if (not isinstance(body, dict) or set(body) - {'plugin_id', 'version'}
            or not isinstance(body.get('plugin_id'), str)
            or not re.fullmatch(KEY_PATTERN, body['plugin_id'])
            or not isinstance(body.get('version'), str)
            or not 1 <= len(body['version']) <= 80):
        return JSONResponse(status_code=422,
                            content={'detail': '插件市场预检请求无效', 'code': 'invalid_request'})
    try:
        return await run_in_threadpool(market.preflight, body['plugin_id'], body['version'])
    except MarketError as exc:
        return _market_error(exc)


@router.get('/api/discovery/rankings/first-page')
def ranking_first_page(source: str = Query(default='javdb', max_length=200),
                       period: str = Query(default='monthly', max_length=32)):
    try:
        snapshot = rankings.first_page(source, period)
        complete = rankings.peek(source, period)
    except RankingSelectionError as exc:
        raise HTTPException(422, str(exc)) from exc
    owned = inventory()

    def mark(chart):
        return {**chart, 'items': [owned.mark(item) for item in chart['items']]} if chart else None

    return {'snapshot': mark(snapshot), 'complete': mark(complete)}


def _verification_available(source, period):
    if source not in RANKING_SOURCE_PERIODS or period not in RANKING_SOURCE_PERIODS[source]:
        return None
    url = ranking_page_url(source, period)
    if not url:
        return None
    return {'available': True, 'source': source, 'period': period,
            'host': urlsplit(url).hostname or '', 'url': url}


def _attach_verification(chart):
    if chart.get('error_code') == 'challenge':
        available = _verification_available(chart.get('source', ''), chart.get('period'))
        if available:
            chart = {**chart, 'verification': available}
    return chart


# A manual browser reports failures as text or stable reason codes. Keep site
# stalls, desktop/browser failures, login, empty, timeout, permission and
# cancellation distinct instead of collapsing every restore error into one
# opaque "verification failed" state.
_BROWSER_ERROR_CODES = {
    'stalled': ('failed', 'stalled'),
    'empty_stalled': ('failed', 'connection'),
    'connection_lost': ('failed', 'connection'),
    'navigation_failed': ('failed', 'connection'),
    'browser_start': ('failed', 'browser_start'),
    'browser_error': ('failed', 'browser_error'),
    'redirect': ('failed', 'redirect'),
    'page_too_large': ('failed', 'verify_failed'),
    'timeout': ('expired', 'timeout'),
    'cancelled': ('cancelled', 'cancelled'),
    'scope_closed': ('cancelled', 'cancelled'),
}
_VERIFICATION_FAILURES = (
    ('cancelled', 'cancelled', ('取消',)),
    ('expired', 'timeout', ('超时',)),
    ('expired', 'expired', ('过期', '失效', '不存在')),
    ('failed', 'login', ('登录',)),
    ('failed', 'stalled', ('没有可操作控件', '页面长时间没有进展', '一直停在', '停滞')),
    ('failed', 'connection', ('连接异常', '连接可能已中断', '没有返回页面内容', '连接中断')),
    ('failed', 'browser_start', ('浏览器组件不可用', '需要容器的 Chromium', '人工验证需要更新后的 Web 面板', '容器缺少浏览器')),
    ('failed', 'browser_error', ('浏览器启动或操作失败', '浏览器环境')),
    ('failed', 'empty', ('空页面', '空白', '没有内容')),
    ('failed', 'permission', ('权限', '订阅', '付费')),
    ('failed', 'redirect', ('跳转', '其他网站')),
)


def _verification_failure(message, code=''):
    mapped = _BROWSER_ERROR_CODES.get(str(code or '').strip().lower())
    if mapped:
        return mapped
    text = str(message or '')
    for state, code, words in _VERIFICATION_FAILURES:
        if any(word in text for word in words):
            return state, code
    return 'failed', 'verify_failed'


def _supersede_verifications(source, period, chart):
    """A newer normal page wins over a waiting manual verification."""
    if not source or not period or chart.get('stale') or chart.get('error'):
        return
    try:
        fetched = datetime.fromisoformat(str(chart.get('fetched_at') or '')).timestamp()
    except ValueError:
        return
    with _ranking_verification_lock:
        records = [record for record in _ranking_verifications.values()
                   if record['source'] == source and record['period'] == period
                   and record['state'] not in _RANKING_VERIFICATION_TERMINAL
                   and record.get('started_clock', 0) < fetched]
    for record in records:
        record['cancel'].set()
        if record['session_id']:
            try:
                manual_manager.cancel(record['session_id'])
            except Exception:
                pass
        _finish_verification(record, 'done')


def _verification_public(record):
    state = record['state']
    terminal = state in _RANKING_VERIFICATION_TERMINAL
    phase = record.get('phase', '')
    if terminal:
        phase = 'ready' if state == 'done' else ('failed' if state == 'failed' else 'ended')
    reason = record.get('terminal_reason', '')
    if not reason and state in ('failed', 'expired', 'cancelled'):
        reason = record['error_code'] or state
    return {'id': record['id'], 'operation_id': record.get('operation_id') or record['id'],
            'state': state, 'source': record['source'], 'period': record['period'],
            'page': 1, 'host': record['host'], 'session_id': record['session_id'],
            'started_at': utc_time(record['created_at']), 'expires_at': utc_time(record['expires_at']),
            'version': record.get('version', ''), 'import_scope': record.get('import_scope', ''),
            'phase': phase, 'viewable': False if terminal else bool(record.get('viewable', False)),
            'needs_interaction': False if terminal else bool(record.get('needs_interaction', False)),
            'terminal_reason': reason, 'error': record['error'], 'error_code': record['error_code']}


def _finish_verification(record, state, error='', error_code=''):
    with _ranking_verification_lock:
        if record['state'] in _RANKING_VERIFICATION_TERMINAL:
            return
        record.update(state=state, error=error, error_code=error_code)
        if state in ('failed', 'expired', 'cancelled'):
            record['terminal_reason'] = error_code or record.get('terminal_reason') or state
    try:
        manual_manager.close_scope(record['scope'])
    except Exception:
        pass


def _scope_session(record):
    """The active browser session of this verification scope, if any."""
    try:
        sessions = manual_manager.status()
    except Exception:
        return None
    for session in sessions:
        if session.get('scope') != record['scope']:
            continue
        if session.get('phase') in ('ended', 'failed') or session.get('status') == 'ended':
            continue
        return session
    return None


def _normal_won(record):
    newest = rankings.stored_timestamp(record['source'], record['period'])
    return newest is not None and newest > record.get('started_clock', 0)


def _verification_page(record, token, url, timeout, cookies, proxy):
    """Read one more board page in the same browser scope without new prompt."""
    job = manual_manager.start(token, url, timeout, cookies, proxy)
    job_id = job.get('job_id') if isinstance(job, dict) else ''
    if not isinstance(job_id, str) or not job_id:
        raise ValueError('人工验证浏览器未返回续取请求')
    deadline = time.monotonic() + timeout + 2
    while time.monotonic() < deadline:
        if record['cancel'].is_set() or record['state'] in _RANKING_VERIFICATION_TERMINAL:
            session = _scope_session(record)
            if session and session.get('id'):
                try:
                    manual_manager.cancel(session['id'])
                except Exception:
                    pass
            raise ValueError('人工验证已取消')
        result = manual_manager.result(token, job_id)
        state = result.get('state')
        if state == 'done':
            payload = result.get('result') or {}
            if not isinstance(payload, dict):
                raise ValueError('人工验证未返回有效页面')
            return payload
        if state == 'error':
            raise ValueError(str(result.get('error') or '后续榜单页面读取失败'))
        session = _scope_session(record)
        if session and (session.get('needs_interaction') is True
                        or (session.get('status') == 'waiting'
                            and session.get('phase') in (None, 'waiting'))):
            # A second challenge means the verified site session is no longer
            # usable; do not hold the exclusive desktop waiting for another click.
            try:
                manual_manager.cancel(session['id'])
            except Exception:
                pass
            raise ValueError('后续榜单页面再次要求人工验证，已停止续取')
        time.sleep(.25)
    raise ValueError('后续榜单页面读取超时')


def _continue_verification(record, page_rows, cookies, proxy):
    """Fetch remaining pages of a paged board in the same verified browser.

    Returns ``(complete, rows, note)``. A bounded failure keeps the first-page
    snapshot and leaves the previous complete board untouched.
    """
    source, period = record['source'], record['period']
    seen = {row['code'] for row in page_rows}
    rows = list(page_rows)
    page_size = RANKING_PAGE_SIZE.get(source, 0)
    max_pages = RANKING_MAX_PAGES.get(source, 1)
    deadline = time.monotonic() + min(
        RANKING_VERIFICATION_CONTINUE_SECONDS,
        max(1.0, record['expires_at'] - time.time() - 5))
    page = 2
    note = ''
    complete = False
    while page <= max_pages:
        if record['cancel'].is_set() or record['state'] in _RANKING_VERIFICATION_TERMINAL:
            return False, rows, '人工验证已取消'
        if _normal_won(record):
            return False, rows, ''
        if time.monotonic() >= deadline:
            note = f'仅恢复首页，第 {page} 页续取超出时间预算'
            break
        remaining = deadline - time.monotonic()
        timeout = max(1.0, min(RANKING_VERIFICATION_PAGE_SECONDS, remaining))
        url = ranking_page_url(source, period, page)
        try:
            payload = _verification_page(record, record['token'], url, timeout, cookies, proxy)
            page_rows = rankings.verified_page_rows(
                source, period, payload.get('response', ''), url=payload.get('url', ''),
                page=page, allow_empty=True)
        except (SourceError, RankingSelectionError):
            note = f'仅恢复首页，第 {page} 页未通过校验'
            break
        except ValueError as exc:
            message = str(exc)
            if '取消' in message:
                note = '人工验证已取消'
            else:
                note = f'仅恢复首页，第 {page} 页续取未完成'
            break
        except Exception:
            note = f'仅恢复首页，第 {page} 页续取未完成'
            break
        fresh = [row for row in page_rows if row['code'] not in seen]
        if not fresh:
            complete = True
            break
        for row in fresh:
            seen.add(row['code'])
        rows.extend(fresh)
        if len(page_rows) < page_size or page >= max_pages:
            complete = True
            break
        page += 1
    else:
        complete = True
    return complete, rows, note


def _complete_verification(record, payload, cookies=None, proxy=''):
    """Restore the verified board once unless a newer normal read already won."""
    with _ranking_verification_lock:
        if record['state'] in _RANKING_VERIFICATION_TERMINAL:
            return
    source, period = record['source'], record['period']
    content = payload.get('response', '')
    final_url = payload.get('url', '')
    try:
        page_rows = rankings.verified_page_rows(source, period, content, url=final_url, page=1)
    except SourceError as exc:
        with _ranking_verification_lock:
            if record['state'] not in _RANKING_VERIFICATION_TERMINAL:
                record.update(state='failed', error=str(exc), error_code=exc.code or 'verify_failed')
        try:
            manual_manager.close_scope(record['scope'])
        except Exception:
            pass
        return
    except RankingSelectionError as exc:
        with _ranking_verification_lock:
            if record['state'] not in _RANKING_VERIFICATION_TERMINAL:
                record.update(state='failed', error=str(exc), error_code='unsupported')
        try:
            manual_manager.close_scope(record['scope'])
        except Exception:
            pass
        return
    except Exception:
        with _ranking_verification_lock:
            if record['state'] not in _RANKING_VERIFICATION_TERMINAL:
                record.update(state='failed', error='人工验证页面写入失败，请重试', error_code='verify_failed')
        try:
            manual_manager.close_scope(record['scope'])
        except Exception:
            pass
        return

    complete = source not in PAGED_SOURCES
    rows = page_rows
    note = ''
    if source in PAGED_SOURCES and not _normal_won(record):
        complete, rows, note = _continue_verification(record, page_rows, cookies or {}, proxy)
    with _ranking_verification_lock:
        if record['state'] in _RANKING_VERIFICATION_TERMINAL:
            return
        if record['cancel'].is_set():
            return
        if _normal_won(record):
            record.update(state='done', error='', error_code='', import_scope='full')
        else:
            try:
                if complete and source in PAGED_SOURCES:
                    chart = rankings.import_verified_board(
                        source, period, rows, url=final_url,
                        not_before=record.get('started_clock', 0),
                        operation_id=record.get('operation_id') or record['id'])
                else:
                    chart = rankings.import_verified(
                        source, period, content, url=final_url, page=1,
                        not_before=record.get('started_clock', 0),
                        operation_id=record.get('operation_id') or record['id'])
            except SourceError as exc:
                record.update(state='failed', error=str(exc), error_code=exc.code or 'verify_failed')
            except RankingSelectionError as exc:
                record.update(state='failed', error=str(exc), error_code='unsupported')
            except Exception:
                record.update(state='failed', error='人工验证页面写入失败，请重试', error_code='verify_failed')
            else:
                imported_scope = 'full' if (source not in PAGED_SOURCES or complete) else 'first_page'
                record.update(state='done', error=note, error_code='partial' if note else '',
                              version=(chart or {}).get('version', ''), import_scope=imported_scope)
    try:
        manual_manager.close_scope(record['scope'])
    except Exception:
        pass


def _run_verification(record, cookies=None, proxy=''):
    try:
        deadline = time.monotonic() + RANKING_VERIFICATION_TTL + 20
        while time.monotonic() < deadline:
            if record['cancel'].is_set():
                _finish_verification(record, 'cancelled', '人工验证已取消', 'cancelled')
                return
            session = _scope_session(record)
            if session:
                # v2 managers expose phase/viewable/needs_interaction; older
                # managers only expose status. Normalize the legacy shape
                # instead of reporting an interactive session as opening.
                phase = str(session.get('phase') or '')
                if not phase:
                    legacy = str(session.get('status') or '')
                    phase = legacy if legacy in (
                        'queued', 'starting', 'opening', 'waiting', 'verifying', 'ready',
                        'ended', 'failed') else 'opening'
                interactive = phase in ('waiting', 'verifying')
                viewable = session.get('viewable')
                needs_interaction = session.get('needs_interaction')
                try:
                    session_expires = float(session.get('expires_at') or 0.0)
                except (TypeError, ValueError):
                    session_expires = 0.0
                with _ranking_verification_lock:
                    record['session_id'] = session.get('id') or record['session_id']
                    record['phase'] = phase
                    record['viewable'] = viewable if isinstance(viewable, bool) else interactive
                    record['needs_interaction'] = (
                        needs_interaction if isinstance(needs_interaction, bool) else interactive)
                    record['terminal_reason'] = str(session.get('terminal_reason') or '')
                    if record['state'] == 'starting':
                        record['state'] = 'waiting'
                    if session_expires > float(record.get('expires_at') or 0.0):
                        record['expires_at'] = session_expires
                if session_expires > time.time():
                    deadline = max(deadline, time.monotonic() + session_expires - time.time() + 20)
            try:
                result = manual_manager.result(record['token'], record['job_id'])
            except ValueError as exc:
                state, code = _verification_failure(str(exc))
                _finish_verification(record, state, str(exc), code)
                return
            state = result.get('state')
            if state == 'done':
                _complete_verification(record, result.get('result') or {}, cookies, proxy)
                return
            if state == 'error':
                message = str(result.get('error') or '人工验证失败')
                state, code = _verification_failure(message, result.get('error_code') or '')
                _finish_verification(record, state, message, code)
                return
            with _ranking_verification_lock:
                if record['state'] in ('starting', 'waiting'):
                    record['state'] = 'verifying' if record['session_id'] else 'waiting'
            time.sleep(.4)
        _finish_verification(record, 'expired', '人工验证等待超时', 'timeout')
    except Exception:
        _finish_verification(record, 'failed', '人工验证恢复失败，请重试', 'verify_failed')
    finally:
        with _ranking_verification_lock:
            finished = record['state'] in _RANKING_VERIFICATION_TERMINAL
        if not finished:
            _finish_verification(record, 'failed', '人工验证未完成，请重试', 'verify_failed')


@router.post('/api/discovery/rankings/verification', status_code=202,
             dependencies=[Depends(require_admin)])
def start_ranking_verification(body: RankingVerificationBody):
    if body.source not in RANKING_SOURCE_PERIODS or body.period not in RANKING_SOURCE_PERIODS[body.source]:
        raise HTTPException(422, '该来源不支持人工验证')
    url = ranking_page_url(body.source, body.period)
    if not url:
        raise HTTPException(422, '该来源没有可验证的榜单地址')
    host = urlsplit(url).hostname or ''
    now = time.time()
    request_id = secrets.token_urlsafe(12)
    record = {'id': request_id, 'operation_id': request_id, 'source': body.source, 'period': body.period,
              'url': url, 'host': host, 'scope': '', 'token': '', 'job_id': '',
              'session_id': '', 'state': 'starting', 'error': '', 'error_code': '',
              'version': '', 'created_at': now, 'started_clock': rankings.clock(),
              'expires_at': now + RANKING_VERIFICATION_TTL, 'cancel': threading.Event()}
    # Reserve the source/period before touching the browser so two concurrent
    # starts cannot open two desktops for the same board.
    with _ranking_verification_lock:
        shared = next((value for value in _ranking_verifications.values()
                       if value['source'] == body.source and value['period'] == body.period
                       and value['state'] not in _RANKING_VERIFICATION_TERMINAL), None)
        if shared is not None:
            return _verification_public(shared)
        cutoff = now - 3600
        for key in [key for key, value in _ranking_verifications.items()
                    if value['state'] in _RANKING_VERIFICATION_TERMINAL
                    and value['expires_at'] < cutoff]:
            _ranking_verifications.pop(key, None)
        _ranking_verifications[record['id']] = record
    scope = ''
    try:
        cookies, _ = _cookiecloud_cookies(url)
        scope = 'discovery:' + secrets.token_urlsafe(18)
        env = manual_manager.register_scope(scope, RANKING_VERIFICATION_TTL)
        token = env['JAVSP_MANUAL_BROWSER_TOKEN']
        job = manual_manager.start(token, url, RANKING_VERIFICATION_TTL, cookies, '')
    except Exception as exc:
        with _ranking_verification_lock:
            _ranking_verifications.pop(record['id'], None)
        if scope:
            try:
                manual_manager.close_scope(scope)
            except Exception:
                pass
        raise HTTPException(409, str(exc) or '人工验证浏览器无法启动') from None
    with _ranking_verification_lock:
        record.update(scope=scope, token=token, job_id=job['job_id'])
    threading.Thread(target=_run_verification, args=(record, cookies, ''), daemon=True).start()
    return _verification_public(record)


@router.get('/api/discovery/rankings/verification/{verification_id}',
            dependencies=[Depends(require_admin)])
def ranking_verification(verification_id: str):
    with _ranking_verification_lock:
        record = _ranking_verifications.get(verification_id)
    if not record:
        raise HTTPException(404, '人工验证请求不存在或已清理')
    return _verification_public(record)


@router.delete('/api/discovery/rankings/verification/{verification_id}',
               dependencies=[Depends(require_admin)])
def cancel_ranking_verification(verification_id: str):
    with _ranking_verification_lock:
        record = _ranking_verifications.get(verification_id)
        if not record:
            raise HTTPException(404, '人工验证请求不存在或已清理')
        if record['state'] in _RANKING_VERIFICATION_TERMINAL:
            return _verification_public(record)
    record['cancel'].set()
    if record['session_id']:
        manual_manager.cancel(record['session_id'])
    _finish_verification(record, 'cancelled', '人工验证已取消', 'cancelled')
    return _verification_public(record)


@router.get('/api/discovery/rankings')
def ranking(source: str = Query(default='javdb', max_length=200),
            period: str | None = Query(default=None, max_length=32), refresh: bool = False):
    try:
        chart = rankings.get(source, period, refresh=refresh)
    except RankingSelectionError as exc:
        raise HTTPException(422, str(exc)) from exc
    except SourceError as exc:
        if exc.code == 'challenge' and source in RANKING_SOURCE_PERIODS:
            resolved = period or (rankings.source_periods(source) or ('',))[0]
            chart = {'source': source, 'period': resolved, 'source_url': rankings.chart_url(source, resolved),
                     'error': str(exc), 'error_code': 'challenge', 'stale': False, 'fetched_at': None,
                     'failed_at': utc_time(time.time()), 'items': [], 'is_complete': False}
            return _attach_verification(chart)
        raise HTTPException(502, str(exc)) from exc
    _supersede_verifications(chart.get('source', ''), chart.get('period', ''), chart)
    owned = inventory()
    chart = _attach_verification(chart)
    return {**chart, 'items': [owned.mark(item) for item in chart['items']]}


@router.get('/api/discovery')
def discover(source: str = Query(default='javdb', max_length=200),
             period: str | None = Query(default=None, max_length=32), refresh: bool = False):
    owned = inventory()
    records, _ = subscriptions.snapshot()
    seen = set()

    def section(items):
        result = []
        for item in items:
            if item['code'] not in seen:
                result.append(owned.mark(item))
                seen.add(item['code'])
                if len(result) == 12:
                    break
        return result

    local = section(owned.recent)
    active = [row for row in records.values() if not row['paused']]
    releases = section(sorted((item for row in active for item in row['items']),
                              key=lambda item: (item['released_at'], item['code']), reverse=True))
    try:
        chart = rankings.get(source, period, refresh=refresh)
    except RankingSelectionError as exc:
        raise HTTPException(422, str(exc)) from exc
    except SourceError as exc:
        if period is None:
            period = (rankings.source_periods(source) or ('',))[0]
        chart = {'source': source, 'period': period, 'source_url': rankings.chart_url(source, period),
                 'error': str(exc), 'error_code': getattr(exc, 'code', ''), 'stale': False,
                 'fetched_at': None, 'failed_at': utc_time(time.time()), 'items': []}
    else:
        _supersede_verifications(chart.get('source', ''), chart.get('period', ''), chart)
    chart = _attach_verification(chart)
    board = {**chart, 'items': section(chart['items'])}
    return {'local': local, 'subscriptions': releases, 'ranking': board,
            'subscription_errors': [{'name': row['name'], 'error': row['last_error']} for row in active if row['last_error']]}


@router.get('/api/subscriptions')
def list_subscriptions():
    records, pending = subscriptions.snapshot()
    if not records:
        return {'refreshing': False, 'items': []}
    owned = inventory()
    return {'refreshing': bool(pending), 'items': [public_row(row, owned, pending) for row in records.values()]}


@router.get('/api/subscriptions/actors')
def find_actors(query: str = Query(min_length=1, max_length=120)):
    value = query.strip()
    if not value:
        raise HTTPException(422, '请输入演员名')
    try:
        return {'items': catalog.actors(value)}
    except SourceError as exc:
        raise HTTPException(502, str(exc)) from exc
    except ValueError as exc:
        raise HTTPException(422, str(exc)) from exc


@router.post('/api/subscriptions/refresh', status_code=202)
def refresh_subscriptions():
    return {'refreshing': subscriptions.enqueue() is not None}


@router.post('/api/subscriptions', status_code=201)
def create_subscription(body: CreateSubscription):
    url = ''
    if body.kind == 'film':
        value = normalize_code(body.value)
        if not value:
            raise HTTPException(422, '请输入完整的影片番号，例如 ABC-123 或 FC2-PPV-1234567')
        name = value
    else:
        value = body.value.strip()
        if value.startswith(JAVDB + '/actors/'):
            value = urlsplit(value).path.removeprefix('/actors/').rstrip('/')
        if not ACTOR_ID.fullmatch(value):
            raise HTTPException(422, '请选择演员搜索结果，或输入有效的 JavDB 演员链接')
        try:
            actor, _ = catalog.actor(value)
        except SourceError as exc:
            if exc.status == 404:
                raise HTTPException(422, '无法识别演员，请从搜索结果选择或检查演员链接') from exc
            raise HTTPException(502, str(exc)) from exc
        name, url = actor['name'], actor['url']
    row = subscriptions.create(body.kind, value, name, url)
    if row is None:
        raise HTTPException(409, '该影片或演员已订阅')
    return public_row(row, inventory(), ())


@router.get('/api/subscriptions/{subscription_id}')
def subscription_status(subscription_id: str):
    records, pending = subscriptions.snapshot()
    if subscription_id not in records:
        raise HTTPException(404, '订阅不存在')
    return public_row(records[subscription_id], inventory(), pending)


@router.patch('/api/subscriptions/{subscription_id}')
def update_subscription(subscription_id: str, body: PauseSubscription):
    if subscriptions.modify(subscription_id, paused=body.paused) is None:
        raise HTTPException(404, '订阅不存在')
    return subscription_status(subscription_id)


@router.delete('/api/subscriptions/{subscription_id}')
def delete_subscription(subscription_id: str):
    if subscriptions.modify(subscription_id) is None:
        raise HTTPException(404, '订阅不存在')
    return {'ok': True}
