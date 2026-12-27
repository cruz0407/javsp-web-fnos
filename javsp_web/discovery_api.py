"""Authenticated next-workspace discovery and subscription endpoints."""
from contextlib import suppress
from datetime import datetime
import re
import secrets
import threading
import time
from typing import Any, Literal
from urllib.parse import urlsplit

from fastapi import APIRouter, Depends, File, HTTPException, Query, Request, UploadFile
from fastapi.responses import JSONResponse
from pydantic import BaseModel, ConfigDict, Field
from starlette.concurrency import run_in_threadpool

from . import javranking, library, sakura_install, storage
from .auth import current_user, require_admin
from .browser_manager import manager as manual_manager
from .discovery import (ACTOR_ID, JAVDB, Inventory, PAGED_SOURCES, RANKING_MAX_PAGES,
                        RANKING_PAGE_SIZE, RANKING_SOURCE_PERIODS, RankingCache,
                        RankingSelectionError, SourceError, WebCatalog, _cookiecloud_cookies,
                        normalize_code, ranking_page_url, utc_time)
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


class RankingVerificationBody(BaseModel):
    model_config = ConfigDict(extra='forbid', strict=True)
    confirmed: bool
    source: str = Field(min_length=1, max_length=200)
    period: str = Field(min_length=1, max_length=32)


