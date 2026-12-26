"""「飞牛同步」控制页与 API（把 fnos-nfo-bridge 内嵌进 JavSP WEB）。"""
from __future__ import annotations

import re
import sqlite3
from typing import Any
from urllib.parse import urlsplit, urlunsplit

from fastapi import APIRouter, Body, Depends, HTTPException, Query
from fastapi.responses import RedirectResponse

from .auth import current_user, require_admin, require_operator
from .fnos_bridge import database, database_delete, manager
from .fnos_bridge import refresh as poster_refresh

router = APIRouter()

_REDACTED = "********"
_SENSITIVE_QUERY_KEY = re.compile(
    r"pass(?:word|wd)?|secret|token|api[_-]?key|access[_-]?key|credential|signature|auth",
    re.IGNORECASE,
)


def _redact_proxy_url(value: Any) -> Any:
    if not isinstance(value, str) or not value:
        return value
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
            (pair.split("=", 1)[0] + "=" + _REDACTED)
            if "=" in pair and _SENSITIVE_QUERY_KEY.search(pair.split("=", 1)[0])
            else pair
            for pair in query.split("&")
        )
    return urlunsplit((parts.scheme, netloc, parts.path, query, parts.fragment))


def _public_bridge_settings(settings: dict[str, Any], user: dict) -> dict[str, Any]:
    """Operators may use the bridge, but the proxy credential stays admin-only."""
    public = dict(settings or {})
    if user.get("role") != "admin" and "proxy" in public:
        public["proxy"] = _redact_proxy_url(public.get("proxy"))
    return public


def database_action(operation):
    try:
        return operation()
    except database.DatabaseError as exc:
        raise HTTPException(status_code=exc.status, detail=str(exc)) from exc


@router.get('/api/fnos-bridge/database/tables')
def database_tables(_: dict = Depends(require_admin)) -> dict:
    return database_action(lambda: database.list_tables(manager.settings().trim_db))


@router.get('/api/fnos-bridge/database/rows')
def database_rows(table: str = Query(max_length=200), q: str = Query(default='', max_length=500),
                  limit: int = Query(default=25, ge=1, le=100), offset: int = Query(default=0, ge=0, le=10000000),
                  sort: str = Query(default='', max_length=200), direction: str = Query(default='asc'),
                  _: dict = Depends(require_admin)) -> dict:
    return database_action(lambda: database.browse(manager.settings().trim_db,table,q,limit,offset,sort,direction))


@router.get('/api/fnos-bridge/database/record')
def database_record(table: str = Query(max_length=200), key: str = Query(max_length=500), _: dict = Depends(require_admin)) -> dict:
    return database_action(lambda: database.record(manager.settings().trim_db,table,key))


@router.patch('/api/fnos-bridge/database/record')
def database_save(payload: dict[str, Any] = Body(...), _: dict = Depends(require_admin)) -> dict:
    if set(payload) != {'table','key','revision','changes'} or not all(isinstance(payload.get(k),str) and len(payload[k])<=500 for k in ('table','key','revision')):
        raise HTTPException(status_code=400, detail='编辑请求格式不正确。')
    result = database_action(lambda: manager.edit_database(lambda path: database.update(path,**payload)))
    if result['changed']:
        manager.log('[INFO] 编辑 %s · 记录 %s · 操作者 %s · %s · 备份 %s' % (payload['table'], payload['key'], _.get('username',''), ', '.join(result['changed']), result['backup']))
    return result


@router.get('/api/fnos-bridge/database/delete-preview')
def database_delete_preview(table: str = Query(max_length=200), key: str = Query(max_length=500), _: dict = Depends(require_admin)) -> dict:
    return database_action(lambda: database_delete.preview(manager.settings().trim_db,table,key))


@router.delete('/api/fnos-bridge/database/record')
def database_delete_record(payload: dict[str, Any] = Body(...), _: dict = Depends(require_admin)) -> dict:
    if set(payload)!={'table','key','revision'} or not all(isinstance(v,str) and 0<len(v)<=500 for v in payload.values()):
        raise HTTPException(status_code=400, detail='删除请求格式不正确。')
    result=database_action(lambda:manager.edit_database(lambda path:database_delete.delete(path,**payload)))
    manager.log('[INFO] 删除数据库记录 %s · %s · 操作者 %s · 清理关联 %s 条 · 备份 %s' % (payload['table'],payload['key'],_.get('username',''),result['related_deleted'],result['backup']))
    return result


