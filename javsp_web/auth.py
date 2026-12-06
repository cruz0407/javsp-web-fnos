from __future__ import annotations

import secrets
import threading
import time
from collections.abc import Mapping
from typing import Any

from fastapi import Depends, HTTPException, Request, status

from .login_security import login_context
from .storage import find_user_by_id

# HTTPS sessions keep the historical name so an upgrade does not log them out.
# HTTP gets a distinct name: browsers never send the Secure cookie over HTTP, so a
# shared name made HTTP login set a cookie that strict browsers silently dropped
# (and lenient ones could use to replace the HTTPS session).
SESSION_COOKIE = "javsp_web_session"
HTTP_SESSION_COOKIE = "javsp_web_session_http"
SESSION_COOKIES = (SESSION_COOKIE, HTTP_SESSION_COOKIE)
_sessions: dict[str, tuple[str, str, float]] = {}
_session_lock = threading.RLock()


def create_session(user: dict) -> str:
    """Bind to the exact account snapshot whose password was verified."""
    token = secrets.token_urlsafe(32)
    with _session_lock:
        _sessions[token] = (user["user_id"], user["auth_version"], time.time() + 60 * 60 * 12)
    return token


def remove_session(token: str | None) -> None:
    if token:
        with _session_lock:
            _sessions.pop(token, None)


def session_cookie_name(secure: bool) -> str:
    return SESSION_COOKIE if secure else HTTP_SESSION_COOKIE


def session_token(cookies: Mapping[str, str], secure: bool) -> str | None:
    """Prefer the cookie written for this scheme, then the historical name.

    On HTTPS both names can arrive (the HTTP cookie is not Secure), so the Secure
    cookie wins and the HTTP session cannot displace it. On HTTP a pre-upgrade
    non-Secure cookie under the historical name remains usable until re-login.
    """
    preferred, fallback = SESSION_COOKIES if secure else tuple(reversed(SESSION_COOKIES))
    return cookies.get(preferred) or cookies.get(fallback)


def session_token_for(connection: Any) -> str | None:
    secure = login_context(connection)[1] or connection.url.scheme == "wss"
    return session_token(connection.cookies, secure)


def authenticate(token: str | None) -> dict:
    if not token:
        raise HTTPException(status_code=status.HTTP_401_UNAUTHORIZED, detail="未登录")
    with _session_lock:
        record = _sessions.get(token)
        if not record or len(record) != 3 or record[2] <= time.time():
            _sessions.pop(token, None)
            raise HTTPException(status_code=status.HTTP_401_UNAUTHORIZED, detail="登录已过期")
    user = find_user_by_id(record[0])
    if not user or user.get("auth_version") != record[1]:
        remove_session(token)
        raise HTTPException(status_code=status.HTTP_401_UNAUTHORIZED, detail="登录已失效，请重新登录")
    return {"username": user["username"], "role": user.get("role", "operator")}


def current_user(request: Request) -> dict:
    return authenticate(session_token_for(request))


def current_user_for(connection: Any) -> dict:
    """Authenticate a WebSocket (or anything exposing cookies/url/client/headers)."""
    return authenticate(session_token_for(connection))


def require_admin(user: dict = Depends(current_user)) -> dict:
    if user.get("role") != "admin":
        raise HTTPException(status_code=status.HTTP_403_FORBIDDEN, detail="需要管理员权限")
    return user


def require_operator(user: dict = Depends(current_user)) -> dict:
    """Existing management roles: administrator or operator."""
    if user.get("role") not in ("admin", "operator"):
        raise HTTPException(status_code=status.HTTP_403_FORBIDDEN, detail="需要管理员或操作员权限")
    return user
