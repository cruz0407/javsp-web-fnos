"""「飞牛同步」控制页与 API（把 fnos-nfo-bridge 内嵌进 JavSP WEB）。"""
from __future__ import annotations

import hashlib
from pathlib import Path
from typing import Any

from fastapi import APIRouter, Body, Depends, HTTPException, Query
from fastapi.responses import HTMLResponse

from .auth import current_user
from .fnos_bridge import manager

WEB_DIR = Path(__file__).resolve().parent / "web"
ASSET_VERSION = hashlib.sha256(
    b"".join(path.read_bytes() for path in sorted((WEB_DIR / "assets").iterdir()) if path.is_file())
).hexdigest()[:16]

router = APIRouter()


@router.get("/fnos-bridge", response_class=HTMLResponse)
def fnos_bridge_page() -> HTMLResponse:
    """控制页（未登录时会由页面脚本跳转到登录页）。"""
    document = (WEB_DIR / "fnos-bridge.html").read_text(encoding="utf-8").replace("__ASSET_VERSION__", ASSET_VERSION)
    return HTMLResponse(document, headers={"Cache-Control": "no-store"})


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
