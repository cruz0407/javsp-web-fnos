"""Preview and save DMM/FANZA copy from a film detail page."""
from __future__ import annotations

import logging

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel, Field

from . import copy_translate, media, movie_copy, tasks
from .auth import current_user

router = APIRouter()


class CopyFetchBody(BaseModel):
    translate: bool = False


class CopySaveBody(BaseModel):
    plot: str | None = Field(default=None, max_length=8000)
    original_plot: str | None = Field(default=None, max_length=8000)


def _film(task_id: str) -> dict:
    item = media.catalog_task(task_id) if task_id.startswith("media-") else tasks.get_task(task_id)
    if not item:
        raise HTTPException(status_code=404, detail="影片不存在")
    return item


def _metadata(item: dict) -> dict:
    meta = (item.get("progress") or {}).get("metadata")
    return meta if isinstance(meta, dict) else {}


def _actress(meta: dict) -> list[str]:
    value = meta.get("actress")
    if isinstance(value, str):
        return [value]
    return [str(name) for name in value or [] if str(name).strip()]


def _existing(item: dict, meta: dict) -> dict:
    override = item.get("metadata_override")
    return {
        "plot": str(meta.get("plot") or ""),
        "manual": bool(isinstance(override, dict) and override.get("plot")),
    }


@router.post("/api/tasks/{task_id}/copy/fetch")
def fetch_copy(task_id: str, body: CopyFetchBody, _: dict = Depends(current_user)) -> dict:
    item = _film(task_id)
    meta = _metadata(item)
    code = str(meta.get("dvdid") or "").strip()
    if not code:
        raise HTTPException(status_code=400, detail="影片缺少番号，无法抓取 DMM 文案")
    try:
        result = movie_copy.fetch_copy(code, str(item.get("preset_id") or "default"))
    except movie_copy.CopyError as exc:
        raise HTTPException(status_code=502, detail=str(exc)) from exc
    from .copy_crawlers import source_label, summarize_attempts
    result["source_label"] = source_label(str(result.get("source") or ""))
    result["attempts"] = list(getattr(result, "attempts", None) or [])
    result["attempt_summary"] = summarize_attempts(result["attempts"])
    engines = copy_translate.engines_for_item(item)
    result.update(translated=None, translation_error="", translation_engine="",
                  translation_engines=[str(engine.get("name") or "") for engine in engines],
                  existing=_existing(item, meta))
    if body.translate:
        try:
            translated, error, used = copy_translate.translate_values_with_engines(
                code, _actress(meta), {"plot": result["original"].get("plot", "")}, engines)
            result["translated"] = translated
            result["translation_error"] = error
            result["translation_engine"] = used
        except Exception:
            logging.exception('影片文案翻译失败')
            result["translation_error"] = "翻译服务处理失败，请查看服务日志"
    return result


@router.put("/api/tasks/{task_id}/copy")
def save_copy(task_id: str, body: CopySaveBody, _: dict = Depends(current_user)) -> dict:
    values = {"plot": body.plot.strip()} if body.plot and body.plot.strip() else {}
    if not values:
        raise HTTPException(status_code=400, detail="请选择要保存的简介")
    if body.original_plot and body.original_plot.strip():
        values["original_plot"] = body.original_plot.strip()
    if task_id.startswith("media-"):
        try:
            result = media.update_catalog_copy(task_id, values)
        except Exception as exc:
            raise HTTPException(status_code=400, detail="媒体库资料保存失败：" + media.connection_error(exc)) from exc
        return {"ok": True, "target": "media", "film_id": task_id, "nfo_path": "", **result}
    try:
        result = tasks.update_film_copy(task_id, values)
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    if result is None:
        raise HTTPException(status_code=404, detail="影片不存在")
    return {"ok": True, **result}
