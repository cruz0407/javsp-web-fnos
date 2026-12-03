import hashlib
import re
import secrets
import threading
import time
from typing import Annotated

from fastapi import APIRouter, Depends, HTTPException, Request, Response
from pydantic import BaseModel, ConfigDict, Field, StringConstraints, field_validator

from . import library
from .auth import current_user, session_token_for
from .media import overview_libraries

router = APIRouter(prefix='/api/extension', dependencies=[Depends(current_user)])
Identifier = Annotated[str, StringConstraints(max_length=80)]
Label = Annotated[str, StringConstraints(strip_whitespace=True, min_length=1, max_length=120)]
_draft_lock = threading.Lock()
_drafts: dict[str, tuple[float, bytes, dict]] = {}


def normalize_identifier(value: str) -> str:
    code = value.strip().upper()
    fc2 = re.fullmatch(r'FC2[-_ ]*(?:PPV[-_ ]*)?(\d+)', code)
    return 'FC2-' + fc2[1] if fc2 else code


def validate_identifier(value: str) -> str:
    code = normalize_identifier(value)
    if not re.fullmatch(r'(?:[A-Z0-9]+[-_])+[A-Z0-9]*\d[A-Z0-9]*', code):
        raise ValueError('番号格式无效，请核对并修正，例如 ABC-123')
    return code


class OwnedBatch(BaseModel):
    ids: list[Identifier] = Field(min_length=1, max_length=200)


class BackfillMetadata(BaseModel):
    model_config = ConfigDict(extra='forbid', str_strip_whitespace=True)
    dvdid: Identifier
    title: str = Field(default='', max_length=1000)
    actress: list[Label] = Field(default_factory=list, max_length=100)
    genre: list[Label] = Field(default_factory=list, max_length=100)
    cover: str = Field(default='', max_length=512)

    @field_validator('dvdid')
    @classmethod
    def check_dvdid(cls, value: str) -> str:
        return validate_identifier(value)

    @field_validator('cover')
    @classmethod
    def check_cover(cls, value: str) -> str:
        if value and not re.fullmatch(r'https://c0[12]\.javdb\.com/[A-Za-z0-9/_.-]+', value):
            raise ValueError('封面请使用 JavDB 图片地址，或留空使用刮削结果')
        return value


@router.post('/owned')
def owned(body: OwnedBatch, response: Response) -> dict:
    try:
        requested = {validate_identifier(identifier) for identifier in body.ids}
    except ValueError as exc:
        raise HTTPException(422, str(exc)) from exc
    items, _, errors = library._collection(overview_libraries())
    if errors:
        raise HTTPException(503, '媒体库暂不可用，请检查 NAS 和媒体服务器连接')
    response.headers['Cache-Control'] = 'no-store'
    return {'owned': sorted(requested.intersection(map(library._identifier, items)))}


def _session_digest(cookie: str) -> bytes:
    return hashlib.sha256(cookie.encode()).digest()


@router.post('/drafts', status_code=201)
def create_draft(body: BackfillMetadata, request: Request, response: Response) -> dict:
    cookie = _session_cookie(request)
    now = time.monotonic()
    key = secrets.token_urlsafe(32)
    with _draft_lock:
        for expired in [key for key, record in _drafts.items() if record[0] <= now]:
            del _drafts[expired]
        if len(_drafts) >= 1024:
            raise HTTPException(429, '待回填项目过多，请稍后重试')
        _drafts[key] = (now + 600, _session_digest(cookie), body.model_dump())
    response.headers['Cache-Control'] = 'no-store'
    return {'draft': key}


def _session_cookie(request: Request) -> str:
    token = session_token_for(request)
    if not token:
        raise HTTPException(401, '未登录')
    return token


@router.post('/drafts/{key}')
def consume_draft(key: str, request: Request, response: Response) -> dict:
    cookie = _session_cookie(request)
    with _draft_lock:
        record = _drafts.get(key)
        if not record or record[0] <= time.monotonic() or not secrets.compare_digest(record[1], _session_digest(cookie)):
            raise HTTPException(410, '回填草稿已过期、已使用或不属于当前登录，请从 JavDB 重新回填')
        del _drafts[key]
    response.headers['Cache-Control'] = 'no-store'
    return record[2]
