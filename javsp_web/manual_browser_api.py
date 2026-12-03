"""Worker capability endpoint and administrator-only interactive desktop."""
import sys
from urllib.parse import urlsplit
from fastapi import APIRouter, Depends, Header, HTTPException, Request, WebSocket
from pydantic import BaseModel, Field

from .auth import SESSION_COOKIE, current_user, require_admin
from .browser_manager import manager
from .login_security import origin_allowed
from .storage import VENDOR_DIR
from .vnc_proxy import forward_vnc

router = APIRouter(prefix='/api/manual-browser')


class BrowserFetch(BaseModel):
    url: str = Field(min_length=1, max_length=4096)
    timeout: float = Field(default=180, ge=1, le=300)
    cookies: dict[str, str] = Field(default_factory=dict, max_length=100)
    proxy: str = Field(default='', max_length=2048)


def internal_access(request: Request, token):
    if not request.client or request.client.host not in ('127.0.0.1', '::1', 'testclient'):
        raise HTTPException(status_code=403, detail='人工验证内部接口仅供本机任务调用')
    try: manager._scope(token)
    except ValueError: raise HTTPException(status_code=403, detail='人工验证任务令牌已失效') from None


@router.post('/internal/fetch')
def fetch(body: BrowserFetch, request: Request, x_javsp_browser_token: str = Header(default='')):
    internal_access(request, x_javsp_browser_token)
    if str(VENDOR_DIR) not in sys.path: sys.path.insert(0, str(VENDOR_DIR))
    from javsp.flaresolverr import browser_proxy_url
    parsed = urlsplit(body.url)
    if parsed.scheme not in ('http', 'https') or not parsed.hostname or parsed.username is not None:
        raise HTTPException(status_code=400, detail='人工验证目标网址无效')
    try: return manager.start(x_javsp_browser_token, body.url, body.timeout, body.cookies, browser_proxy_url(body.proxy))
    except ValueError as exc: raise HTTPException(status_code=400, detail=str(exc)) from None


@router.get('/internal/result/{job_id}')
def result(job_id: str, request: Request, x_javsp_browser_token: str = Header(default='')):
    internal_access(request, x_javsp_browser_token)
    try: return manager.result(x_javsp_browser_token, job_id)
    except ValueError as exc: raise HTTPException(status_code=404, detail=str(exc)) from None


@router.get('')
def sessions(_: dict = Depends(require_admin)):
    return {'sessions': manager.status()}


@router.delete('/{session_id}')
def cancel(session_id: str, _: dict = Depends(require_admin)):
    if not manager.cancel(session_id): raise HTTPException(status_code=404, detail='验证会话已结束')
    return {'ok': True}


@router.websocket('/{session_id}/desktop')
async def desktop(session_id: str, websocket: WebSocket):
    def allowed():
        if not origin_allowed(websocket.headers.get('origin'), websocket.headers.get('host')): return False
        try: return current_user(websocket.cookies.get(SESSION_COOKIE)).get('role') == 'admin' and manager.browser_active(session_id)
        except HTTPException: return False
    await forward_vnc(websocket, allowed)
