"""「飞牛同步」控制页与 API（把 fnos-nfo-bridge 内嵌进 JavSP WEB）。"""
from __future__ import annotations

from typing import Any

from fastapi import APIRouter, Body, Depends, HTTPException, Query
from fastapi.responses import RedirectResponse

from .auth import current_user
from .fnos_bridge import manager

router = APIRouter()


@router.get("/fnos-bridge")
def fnos_bridge_page() -> RedirectResponse:
    """Keep existing bookmarks working inside the unified application."""
    return RedirectResponse('/#fnos-bridge', headers={"Cache-Control": "no-store"})


@router.get("/api/fnos-bridge/status")
def fnos_bridge_status(_: dict = Depends(current_user)) -> dict:
    manager.start()
    return manager.status()


@router.post("/api/fnos-bridge/run")
def fnos_bridge_run(payload: dict[str, Any] = Body(default={}), _: dict = Depends(current_user)) -> dict:
    manager.start()
    dry_run = bool(payload.get("dry_run")) if isinstance(payload, dict) else False
    result = manager.run_now(dry_run=dry_run)
    if not result.get("started"):
        raise HTTPException(status_code=409, detail=result.get("reason", "正在同步中"))
    return {"started": True, "dry_run": dry_run}


@router.get("/api/fnos-bridge/logs")
def fnos_bridge_logs(limit: int = Query(default=200, ge=1, le=800), _: dict = Depends(current_user)) -> dict:
    return {"logs": manager.logs(limit)}


@router.get("/api/fnos-bridge/config")
def fnos_bridge_config(_: dict = Depends(current_user)) -> dict:
    settings = manager.settings()
    return {"settings": settings.to_dict(), "preflight": manager.preflight(settings)}


@router.put("/api/fnos-bridge/config")
def fnos_bridge_save_config(payload: dict[str, Any] = Body(...), _: dict = Depends(current_user)) -> dict:
    values = payload.get("settings") if isinstance(payload, dict) and "settings" in payload else payload
    if not isinstance(values, dict):
        raise HTTPException(status_code=400, detail="请求内容必须是 JSON 对象")
    settings, problems = manager.save_settings(values)
    if problems:
        raise HTTPException(status_code=400, detail="；".join(problems))
    manager.start()
    return {"settings": settings.to_dict(), "preflight": manager.preflight(settings)}
