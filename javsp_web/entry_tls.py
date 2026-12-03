"""Listener plan for plain HTTP, direct TLS, or native dual HTTP+TLS.

The default deployment is HTTP behind a reverse proxy. Setting a certificate and
key makes the main port HTTPS, as before. Adding ``JAVSP_WEB_TLS_PORT`` keeps the
main port HTTP and opens a second HTTPS listener in the same process and lifespan.
"""
from __future__ import annotations

import os
from dataclasses import dataclass
from pathlib import Path

CERT_ENV = "JAVSP_WEB_TLS_CERTFILE"
KEY_ENV = "JAVSP_WEB_TLS_KEYFILE"
TLS_PORT_ENV = "JAVSP_WEB_TLS_PORT"
HOST_ENV = "JAVSP_WEB_HOST"
PORT_ENV = "JAVSP_WEB_PORT"
DEFAULT_PORT = 8090


def _port(label: str, value: object) -> int:
    raw = str(value).strip()
    try:
        port = int(raw)
    except ValueError:
        raise ValueError(f"{label} 必须是 1-65535 的整数：{raw or value!r}") from None
    if not 1 <= port <= 65535:
        raise ValueError(f"{label} 必须是 1-65535 的整数：{port}")
    return port


def tls_enabled(environ=None) -> bool:
    environ = os.environ if environ is None else environ
    return bool(str(environ.get(CERT_ENV, "")).strip() and str(environ.get(KEY_ENV, "")).strip())


def tls_options(environ=None) -> dict[str, str]:
    """Return uvicorn TLS arguments, or {} for plain HTTP.

    Reverse-proxy TLS is the default deployment and leaves both variables unset.
    """
    environ = os.environ if environ is None else environ
    cert = str(environ.get(CERT_ENV, "")).strip()
    key = str(environ.get(KEY_ENV, "")).strip()
    if not cert and not key:
        return {}
    if not cert or not key:
        raise ValueError(f"{CERT_ENV} 与 {KEY_ENV} 必须同时设置")
    for label, value in ((CERT_ENV, cert), (KEY_ENV, key)):
        if not Path(value).is_file():
            raise ValueError(f"{label} 指向的文件不存在：{value}")
    return {"ssl_certfile": cert, "ssl_keyfile": key}


def dual_tls_enabled(environ=None) -> bool:
    """True only when both certificate material and a second TLS port are set."""
    environ = os.environ if environ is None else environ
    return tls_enabled(environ) and bool(str(environ.get(TLS_PORT_ENV, "")).strip())


@dataclass(frozen=True)
class ListenerPlan:
    host: str
    http_port: int
    tls_port: int | None
    tls_options: dict[str, str]

    @property
    def dual_tls(self) -> bool:
        return self.tls_port is not None


def plan_listeners(environ=None) -> ListenerPlan:
    """Resolve and validate every listener before the process starts serving."""
    environ = os.environ if environ is None else environ
    tls = tls_options(environ)
    raw_tls_port = str(environ.get(TLS_PORT_ENV, "")).strip()
    if raw_tls_port and not tls:
        raise ValueError(f"设置 {TLS_PORT_ENV} 时必须同时设置 {CERT_ENV} 与 {KEY_ENV}")
    http_port = _port(PORT_ENV, environ.get(PORT_ENV, DEFAULT_PORT))
    tls_port = _port(TLS_PORT_ENV, raw_tls_port) if raw_tls_port else None
    if tls_port is not None and tls_port == http_port:
        raise ValueError(f"{TLS_PORT_ENV} 不能与 {PORT_ENV} 相同（{http_port}）")
    host = str(environ.get(HOST_ENV, "127.0.0.1")).strip() or "127.0.0.1"
    return ListenerPlan(host=host, http_port=http_port, tls_port=tls_port, tls_options=tls)


def internal_scheme(environ=None) -> str:
    """Scheme for loopback self-calls and health probes of our own process.

    In dual mode the loopback endpoint is the main HTTP port. Single TLS keeps
    using HTTPS on the main port; plain HTTP stays HTTP.
    """
    environ = os.environ if environ is None else environ
    return "https" if tls_enabled(environ) and not dual_tls_enabled(environ) else "http"
