"""路径历史 API：按登录账号记住每个用途的上次位置与最近目录。"""
from __future__ import annotations

from typing import Any

from fastapi import APIRouter, Body, Depends, HTTPException

from .auth import current_user
from .path_history import HistoryError, load_history, record_path

router = APIRouter()


@router.get("/api/path-history")
def get_path_history(user: dict = Depends(current_user)) -> dict:
    return {"histories": load_history(user.get("username", ""))}


@router.put("/api/path-history")
def put_path_history(payload: dict[str, Any] = Body(...), user: dict = Depends(current_user)) -> dict:
    if not isinstance(payload, dict):
        raise HTTPException(status_code=400, detail="请求内容必须是 JSON 对象")
    try:
        record = record_path(user.get("username", ""), payload.get("key", ""), payload.get("path", ""))
    except HistoryError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {"key": payload.get("key"), **record}