@router.get("/fnos-bridge")
def fnos_bridge_page() -> RedirectResponse:
    """Keep existing bookmarks working inside the unified application."""
    return RedirectResponse('/#fnos-bridge', headers={"Cache-Control": "no-store"})


@router.get("/api/fnos-bridge/status")
def fnos_bridge_status(user: dict = Depends(current_user)) -> dict:
    """Read-only: polling must never start, recover or enqueue a sync batch."""
    payload = manager.status()
    payload["settings"] = _public_bridge_settings(payload.get("settings") or {}, user)
    last_run = payload.get("last_run") or {}
    payload["thumb_audit_status"] = last_run.get("thumb_audit") or None
    return payload


@router.post("/api/fnos-bridge/run")
def fnos_bridge_run(payload: dict[str, Any] = Body(default={}), _: dict = Depends(current_user)) -> dict:
    manager.start()
    dry_run = bool(payload.get("dry_run")) if isinstance(payload, dict) else False
    requested = str(payload.get("mode") or "incremental").strip().lower() if isinstance(payload, dict) else "incremental"
    if requested not in ("incremental", "full"):
        raise HTTPException(status_code=400, detail="同步模式只能是增量或全库")
    run_mode = "full" if requested == "full" else "manual"
    result = manager.run_now(dry_run=dry_run, mode=run_mode)
    if not result.get("started"):
        raise HTTPException(status_code=409, detail=result.get("reason", "正在同步中"))
    return {"started": True, "dry_run": dry_run, "mode": run_mode,
            "scope": "full" if run_mode == "full" else "incremental"}


def poster_refresh_action(operation):
    try:
        return operation()
    except poster_refresh.RefreshError as exc:
        raise HTTPException(status_code=exc.status, detail=str(exc)) from exc
    except sqlite3.Error as exc:
        raise HTTPException(status_code=503, detail="飞牛数据库暂时不可用：%s" % exc) from exc
    except (OSError, ValueError) as exc:
        raise HTTPException(status_code=503, detail="飞牛封面强刷失败：%s" % exc) from exc


@router.get("/api/fnos-bridge/poster/status")
def fnos_poster_status(task_id: str = Query(min_length=1, max_length=300),
                       _: dict = Depends(current_user)) -> dict:
    """Read-only view of this film's fnOS poster reference and cache boundary."""
    return poster_refresh_action(lambda: poster_refresh.inspect(task_id))


@router.post("/api/fnos-bridge/poster/refresh")
def fnos_poster_refresh(payload: dict[str, Any] = Body(...),
                        _: dict = Depends(require_operator)) -> dict:
    """Force this one film's fnOS poster to a new versioned URL."""
    task_id = payload.get("task_id") if isinstance(payload, dict) else None
    if not isinstance(task_id, str) or not task_id.strip() or len(task_id) > 300:
        raise HTTPException(status_code=400, detail="缺少有效的影片标识。")
    return poster_refresh_action(lambda: poster_refresh.refresh(task_id.strip()))


@router.get("/api/fnos-bridge/logs")
def fnos_bridge_logs(limit: int = Query(default=200, ge=1, le=800), _: dict = Depends(current_user)) -> dict:
    return {"logs": manager.logs(limit)}


@router.get('/api/fnos-bridge/history')
def fnos_bridge_history(_: dict = Depends(current_user)) -> dict:
    return {'runs':manager.history()}


@router.get("/api/fnos-bridge/config")
def fnos_bridge_config(user: dict = Depends(current_user)) -> dict:
    settings = manager.settings()
    return {"settings": _public_bridge_settings(settings.to_dict(), user),
            "preflight": manager.preflight(settings)}


@router.put("/api/fnos-bridge/config")
def fnos_bridge_save_config(payload: dict[str, Any] = Body(...), user: dict = Depends(current_user)) -> dict:
    values = payload.get("settings") if isinstance(payload, dict) and "settings" in payload else payload
    if not isinstance(values, dict):
        raise HTTPException(status_code=400, detail="请求内容必须是 JSON 对象")
    settings, problems = manager.save_settings(values)
    if problems:
        raise HTTPException(status_code=400, detail="；".join(problems))
    manager.start()
    return {"settings": _public_bridge_settings(settings.to_dict(), user),
            "preflight": manager.preflight(settings)}
