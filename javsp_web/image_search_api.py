"""Authenticated image index operations and in-memory image uploads."""
from contextlib import asynccontextmanager
from typing import Annotated
import sqlite3

from anyio import CapacityLimiter, fail_after
from fastapi import APIRouter, Depends, HTTPException, Path as PathParam, Request, Response
from pydantic import BaseModel, StrictBool
from starlette.concurrency import run_in_threadpool

from . import storage
from .auth import current_user, require_admin
from .image_search import ImageIndex
from .image_search_features import InvalidImage, MAX_UPLOAD, MIME_FORMAT, UnsupportedImage

router = APIRouter(prefix='/api/image-search')


@asynccontextmanager
async def lifespan(app):
    index = ImageIndex(storage.DATA_DIR / 'image-search.sqlite3')
    app.state.image_search = index
    app.state.image_thumbnail_limiter = CapacityLimiter(2)
    index.start()
    try:
        yield
    finally:
        await run_in_threadpool(index.stop)


class PauseBody(BaseModel):
    paused: StrictBool


def index_for(request: Request) -> ImageIndex:
    index = getattr(request.app.state, 'image_search', None)
    if index is None:
        raise HTTPException(503, '图片索引正在启动，请稍后重试')
    return index


@router.get('/status', dependencies=[Depends(current_user)])
def status(request: Request, response: Response):
    response.headers['Cache-Control'] = 'no-store'
    return index_for(request).status()


@router.post('/rebuild', status_code=202, dependencies=[Depends(require_admin)])
def rebuild(request: Request):
    return index_for(request).schedule_rebuild()


@router.post('/pause', dependencies=[Depends(require_admin)])
def pause(request: Request, body: PauseBody):
    return index_for(request).set_paused(body.paused)


@router.post('/query', dependencies=[Depends(current_user)], openapi_extra={
    'requestBody': {'required': True, 'content': {mime: {'schema': {'type': 'string', 'format': 'binary'}} for mime in MIME_FORMAT}},
})
async def query_image(request: Request, response: Response):
    index = index_for(request)
    state = index.status()
    if not state['ready']:
        raise HTTPException(503, state['detail'] or '图片索引尚未就绪，请稍后重试')
    mime = request.headers.get('content-type', '').split(';', 1)[0].strip().lower()
    if mime not in MIME_FORMAT:
        raise HTTPException(415, '仅支持 JPEG、PNG 或 WebP 图片')
    length = request.headers.get('content-length', '')
    if length.isascii() and length.isdecimal() and (len(length) > 12 or int(length) > MAX_UPLOAD):
        raise HTTPException(413, '图片不能超过 8 MiB')
    if not index.query_slots.acquire(blocking=False):
        raise HTTPException(429, '图搜正在处理其他图片，请稍后重试')
    try:
        content = bytearray()
        with fail_after(15):
            async for chunk in request.stream():
                if len(content) + len(chunk) > MAX_UPLOAD:
                    raise HTTPException(413, '图片不能超过 8 MiB')
                content.extend(chunk)
        matches = await run_in_threadpool(index.search, content, mime)
    except TimeoutError as exc:
        raise HTTPException(408, '上传超时，请重新提交图片') from exc
    except UnsupportedImage as exc:
        raise HTTPException(415, str(exc)) from exc
    except InvalidImage as exc:
        raise HTTPException(422, str(exc)) from exc
    except sqlite3.Error as exc:
        raise HTTPException(503, 'SQLite 图片索引暂不可读，请检查索引状态') from exc
    finally:
        index.query_slots.release()
    response.headers['Cache-Control'] = 'no-store'
    return {'results': matches}


@router.get('/images/{image_id}', dependencies=[Depends(current_user)])
async def matched_image(request: Request, image_id: Annotated[str, PathParam(pattern=r'^[a-f0-9]{64}$')]):
    index = index_for(request)
    if not index.status()['ready']:
        raise HTTPException(503, '图片索引尚未就绪')
    try:
        limiter = request.app.state.image_thumbnail_limiter
        async with limiter:
            content = await run_in_threadpool(index.thumbnail, image_id)
    except (InvalidImage, sqlite3.Error) as exc:
        raise HTTPException(503, '无法读取索引图片，请刷新或重新查询') from exc
    if content is None:
        raise HTTPException(404, '匹配图片已失效')
    return Response(content, media_type='image/jpeg', headers={'Cache-Control': 'private, no-store'})
