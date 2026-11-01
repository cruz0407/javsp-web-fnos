"""刮削状态检查 API。"""
from __future__ import annotations

from typing import Any

from fastapi import APIRouter, Body, Depends, HTTPException

from .auth import current_user
from .scrape_status import inspect as inspect_scrape_status

router = APIRouter()


@router.post("/api/scrape-status")
def scrape_status_check(body: dict[str, Any] = Body(...), _: dict = Depends(current_user)) -> dict:
    path = str((body or {}).get("path") or "").strip()
    if not path:
        raise HTTPException(status_code=400, detail="请先选择要检查的路径")
    try:
        return inspect_scrape_status(path)
    except Exception as exc:  # noqa: BLE001
        raise HTTPException(status_code=400, detail=f"检查失败：{exc}") from exc
