"""Authenticated next-workspace discovery and subscription endpoints."""
import re
from typing import Any, Literal
from urllib.parse import urlsplit

from fastapi import APIRouter, Depends, File, HTTPException, Query, Request, UploadFile
from fastapi.responses import JSONResponse
from pydantic import BaseModel, ConfigDict, Field
from starlette.concurrency import run_in_threadpool

from . import javranking, library, sakura_install, storage
from .auth import current_user, require_admin
from .discovery import (ACTOR_ID, JAVDB, Inventory, RankingCache, RankingSelectionError,
                        SourceError, WebCatalog, normalize_code)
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
# boards join the same source list, cache keys, refresh path and UI.
ranking_providers = (javranking.JavRankingProvider(
    storage.DATA_DIR / 'javranking-awarded.json'),)
rankings = RankingCache(storage.DATA_DIR / 'rankings-cache.json', plugin_host=plugin_host,
                        providers=ranking_providers)
javranking_sync = javranking.JavRankingSync(storage.DATA_DIR / 'javranking-schedule.json', rankings)
subscriptions = Subscriptions(storage.DATA_DIR / 'subscriptions.json', catalog, plugin_host=plugin_host)


class CreateSubscription(BaseModel):
    kind: Literal['film', 'actor']
    value: str = Field(min_length=1, max_length=250)


class PauseSubscription(BaseModel):
    paused: bool


class JavRankingScheduleBody(BaseModel):
    enabled: bool
    cron: str = Field(default=javranking.DEFAULT_CRON, max_length=120)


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


@router.get('/api/discovery/rankings')
def ranking(source: str = Query(default='javdb', max_length=200),
            period: str | None = Query(default=None, max_length=32), refresh: bool = False):
    try:
        chart = rankings.get(source, period, refresh=refresh)
    except RankingSelectionError as exc:
        raise HTTPException(422, str(exc)) from exc
    except SourceError as exc:
        raise HTTPException(502, str(exc)) from exc
    owned = inventory()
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
                 'error': str(exc), 'stale': False, 'fetched_at': None, 'failed_at': None, 'items': []}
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
