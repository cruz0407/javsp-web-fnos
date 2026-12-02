"""Authenticated next-workspace discovery and subscription endpoints."""
from typing import Literal
from urllib.parse import urlsplit

from fastapi import APIRouter, Depends, HTTPException, Query
from pydantic import BaseModel, Field

from . import library, storage
from .auth import current_user, require_admin
from .discovery import (ACTOR_ID, JAVDB, Inventory, RankingCache, RankingSelectionError,
                        SourceError, WebCatalog, normalize_code, ranking_url)
from .sakura_host import PluginError, configured_host
from .subscriptions import Subscriptions, public_row

router = APIRouter(dependencies=[Depends(current_user)])
catalog = WebCatalog()
plugin_host = configured_host()
rankings = RankingCache(storage.DATA_DIR / 'rankings-cache.json', plugin_host=plugin_host)
subscriptions = Subscriptions(storage.DATA_DIR / 'subscriptions.json', catalog, plugin_host=plugin_host)


class CreateSubscription(BaseModel):
    kind: Literal['film', 'actor']
    value: str = Field(min_length=1, max_length=250)


class PauseSubscription(BaseModel):
    paused: bool


def inventory():
    items, _ = library.local_catalog()
    return Inventory(items)


def schedule_tick():
    subscriptions.enqueue(due_only=True)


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
        period = ('daily' if source in ('javdb', 'fc2') else '') if period is None else period
        chart = {'source': source, 'period': period, 'source_url': ranking_url(source, period),
                 'error': str(exc), 'stale': False, 'fetched_at': None, 'items': []}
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
