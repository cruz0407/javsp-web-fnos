"""Authenticated channel-health API used by the Web health page."""
from __future__ import annotations

from fastapi import APIRouter, Depends, HTTPException
from pydantic import BaseModel

from . import source_health
from .auth import current_user, require_admin

router = APIRouter(prefix='/api/channel-health', tags=['channel-health'])


class ProbeBody(BaseModel):
    sources: list[str] | None = None
    preset_id: str | None = None


class HealthSettingsBody(BaseModel):
    auto_probe_enabled: bool | None = None
    probe_interval_seconds: int | None = None
    probe_timeout_seconds: int | None = None
    probe_concurrency: int | None = None
    cooldown_seconds: int | None = None
    cooldown_max_seconds: int | None = None


@router.get('', dependencies=[Depends(current_user)])
def channel_health(include_inactive: bool = True) -> dict:
    return source_health.snapshot(include_inactive=include_inactive)


@router.post('/probe', dependencies=[Depends(require_admin)])
def probe_channels(body: ProbeBody | None = None) -> dict:
    body = body or ProbeBody()
    try:
        rows = source_health.probe_all(
            [str(source) for source in (body.sources or [])] or None,
            preset_id=body.preset_id, force=True, origin='manual',
        )
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {
        'sources': rows,
        'summary': source_health.summary(),
        'settings': source_health.get_settings(),
    }


@router.post('/{source}/probe', dependencies=[Depends(require_admin)])
def probe_channel(source: str) -> dict:
    try:
        row = source_health.probe_source(source, force=True, origin='manual')
    except ValueError as exc:
        raise HTTPException(status_code=400, detail=str(exc)) from exc
    return {'source': row, 'summary': source_health.summary()}


@router.post('/reset', dependencies=[Depends(require_admin)])
def reset_channels() -> dict:
    source_health.reset_all()
    return source_health.snapshot(include_inactive=True)


@router.post('/{source}/reset', dependencies=[Depends(require_admin)])
def reset_channel(source: str) -> dict:
    row = source_health.reset_source(source)
    if row is None:
        raise HTTPException(status_code=400, detail='无效的渠道名称')
    return {'source': row, 'summary': source_health.summary()}


@router.put('/settings', dependencies=[Depends(require_admin)])
def update_health_settings(body: HealthSettingsBody) -> dict:
    values = {key: value for key, value in body.model_dump().items() if value is not None}
    source_health.update_settings(values)
    return source_health.snapshot(include_inactive=True)
