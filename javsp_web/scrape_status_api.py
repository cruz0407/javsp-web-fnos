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
    selected=body.get('input_files')
    if selected is not None and (not isinstance(selected,list) or not 1<=len(selected)<=10000 or any(not isinstance(p,str) or not p.strip() or '\0' in p for p in selected)):
        raise HTTPException(status_code=400,detail='所选文件清单无效。')
    try:
        preset=body.get('preset_id')
        if preset:
            if not isinstance(preset,str) or len(preset)>128:raise ValueError('预设标识无效')
            from .tasks import _preset_config_data
            config,_=_preset_config_data(preset)
            return inspect_scrape_status(path,selected,config)
        return inspect_scrape_status(path, selected) if selected is not None else inspect_scrape_status(path)
    except Exception as exc:  # noqa: BLE001
        raise HTTPException(status_code=400, detail=f"检查失败：{exc}") from exc