RANKING_VERIFICATION_TTL = 300
RANKING_VERIFICATION_CONTINUE_SECONDS = 25.0
RANKING_VERIFICATION_PAGE_SECONDS = 15.0
_RANKING_VERIFICATION_TERMINAL = ('done', 'expired', 'cancelled', 'failed')
_ranking_verifications: dict[str, dict[str, Any]] = {}
_ranking_verification_lock = threading.Lock()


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
    return {'available': True, 'state': 'pending_confirmation', 'source': source, 'period': period,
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


def _release_scope(scope):
    if scope:
        with suppress(Exception):
            manual_manager.close_scope(scope)


def _finish_verification(record, state, error='', error_code=''):
    with _ranking_verification_lock:
        if record['state'] in _RANKING_VERIFICATION_TERMINAL:
            return
        record.update(state=state, error=error, error_code=error_code)
        if state in ('failed', 'expired', 'cancelled'):
            record['terminal_reason'] = error_code or record.get('terminal_reason') or state
    _release_scope(record['scope'])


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
            record['last_read_at'] = time.time()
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
    # The moment this round's latest successful page came back from the browser.
    # A refresh failure recorded before it belongs to the same/older round and is
    # superseded by this verified read; a later failure is a newer round.
    record['last_read_at'] = time.time()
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
                page_read_at = float(record.get('last_read_at') or time.time())
                if complete and source in PAGED_SOURCES:
                    chart = rankings.import_verified_board(
                        source, period, rows, url=final_url,
                        not_before=record.get('started_clock', 0),
                        page_read_at=page_read_at,
                        operation_id=record.get('operation_id') or record['id'])
                else:
                    chart = rankings.import_verified(
                        source, period, content, url=final_url, page=1,
                        not_before=record.get('started_clock', 0),
                        page_read_at=page_read_at,
                        operation_id=record.get('operation_id') or record['id'])
            except SourceError as exc:
                record.update(state='failed', error=str(exc), error_code=exc.code or 'verify_failed')
            except RankingSelectionError as exc:
                record.update(state='failed', error=str(exc), error_code='unsupported')
            except Exception:
                record.update(state='failed', error='人工验证页面写入失败，请重试', error_code='verify_failed')
            else:
                imported_scope = ((chart or {}).get('import_scope')
                                  or ('full' if (source not in PAGED_SOURCES or complete) else 'first_page'))
                record.update(state='done', error=note, error_code='partial' if note else '',
                              version=(chart or {}).get('version', ''), import_scope=imported_scope)
    _release_scope(record['scope'])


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


def _active_verification_locked(source, period):
    return next((value for value in _ranking_verifications.values()
                 if value['source'] == source and value['period'] == period
                 and value['state'] not in _RANKING_VERIFICATION_TERMINAL), None)


def _begin_ranking_verification(source, period):
    """Start or join one board's browser session after explicit confirmation."""
    if source not in RANKING_SOURCE_PERIODS or period not in RANKING_SOURCE_PERIODS[source]:
        raise HTTPException(422, '该来源不支持人工验证')
    url = ranking_page_url(source, period)
    if not url:
        raise HTTPException(422, '该来源没有可验证的榜单地址')
    host = urlsplit(url).hostname or ''
    now = time.time()
    request_id = secrets.token_urlsafe(12)
    record = {'id': request_id, 'operation_id': request_id, 'source': source, 'period': period,
              'url': url, 'host': host, 'scope': '', 'token': '', 'job_id': '',
              'session_id': '', 'state': 'starting', 'error': '', 'error_code': '',
              'version': '', 'created_at': now, 'started_clock': rankings.clock(),
              'expires_at': now + RANKING_VERIFICATION_TTL, 'cancel': threading.Event()}
    # Reserve the source/period before touching the browser so two concurrent
    # starts cannot open two desktops for the same board.
    with _ranking_verification_lock:
        shared = _active_verification_locked(source, period)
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
        if record['cancel'].is_set():
            _release_scope(scope)
            return _verification_public(record)
        job = manual_manager.start(token, url, RANKING_VERIFICATION_TTL, cookies, '')
    except Exception as exc:
        with _ranking_verification_lock:
            _ranking_verifications.pop(record['id'], None)
        _release_scope(scope)
        raise HTTPException(409, str(exc) or '人工验证浏览器无法启动') from None
    with _ranking_verification_lock:
        stopped = record['cancel'].is_set() or record['state'] in _RANKING_VERIFICATION_TERMINAL
        if not stopped:
            record.update(scope=scope, token=token, job_id=job['job_id'])
    if stopped:
        # A joined tab cancelled before the scope was published to the registry.
        _release_scope(scope)
        return _verification_public(record)
    threading.Thread(target=_run_verification, args=(record, cookies, ''), daemon=True).start()
    return _verification_public(record)


@router.post('/api/discovery/rankings/verification', status_code=202,
             dependencies=[Depends(require_admin)])
def start_ranking_verification(body: RankingVerificationBody):
    if not body.confirmed:
        raise HTTPException(422, '请先确认启动手动验证')
    return _begin_ranking_verification(body.source, body.period)


def _auto_verification_payload(public):
    """Session pointer embedded in a challenge chart for an auto refresh."""
    return {'auto': True, 'id': public['id'], 'operation_id': public.get('operation_id') or public['id'],
            'state': public.get('state') or '', 'phase': public.get('phase') or '',
            'page': public.get('page') or 1, 'session_id': public.get('session_id') or '',
            'viewable': bool(public.get('viewable')), 'needs_interaction': bool(public.get('needs_interaction')),
            'started_at': public.get('started_at') or '', 'expires_at': public.get('expires_at') or '',
            'version': public.get('version') or '', 'import_scope': public.get('import_scope') or '',
            'terminal_reason': public.get('terminal_reason') or '',
            'error': public.get('error') or '', 'error_code': public.get('error_code') or ''}


def _maybe_auto_verify(chart):
    """Refresh may rejoin a confirmed session, but never create one."""
    if chart.get('error_code') != 'challenge':
        return chart
    available = chart.get('verification')
    if not isinstance(available, dict) or not available.get('available'):
        return chart
    with _ranking_verification_lock:
        shared = _active_verification_locked(chart['source'], chart['period'])
        if shared is None:
            return chart
        public = _verification_public(shared)
    return {**chart, 'verification': {**available, **_auto_verification_payload(public)}}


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
            period: str | None = Query(default=None, max_length=32), refresh: bool = False,
            user: dict = Depends(current_user)):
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
            chart = _attach_verification(chart)
            if refresh and user.get('role') == 'admin':
                chart = _maybe_auto_verify(chart)
            return chart
        raise HTTPException(502, str(exc)) from exc
    _supersede_verifications(chart.get('source', ''), chart.get('period', ''), chart)
    owned = inventory()
    chart = _attach_verification(chart)
    if refresh and user.get('role') == 'admin':
        chart = _maybe_auto_verify(chart)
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
